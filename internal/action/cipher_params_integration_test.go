//go:build integration

package action

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// An action that has to wait keeps its parameters in the database. What goes into an encrypted property must not be
// readable there, nor in what the API answers, and still arrive when the action runs.
func TestIntegrationWaitingActionsKeepNoPlaintext(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	run := strconv.FormatInt(time.Now().UnixNano(), 36)
	ontology, org := "keep_"+run, "org-"+run
	ctx := tenant.WithOrg(t.Context(), org)

	changeContact := func(name, approval string) string {
		return "  - apiName: " + name + "\n" + approval + `    parameters:
      customer: { type: objectRef<Customer>, required: true }
      phone: { type: string, required: true }
      badge: { type: integer, required: true }
      reason: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{customer}}"
          set: { phone: "+86{{phone}}", badge: "{{string(badge)}}", name: "{{reason}}" }
`
	}
	loaded, diags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: " + ontology + "\n  displayName: Kept parameters\n  cipherChannels:\n    - apiName: piiVault\n")},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Customer
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      phone: { type: string, cipher: { channel: piiVault, maskPattern: last4 } }
      badge: { type: string, cipher: { channel: piiVault } }
`)},
		"actions.yaml": {Data: []byte(`actionTypes:
  - apiName: createCustomer
    parameters: { id: { type: string, required: true } }
    rules:
      - createObject: { objectType: Customer, set: { id: "{{id}}", name: "{{id}}" } }
` + changeContact("changeContact", "") + changeContact("changeContactApproved", "    approval:\n      stages: [{ name: lead, approverGroups: [leads] }]\n"))},
	}, ".")
	ont, compiled := spec.Compile(loaded)
	if diags = append(diags, compiled...); diags.HasErrors(false) {
		t.Fatal(diags)
	}
	ont.Version = 1
	ddl, err := objstore.PlanDDL(nil, ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range ddl {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+ont.ObjectTypes["Customer"].TableName+" CASCADE")
	})

	vault, err := secrets.NewStore(pool, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO iam.cipher_license (id, org_id, ontology, channel, principal_kind, principal_id, permissions, granted_by)
VALUES ($1, $2, $3, 'piiVault', 'USER', 'alice', '{ENCRYPT}', 'admin')`, "lic-"+run, org, ontology); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	store := objstore.New(pool)
	eng := &Engine{Ontologies: staticOntForSched{ont: ont}, Objects: store, Authz: authz.AllowAll{}, Committer: NewPGCommitter(pool, store),
		Approvals: &PGApprovalStore{DB: pool}, ScheduledActions: &PGScheduledActionStore{DB: pool}, Scenarios: &objstore.PGScenarioStore{DB: pool},
		CipherStore: vault, CipherLicenses: &PGCipherLicenseChecker{Pool: pool}, Now: func() time.Time { return now }}
	worker := &ScheduledActionWorker{Engine: eng, Ontology: ontology, Now: func() time.Time { return now.Add(2 * time.Hour) },
		Requester: PresentRequester(&auth.RequesterTokens{Unverified: true})}
	alice := Actor{ID: "alice", OrgID: org, Kind: ActorUser}
	lead := Actor{ID: "eve", OrgID: org, Kind: ActorUser, Groups: []string{"leads"}}
	at := now.Add(time.Hour)

	approve := func(t *testing.T, res *ApplyResult) any {
		ar, err := eng.GetApproval(ctx, ontology, res.ApprovalID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.DecideApproval(ctx, ontology, res.ApprovalID, lead, "APPROVE", ""); err != nil {
			t.Fatal(err)
		}
		return ar
	}
	runDue := func(t *testing.T, res *ApplyResult) any {
		rec, err := eng.ScheduledActions.Get(ctx, ontology, res.ScheduledActionID)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := worker.ProcessDueOnce(ctx); err != nil || n != 1 {
			t.Fatalf("processed %d actions: %v", n, err)
		}
		return rec
	}
	// The values are searched for as text, so they are long enough not to turn up in a random identifier or a digest.
	for name, tc := range map[string]struct {
		action   string
		at       *time.Time
		scenario bool
		finish   func(*testing.T, *ApplyResult) any // returns what the API answers about the waiting action
	}{
		"approval": {action: "changeContactApproved", finish: approve},
		"schedule": {action: "changeContact", at: &at, finish: runDue},
		"approval and schedule": {action: "changeContactApproved", at: &at, finish: func(t *testing.T, res *ApplyResult) any {
			return []any{approve(t, res), runDue(t, res)}
		}},
		"scenario": {action: "changeContact", scenario: true, finish: func(t *testing.T, res *ApplyResult) any {
			det, err := eng.GetScenarioDetail(ctx, ontology, res.ScenarioID, alice)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := eng.CommitScenario(ctx, ontology, res.ScenarioID, alice); err != nil {
				t.Fatal(err)
			}
			return det.Steps
		}},
		"scenario brought up to date and approved": {action: "changeContactApproved", scenario: true, finish: func(t *testing.T, res *ApplyResult) any {
			var reb *RebaseScenarioResult
			if reb, err = eng.RebaseScenario(ctx, ontology, res.ScenarioID, alice, RebaseScenarioRequest{}); err != nil {
				t.Fatal(err)
			}
			commit, err := eng.CommitScenario(ctx, ontology, res.ScenarioID, alice)
			if err != nil {
				t.Fatal(err)
			}
			return []any{reb.Scenario.Steps, approve(t, commit.Commit)}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			pk := "C-" + strings.ReplaceAll(name, " ", "-")
			if _, err := eng.Apply(ctx, ApplyRequest{ActionType: "createCustomer", Actor: alice, Parameters: map[string]any{"id": pk}}); err != nil {
				t.Fatal(err)
			}
			req := ApplyRequest{ActionType: tc.action, Actor: alice, ScheduledAt: tc.at, IdempotencyKey: "key-" + pk,
				Parameters: map[string]any{"customer": pk, "phone": "13800135678", "badge": 1904041738, "reason": "moved"}}
			if tc.scenario {
				sc, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "contacts"})
				if err != nil {
					t.Fatal(err)
				}
				req.ScenarioID = sc.ScenarioID
			}
			res, err := eng.Apply(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if tc.at != nil {
				again, err := eng.Apply(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				if again.ScheduledActionID != res.ScheduledActionID || again.ApprovalID != res.ApprovalID {
					t.Errorf("repeating the request gave %+v, want the action of %+v", again, res)
				}
			}
			answer, err := json.Marshal(tc.finish(t, res))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{`"phone":"****5678"`, `"badge":"********"`, `"reason":"moved"`, `"customer":"` + pk + `"`} {
				if !strings.Contains(string(answer), want) {
					t.Errorf("the API should show %s, got %s", want, answer)
				}
			}
			if strings.Contains(string(answer), "13800135678") || strings.Contains(string(answer), "1904041738") || strings.Contains(string(answer), secrets.CipherEnvelopePrefix+parameterChannel) {
				t.Errorf("the API shows a secret: %s", answer)
			}

			ref := objstore.ObjectRef{Type: "Customer", PK: pk}
			objs, err := store.GetMany(ctx, ont, []objstore.ObjectRef{ref})
			if err != nil || objs[ref] == nil {
				t.Fatalf("read %s: %v", ref, err)
			}
			for prop, want := range map[string]string{"phone": "+8613800135678", "badge": "1904041738"} {
				stored, _ := objs[ref].Props[prop].(string)
				if got, _, err := vault.OpenCipherValue(ctx, "piiVault", stored); err != nil || got != want {
					t.Errorf("%s holds %q (%v), want %q", prop, got, err, want)
				}
			}
			if objs[ref].Props["name"] != "moved" {
				t.Errorf("name = %v", objs[ref].Props["name"])
			}
		})
	}

	// Nothing that belongs to the tests' organisation may hold the values, wherever it is.
	rows, err := pool.Query(ctx, `SELECT table_schema || '.' || table_name FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
WHERE table_schema IN ('edits', 'obj', 'obj_history', 'audit') AND column_name IN ('org_id', '_org_id') AND table_type = 'BASE TABLE' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil || len(tables) < 10 {
		t.Fatalf("tables %v: %v", tables, err)
	}
	waiting := 0
	for _, table := range tables {
		var n, leaks int
		if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE r::text ~ '13800135678|1904041738') FROM `+table+` r WHERE r::text LIKE '%' || $1 || '%'`, org).Scan(&n, &leaks); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if leaks > 0 {
			t.Errorf("%d of %d rows of %s hold plaintext", leaks, n, table)
		}
		if n > 0 && (table == "edits.approval_request" || table == "edits.scheduled_action" || table == "edits.scenario_action") {
			waiting++
		}
	}
	if waiting != 3 {
		t.Errorf("looked at %d of the 3 tables that keep parameters", waiting)
	}
}
