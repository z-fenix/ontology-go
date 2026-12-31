//go:build integration

package oms

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

const (
	sharedTableFirstOrg  = "org_shared_table_first"
	sharedTableSecondOrg = "org_shared_table_second"
	sharedTableRole      = "onto_shared_table_service"
)

// sharedTableFixture has two organizations whose ontologies "plant" use the same obj.* tables. The service logs in with
// a role that row-level security applies to, as in production.
type sharedTableFixture struct {
	t      *testing.T
	admin  *pgxpool.Pool
	pool   *pgxpool.Pool
	svc    *Service
	store  *Store
	first  context.Context
	second context.Context
}

func newSharedTableFixture(t *testing.T) *sharedTableFixture {
	t.Helper()
	ctx, admin, _, _ := setup(t)
	f := &sharedTableFixture{t: t, admin: admin,
		first: tenant.WithOrg(ctx, sharedTableFirstOrg), second: tenant.WithOrg(ctx, sharedTableSecondOrg)}
	t.Cleanup(func() { // after the role and its schema obj are gone
		f.exec(`TRUNCATE oms.branch, oms.ontology_version, oms.type_registry, oms.applied_migration CASCADE`)
		f.exec(`DELETE FROM oms.ontology`)
		f.exec(`CREATE SCHEMA IF NOT EXISTS obj`)
	})
	f.pool = tenanttest.ServicePool(t, admin, sharedTableRole, "oms", "iam", "edits", "query", "authz", "automate", "indexer")
	f.exec(`DROP SCHEMA obj CASCADE`) // the service creates it and owns its tables
	f.exec(`DO $$ BEGIN EXECUTE format('GRANT CREATE ON DATABASE %I TO ` + sharedTableRole + `', current_database()); END $$`)
	f.store = NewStore(f.pool)
	f.svc = NewService(f.store)
	return f
}

func (f *sharedTableFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.admin.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%v\n%s", err, sql)
	}
}

const sharedTableOntology = "ontology:\n  apiName: plant\n  displayName: Plant\n  connectors:\n    erp: { kind: postgres }\n"

// siteFiles is an ontology without assets.
func siteFiles() []SourceFile {
	return []SourceFile{{Path: "ontology.yaml", Content: sharedTableOntology}, {Path: "site.yaml", Content: `objectTypes:
  - apiName: Site
    displayName: Site
    primaryKey: siteId
    titleProperty: siteId
    datasource: { connector: erp, table: erp_sites }
    properties:
      siteId: { type: string, required: true }
`}}
}

// plantFiles adds assets with the given properties to siteFiles, and a link between assets with the given ones.
func plantFiles(assetProps, linkProps string) []SourceFile {
	if linkProps != "" {
		linkProps = "    properties:\n" + linkProps
	}
	return append(siteFiles(), SourceFile{Path: "asset.yaml", Content: `objectTypes:
  - apiName: Asset
    displayName: Asset
    primaryKey: assetId
    titleProperty: assetId
    datasource: { connector: erp, table: erp_assets }
    properties:
      assetId: { type: string, required: true }
` + assetProps}, SourceFile{Path: "links.yaml", Content: `linkTypes:
  - apiName: spareAssets
    from: { objectType: Asset, apiName: spares, cardinality: MANY }
    to: { objectType: Asset, apiName: spareOf, cardinality: MANY }
    joinTable: { connector: erp, table: erp_spares, fromColumn: asset, toColumn: spare }
` + linkProps})
}

func (f *sharedTableFixture) publish(ctx context.Context, files []SourceFile) {
	f.t.Helper()
	res, err := f.svc.Publish(ctx, PublishInput{Ontology: "plant", Actor: "alice", Files: files})
	if err != nil {
		f.t.Fatalf("publish: %v (%+v)", err, res)
	}
}

// asset reads an asset as the organization of ctx.
func (f *sharedTableFixture) asset(ctx context.Context, pk string) map[string]any {
	f.t.Helper()
	ont, err := f.store.GetActiveCompiled(ctx, "plant")
	if err != nil {
		f.t.Fatal(err)
	}
	obj, err := objstore.New(f.pool).Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: pk})
	if err != nil {
		f.t.Fatalf("read asset %s: %v", pk, err)
	}
	return obj.Props
}

func TestIntegrationFirstPublishAddsMissingColumnsToASharedTable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before []SourceFile // what the second organization has published already
	}{
		{"first version of the ontology", nil},
		{"new object type", siteFiles()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSharedTableFixture(t)
			f.publish(f.first, plantFiles("", ""))
			f.exec(`INSERT INTO obj.plant__asset (_org_id, _pk, _rid, asset_id) VALUES ($1, 'A-1', 'ri.first', 'A-1')`, sharedTableFirstOrg)
			if tc.before != nil {
				f.publish(f.second, tc.before)
			}

			f.publish(f.second, plantFiles("      legacyNotes: { type: string }\n", "      quantity: { type: integer }\n"))
			f.exec(`INSERT INTO obj.plant__asset (_org_id, _pk, _rid, asset_id, legacy_notes)
VALUES ($1, 'A-1', 'ri.second', 'A-1', 'keep me')`, sharedTableSecondOrg)
			f.exec(`INSERT INTO obj.plant__link_spare_assets (_org_id, from_pk, to_pk, _source, quantity) VALUES ($1, 'A-1', 'A-1', 'EDIT', 3)`, sharedTableSecondOrg)

			if got := f.asset(f.second, "A-1"); got["legacyNotes"] != "keep me" {
				t.Errorf("second organization reads %v", got)
			}
			var link map[string]any
			ont, err := f.store.GetActiveCompiled(f.second, "plant")
			if err != nil {
				t.Fatal(err)
			}
			if err := pgx.BeginFunc(f.second, f.pool, func(tx pgx.Tx) (err error) {
				if err := tenant.ApplyTx(f.second, tx); err != nil {
					return err
				}
				link, err = objstore.GetLinkProps(f.second, tx, ont, "spareAssets", "A-1", "A-1")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if link["quantity"] != int64(3) {
				t.Errorf("link properties = %v", link)
			}
			if got := f.asset(f.first, "A-1"); got["assetId"] != "A-1" || got["legacyNotes"] != nil {
				t.Errorf("first organization reads %v", got)
			}
		})
	}
}

// A column that is added to a table has the index and the check that it has in a new table.
func TestIntegrationFirstPublishAddsAGeoShapeToASharedTable(t *testing.T) {
	f := newSharedTableFixture(t)
	f.publish(f.first, plantFiles("", ""))
	f.publish(f.second, plantFiles("      footprint: { type: geoshape }\n", ""))
	insert := `INSERT INTO obj.plant__asset (_org_id, _pk, _rid, asset_id, footprint) VALUES ($1, $2, $2, $2, ST_GeomFromText($3, 4326))`
	f.exec(insert, sharedTableSecondOrg, "A-1", "POLYGON((0 0, 1 0, 1 1, 0 0))")
	_, err := f.admin.Exec(context.Background(), insert, sharedTableSecondOrg, "A-2", "POLYGON((0 0, 1 1, 0 1, 1 0, 0 0))")
	if err == nil || !strings.Contains(err.Error(), "check constraint") {
		t.Errorf("invalid geometry: err = %v, want a violated check constraint", err)
	}
	if f.asset(f.second, "A-1")["footprint"] == nil {
		t.Error("the shape cannot be read")
	}
}

func TestIntegrationPublishRefusesColumnsOfAnotherType(t *testing.T) {
	text := "      legacyNotes: { type: string }\n"
	for _, tc := range []struct {
		name, assets, links string
		before              []SourceFile
		property, needs     string
	}{
		{"first version of the ontology", "      legacyNotes: { type: integer }\n", "", nil, "Asset.legacyNotes", "INTEGER"},
		{"new object type", "      legacyNotes: { type: integer }\n", "", siteFiles(), "Asset.legacyNotes", "INTEGER"},
		{"new property", "      legacyNotes: { type: integer }\n", "", plantFiles("", ""), "Asset.legacyNotes", "INTEGER"},
		{"other precision", "      weight: { type: \"decimal(10,3)\" }\n", "", nil, "Asset.weight", "NUMERIC(10,3)"},
		{"first version of a link", "", "      remark: { type: integer }\n", nil, "spareAssets.remark", "INTEGER"},
		{"new property of a link", "", "      remark: { type: integer }\n", plantFiles("", ""), "spareAssets.remark", "INTEGER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSharedTableFixture(t)
			f.publish(f.first, plantFiles(text+"      weight: { type: \"decimal(12,2)\" }\n", "      remark: { type: string }\n"))
			f.exec(`INSERT INTO obj.plant__asset (_org_id, _pk, _rid, asset_id, legacy_notes) VALUES ($1, 'A-1', 'ri.first', 'A-1', 'keep me')`, sharedTableFirstOrg)
			if tc.before != nil {
				f.publish(f.second, tc.before)
			}

			res, err := f.svc.Publish(f.second, PublishInput{Ontology: "plant", Actor: "alice", Files: plantFiles(tc.assets, tc.links)})
			var ae *apperr.Error
			if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusConflict || ae.Code != "COLUMN_TYPE_CONFLICT" {
				t.Fatalf("err = %v, want 409 COLUMN_TYPE_CONFLICT", err)
			}
			if !strings.Contains(ae.Message, tc.property) || !strings.Contains(ae.Message, tc.needs) {
				t.Errorf("message = %q, want it to name %s and %s", ae.Message, tc.property, tc.needs)
			}
			if res == nil || res.Status != StatusFailed {
				t.Errorf("result = %+v, want %s", res, StatusFailed)
			}
			// Neither the answer nor the stored version tells about the other organization or its column.
			var stored string
			if err := f.admin.QueryRow(context.Background(), `SELECT status || ' ' || error::text FROM oms.ontology_version
WHERE org_id = $1 ORDER BY version DESC LIMIT 1`, sharedTableSecondOrg).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(stored, StatusFailed+" ") {
				t.Errorf("stored version = %s", stored)
			}
			for _, text := range []string{err.Error(), ae.Message, stored} {
				for _, secret := range []string{sharedTableFirstOrg, "organization", "NUMERIC(12,2)", "numeric(12,2)", "TEXT", "text"} {
					if strings.Contains(text, secret) {
						t.Errorf("%q reveals %q", text, secret)
					}
				}
			}
			if got := f.asset(f.first, "A-1"); got["legacyNotes"] != "keep me" {
				t.Errorf("first organization reads %v", got)
			}
		})
	}
}
