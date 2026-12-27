package action

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
)

type allLicenses struct{}

func (allLicenses) HasCipherPermission(context.Context, string, string, string, []string, string) (bool, error) {
	return true, nil
}

// encryptedSummary is the engine of approvalTestFixture with a work order whose summary is encrypted.
func encryptedSummary(t *testing.T) (*Engine, *secrets.Store, *spec.ActionType, *fakeObjects) {
	t.Helper()
	eng, objs, _, _ := approvalTestFixture(t)
	vault, err := secrets.NewStore(nil, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	ont := eng.Ontologies.(fakeOnt).o
	ont.CipherChannels = map[string]*spec.CipherChannel{"piiVault": {APIName: "piiVault"}}
	ont.ObjectTypes["WorkOrder"].Properties["summary"].Cipher = &spec.PropertyCipherConfig{Channel: "piiVault", MaskPattern: spec.CipherMaskLast4}
	sealed, _, err := vault.SealCipherValue(t.Context(), "piiVault", spec.CipherMaskLast4, "SECRET")
	if err != nil {
		t.Fatal(err)
	}
	objs.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Props["summary"] = sealed
	eng.CipherStore, eng.CipherLicenses = vault, allLicenses{}

	at := ont.ActionTypes["updateBudget"]
	at.Parameters["text"] = &spec.ActionParam{APIName: "text", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TString}}
	at.ParamOrder = append(at.ParamOrder, "text")
	at.Approval.When, at.Approval.Stages = "", at.Approval.Stages[:1]
	at.Rules[0].Set = map[string]string{"summary": "{{text}}"}
	return eng, vault, at, objs
}

// Publishing refuses conditions on encrypted properties. One that it cannot recognise must not be decided by ciphertext.
func TestConditionsNeverSeeCiphertext(t *testing.T) {
	bob := Actor{ID: "bob", OrgID: "default", Kind: ActorUser}
	params := map[string]any{"wo": "WO-1", "cost": 10, "text": "summary"}
	for _, expr := range []string{`wo["summary"] != "SECRET"`, `wo[text] != "SECRET"`, `wo[text].startsWith("CIPHER")`} {
		eng, _, at, _ := encryptedSummary(t)
		at.SubmissionCriteria = []spec.Criterion{{Expr: expr, Message: "no"}}
		if _, err := eng.Apply(t.Context(), ApplyRequest{ActionType: "updateBudget", Actor: bob, Parameters: params}); err == nil || apperr.As(err).Code != "SUBMISSION_CRITERIA_FAILED" {
			t.Errorf("criterion %s: %v, want SUBMISSION_CRITERIA_FAILED", expr, err)
		}
		eng, _, at, _ = encryptedSummary(t) // compiled conditions are kept
		at.Approval.When = expr
		if res, err := eng.Apply(t.Context(), ApplyRequest{ActionType: "updateBudget", Actor: bob, Parameters: params}); err == nil {
			t.Errorf("approval condition %s: the action went on as %s", expr, res.Status)
		}
	}
	eng, _, at, _ := encryptedSummary(t)
	at.SubmissionCriteria = []spec.Criterion{{Expr: `wo["status"] == "OPEN" && text != ""`, Message: "no"}}
	if _, err := eng.Apply(t.Context(), ApplyRequest{ActionType: "updateBudget", Actor: bob, Parameters: params}); err != nil {
		t.Errorf("a condition on other values: %v", err)
	}
}

// The ciphertext of a property is of no use as a parameter: nobody gets to write out what they may not decrypt.
func TestKeptParametersOpenOnlyWhatWasSealedForThem(t *testing.T) {
	eng, vault, _, objs := encryptedSummary(t)
	stolen := objs.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Props["summary"].(string)
	opened, err := eng.openParams(t.Context(), KeptParameters{"text": stolen, "list": []any{stolen, 1.5, nil}})
	if err != nil || opened["text"] != stolen || opened["list"].([]any)[0] != stolen {
		t.Errorf("ciphertext of a property: got %v, %v; want it as it was", opened, err)
	}
	forged := strings.Replace(stolen, "::piiVault::", "::"+parameterChannel+"::", 1)
	if opened, err := eng.openParams(t.Context(), KeptParameters{"text": forged}); err == nil {
		t.Errorf("ciphertext of a property under the name of parameters: got %v", opened)
	}
	own, err := vault.SealCipherMasked(t.Context(), parameterChannel, "****", `{"a":1}`)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(KeptParameters{"steps": []any{map[string]any{"text": own}}, "n": 1})
	if err != nil || string(raw) != `{"n":1,"steps":[{"text":"****"}]}` {
		t.Errorf("shown as %s, %v", raw, err)
	}
}

// While the key service does not answer, a due action waits; it does not fail for good.
func TestScheduledActionsWaitForTheKey(t *testing.T) {
	eng, vault, at, objs := encryptedSummary(t)
	at.Approval = nil
	sched := &memScheduledActions{}
	eng.ScheduledActions = sched
	due := eng.nowTime().Add(time.Hour)
	res, err := eng.Apply(t.Context(), ApplyRequest{ActionType: "updateBudget", Actor: Actor{ID: "bob", OrgID: "default", Kind: ActorUser},
		ScheduledAt: &due, Parameters: map[string]any{"wo": "WO-1", "cost": 10, "text": "13800135678"}})
	if err != nil || res.Status != StatusScheduled {
		t.Fatalf("schedule: %+v, %v", res, err)
	}
	if shown, _ := json.Marshal(sched.recs[0]); strings.Contains(string(shown), "13800135678") || !strings.Contains(string(shown), "****5678") {
		t.Errorf("shown as %s", shown)
	}
	worker := &ScheduledActionWorker{Engine: eng, Ontology: "mro", Now: func() time.Time { return due.Add(time.Minute) },
		Requester: func(context.Context, *ScheduledAction) (Actor, error) {
			return Actor{ID: "bob", OrgID: "default", Kind: ActorUser}, nil
		}}
	wrongKey, err := secrets.NewStore(nil, []byte("fedcba9876543210fedcba9876543210"))
	if err != nil {
		t.Fatal(err)
	}
	for _, unavailable := range []*secrets.Store{nil, wrongKey} {
		eng.CipherStore = unavailable
		if _, err := eng.openParams(t.Context(), sched.recs[0].Parameters); err == nil || apperr.As(err).HTTPStatus != http.StatusServiceUnavailable {
			t.Errorf("open without the key: %v, want 503", err)
		}
		if _, err := worker.ProcessDueOnce(t.Context()); err != nil || sched.recs[0].Status != ScheduledStatusExecuting {
			t.Fatalf("without the key: %s, %v", sched.recs[0].Status, err)
		}
	}
	eng.CipherStore = vault
	if _, err := worker.ProcessDueOnce(t.Context()); err != nil || sched.recs[0].Status != ScheduledStatusCommitted {
		t.Fatalf("with the key: %+v, %v", sched.recs[0], err)
	}
	stored := objs.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Props["summary"].(string)
	if text, _, err := vault.OpenCipherValue(t.Context(), "piiVault", stored); err != nil || text != "13800135678" {
		t.Errorf("the summary holds %q, %v", text, err)
	}
}
