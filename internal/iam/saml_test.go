package iam

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
	dsig "github.com/russellhaering/goxmldsig"
)

type testSAMLIdP struct {
	key      *rsa.PrivateKey
	cert     *x509.Certificate
	certPEM  string
	entityID string
	ssoURL   string
	sloURL   string
}

func newTestSAMLIdP(t *testing.T, entityID, ssoURL, sloURL string) *testSAMLIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: entityID},
		NotBefore:             time.Now().UTC().Add(-time.Hour),
		NotAfter:              time.Now().UTC().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return &testSAMLIdP{
		key:      key,
		cert:     cert,
		certPEM:  string(pemBytes),
		entityID: entityID,
		ssoURL:   ssoURL,
		sloURL:   sloURL,
	}
}

func (i *testSAMLIdP) metadataXML(t *testing.T) string {
	t.Helper()
	certB64 := base64.StdEncoding.EncodeToString(i.cert.Raw)
	ed := saml.EntityDescriptor{
		EntityID: i.entityID,
		IDPSSODescriptors: []saml.IDPSSODescriptor{{
			SSODescriptor: saml.SSODescriptor{
				RoleDescriptor: saml.RoleDescriptor{
					ProtocolSupportEnumeration: "urn:oasis:names:tc:SAML:2.0:protocol",
					KeyDescriptors: []saml.KeyDescriptor{{
						Use: "signing",
						KeyInfo: saml.KeyInfo{
							X509Data: saml.X509Data{
								X509Certificates: []saml.X509Certificate{{Data: certB64}},
							},
						},
					}},
				},
				SingleLogoutServices: []saml.Endpoint{{
					Binding:  saml.HTTPRedirectBinding,
					Location: i.sloURL,
				}},
			},
			SingleSignOnServices: []saml.Endpoint{{
				Binding:  saml.HTTPRedirectBinding,
				Location: i.ssoURL,
			}},
		}},
	}
	raw, err := xml.MarshalIndent(ed, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent IdP metadata: %v", err)
	}
	return xml.Header + string(raw)
}

func (i *testSAMLIdP) signSAMLResponse(t *testing.T, assertionID, inResponseTo, acsURL, spEntityID, nameID, email, username, displayName, department string, groups []string) string {
	t.Helper()
	now := time.Now().UTC()
	attrs := []saml.Attribute{
		{Name: "email", Values: []saml.AttributeValue{{Type: "xs:string", Value: email}}},
		{Name: "uid", Values: []saml.AttributeValue{{Type: "xs:string", Value: username}}},
		{Name: "displayName", Values: []saml.AttributeValue{{Type: "xs:string", Value: displayName}}},
		{Name: "department", Values: []saml.AttributeValue{{Type: "xs:string", Value: department}}},
	}
	if len(groups) > 0 {
		gv := make([]saml.AttributeValue, 0, len(groups))
		for _, g := range groups {
			gv = append(gv, saml.AttributeValue{Type: "xs:string", Value: g})
		}
		attrs = append(attrs, saml.Attribute{Name: "groups", Values: gv})
	}
	assertion := saml.Assertion{
		ID:           assertionID,
		IssueInstant: now,
		Version:      "2.0",
		Issuer: saml.Issuer{
			Format: "urn:oasis:names:tc:SAML:2.0:nameid-format:entity",
			Value:  i.entityID,
		},
		Subject: &saml.Subject{
			NameID: &saml.NameID{
				Format: string(saml.EmailAddressNameIDFormat),
				Value:  nameID,
			},
			SubjectConfirmations: []saml.SubjectConfirmation{{
				Method: "urn:oasis:names:tc:SAML:2.0:cm:bearer",
				SubjectConfirmationData: &saml.SubjectConfirmationData{
					InResponseTo: inResponseTo,
					NotOnOrAfter: now.Add(5 * time.Minute),
					Recipient:    acsURL,
				},
			}},
		},
		Conditions: &saml.Conditions{
			NotBefore:    now.Add(-time.Minute),
			NotOnOrAfter: now.Add(5 * time.Minute),
			AudienceRestrictions: []saml.AudienceRestriction{{
				Audience: saml.Audience{Value: spEntityID},
			}},
		},
		AuthnStatements: []saml.AuthnStatement{{
			AuthnInstant: now,
			SessionIndex: "sess-" + assertionID,
			AuthnContext: saml.AuthnContext{
				AuthnContextClassRef: &saml.AuthnContextClassRef{
					Value: "urn:oasis:names:tc:SAML:2.0:ac:classes:PasswordProtectedTransport",
				},
			},
		}},
		AttributeStatements: []saml.AttributeStatement{{Attributes: attrs}},
	}

	resp := saml.Response{
		ID:           "resp-" + assertionID,
		InResponseTo: inResponseTo,
		Version:      "2.0",
		IssueInstant: now,
		Destination:  acsURL,
		Issuer: &saml.Issuer{
			Format: "urn:oasis:names:tc:SAML:2.0:nameid-format:entity",
			Value:  i.entityID,
		},
		Status: saml.Status{
			StatusCode: saml.StatusCode{Value: saml.StatusSuccess},
		},
		Assertion: &assertion,
	}
	ks := dsig.TLSCertKeyStore{
		PrivateKey:  i.key,
		Certificate: [][]byte{i.cert.Raw},
	}
	sctx := dsig.NewDefaultSigningContext(&ks)
	sctx.Canonicalizer = dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList("")
	if err := sctx.SetSignatureMethod(dsig.RSASHA256SignatureMethod); err != nil {
		t.Fatalf("SetSignatureMethod: %v", err)
	}
	signedEl, err := sctx.SignEnveloped(resp.Element())
	if err != nil {
		t.Fatalf("SignEnveloped: %v", err)
	}
	doc := etree.NewDocumentWithRoot(signedEl)
	var buf bytes.Buffer
	if _, err := doc.WriteTo(&buf); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func decodeAuthnRequestFromRedirect(t *testing.T, loc string) (*saml.AuthnRequest, string) {
	t.Helper()
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("parse redirect URL %q: %v", loc, err)
	}
	rawReq := u.Query().Get("SAMLRequest")
	relay := u.Query().Get("RelayState")
	compressed, err := base64.StdEncoding.DecodeString(rawReq)
	if err != nil {
		t.Fatalf("base64 decode SAMLRequest: %v", err)
	}
	xmlBytes, err := io.ReadAll(flate.NewReader(bytes.NewReader(compressed)))
	if err != nil {
		t.Fatalf("flate inflate SAMLRequest: %v", err)
	}
	var ar saml.AuthnRequest
	if err := xml.Unmarshal(xmlBytes, &ar); err != nil {
		t.Fatalf("unmarshal AuthnRequest: %v", err)
	}
	return &ar, relay
}

func TestSAML20EndToEndMetadataLoginACSReplayDomainSLOAndDiscovery(t *testing.T) {
	ctx := context.Background()
	svc, _, srv, store := newTestIAM(t)
	defer srv.Close()

	// Create two additional tenant orgs to verify org-scoped SAML & email-domain discovery isolation.
	_ = store.UpsertOrganization(ctx, &Organization{
		ID: "org-acme", Name: "acme", DisplayName: "Acme Corp", Status: OrgStatusActive,
		PasswordPolicy: DefaultPasswordPolicy(), AllowedOntologies: []string{"supply_chain"},
	})
	_ = store.UpsertGroup(ctx, &Group{
		ID: "grp-acme-ops", OrgID: "org-acme", Name: "acme_ops", DisplayName: "Acme Ops", Path: "/acme/ops", Clearance: ClearanceConfidential,
	})
	_ = store.UpsertOrganization(ctx, &Organization{
		ID: "org-beta", Name: "beta", DisplayName: "Beta Corp", Status: OrgStatusActive,
		PasswordPolicy: DefaultPasswordPolicy(),
	})

	aliceRes, err := svc.ResolveIdentity(ctx, "usr-alice")
	if err != nil {
		t.Fatalf("ResolveIdentity alice: %v", err)
	}
	aliceTok, err := svc.IssueTokens(ctx, aliceRes, IssueOptions{
		ClientID: "ontology-console",
		Scopes:   []string{"openid", "profile", "email", "groups", "iam:admin"},
	})
	if err != nil {
		t.Fatalf("IssueTokens alice: %v", err)
	}

	// 1. Register SAML 2.0 IdP for org-acme with allowedEmailDomains=["acme.com"] and another for org-beta.
	idpMock := newTestSAMLIdP(t, "https://idp.acme.com/saml", "https://idp.acme.com/sso", "https://idp.acme.com/slo")
	createResp := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/providers", aliceTok.AccessToken, `{
		"id": "idp-acme-saml",
		"orgId": "org-acme",
		"name": "acme-saml",
		"displayName": "Acme Okta SAML 2.0",
		"providerType": "SAML",
		"enabled": true,
		"jitEnabled": true,
		"allowedEmailDomains": ["acme.com"],
		"config": {"signAuthnRequests": true},
		"claimMapping": {"username":"uid","email":"email","displayName":"displayName","groups":"groups","department":"department"}
	}`)
	if createResp.Status != http.StatusOK {
		t.Fatalf("create SAML provider failed: %d %v", createResp.Status, createResp.Body)
	}
	_ = store.UpsertIdentityProvider(ctx, &IdentityProvider{
		ID: "idp-beta-oidc", OrgID: "org-beta", Name: "beta-oidc", DisplayName: "Beta OIDC",
		ProviderType: ProviderOIDC, Enabled: true, AllowedEmailDomains: []string{"beta.io"},
	})

	// 2. Import IdP Metadata XML via admin endpoint.
	impBody, _ := json.Marshal(map[string]string{"metadataXml": idpMock.metadataXML(t)})
	impResp := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/providers/idp-acme-saml/saml/import-metadata", aliceTok.AccessToken, string(impBody))
	if impResp.Status != http.StatusOK {
		t.Fatalf("import metadata failed: %d %v", impResp.Status, impResp.Body)
	}
	if impResp.Body["ssoUrl"] != "https://idp.acme.com/sso" {
		t.Fatalf("expected extracted ssoUrl in import response, got %v", impResp.Body)
	}

	// 3. Export SP Metadata XML via GET /iam/saml/{providerId}/metadata.
	metaResp, err := http.Get(srv.URL + "/iam/saml/idp-acme-saml/metadata")
	if err != nil || metaResp.StatusCode != http.StatusOK {
		t.Fatalf("GET SP metadata failed: err=%v status=%v", err, metaResp)
	}
	metaRaw, _ := io.ReadAll(metaResp.Body)
	metaResp.Body.Close()
	if !strings.Contains(string(metaRaw), "AssertionConsumerService") || !strings.Contains(string(metaRaw), "/iam/saml/idp-acme-saml/acs") {
		t.Fatalf("unexpected SP metadata XML: %s", string(metaRaw))
	}
	var spMeta saml.EntityDescriptor
	if err := xml.Unmarshal(metaRaw, &spMeta); err != nil {
		t.Fatalf("SP metadata XML invalid: %v", err)
	}

	// 4. Org-scoped email-domain discovery must return ONLY org-acme's SAML IdP for bob@acme.com.
	discResp := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/providers/discover", "", `{"email":"bob@acme.com"}`)
	if discResp.Status != http.StatusOK {
		t.Fatalf("discover failed: %d %v", discResp.Status, discResp.Body)
	}
	provs, _ := discResp.Body["providers"].([]any)
	if len(provs) != 1 {
		t.Fatalf("expected exclusively 1 org-acme SAML IdP, got %v", discResp.Body)
	}
	firstProv, _ := provs[0].(map[string]any)
	if firstProv["providerId"] != "idp-acme-saml" || firstProv["orgId"] != "org-acme" {
		t.Fatalf("unexpected discovered provider: %v", firstProv)
	}

	// 5. Start SAML login (do not follow redirects) and extract AuthnRequest.ID + RelayState.
	noRedirClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	loginResp, err := noRedirClient.Get(srv.URL + "/iam/saml/idp-acme-saml/login?return_to=/console")
	if err != nil || loginResp.StatusCode != http.StatusFound {
		t.Fatalf("SAML login start failed: err=%v status=%v", err, loginResp)
	}
	authnReq, relayState := decodeAuthnRequestFromRedirect(t, loginResp.Header.Get("Location"))
	if authnReq.ID == "" || relayState == "" {
		t.Fatalf("missing AuthnRequest.ID or RelayState")
	}

	// 6. Complete SAML ACS POST with valid RSA-SHA256 signed Assertion -> JIT user + department + groups + SSO cookie + JWT.
	acsURL := srv.URL + "/iam/saml/idp-acme-saml/acs"
	signedResp := idpMock.signSAMLResponse(t, "assert-001", authnReq.ID, acsURL, spMeta.EntityID,
		"bob@acme.com", "bob@acme.com", "bob_acme", "Bob Acme", "SupplyChain", []string{"acme_ops"})
	form := url.Values{"SAMLResponse": {signedResp}, "RelayState": {relayState}}
	acsReq, _ := http.NewRequest(http.MethodPost, acsURL, strings.NewReader(form.Encode()))
	acsReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	acsReq.Header.Set("Accept", "application/json")
	acsResp, err := noRedirClient.Do(acsReq)
	if err != nil {
		t.Fatalf("ACS POST: %v", err)
	}
	acsBody, _ := io.ReadAll(acsResp.Body)
	acsResp.Body.Close()
	if acsResp.StatusCode != http.StatusOK {
		t.Fatalf("ACS expected 200, got %d: %s", acsResp.StatusCode, string(acsBody))
	}
	var acsJSON struct {
		User   User          `json:"user"`
		Tokens TokenResponse `json:"tokens"`
	}
	_ = json.Unmarshal(acsBody, &acsJSON)
	if acsJSON.User.OrgID != "org-acme" || acsJSON.User.Username != "bob_acme" || acsJSON.Tokens.AccessToken == "" {
		t.Fatalf("unexpected ACS provisioned user/tokens: %+v", acsJSON)
	}
	if dept, _ := acsJSON.User.Attributes["department"].(string); dept != "SupplyChain" {
		t.Fatalf("expected SAML department attribute SupplyChain, got %+v", acsJSON.User.Attributes)
	}

	// 7. Replay attack test: fresh AuthnRequest + RelayState reusing the EXACT same AssertionID ("assert-001") -> 403 SAML_ASSERTION_REPLAY!
	loginResp2, _ := noRedirClient.Get(srv.URL + "/iam/saml/idp-acme-saml/login")
	authnReq2, relayState2 := decodeAuthnRequestFromRedirect(t, loginResp2.Header.Get("Location"))
	replayedResp := idpMock.signSAMLResponse(t, "assert-001", authnReq2.ID, acsURL, spMeta.EntityID,
		"bob@acme.com", "bob@acme.com", "bob_acme", "Bob Acme", "SupplyChain", []string{"acme_ops"})
	formReplay := url.Values{"SAMLResponse": {replayedResp}, "RelayState": {relayState2}}
	replayReq, _ := http.NewRequest(http.MethodPost, acsURL, strings.NewReader(formReplay.Encode()))
	replayReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	replayRes, err := noRedirClient.Do(replayReq)
	if err != nil {
		t.Fatalf("replay POST: %v", err)
	}
	replayBody, _ := io.ReadAll(replayRes.Body)
	replayRes.Body.Close()
	if replayRes.StatusCode != http.StatusForbidden || !strings.Contains(string(replayBody), "SAML_ASSERTION_REPLAY") {
		t.Fatalf("expected 403 SAML_ASSERTION_REPLAY, got %d %s", replayRes.StatusCode, string(replayBody))
	}

	// 8. Email outside allowedEmailDomains ("mallory@evil.com") -> 403 SAML_EMAIL_DOMAIN_FORBIDDEN!
	loginResp3, _ := noRedirClient.Get(srv.URL + "/iam/saml/idp-acme-saml/login")
	authnReq3, relayState3 := decodeAuthnRequestFromRedirect(t, loginResp3.Header.Get("Location"))
	badDomainResp := idpMock.signSAMLResponse(t, "assert-002", authnReq3.ID, acsURL, spMeta.EntityID,
		"mallory@evil.com", "mallory@evil.com", "mallory", "Mallory", "Ops", nil)
	formBad := url.Values{"SAMLResponse": {badDomainResp}, "RelayState": {relayState3}}
	badReq, _ := http.NewRequest(http.MethodPost, acsURL, strings.NewReader(formBad.Encode()))
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badRes, _ := noRedirClient.Do(badReq)
	badBody, _ := io.ReadAll(badRes.Body)
	badRes.Body.Close()
	if badRes.StatusCode != http.StatusForbidden || !strings.Contains(string(badBody), "SAML_EMAIL_DOMAIN_FORBIDDEN") {
		t.Fatalf("expected 403 SAML_EMAIL_DOMAIN_FORBIDDEN, got %d %s", badRes.StatusCode, string(badBody))
	}

	// 9. SLO revokes active browser session.
	sloReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/iam/saml/idp-acme-saml/slo", nil)
	for _, c := range acsResp.Cookies() {
		sloReq.AddCookie(c)
	}
	sloRes, err := noRedirClient.Do(sloReq)
	if err != nil || sloRes.StatusCode != http.StatusOK {
		t.Fatalf("SAML SLO failed: err=%v status=%v", err, sloRes)
	}
	sloRes.Body.Close()
	activeSess, _ := store.ListSessions(ctx, acsJSON.User.ID, true)
	if len(activeSess) != 0 {
		t.Fatalf("expected all sessions revoked after SLO, still active: %d", len(activeSess))
	}
}
