package query

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type fixedOntSource struct{ ont *spec.CompiledOntology }

func (f fixedOntSource) Active(context.Context) (*spec.CompiledOntology, error) { return f.ont, nil }
func (f fixedOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return f.ont, nil
}

type memObjStore struct {
	objs map[objstore.ObjectRef]*objstore.Object
}

func (m *memObjStore) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, r := range refs {
		if o, ok := m.objs[r]; ok {
			out[r] = o
		}
	}
	return out, nil
}

func (m *memObjStore) Links(context.Context, *spec.CompiledOntology, objstore.ObjectRef, string, int) ([]*objstore.Object, error) {
	return nil, nil
}

func (m *memObjStore) Search(context.Context, *spec.CompiledOntology, string, objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	return nil, false, nil
}

func (m *memObjStore) Aggregate(context.Context, *spec.CompiledOntology, string, objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}

type mapAuthorizer map[string]bool

func (a mapAuthorizer) Check(_ context.Context, user, relation, object string) (bool, error) {
	return a[user+"|"+relation+"|"+object], nil
}

func TestAttachmentDownloadEnforcesParentViewerAndPropertyRedaction(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n")},
		"doc.yaml": {Data: []byte(`
objectType:
  apiName: ManualDoc
  primaryKey: docId
  titleProperty: docId
  authz:
    fgaType: manual_doc
  properties:
    docId: { type: string, required: true }
    secretPdf: { type: attachment, sensitivity: CONFIDENTIAL }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	ont.Version = 2

	ctx := context.Background()
	attStore := attachment.NewMemStore()
	attBlobs := attachment.NewMemBlobStorage("http://s3.local/onto")
	attMgr := &attachment.Manager{Store: attStore, Blobs: attBlobs}

	store := &memObjStore{objs: map[objstore.ObjectRef]*objstore.Object{}}
	fga := mapAuthorizer{
		"user:alice|viewer|manual_doc:D-1": true,
		"user:bob|viewer|manual_doc:D-1":   true,
	}
	clearances, _ := authz.ParseClearances("grp-finance=CONFIDENTIAL")
	svc := &Service{
		Ontologies:  fixedOntSource{ont},
		Store:       store,
		Authz:       fga,
		Clearances:  clearances,
		Attachments: attMgr,
	}

	// 1. Alice initiates upload -> STAGING cannot be downloaded yet.
	up, _, err := svc.InitiateAttachmentUpload(ctx, Caller{ID: "alice", Kind: "USER"}, nil, attachment.UploadRequest{
		Filename:    "confidential_cost.pdf",
		ContentType: "application/pdf",
		SizeBytes:   256,
	})
	if err != nil {
		t.Fatalf("InitiateAttachmentUpload: %v", err)
	}
	if _, _, err := svc.DownloadAttachment(ctx, Caller{ID: "alice", Kind: "USER"}, nil, up.AttachmentID); apperr.As(err).Code != "ATTACHMENT_NOT_BOUND" {
		t.Fatalf("STAGING download must fail ATTACHMENT_NOT_BOUND, got %v", err)
	}

	// 2. Action binds attachment to ManualDoc/D-1.secretPdf.
	if err := attMgr.BindEdits(ctx, ont, "alice", []objstore.Edit{{
		Op:      objstore.OpCreate,
		Ref:     objstore.ObjectRef{Type: "ManualDoc", PK: "D-1"},
		Changes: map[string]any{"docId": "D-1", "secretPdf": up.AttachmentID},
	}}); err != nil {
		t.Fatalf("BindEdits: %v", err)
	}
	store.objs[objstore.ObjectRef{Type: "ManualDoc", PK: "D-1"}] = &objstore.Object{
		Ref:     objstore.ObjectRef{Type: "ManualDoc", PK: "D-1"},
		RID:     "ri.doc.1",
		Version: 1,
		Props:   map[string]any{"docId": "D-1", "secretPdf": up.AttachmentID},
	}

	// 3. Mallory has no OpenFGA viewer permission on ManualDoc/D-1 -> 404 ATTACHMENT_NOT_FOUND.
	if _, _, err := svc.DownloadAttachment(ctx, Caller{ID: "mallory", Kind: "USER"}, nil, up.AttachmentID); apperr.As(err).Code != "ATTACHMENT_NOT_FOUND" {
		t.Fatalf("invisible parent must return ATTACHMENT_NOT_FOUND, got %v", err)
	}

	// 4. Bob can view ManualDoc/D-1, but lacks CONFIDENTIAL clearance -> 403 FIELD_NOT_PERMITTED.
	if _, _, err := svc.DownloadAttachment(ctx, Caller{ID: "bob", Kind: "USER"}, nil, up.AttachmentID); apperr.As(err).Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("redacted property must return FIELD_NOT_PERMITTED, got %v", err)
	}

	// 5. Alice with grp-finance has both viewer permission and CONFIDENTIAL clearance -> gets presigned GET URL.
	dl, _, err := svc.DownloadAttachment(ctx, Caller{ID: "alice", Kind: "USER", Groups: []string{"grp-finance"}}, nil, up.AttachmentID)
	if err != nil || dl.DownloadURL == "" {
		t.Fatalf("authorized download = %+v, err=%v", dl, err)
	}
}
