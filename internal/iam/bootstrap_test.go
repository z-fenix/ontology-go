package iam

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// The address of the console may be configured, or change, long after the first administrator was created.
func TestConsoleSignsInFromAnAddressConfiguredLater(t *testing.T) {
	ctx := context.Background()
	svc := newEmptyIAM(t)
	if _, err := svc.BootstrapAdmin(ctx, BootstrapOptions{Username: "root.admin", Password: "Long-Enough-1"}); err != nil {
		t.Fatal(err)
	}
	routes := NewHandler(svc).Routes()
	accepted := func(console string) bool {
		t.Helper()
		q := url.Values{"response_type": {"code"}, "client_id": {"ontology-console"}, "redirect_uri": {console + "/auth/callback"},
			"code_challenge": {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, "code_challenge_method": {"S256"}}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+q.Encode(), nil))
		if w.Code != http.StatusFound && w.Code != http.StatusBadRequest {
			t.Fatalf("sign-in from %s: status %d, %s", console, w.Code, w.Body)
		}
		return w.Code == http.StatusFound
	}
	start := func(console string, want bool) {
		t.Helper()
		if changed, err := svc.RegisterConsole(ctx, console); err != nil || changed != want {
			t.Fatalf("start with console %q: changed=%v err=%v, want changed=%v", console, changed, err, want)
		}
	}
	const first, second, manual = "https://console.example.test", "https://console.example.org", "https://console.internal.test"

	start("", false)
	if accepted(first) {
		t.Fatal("an address that nobody configured is accepted")
	}
	start(first+"/", true)
	start(first, false) // a restart, or the other replica
	if !accepted(first) {
		t.Fatal("the console cannot sign in from its address")
	}

	app, err := svc.Store.GetApplication(ctx, "ontology-console")
	if err != nil {
		t.Fatal(err)
	}
	app.RedirectURIs = append(app.RedirectURIs, manual+"/auth/callback")
	app.HomepageURL, app.AccessTokenTTLS = manual, 300
	if err := svc.Store.UpsertApplication(ctx, app); err != nil {
		t.Fatal(err)
	}
	start(second, true)
	if !accepted(first) || !accepted(second) || !accepted(manual) {
		t.Errorf("accepted: first %v, second %v, set by an administrator %v; want all", accepted(first), accepted(second), accepted(manual))
	}
	app, err = svc.Store.GetApplication(ctx, "ontology-console")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(app.PostLogoutURIs, second+"/") {
		t.Errorf("signing out does not lead back to the console: %v", app.PostLogoutURIs)
	}
	if app.HomepageURL != manual || app.AccessTokenTTLS != 300 {
		t.Errorf("settings of an administrator were replaced: homepage %q, token lifetime %d", app.HomepageURL, app.AccessTokenTTLS)
	}

	if err := svc.Store.DeleteApplication(ctx, "ontology-console"); err != nil {
		t.Fatal(err)
	}
	start(second, false)
	if _, err := svc.Store.GetApplication(ctx, "ontology-console"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a deleted client came back: %v", err)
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
