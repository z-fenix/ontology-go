package iam

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestBootstrapAdminCreatesOnlyTheConfiguredAdministrator(t *testing.T) {
	ctx := context.Background()
	svc := newEmptyIAM(t)
	opts := BootstrapOptions{Username: "root.admin", Password: "Long-Enough-1", ConsoleURL: "https://console.example.test/"}
	created, err := svc.BootstrapAdmin(ctx, opts)
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	users, _ := svc.Store.ListUsers(ctx, "")
	if len(users) != 1 || users[0].Username != "root.admin" {
		t.Fatalf("accounts = %+v, want only the configured administrator", users)
	}
	res, err := svc.AuthenticateUser(ctx, "root.admin", "Long-Enough-1", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !svc.IsPlatformAdmin(ctx, res) {
		t.Fatal("the first administrator has no administrator rights")
	}
	if res.Org.DemoLoginEnabled {
		t.Fatal("a bootstrapped organization must not allow demo login")
	}
	app, err := svc.Store.GetApplication(ctx, "ontology-console")
	if err != nil || !slices.Contains(app.RedirectURIs, "https://console.example.test/auth/callback") {
		t.Fatalf("console client = %+v, err %v", app, err)
	}
	if leaked, err := svc.PublishedCredentialsInUse(ctx); err != nil || len(leaked) != 0 {
		t.Fatalf("published credentials after bootstrap: %v, err %v", leaked, err)
	}

	// A restart with another password must not reset the account.
	opts.Password = "Another-Pass-2"
	if created, err := svc.BootstrapAdmin(ctx, opts); err != nil || created {
		t.Fatalf("second start: created=%v err=%v", created, err)
	}
	if _, err := svc.AuthenticateUser(ctx, "root.admin", "Another-Pass-2", "", "", ""); err == nil {
		t.Fatal("a restart replaced the administrator's password")
	}
}

func TestBootstrapAdminRejectsMissingOrWeakSettings(t *testing.T) {
	ctx := context.Background()
	svc := newEmptyIAM(t)
	if _, err := svc.BootstrapAdmin(ctx, BootstrapOptions{}); !errors.Is(err, ErrNoAdministrator) {
		t.Errorf("no settings: err = %v, want ErrNoAdministrator", err)
	}
	for _, o := range []BootstrapOptions{
		{Username: "root"},
		{Password: "Long-Enough-1"},
		{Username: "root", Password: "short1"},
		{Username: "root", Password: publishedDemoPassword},
	} {
		if _, err := svc.BootstrapAdmin(ctx, o); err == nil || errors.Is(err, ErrNoAdministrator) {
			t.Errorf("%+v: err = %v, want a configuration error", o, err)
		}
	}
	if users, _ := svc.Store.ListUsers(ctx, ""); len(users) != 0 {
		t.Fatalf("%d accounts created from invalid settings", len(users))
	}
}

func TestPublishedCredentialsAreReportedUntilReplaced(t *testing.T) {
	ctx := context.Background()
	svc, _, _, store := newTestIAM(t)
	leaked, err := svc.PublishedCredentialsInUse(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(leaked) != len(demoAccountIDs)+1 || !slices.Contains(leaked, "user:sys_admin") || !slices.Contains(leaked, "client:"+publishedAgentClientID) {
		t.Fatalf("reported %v", leaked)
	}
	u, _ := store.GetUserByUsername(ctx, "sys_admin")
	u.PasswordHash, _ = HashPassword("Replaced-Pass-1")
	_ = store.UpsertUser(ctx, u)
	if leaked, _ = svc.PublishedCredentialsInUse(ctx); slices.Contains(leaked, "user:sys_admin") {
		t.Fatal("an account with a replaced password is still reported")
	}
}
