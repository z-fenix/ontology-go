package iam

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestDeclassifyGrantsResolveIntoIdentityTokensAndRuntimePolicy(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	box, err := NewSecretBox([]byte("test-master-secret-key-32-bytes!"))
	if err != nil {
		t.Fatalf("NewSecretBox: %v", err)
	}
	svc, err := NewService(ctx, store, box, nil, "http://127.0.0.1:8087", nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.SeedDefaults(ctx, "Admin123!"); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}
	u, err := store.GetUserByUsername(ctx, "sys_admin")
	if err != nil {
		t.Fatalf("GetUserByUsername: %v", err)
	}
	mk := &Marking{
		ID:          "COMPARTMENT:TREASURY",
		OrgID:       u.OrgID,
		Category:    MarkingCategoryCompartment,
		Name:        "TREASURY",
		DisplayName: "Treasury",
	}
	if err := store.UpsertMarking(ctx, mk); err != nil {
		t.Fatalf("UpsertMarking: %v", err)
	}
	future := time.Now().UTC().Add(time.Hour)
	past := time.Now().UTC().Add(-time.Minute)
	if _, err := svc.declassifyStore().UpsertDeclassifyGrant(ctx, DeclassifyGrant{
		OrgID:       u.OrgID,
		MarkingID:   mk.ID,
		SubjectType: "user",
		SubjectID:   u.ID,
		ExpiresAt:   &future,
		GrantedBy:   "admin",
	}); err != nil {
		t.Fatalf("UpsertDeclassifyGrant future: %v", err)
	}
	if _, err := svc.declassifyStore().UpsertDeclassifyGrant(ctx, DeclassifyGrant{
		OrgID:       u.OrgID,
		MarkingID:   "COMPARTMENT:FINANCE",
		SubjectType: "user",
		SubjectID:   u.ID,
		ExpiresAt:   &past,
		GrantedBy:   "admin",
	}); err != nil {
		t.Fatalf("UpsertDeclassifyGrant expired: %v", err)
	}

	res, err := svc.ResolveIdentity(ctx, u.ID)
	if err != nil {
		t.Fatalf("ResolveIdentity: %v", err)
	}
	if !slices.Contains(res.EffectiveDeclassifyMarkings, mk.ID) {
		t.Fatalf("expected active declassify grant %s in %v", mk.ID, res.EffectiveDeclassifyMarkings)
	}
	if slices.Contains(res.EffectiveDeclassifyMarkings, "COMPARTMENT:FINANCE") {
		t.Fatalf("expired declassify grant must be excluded: %v", res.EffectiveDeclassifyMarkings)
	}

	pol, err := svc.RuntimePolicy(ctx)
	if err != nil {
		t.Fatalf("RuntimePolicy: %v", err)
	}
	gotUser := pol.UserDeclassifyMarkings[u.OrgID+":"+u.Username]
	if !slices.Contains(gotUser, mk.ID) || slices.Contains(gotUser, "COMPARTMENT:FINANCE") {
		t.Fatalf("unexpected RuntimePolicy UserDeclassifyMarkings: %v", gotUser)
	}

	tok, err := svc.IssueTokens(ctx, res, IssueOptions{ClientID: "ontology-console"})
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	claims, _, err := svc.VerifyToken(ctx, tok.AccessToken)
	if err != nil {
		t.Fatalf("VerifyToken: %v", err)
	}
	raw, _ := claims["declassify_markings"].([]any)
	found := false
	for _, item := range raw {
		if s, _ := item.(string); s == mk.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected JWT declassify_markings claim to contain %s, got %#v", mk.ID, claims["declassify_markings"])
	}
}
