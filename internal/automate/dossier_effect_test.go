package automate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type recordingNotifier struct{ subjects []string }

func (n *recordingNotifier) NotifyStep(_ context.Context, _, _ string, _ spec.AutomationNotifyStep, msg StepMessage) error {
	n.subjects = append(n.subjects, msg.Subject)
	return nil
}

// dossierPipeline runs an automation that makes a dossier and then tells bob its job, against a query-service that
// answers with status and answer. It returns the outcome, the requests query-service got and the notifications sent.
func dossierPipeline(t *testing.T, step spec.AutomationDossierStep, status int, answer string) (pipelineOutcome, []map[string]any, []string) {
	t.Helper()
	var requests []map[string]any
	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/ontologies/mro/reports/rpt_incident_pack/dossier-deliveries" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("request body: %v", err)
		}
		requests = append(requests, body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(querySrv.Close)
	notifier := &recordingNotifier{}
	l := launcher{
		notifier: notifier,
		functions: &HTTPFunctionInvoker{
			BaseURL: querySrv.URL,
			Client:  querySrv.Client(),
			Tokens:  &auth.RequesterTokens{Unverified: true},
		},
	}
	step.ReportID = "rpt_incident_pack"
	at := &spec.AutomationType{APIName: "incidentPack", Effects: []spec.AutomationEffectStep{
		{ID: "buildDossier", Kind: "generateDossier", GenerateDossier: &step},
		{ID: "tellBob", Kind: "notify", When: "steps.buildDossier.output.dossierJobId != ''", Notify: &spec.AutomationNotifyStep{
			Recipients: []string{"bob"}, Subject: "Job {{steps.buildDossier.output.dossierJobId}}",
		}},
	}}
	res := l.executeEffectsPipeline(context.Background(), &spec.CompiledOntology{APIName: "mro", Version: 1}, at, occasion{
		cause: "event:7", objectType: "Aircraft", pk: "B-9001",
		vars: map[string]any{"object": map[string]any{"tailNumber": "B-9001", "severity": "CRITICAL"}},
	}, 0, nil)
	return res, requests, notifier.subjects
}

func TestDossierStepDeliversOneDossierPerRecipient(t *testing.T) {
	res, requests, notified := dossierPipeline(t, spec.AutomationDossierStep{
		ParameterName: "aircraft",
		ObjectPK:      "{{object.tailNumber}}",
		ObjectType:    "Aircraft",
		Parameters:    map[string]string{"severity": "{{object.severity}}"},
		Justification: "Automated incident dossier for {{object.tailNumber}}",
		Recipients:    []string{"alice", "carol"},
	}, http.StatusCreated, `{"dossierJobId":"dos_1","snapshots":[{"snapshotId":"rsnp_1","recipientId":"alice"}],
		"skippedRecipients":[{"recipientId":"carol","errorCode":"OBJECT_NOT_FOUND"}]}`)
	if res.status != "COMMITTED" || res.err != nil {
		t.Fatalf("status %s, error %v", res.status, res.err)
	}
	if len(requests) != 1 {
		t.Fatalf("%d requests, want 1", len(requests))
	}
	req := requests[0]
	if req["objectPk"] != "B-9001" || req["objectType"] != "Aircraft" || req["parameterName"] != "aircraft" ||
		req["justification"] != "Automated incident dossier for B-9001" || req["parameters"].(map[string]any)["severity"] != "CRITICAL" {
		t.Errorf("request %v", req)
	}
	if got := req["recipients"].([]any); !slices.Equal(got, []any{"alice", "carol"}) {
		t.Errorf("recipients %v", got)
	}
	// A repeated run for the same cause has to be recognized by query-service.
	if key, _ := req["deliveryKey"].(string); !strings.Contains(key, "event:7") || !strings.Contains(key, "buildDossier") {
		t.Errorf("delivery key %q does not name the cause and the step", key)
	}
	// query-service tells the recipients; the only notification from here is the one of the next step.
	if !slices.Equal(notified, []string{"Job dos_1"}) {
		t.Errorf("notifications %q, want only the one of the notify step", notified)
	}
	if len(res.warnings) != 1 || !strings.Contains(res.warnings[0], "carol") || !strings.Contains(res.warnings[0], "OBJECT_NOT_FOUND") {
		t.Errorf("warnings %q do not say that carol got nothing", res.warnings)
	}
}

func TestDossierStepDoesNotMakeUpAJustification(t *testing.T) {
	res, requests, notified := dossierPipeline(t, spec.AutomationDossierStep{Recipients: []string{"alice"}},
		http.StatusPreconditionRequired, `{"errorCode":"EXPORT_JUSTIFICATION_REQUIRED","message":"sensitive"}`)
	if len(requests) != 1 {
		t.Fatalf("%d requests, want 1", len(requests))
	}
	if just, _ := requests[0]["justification"].(string); just != "" {
		t.Errorf("justification %q, but the step declares none", just)
	}
	if ae := apperr.As(res.err); res.status != "FAILED" || ae == nil || ae.Code != "EXPORT_JUSTIFICATION_REQUIRED" {
		t.Errorf("status %s, error %v; want the step to fail with EXPORT_JUSTIFICATION_REQUIRED", res.status, res.err)
	}
	if len(notified) != 0 {
		t.Errorf("notifications %q although there is no dossier", notified)
	}
}
