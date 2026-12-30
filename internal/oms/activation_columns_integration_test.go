//go:build integration

package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// activateFirst asks for the activation of the caller's version 1 over HTTP.
func (f *reclaimFixture) activateFirst() (status int, body string) {
	f.t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.srv.URL+"/api/v1/ontologies/plant/versions/1/activate", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Actor-Groups", "sys_admin")
	req.Header.Set(tenant.OrgHeader, reclaimCaller)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw bytes.Buffer
	if _, err := raw.ReadFrom(resp.Body); err != nil {
		f.t.Fatal(err)
	}
	return resp.StatusCode, raw.String()
}

// wantActive checks which version of the caller is active, and that its objects can be read.
func (f *reclaimFixture) wantActive(version int64) {
	f.t.Helper()
	ont, err := f.store.GetActiveCompiled(f.caller, "plant")
	if err != nil {
		f.t.Fatal(err)
	}
	if ont.Version != version {
		f.t.Errorf("active version = %d, want %d", ont.Version, version)
	}
	if _, err := objstore.New(f.store.db).Get(f.caller, ont, objstore.ObjectRef{Type: "Asset", PK: "A-1"}); err != nil {
		f.t.Errorf("read an object with version %d: %v", ont.Version, err)
	}
	var status string
	if err := f.admin.QueryRow(context.Background(), `SELECT string_agg(version::text, ',') FROM oms.ontology_version
WHERE org_id = $1 AND status = 'ACTIVE'`, reclaimCaller).Scan(&status); err != nil {
		f.t.Fatal(err)
	}
	if want := string(rune('0' + version)); status != want {
		f.t.Errorf("versions with the status ACTIVE: %s, want %s", status, want)
	}
}

func (f *reclaimFixture) addAsset() {
	f.t.Helper()
	f.exec(`INSERT INTO obj.plant__asset (_org_id, _pk, _rid, asset_id) VALUES ($1, 'A-1', 'ri.a1', 'A-1')`, reclaimCaller)
}

// A version whose column was dropped cannot be read, so it must not become active until the column exists again.
func TestIntegrationActivationRefusesVersionsWithDroppedColumns(t *testing.T) {
	f := newReclaimFixture(t)
	f.dropLegacyNotes(f.caller)
	f.addAsset()
	if _, res, raw := f.reclaim(reclaimForReal); res.ReclaimedCount != 1 {
		t.Fatalf("reclaim: %s", raw)
	}

	status, body := f.activateFirst()
	var refusal struct {
		ErrorCode string `json:"errorCode"`
		Message   string `json:"message"`
		Details   struct {
			MissingColumns []objstore.MissingColumn `json:"missingColumns"`
		} `json:"details"`
	}
	if err := json.Unmarshal([]byte(body), &refusal); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	want := objstore.MissingColumn{ObjectType: "Asset", Property: "legacyNotes", Table: "obj.plant__asset", Column: "legacy_notes"}
	if missing := refusal.Details.MissingColumns; status != http.StatusConflict || refusal.ErrorCode != "ROLLBACK_INCOMPATIBLE" ||
		!strings.Contains(refusal.Message, "obj.plant__asset.legacy_notes") || len(missing) != 1 || missing[0] != want {
		t.Errorf("status %d, want 409 ROLLBACK_INCOMPATIBLE naming %+v: %s", status, want, body)
	}
	f.wantActive(2)

	// A new version with the property adds the column again. Then version 1 fits the table, too.
	f.publish(f.caller, reclaimLegacyNotes+"      site: { type: string }\n", "")
	f.wantActive(3)
	if status, body := f.activateFirst(); status != http.StatusOK {
		t.Fatalf("activate version 1 with its column: status %d: %s", status, body)
	}
	f.wantActive(1)
}

// The column still exists when the activation starts, and is gone when the activation gets its turn.
func TestIntegrationActivationNoticesAColumnDroppedMeanwhile(t *testing.T) {
	f := newReclaimFixture(t)
	f.dropLegacyNotes(f.caller)
	f.addAsset()
	ctx := context.Background()
	reader, err := f.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(ctx) }()
	if _, err := reader.Exec(ctx, `LOCK TABLE obj.plant__asset IN ACCESS SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	reclaimed := make(chan string, 1)
	go func() {
		_, _, raw := f.reclaim(map[string]any{"dryRun": false, "retainVersions": 0, "lockTimeoutMs": 10000,
			"justification": "approved storage reclamation"})
		reclaimed <- raw
	}()
	f.waitForLocks(1)
	activated := make(chan error, 1)
	go func() { activated <- f.svc.ActivateVersion(f.caller, "plant", 1) }()
	f.waitForLocks(2)
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if raw := <-reclaimed; f.hasLegacyNotes() {
		t.Fatalf("the column is still there: %s", raw)
	}
	var refusal *apperr.Error
	if err := <-activated; !errors.As(err, &refusal) || refusal.Code != "ROLLBACK_INCOMPATIBLE" {
		t.Errorf("activation after the reclaim: err = %v, want ROLLBACK_INCOMPATIBLE", err)
	}
	f.wantActive(2)
}

// waitForLocks returns once n sessions of the service wait for a lock.
func (f *reclaimFixture) waitForLocks(n int) {
	f.t.Helper()
	waiting := 0
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err := f.admin.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
WHERE usename = $1 AND wait_event_type = 'Lock'`, reclaimRole).Scan(&waiting); err != nil {
			f.t.Fatal(err)
		}
		if waiting >= n {
			return
		}
	}
	f.t.Fatalf("%d sessions wait for a lock, want %d", waiting, n)
}
