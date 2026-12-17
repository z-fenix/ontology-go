package query

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
)

type allowAllAuthz struct{}

func (allowAllAuthz) Check(context.Context, string, string, string) (bool, error) { return true, nil }

func TestCBACMarkingsFilteringRedactionAttachmentsAndContext(t *testing.T) {
	ont := loadOntology(t)
	wo := ont.ObjectTypes["WorkOrder"]
	// Mark description with COMPARTMENT:FINANCE and give it a visibleToRelation to prove
	// visibleToRelation NEVER overrides Mandatory CBAC Markings.
	wo.Properties["description"].Markings = []string{"COMPARTMENT:FINANCE"}
	wo.Properties["description"].VisibleToRelation = "viewer"

	store := &fakeStore{objs: []*objstore.Object{
		{
			Ref: objstore.ObjectRef{Type: "Aircraft", PK: "N100"}, RID: "ri.a.1", Version: 1,
			Props: map[string]any{"tailNumber": "N100", "status": "ACTIVE"},
		},
		{
			Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-PUB"}, RID: "ri.wo.1", Version: 1,
			Markings: []string{"EXPORT_CONTROL:CN_ONLY"},
			Props:    map[string]any{"id": "WO-PUB", "tailNumber": "N100", "status": "OPEN", "description": "financial detail"},
		},
		{
			Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-SEC"}, RID: "ri.wo.2", Version: 1,
			Markings: []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"},
			Props:    map[string]any{"id": "WO-SEC", "tailNumber": "N100", "status": "OPEN", "description": "classified budget"},
		},
	}}

	attStore := attachment.NewMemStore()
	now := time.Now().UTC()
	_ = attStore.SaveStaging(context.Background(), attachment.Record{
		AttachmentID: "att-1",
		Ontology:     ont.APIName,
		S3Key:        "default/mro/staging/alice/att-1/report.txt",
		Filename:     "report.txt",
		ContentType:  "text/plain",
		SizeBytes:    12,
		Status:       attachment.StatusStaging,
		UploaderID:   "alice",
		Markings:     []string{"COMPARTMENT:PII"},
		CreatedAt:    now,
		ExpiresAt:    now.Add(time.Hour),
	})
	_ = attStore.Bind(context.Background(), ont.APIName, "att-1", "WorkOrder", "WO-PUB", "description", []string{"COMPARTMENT:FINANCE"}, now)

	svc := &Service{
		Ontologies:  fakeOnt{ont},
		Store:       store,
		Authz:       allowAllAuthz{},
		Attachments: &attachment.Manager{Store: attStore},
	}

	// 1. Caller with only EXPORT_CONTROL:CN_ONLY sees WO-PUB (with description redacted!), not WO-SEC.
	cnOnly := Caller{ID: "bob", Kind: "USER", Markings: []string{"EXPORT_CONTROL:CN_ONLY"}}
	if _, _, err := svc.Get(context.Background(), cnOnly, nil, "WorkOrder", "WO-SEC"); apperr.As(err).HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected 404 for WO-SEC missing COMPARTMENT:FINANCE, got %v", err)
	}
	vPub, _, err := svc.Get(context.Background(), cnOnly, nil, "WorkOrder", "WO-PUB")
	if err != nil {
		t.Fatalf("Get WO-PUB failed: %v", err)
	}
	if !slices.Contains(vPub.Redacted, "description") || vPub.Properties["description"] != nil {
		t.Fatalf("expected description redacted despite visibleToRelation=viewer; redacted=%v props=%v", vPub.Redacted, vPub.Properties)
	}

	// 2. Filtering on marked property without holding its marking fails with 403 FIELD_NOT_PERMITTED.
	_, err = svc.Search(context.Background(), cnOnly, "WorkOrder", SearchRequest{
		Where: &objstore.Where{Eq: &objstore.Cmp{Field: "description", Value: "financial detail"}},
	})
	if apperr.As(err).HTTPStatus != http.StatusForbidden || apperr.As(err).Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED when filtering on marked property, got %v", err)
	}

	// 3. Attachment download requires caller to satisfy attachment's Markings (COMPARTMENT:FINANCE + COMPARTMENT:PII).
	if _, _, err := svc.DownloadAttachment(context.Background(), cnOnly, nil, "att-1"); apperr.As(err).HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 for attachment missing markings, got %v", err)
	}

	// 4. Full-marked caller sees both objects, unredacted description, and ObjectsContext propagates union markings!
	fullCaller := Caller{ID: "alice", Kind: "USER", Markings: []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY", "COMPARTMENT:PII"}}
	vSec, _, err := svc.Get(context.Background(), fullCaller, nil, "WorkOrder", "WO-SEC")
	if err != nil {
		t.Fatalf("fullCaller Get WO-SEC failed: %v", err)
	}
	if vSec.Properties["description"] != "classified budget" {
		t.Fatalf("expected unredacted description for fullCaller, got %v", vSec.Properties["description"])
	}
	maxHops := 1
	ctxRes, err := svc.ObjectsContext(context.Background(), fullCaller, ContextRequest{
		Seeds:   []objstore.ObjectRef{{Type: "Aircraft", PK: "N100"}},
		MaxHops: &maxHops,
	})
	if err != nil {
		t.Fatalf("ObjectsContext failed: %v", err)
	}
	if !slices.Contains(ctxRes.Markings, "COMPARTMENT:FINANCE") || !slices.Contains(ctxRes.Markings, "EXPORT_CONTROL:CN_ONLY") {
		t.Fatalf("expected ObjectsContext to propagate union markings, got %v", ctxRes.Markings)
	}
}
