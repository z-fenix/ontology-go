package automate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

func TestAutomationEffectsGenerateDossierStep(t *testing.T) {
	var receivedBody map[string]any
	var receivedJust string
	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/ontologies/mro/reports/rpt_incident_pack/generate-dossiers" {
			http.NotFound(w, r)
			return
		}
		receivedJust = r.Header.Get("X-Onto-Checkpoint-Justification")
		_ = json.NewDecoder(r.Body).Decode(&receivedBody)
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("X-Onto-Dossier-Job-Id", "dos_auto_001")
		w.Header().Set("X-Onto-Export-Id", "exp_auto_001")
		w.Header().Set("X-Onto-Export-Watermark", "actor=automation:incidentPack | sha256=deadbeef")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("%PDF-1.7 mock dossier"))
	}))
	defer querySrv.Close()

	ont := &spec.CompiledOntology{APIName: "mro", Version: 1}
	at := &spec.AutomationType{
		APIName: "incidentPack",
		Effects: []spec.AutomationEffectStep{
			{
				ID:   "buildDossier",
				Kind: "generateDossier",
				GenerateDossier: &spec.AutomationDossierStep{
					ReportID:      "rpt_incident_pack",
					ParameterName: "aircraft",
					ObjectPK:      "{{object.tailNumber}}",
					ObjectType:    "Aircraft",
					Parameters:    map[string]string{"severity": "{{object.severity}}"},
					Justification: "Automated incident dossier for {{object.tailNumber}}",
				},
			},
		},
	}

	l := launcher{
		functions: &HTTPFunctionInvoker{
			BaseURL: querySrv.URL,
			Client:  querySrv.Client(),
			Tokens:  &auth.RequesterTokens{Unverified: true},
		},
	}
	res := l.executeEffectsPipeline(context.Background(), ont, at, occasion{
		cause:      "evt-1",
		objectType: "Aircraft",
		pk:         "B-9001",
		vars: map[string]any{
			"object": map[string]any{"tailNumber": "B-9001", "severity": "CRITICAL"},
		},
	}, 0, nil)
	if res.status != "COMMITTED" || res.err != nil {
		t.Fatalf("expected COMMITTED dossier pipeline, got status=%s err=%v msg=%s", res.status, res.err, res.errMsg)
	}
	if receivedBody["objectPk"] != "B-9001" || receivedBody["parameterName"] != "aircraft" {
		t.Fatalf("unexpected dossier request body: %+v", receivedBody)
	}
	if receivedJust != "Automated incident dossier for B-9001" {
		t.Fatalf("unexpected justification header: %q", receivedJust)
	}
	stepOut, ok := res.stepOutputs["buildDossier"].(map[string]any)
	if !ok {
		t.Fatalf("expected buildDossier output map, got %+v", res.stepOutputs)
	}
	dres, ok := stepOut["output"].(*DossierGenerateResult)
	if !ok || dres.DossierJobID != "dos_auto_001" {
		t.Fatalf("expected DossierGenerateResult with dos_auto_001, got %+v", stepOut["output"])
	}
}
