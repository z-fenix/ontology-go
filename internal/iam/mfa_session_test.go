package iam

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

// enrollTOTP turns on two-factor authentication for a user and returns the TOTP secret.
func enrollTOTP(t *testing.T, base, bearer string) string {
	t.Helper()
	got := callAPI(t, "POST", base+"/api/v1/iam/account/mfa/enroll", bearer, "")
	secret, _ := got.Body["secret"].(string)
	if secret == "" {
		t.Fatalf("enroll: status %d %v", got.Status, got.Body)
	}
	if got := callAPI(t, "POST", base+"/api/v1/iam/account/mfa/confirm", bearer, `{"code":"`+totpNow(t, secret)+`"}`); got.Status != http.StatusOK {
		t.Fatalf("confirm: status %d %v", got.Status, got.Body)
	}
	return secret
}

func totpNow(t *testing.T, secret string) string {
	t.Helper()
	code, err := totp.GenerateCode(secret, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestStolenSessionCannotRemoveOrReplaceTheSecondFactor(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	ctx := context.Background()
	bob := tokenFor(t, svc, "bob")
	secret := enrollTOTP(t, srv.URL, bob)
	disable := srv.URL + "/api/v1/iam/account/mfa/disable"

	for name, body := range map[string]string{
		"session only":   `{}`,
		"password only":  `{"password":"Ontology@2026"}`,
		"wrong password": `{"password":"nope","mfaCode":"` + totpNow(t, secret) + `"}`,
		"wrong code":     `{"password":"Ontology@2026","mfaCode":"abcdef"}`,
	} {
		if got := callAPI(t, "POST", disable, bob, body); got.Status != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, got.Status)
		}
	}
	if got := callAPI(t, "POST", srv.URL+"/api/v1/iam/account/mfa/enroll", bob, ""); got.Status != http.StatusConflict {
		t.Errorf("replacing the authenticator of a protected account: status %d, want 409", got.Status)
	}
	if u, _ := store.GetUser(ctx, "usr-bob"); !u.MFAEnabled {
		t.Fatal("two-factor authentication was turned off")
	}
	if got := callAPI(t, "POST", disable, bob, `{"password":"Ontology@2026","mfaCode":"`+totpNow(t, secret)+`"}`); got.Status != http.StatusOK {
		t.Errorf("owner with both factors: status %d %v", got.Status, got.Body)
	}
}

func TestOrganizationPolicyRequiresASecondFactorAtSignIn(t *testing.T) {
	_, _, srv, store := newTestIAM(t)
	ctx := context.Background()
	org, _ := store.GetOrganization(ctx, "default")
	org.MFARequired = true
	_ = store.UpsertOrganization(ctx, org)
	login := srv.URL + "/api/v1/iam/auth/login"
	credentials := `{"username":"bob","password":"Ontology@2026"}`

	first := callAPI(t, "POST", login, "", credentials)
	ticket, _ := first.Body["enrollmentTicket"].(string)
	if first.Status != http.StatusUnauthorized || first.Body["errorCode"] != "MFA_ENROLLMENT_REQUIRED" || ticket == "" || len(first.Cookies) != 0 {
		t.Fatalf("sign-in without a second factor: status %d %v", first.Status, first.Body)
	}
	if got := callAPI(t, "POST", srv.URL+"/oauth/token", "", `{"grant_type":"password","client_id":"ontology-cli","username":"bob","password":"Ontology@2026"}`); got.Status != http.StatusUnauthorized {
		t.Errorf("password grant: status %d, want 401", got.Status)
	}
	if got := callAPI(t, "POST", srv.URL+"/api/v1/iam/auth/demo-login", "", `{"username":"bob"}`); got.Status != http.StatusForbidden {
		t.Errorf("password-free login despite the policy: status %d, want 403", got.Status)
	}
	if got := callAPI(t, "GET", srv.URL+"/api/v1/iam/me", ticket, ""); got.Status != http.StatusUnauthorized {
		t.Errorf("the enrollment ticket works as a token: status %d", got.Status)
	}

	enroll := callAPI(t, "POST", srv.URL+"/api/v1/iam/auth/mfa/enroll", "", `{"enrollmentTicket":"`+ticket+`"}`)
	secret, _ := enroll.Body["secret"].(string)
	if enroll.Status != http.StatusOK || secret == "" {
		t.Fatalf("enroll: status %d %v", enroll.Status, enroll.Body)
	}
	confirm := srv.URL + "/api/v1/iam/auth/mfa/confirm"
	if got := callAPI(t, "POST", confirm, "", `{"enrollmentTicket":"forged","code":"`+totpNow(t, secret)+`"}`); got.Status != http.StatusUnauthorized {
		t.Errorf("forged ticket: status %d, want 401", got.Status)
	}
	if got := callAPI(t, "POST", confirm, "", `{"enrollmentTicket":"`+ticket+`","code":"`+totpNow(t, secret)+`"}`); got.Status != http.StatusOK || len(got.Cookies) == 0 {
		t.Fatalf("confirm: status %d %v", got.Status, got.Body)
	}
	// The ticket must not let its holder replace the factor that now protects the account.
	if got := callAPI(t, "POST", srv.URL+"/api/v1/iam/auth/mfa/enroll", "", `{"enrollmentTicket":"`+ticket+`"}`); got.Status != http.StatusConflict {
		t.Errorf("reused ticket: status %d, want 409", got.Status)
	}
	if got := callAPI(t, "POST", login, "", `{"username":"bob","password":"Ontology@2026","mfaCode":"`+totpNow(t, secret)+`"}`); got.Status != http.StatusOK {
		t.Errorf("sign-in with both factors: status %d %v", got.Status, got.Body)
	}
}

func TestWrongSecondFactorsLockTheAccount(t *testing.T) {
	svc, _, srv, _ := newTestIAM(t)
	enrollTOTP(t, srv.URL, tokenFor(t, svc, "bob"))
	var last apiReply
	for i := 0; i <= DefaultPasswordPolicy().MaxFailedAttempts; i++ {
		last = callAPI(t, "POST", srv.URL+"/api/v1/iam/auth/login", "", `{"username":"bob","password":"Ontology@2026","mfaCode":"abcdef"}`)
	}
	if last.Status != http.StatusLocked {
		t.Errorf("status %d after repeated wrong codes, want 423", last.Status)
	}
}

func TestSessionCookieIsSecureBehindHTTPS(t *testing.T) {
	svc, h, _, _ := newTestIAM(t)
	base := svc.Issuer
	for issuer, secure := range map[string]bool{"https://iam.example.test": true, base: false} {
		svc.Issuer = issuer
		if got := signIn(t, base, "bob"); got.Secure != secure {
			t.Errorf("issuer %s: Secure = %v, want %v", issuer, got.Secure, secure)
		}
	}
	_ = h
}

func TestDirectoryLoginKeepsTheSecondFactor(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	ctx := context.Background()
	secret := enrollTOTP(t, srv.URL, tokenFor(t, svc, "bob"))
	idp := &IdentityProvider{ID: "idp-dir", OrgID: "default", Name: "dir", ProviderType: ProviderLDAP, Enabled: true}
	if err := svc.LinkIdentity(ctx, idp, "usr-bob", "uid=bob", nil, "", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.completeDirectoryLogin(ctx, idp, "uid=bob", nil, "", "", ""); err != ErrMFARequired {
		t.Errorf("directory password alone: err = %v, want ErrMFARequired", err)
	}
	if _, err := svc.completeDirectoryLogin(ctx, idp, "uid=bob", nil, totpNow(t, secret), "", ""); err != nil {
		t.Errorf("directory password and code: %v", err)
	}
	_ = store
}
