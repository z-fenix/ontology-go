package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

type allowCipherLicenseStore struct{}

func (allowCipherLicenseStore) HasCipherPermission(context.Context, string, string, string, []string, string) (bool, error) {
	return true, nil
}

func (allowCipherLicenseStore) AllowedCipherChannels(context.Context, string, string, []string, string) (map[string]bool, error) {
	return map[string]bool{"pii": true}, nil
}

func TestDecryptCipherPropertyAcceptsCheckpointHeaderFallback(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		Version: 1,
		CipherChannels: map[string]*spec.CipherChannel{
			"pii": {APIName: "pii"},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"Crew": {
				APIName:       "Crew",
				PrimaryKey:    "id",
				PropertyOrder: []string{"id", "nationalId"},
				Properties: map[string]*spec.Property{
					"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
					"nationalId": {
						APIName: "nationalId",
						Type:    spec.TypeRef{Base: spec.TString},
						Cipher:  &spec.PropertyCipherConfig{Channel: "pii", MaskPattern: "****-1234"},
					},
				},
			},
		},
	}

	readAudit := audit.NewMemoryReadAuditStore()
	svc := &Service{
		Ontologies: fixedOntSource{ont: ont},
		Store: &memObjStore{objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Crew", PK: "C-1"}: {
				Ref:     objstore.ObjectRef{Type: "Crew", PK: "C-1"},
				Version: 1,
				Props:   map[string]any{"id": "C-1", "nationalId": "110101199001011234"},
			},
		}},
		CipherLicenses: allowCipherLicenseStore{},
		ReadAudit:      readAudit,
	}
	h := &Handler{Service: svc, Ontology: "mro", Auth: auth.HeaderAuthenticator{}}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	// 1. Header-only justification succeeds.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/mro/objects/Crew/C-1/cipher/nationalId/decrypt", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Checkpoint-Justification", "INC-42 header audit check")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("decrypt request: %v", err)
	}
	var out CipherDecryptResult
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || out.Value != "110101199001011234" || out.AuditEventID == "" {
		t.Fatalf("header fallback decrypt: status=%d out=%+v", resp.StatusCode, out)
	}

	// 2. Empty header + empty body is rejected with 428 Precondition Required.
	req2, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/mro/objects/Crew/C-1/cipher/nationalId/decrypt", bytes.NewReader([]byte(`{}`)))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Actor", "alice")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("empty justification request: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusPreconditionRequired {
		t.Fatalf("empty justification: status=%d, want 428", resp2.StatusCode)
	}
}
