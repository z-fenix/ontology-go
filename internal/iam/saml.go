package iam

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewjam/saml"
	"github.com/go-chi/chi/v5"
)

var (
	// ErrSAMLAssertionReplay is returned when an AssertionID has already been consumed.
	ErrSAMLAssertionReplay = errors.New("SAML assertion has already been consumed (replay detected)")
	// ErrSAMLEmailDomainForbidden is returned when the asserted user email falls outside allowedEmailDomains.
	ErrSAMLEmailDomainForbidden = errors.New("email domain is not permitted for this identity provider")
	// ErrOrgSuspended is returned when an organization is suspended, disabled, or offboarded.
	ErrOrgSuspended = errors.New("organization is suspended or offboarded")
)

// ParseSAMLMetadataXML parses either an <EntityDescriptor> or an <EntitiesDescriptor>
// containing an IDPSSODescriptor, returning the matched EntityDescriptor.
func ParseSAMLMetadataXML(raw []byte) (*saml.EntityDescriptor, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty SAML IdP metadata XML")
	}
	var ed saml.EntityDescriptor
	if err := xml.Unmarshal(trimmed, &ed); err == nil && len(ed.IDPSSODescriptors) > 0 {
		return &ed, nil
	}
	var eds saml.EntitiesDescriptor
	if err := xml.Unmarshal(trimmed, &eds); err == nil {
		if found := findFirstIDPDescriptor(&eds); found != nil {
			return found, nil
		}
	}
	return nil, errors.New("SAML metadata XML contains no valid IDPSSODescriptor")
}

func findFirstIDPDescriptor(eds *saml.EntitiesDescriptor) *saml.EntityDescriptor {
	for i := range eds.EntityDescriptors {
		if len(eds.EntityDescriptors[i].IDPSSODescriptors) > 0 {
			return &eds.EntityDescriptors[i]
		}
	}
	for i := range eds.EntitiesDescriptors {
		if found := findFirstIDPDescriptor(&eds.EntitiesDescriptors[i]); found != nil {
			return found
		}
	}
	return nil
}

// buildManualIDPMetadata constructs a saml.EntityDescriptor from explicit config fields
// (`entityId`, `ssoUrl`, optional `sloUrl`, and `idpCertPem`) when raw IdP Metadata XML is not stored.
func buildManualIDPMetadata(cfg map[string]any) (*saml.EntityDescriptor, error) {
	ssoURL := cfgString(cfg, "ssoUrl")
	certPEM := cfgString(cfg, "idpCertPem")
	if ssoURL == "" || certPEM == "" {
		return nil, errors.New("SAML provider requires idpMetadataXml, idpMetadataUrl, or both ssoUrl and idpCertPem")
	}
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		return nil, errors.New("invalid PEM encoding in idpCertPem")
	}
	if _, err := x509.ParseCertificate(block.Bytes); err != nil {
		return nil, fmt.Errorf("invalid X.509 certificate in idpCertPem: %w", err)
	}
	entityID := firstNonEmpty(cfgString(cfg, "entityId"), ssoURL)
	certB64 := base64.StdEncoding.EncodeToString(block.Bytes)
	desc := saml.IDPSSODescriptor{
		SSODescriptor: saml.SSODescriptor{
			RoleDescriptor: saml.RoleDescriptor{
				ProtocolSupportEnumeration: "urn:oasis:names:tc:SAML:2.0:protocol",
				KeyDescriptors: []saml.KeyDescriptor{
					{
						Use: "signing",
						KeyInfo: saml.KeyInfo{
							X509Data: saml.X509Data{
								X509Certificates: []saml.X509Certificate{{Data: certB64}},
							},
						},
					},
				},
			},
		},
		SingleSignOnServices: []saml.Endpoint{
			{Binding: saml.HTTPRedirectBinding, Location: ssoURL},
			{Binding: saml.HTTPPostBinding, Location: ssoURL},
		},
	}
	if sloURL := cfgString(cfg, "sloUrl"); sloURL != "" {
		desc.SingleLogoutServices = []saml.Endpoint{
			{Binding: saml.HTTPRedirectBinding, Location: sloURL},
			{Binding: saml.HTTPPostBinding, Location: sloURL},
		}
	}
	return &saml.EntityDescriptor{
		EntityID:          entityID,
		IDPSSODescriptors: []saml.IDPSSODescriptor{desc},
	}, nil
}

// loadSAMLIDPMetadata resolves an IdP's EntityDescriptor from stored XML, metadata URL, or manual fields.
func (s *Service) loadSAMLIDPMetadata(ctx context.Context, idp *IdentityProvider) (*saml.EntityDescriptor, error) {
	if rawXML := cfgString(idp.Config, "idpMetadataXml"); rawXML != "" {
		return ParseSAMLMetadataXML([]byte(rawXML))
	}
	if metaURL := cfgString(idp.Config, "idpMetadataUrl"); metaURL != "" {
		raw, err := s.fetchSAMLMetadataURL(ctx, metaURL)
		if err != nil {
			return nil, err
		}
		return ParseSAMLMetadataXML(raw)
	}
	return buildManualIDPMetadata(idp.Config)
}

func (s *Service) fetchSAMLMetadataURL(ctx context.Context, metaURL string) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(metaURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("invalid idpMetadataUrl %q", metaURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/samlmetadata+xml, application/xml, text/xml")
	client := s.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch SAML IdP metadata: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("SAML IdP metadata returned HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

// resolveSAMLSPCredentials loads the provider's configured SP signing keypair/certificate, or
// generates a self-signed X.509 certificate backed by the platform's active RSA signing key so
// SP Metadata export and signed AuthnRequests work out of the box without manual cert setup.
func (s *Service) resolveSAMLSPCredentials(ctx context.Context, idp *IdentityProvider, entityID string) (crypto.Signer, *x509.Certificate, error) {
	if certPEM := cfgString(idp.Config, "spCertPem"); certPEM != "" && len(idp.SecretEnc) > 0 {
		keyPEM, err := s.Box.Decrypt(idp.SecretEnc)
		if err != nil {
			return nil, nil, fmt.Errorf("decrypt SAML SP key: %w", err)
		}
		certBlock, _ := pem.Decode([]byte(certPEM))
		if certBlock == nil {
			return nil, nil, errors.New("invalid PEM in spCertPem")
		}
		cert, err := x509.ParseCertificate(certBlock.Bytes)
		if err != nil {
			return nil, nil, fmt.Errorf("parse spCertPem: %w", err)
		}
		keyBlock, _ := pem.Decode(keyPEM)
		if keyBlock == nil {
			return nil, nil, errors.New("invalid PEM in encrypted SP private key")
		}
		var signer crypto.Signer
		if k, err := x509.ParsePKCS1PrivateKey(keyBlock.Bytes); err == nil {
			signer = k
		} else if pk, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes); err == nil {
			if cs, ok := pk.(crypto.Signer); ok {
				signer = cs
			}
		} else if ec, err := x509.ParseECPrivateKey(keyBlock.Bytes); err == nil {
			signer = ec
		}
		if signer == nil {
			return nil, nil, errors.New("unsupported encrypted SAML SP private key format")
		}
		return signer, cert, nil
	}

	// Derive a valid self-signed SP certificate from the active RSA signing key (or an ephemeral RSA key in tests).
	var signer crypto.Signer
	s.keyMu.RLock()
	activeSign := s.activeSign
	s.keyMu.RUnlock()
	if rsaKey, ok := activeSign.(*rsa.PrivateKey); ok && rsaKey != nil {
		signer = rsaKey
	}
	if signer == nil {
		gen, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return nil, nil, err
		}
		signer = gen
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   firstNonEmpty(entityID, "ontology-saml-sp"),
			Organization: []string{"Ontology Platform SAML SP"},
		},
		NotBefore:             time.Now().UTC().Add(-5 * time.Minute),
		NotAfter:              time.Now().UTC().AddDate(5, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, signer.Public(), signer)
	if err != nil {
		return nil, nil, fmt.Errorf("synthesize SAML SP cert: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	return signer, cert, nil
}

// buildSAMLServiceProvider builds a configured github.com/crewjam/saml ServiceProvider for idp.
func (s *Service) buildSAMLServiceProvider(ctx context.Context, idp *IdentityProvider, baseURL string, requireIDPMetadata bool) (*saml.ServiceProvider, error) {
	if idp == nil || idp.ProviderType != ProviderSAML {
		return nil, errors.New("provider is not a SAML 2.0 identity provider")
	}
	base := strings.TrimRight(firstNonEmpty(baseURL, s.Issuer), "/")
	metaStr := base + "/iam/saml/" + url.PathEscape(idp.ID) + "/metadata"
	acsStr := base + "/iam/saml/" + url.PathEscape(idp.ID) + "/acs"
	sloStr := base + "/iam/saml/" + url.PathEscape(idp.ID) + "/slo"
	entityID := firstNonEmpty(cfgString(idp.Config, "spEntityId"), metaStr)

	metaURL, err := url.Parse(metaStr)
	if err != nil {
		return nil, err
	}
	acsURL, err := url.Parse(acsStr)
	if err != nil {
		return nil, err
	}
	sloURL, err := url.Parse(sloStr)
	if err != nil {
		return nil, err
	}
	signer, cert, err := s.resolveSAMLSPCredentials(ctx, idp, entityID)
	if err != nil {
		return nil, err
	}
	var idpMeta *saml.EntityDescriptor
	if requireIDPMetadata {
		idpMeta, err = s.loadSAMLIDPMetadata(ctx, idp)
		if err != nil {
			return nil, err
		}
	} else {
		idpMeta, _ = s.loadSAMLIDPMetadata(ctx, idp)
	}
	signRequests := false
	if b, ok := idp.Config["signAuthnRequests"].(bool); ok {
		signRequests = b
	}
	allowIDPInitiated := false
	if b, ok := idp.Config["allowIdpInitiated"].(bool); ok {
		allowIDPInitiated = b
	}
	nameIDFormat := firstNonEmpty(cfgString(idp.Config, "nameIdFormat"), string(saml.EmailAddressNameIDFormat))
	sp := &saml.ServiceProvider{
		EntityID:           entityID,
		Key:                signer,
		Certificate:        cert,
		KeyOnlySigns:       true,
		MetadataURL:        *metaURL,
		AcsURL:             *acsURL,
		SloURL:             *sloURL,
		IDPMetadata:        idpMeta,
		AuthnNameIDFormat:  saml.NameIDFormat(nameIDFormat),
		AllowIDPInitiated:  allowIDPInitiated,
		SignatureMethod:    "http://www.w3.org/2001/04/xmldsig-more#rsa-sha256",
		DefaultRedirectURI: "/",
		ForceAuthn:         nil,
		HTTPClient:         s.HTTP,
	}
	if !signRequests {
		sp.SignatureMethod = ""
	}
	return sp, nil
}

// SAMLMetadataXML returns the standard SP Metadata XML document for providerID.
func (s *Service) SAMLMetadataXML(ctx context.Context, providerID, baseURL string) ([]byte, error) {
	idp, err := s.Store.GetIdentityProvider(ctx, providerID)
	if err != nil {
		return nil, err
	}
	sp, err := s.buildSAMLServiceProvider(ctx, idp, baseURL, false)
	if err != nil {
		return nil, err
	}
	md := sp.Metadata()
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(md); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// SAMLStartLogin creates an AuthnRequest, records its RequestID in FederationState (for InResponseTo
// verification), and returns the HTTP-Redirect SSO URL pointing at the IdP.
func (s *Service) SAMLStartLogin(ctx context.Context, providerID, baseURL, returnTo string) (string, string, error) {
	idp, err := s.Store.GetIdentityProvider(ctx, providerID)
	if err != nil {
		return "", "", err
	}
	if !idp.Enabled || idp.ProviderType != ProviderSAML {
		return "", "", errors.New("SAML identity provider is disabled or misconfigured")
	}
	if err := s.ensureOrgActive(ctx, idp.OrgID); err != nil {
		return "", "", err
	}
	sp, err := s.buildSAMLServiceProvider(ctx, idp, baseURL, true)
	if err != nil {
		return "", "", err
	}
	binding := saml.HTTPRedirectBinding
	idpSSO := sp.GetSSOBindingLocation(binding)
	if idpSSO == "" {
		binding = saml.HTTPPostBinding
		idpSSO = sp.GetSSOBindingLocation(binding)
	}
	if idpSSO == "" {
		return "", "", errors.New("SAML IdP metadata has no SingleSignOnService endpoint")
	}
	authnReq, err := sp.MakeAuthenticationRequest(idpSSO, binding, saml.HTTPPostBinding)
	if err != nil {
		return "", "", fmt.Errorf("create SAML AuthnRequest: %w", err)
	}
	relayState := RandomToken(18)
	// Store RelayState -> RequestID (using LinkSession to carry the SAML AuthnRequest ID cleanly).
	if err := s.Store.CreateFederationState(ctx, &FederationState{
		State:       relayState,
		ProviderID:  idp.ID,
		ReturnTo:    safeReturnTo(returnTo),
		LinkSession: authnReq.ID,
		ExpiresAt:   time.Now().UTC().Add(10 * time.Minute),
	}); err != nil {
		return "", "", err
	}
	redirectURL, err := authnReq.Redirect(relayState, sp)
	if err != nil {
		return "", "", fmt.Errorf("encode SAML redirect URL: %w", err)
	}
	return redirectURL.String(), authnReq.ID, nil
}

// SAMLCompleteACS validates a SAMLResponse POST to the Assertion Consumer Service endpoint:
// verifies XMLDSig signature, InResponseTo, Audience, NotBefore/NotOnOrAfter, AssertionID replay
// protection in iam.saml_consumed_assertion, allowedEmailDomains, and organization active status.
func (s *Service) SAMLCompleteACS(ctx context.Context, providerID, baseURL string, r *http.Request, ip, ua string) (*ResolvedIdentity, string, *saml.Assertion, error) {
	idp, err := s.Store.GetIdentityProvider(ctx, providerID)
	if err != nil {
		return nil, "", nil, err
	}
	if !idp.Enabled || idp.ProviderType != ProviderSAML {
		return nil, "", nil, errors.New("SAML identity provider is disabled")
	}
	if err := s.ensureOrgActive(ctx, idp.OrgID); err != nil {
		return nil, "", nil, err
	}
	sp, err := s.buildSAMLServiceProvider(ctx, idp, baseURL, true)
	if err != nil {
		return nil, "", nil, err
	}
	if err := r.ParseForm(); err != nil {
		return nil, "", nil, fmt.Errorf("parse SAML ACS form: %w", err)
	}
	relayState := strings.TrimSpace(r.PostFormValue("RelayState"))
	var possibleIDs []string
	returnTo := "/"
	if relayState != "" {
		st, serr := s.Store.ConsumeFederationState(ctx, relayState)
		if serr != nil {
			return nil, "", nil, errors.New("invalid or expired SAML RelayState")
		}
		if st.ProviderID != idp.ID {
			return nil, "", nil, errors.New("SAML RelayState provider mismatch")
		}
		if st.LinkSession != "" {
			possibleIDs = []string{st.LinkSession}
		}
		if st.ReturnTo != "" {
			returnTo = st.ReturnTo
		}
	} else if !sp.AllowIDPInitiated {
		return nil, "", nil, errors.New("missing SAML RelayState (IdP-initiated login is disabled)")
	}

	assertion, err := sp.ParseResponse(r, possibleIDs)
	if err != nil {
		var invErr *saml.InvalidResponseError
		if errors.As(err, &invErr) && invErr.PrivateErr != nil {
			s.audit(ctx, idp.OrgID, "", "auth.saml.acs", "provider", idp.ID, "DENIED", ip, ua, map[string]any{"reason": invErr.PrivateErr.Error()})
			return nil, "", nil, fmt.Errorf("SAML response validation failed: %v", invErr.PrivateErr)
		}
		s.audit(ctx, idp.OrgID, "", "auth.saml.acs", "provider", idp.ID, "DENIED", ip, ua, map[string]any{"reason": err.Error()})
		return nil, "", nil, fmt.Errorf("SAML response validation failed: %w", err)
	}

	// Anti-replay defense: atomically consume Assertion.ID in strict-RLS iam.saml_consumed_assertion.
	assertionID := strings.TrimSpace(assertion.ID)
	if assertionID == "" {
		return nil, "", nil, errors.New("SAML assertion missing ID attribute")
	}
	expAt := time.Now().UTC().Add(15 * time.Minute)
	if assertion.Conditions != nil && !assertion.Conditions.NotOnOrAfter.IsZero() {
		expAt = assertion.Conditions.NotOnOrAfter.UTC()
	}
	nameID := ""
	if assertion.Subject != nil && assertion.Subject.NameID != nil {
		nameID = strings.TrimSpace(assertion.Subject.NameID.Value)
	}
	fresh, err := s.Store.ConsumeSAMLAssertion(ctx, idp.OrgID, idp.ID, assertionID, nameID, expAt)
	if err != nil {
		return nil, "", nil, fmt.Errorf("record SAML assertion replay guard: %w", err)
	}
	if !fresh {
		s.audit(ctx, idp.OrgID, nameID, "auth.saml.replay_blocked", "provider", idp.ID, "DENIED", ip, ua, map[string]any{"assertionId": assertionID})
		return nil, "", nil, ErrSAMLAssertionReplay
	}

	// Extract profile attributes using claimMapping (email / username / displayName / groups / department).
	profile := extractSAMLProfile(assertion, idp.ClaimMapping)
	email := strings.ToLower(strings.TrimSpace(strVal(profile[firstNonEmpty(idp.ClaimMapping["email"], "email")])))
	if email == "" && strings.Contains(nameID, "@") {
		email = strings.ToLower(nameID)
		profile["email"] = email
	}
	if len(idp.AllowedEmailDomains) > 0 {
		if !emailMatchesAllowedDomains(email, idp.AllowedEmailDomains) {
			s.audit(ctx, idp.OrgID, firstNonEmpty(email, nameID), "auth.saml.domain_denied", "provider", idp.ID, "DENIED", ip, ua, map[string]any{"email": email, "allowedDomains": idp.AllowedEmailDomains})
			return nil, "", nil, ErrSAMLEmailDomainForbidden
		}
	}

	extSub := firstNonEmpty(nameID, email, strVal(profile["sub"]), strVal(profile["username"]))
	if extSub == "" {
		return nil, "", nil, errors.New("SAML assertion missing NameID and subject attribute")
	}
	res, err := s.resolveFederatedUser(ctx, idp, extSub, profile, ip, ua)
	if err != nil {
		return nil, "", nil, err
	}
	// Persist department attribute if supplied in SAML assertion.
	deptKey := firstNonEmpty(idp.ClaimMapping["department"], "department")
	if dept := strings.TrimSpace(strVal(profile[deptKey])); dept != "" {
		if u, uerr := s.Store.GetUser(ctx, res.User.ID); uerr == nil {
			if u.Attributes == nil {
				u.Attributes = map[string]any{}
			}
			if u.Attributes["department"] != dept {
				u.Attributes["department"] = dept
				_ = s.Store.UpsertUser(ctx, u)
				if refreshed, rerr := s.ResolveIdentity(ctx, u.ID); rerr == nil {
					res = refreshed
				}
			}
		}
	}
	s.audit(ctx, idp.OrgID, res.User.Username, "auth.saml.login", "provider", idp.ID, "SUCCESS", ip, ua, map[string]any{
		"assertionId": assertionID,
		"nameId":      nameID,
	})
	return res, returnTo, assertion, nil
}

// ImportSAMLMetadata parses IdP metadata from raw XML or remote URL, extracts entityId/SSO/SLO/certs,
// updates idp.Config, and persists the provider.
func (s *Service) ImportSAMLMetadata(ctx context.Context, idp *IdentityProvider, metadataXML, metadataURL string) (map[string]any, error) {
	var raw []byte
	var err error
	if strings.TrimSpace(metadataXML) != "" {
		raw = []byte(metadataXML)
	} else if strings.TrimSpace(metadataURL) != "" {
		raw, err = s.fetchSAMLMetadataURL(ctx, metadataURL)
		if err != nil {
			return nil, err
		}
	} else {
		return nil, errors.New("either metadataXml or metadataUrl is required")
	}
	ed, err := ParseSAMLMetadataXML(raw)
	if err != nil {
		return nil, err
	}
	ssoURL, sloURL := "", ""
	certCount := 0
	for _, desc := range ed.IDPSSODescriptors {
		for _, ep := range desc.SingleSignOnServices {
			if ep.Binding == saml.HTTPRedirectBinding && ssoURL == "" {
				ssoURL = ep.Location
			}
		}
		if ssoURL == "" && len(desc.SingleSignOnServices) > 0 {
			ssoURL = desc.SingleSignOnServices[0].Location
		}
		for _, ep := range desc.SingleLogoutServices {
			if sloURL == "" {
				sloURL = ep.Location
			}
		}
		for _, kd := range desc.KeyDescriptors {
			certCount += len(kd.KeyInfo.X509Data.X509Certificates)
		}
	}
	if idp.Config == nil {
		idp.Config = map[string]any{}
	}
	idp.ProviderType = ProviderSAML
	idp.Config["entityId"] = ed.EntityID
	if ssoURL != "" {
		idp.Config["ssoUrl"] = ssoURL
	}
	if sloURL != "" {
		idp.Config["sloUrl"] = sloURL
	}
	if strings.TrimSpace(metadataURL) != "" {
		idp.Config["idpMetadataUrl"] = strings.TrimSpace(metadataURL)
	}
	idp.Config["idpMetadataXml"] = string(raw)
	if err := s.Store.UpsertIdentityProvider(ctx, idp); err != nil {
		return nil, err
	}
	return map[string]any{
		"providerId": idp.ID,
		"entityId":   ed.EntityID,
		"ssoUrl":     ssoURL,
		"sloUrl":     sloURL,
		"certCount":  certCount,
	}, nil
}

// DiscoverProviders finds enabled org-scoped IdPs matching an email domain or organization slug.
// Strictly isolates tenants: an email domain bound to Org A never returns Org B's IdPs.
func (s *Service) DiscoverProviders(ctx context.Context, email, orgSlug, baseURL string) ([]ProviderDiscoveryMatch, error) {
	orgs, err := s.Store.ListOrganizations(ctx)
	if err != nil {
		return nil, err
	}
	orgByID := make(map[string]Organization, len(orgs))
	var targetOrgID string
	slug := strings.ToLower(strings.TrimSpace(orgSlug))
	for _, o := range orgs {
		orgByID[o.ID] = o
		if slug != "" && (strings.EqualFold(o.ID, slug) || strings.EqualFold(o.Name, slug)) {
			targetOrgID = o.ID
		}
	}
	domain := ""
	if at := strings.LastIndex(strings.TrimSpace(email), "@"); at >= 0 {
		domain = strings.ToLower(strings.TrimSpace(email[at+1:]))
	}
	if domain == "" && targetOrgID == "" {
		return []ProviderDiscoveryMatch{}, nil
	}
	list, err := s.Store.ListIdentityProviders(ctx, targetOrgID)
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(firstNonEmpty(baseURL, s.Issuer), "/")
	out := make([]ProviderDiscoveryMatch, 0)
	for _, idp := range list {
		if !idp.Enabled {
			continue
		}
		org, ok := orgByID[idp.OrgID]
		if !ok || org.Status == OrgStatusOffboarded || org.Status == OrgStatusDisabled {
			continue
		}
		if domain != "" {
			if !slices.Contains(normalizeEmailDomains(idp.AllowedEmailDomains), domain) {
				continue
			}
		}
		loginURL := base + "/auth/federation/" + url.PathEscape(idp.ID) + "/start"
		if idp.ProviderType == ProviderSAML {
			loginURL = base + "/iam/saml/" + url.PathEscape(idp.ID) + "/login"
		} else if idp.ProviderType == ProviderLDAP {
			loginURL = base + "/api/v1/iam/auth/ldap-login"
		}
		out = append(out, ProviderDiscoveryMatch{
			OrgID:        org.ID,
			OrgName:      org.Name,
			OrgStatus:    org.Status,
			ProviderID:   idp.ID,
			ProviderName: idp.Name,
			DisplayName:  idp.DisplayName,
			ProviderType: idp.ProviderType,
			LoginURL:     loginURL,
		})
	}
	return out, nil
}

func extractSAMLProfile(a *saml.Assertion, mapping map[string]string) map[string]any {
	rawAttrs := map[string][]string{}
	for _, stmt := range a.AttributeStatements {
		for _, attr := range stmt.Attributes {
			var vals []string
			for _, v := range attr.Values {
				if t := strings.TrimSpace(v.Value); t != "" {
					vals = append(vals, t)
				}
			}
			if len(vals) == 0 {
				continue
			}
			if attr.Name != "" {
				rawAttrs[attr.Name] = append(rawAttrs[attr.Name], vals...)
			}
			if attr.FriendlyName != "" && attr.FriendlyName != attr.Name {
				rawAttrs[attr.FriendlyName] = append(rawAttrs[attr.FriendlyName], vals...)
			}
		}
	}
	profile := map[string]any{}
	for k, vals := range rawAttrs {
		if len(vals) == 1 {
			profile[k] = vals[0]
		} else {
			profile[k] = vals
		}
	}
	if a.Subject != nil && a.Subject.NameID != nil {
		profile["sub"] = strings.TrimSpace(a.Subject.NameID.Value)
	}
	// Populate canonical claim aliases so resolveFederatedUser picks up standard SAML URNs or friendly names.
	resolveOne := func(target string, fallbacks ...string) {
		if _, exists := profile[target]; exists {
			return
		}
		if mapped := strings.TrimSpace(mapping[target]); mapped != "" {
			if vals, ok := rawAttrs[mapped]; ok && len(vals) > 0 {
				if target == "groups" {
					profile[mapped] = vals
					profile[target] = vals
				} else {
					profile[mapped] = vals[0]
					profile[target] = vals[0]
				}
				return
			}
		}
		for _, fb := range fallbacks {
			if vals, ok := rawAttrs[fb]; ok && len(vals) > 0 {
				if target == "groups" {
					profile[target] = vals
				} else {
					profile[target] = vals[0]
				}
				return
			}
		}
	}
	resolveOne("email", "mail", "emailAddress", "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress", "urn:oid:0.9.2342.19200300.100.1.3")
	resolveOne("username", "preferred_username", "uid", "sAMAccountName", "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/name", "urn:oid:0.9.2342.19200300.100.1.1")
	resolveOne("displayName", "name", "cn", "displayName", "http://schemas.microsoft.com/identity/claims/displayname", "urn:oid:2.16.840.1.113730.3.1.241")
	resolveOne("groups", "memberOf", "groups", "http://schemas.microsoft.com/ws/2008/06/identity/claims/groups", "urn:oid:1.3.6.1.4.1.5923.1.5.1.1")
	resolveOne("department", "department", "ou", "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/department")
	return profile
}

func emailMatchesAllowedDomains(email string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	at := strings.LastIndex(strings.TrimSpace(email), "@")
	if at < 0 {
		return false
	}
	dom := strings.ToLower(strings.TrimSpace(email[at+1:]))
	return slices.Contains(normalizeEmailDomains(allowed), dom)
}

func safeReturnTo(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "/"
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return raw
	}
	if u, err := url.Parse(raw); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		return raw
	}
	return "/"
}

// ---------- HTTP Handlers for SAML 2.0 SP & Org-Scoped IdP Discovery ----------

func (h *Handler) handleSAMLMetadata(w http.ResponseWriter, r *http.Request) {
	providerID := chi.URLParam(r, "providerId")
	xmlBytes, err := h.Svc.SAMLMetadataXML(r.Context(), providerID, h.issuerFor(r))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "PROVIDER_NOT_FOUND", "SAML identity provider not found")
			return
		}
		writeErr(w, http.StatusBadRequest, "SAML_METADATA_ERROR", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(xmlBytes)
}

func (h *Handler) handleSAMLLogin(w http.ResponseWriter, r *http.Request) {
	providerID := chi.URLParam(r, "providerId")
	returnTo := r.URL.Query().Get("return_to")
	redirectURL, _, err := h.Svc.SAMLStartLogin(r.Context(), providerID, h.issuerFor(r), returnTo)
	if err != nil {
		if errors.Is(err, ErrOrgSuspended) {
			writeErr(w, http.StatusForbidden, "ORGANIZATION_SUSPENDED", err.Error())
			return
		}
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "PROVIDER_NOT_FOUND", "SAML identity provider not found")
			return
		}
		writeErr(w, http.StatusBadRequest, "SAML_LOGIN_ERROR", err.Error())
		return
	}
	http.Redirect(w, r, redirectURL, http.StatusFound)
}

func (h *Handler) handleSAMLACS(w http.ResponseWriter, r *http.Request) {
	providerID := chi.URLParam(r, "providerId")
	res, returnTo, _, err := h.Svc.SAMLCompleteACS(r.Context(), providerID, h.issuerFor(r), r, clientIP(r), r.UserAgent())
	if err != nil {
		switch {
		case errors.Is(err, ErrSAMLAssertionReplay):
			writeErr(w, http.StatusForbidden, "SAML_ASSERTION_REPLAY", err.Error())
		case errors.Is(err, ErrSAMLEmailDomainForbidden):
			writeErr(w, http.StatusForbidden, "SAML_EMAIL_DOMAIN_FORBIDDEN", err.Error())
		case errors.Is(err, ErrOrgSuspended):
			writeErr(w, http.StatusForbidden, "ORGANIZATION_SUSPENDED", err.Error())
		case errors.Is(err, ErrFederationLinkRequired):
			writeErr(w, http.StatusConflict, "FEDERATION_LINK_REQUIRED", err.Error())
		case refusedNameCode(err) != "":
			writeErr(w, http.StatusForbidden, refusedNameCode(err), err.Error())
		default:
			writeErr(w, http.StatusUnauthorized, "SAML_ACS_FAILED", err.Error())
		}
		return
	}
	// Issue browser SSO session cookie and OIDC token response (JSON when Accept: application/json, else redirect).
	if _, err := h.setBrowserSessionCookie(w, r, res, ""); err != nil {
		writeErr(w, http.StatusInternalServerError, "SESSION_ERROR", err.Error())
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		toks, terr := h.Svc.IssueTokens(r.Context(), res, IssueOptions{
			ClientID:     "ontology-console",
			Scopes:       []string{"openid", "profile", "email", "groups"},
			IssueRefresh: true,
			IPAddr:       clientIP(r),
			UserAgent:    r.UserAgent(),
		})
		if terr != nil {
			writeErr(w, http.StatusInternalServerError, "TOKEN_ERROR", terr.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"user":     res.User,
			"tokens":   toks,
			"returnTo": returnTo,
		})
		return
	}
	http.Redirect(w, r, safeReturnTo(returnTo), http.StatusFound)
}

func (h *Handler) handleSAMLSLO(w http.ResponseWriter, r *http.Request) {
	providerID := chi.URLParam(r, "providerId")
	idp, err := h.Svc.Store.GetIdentityProvider(r.Context(), providerID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "PROVIDER_NOT_FOUND", "SAML identity provider not found")
		return
	}
	sp, err := h.Svc.buildSAMLServiceProvider(r.Context(), idp, h.issuerFor(r), false)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "SAML_SLO_ERROR", err.Error())
		return
	}
	revokedUser := ""
	// 1. Revoke browser session cookie if present.
	if c, cerr := r.Cookie(ssoCookieName); cerr == nil && c.Value != "" {
		if sess, serr := h.Svc.Store.GetSession(r.Context(), c.Value); serr == nil {
			_ = h.Svc.Store.RevokeAllUserSessions(r.Context(), sess.UserID)
			revokedUser = sess.UserID
		}
		http.SetCookie(w, h.sessionCookie(r, "", -1))
	}
	// 2. If a SAML LogoutRequest arrived (IdP-initiated SLO), validate it and revoke that NameID's sessions.
	var logoutReqID string
	if sp.IDPMetadata != nil && (r.FormValue("SAMLRequest") != "" || r.URL.Query().Get("SAMLRequest") != "") {
		if lreq, lerr := sp.ValidateLogoutRequest(r); lerr == nil && lreq != nil {
			logoutReqID = lreq.ID
			if lreq.NameID != nil && lreq.NameID.Value != "" {
				if ui, uerr := h.Svc.Store.FindUserIdentity(r.Context(), idp.ID, lreq.NameID.Value); uerr == nil {
					_ = h.Svc.Store.RevokeAllUserSessions(r.Context(), ui.UserID)
					revokedUser = ui.UserID
				}
			}
		}
	}
	h.Svc.notifyIAM(r.Context(), "saml_slo:"+providerID)
	h.Svc.audit(r.Context(), idp.OrgID, revokedUser, "auth.saml.slo", "provider", idp.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"logoutRequestId": logoutReqID})

	if logoutReqID != "" && sp.IDPMetadata != nil {
		if sloLoc := sp.GetSLOBindingLocation(saml.HTTPRedirectBinding); sloLoc != "" {
			if lr, lerr := sp.MakeLogoutResponse(sloLoc, logoutReqID); lerr == nil {
				if redir, rerr := sp.RedirectLogoutResponseURL(lr, r.FormValue("RelayState")); rerr == nil {
					http.Redirect(w, r, redir.String(), http.StatusFound)
					return
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "LOGGED_OUT",
		"providerId":  idp.ID,
		"revokedUser": revokedUser,
	})
}

func (h *Handler) handleImportSAMLMetadata(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	idp, ok := h.administeredProvider(w, r)
	if !ok {
		return
	}
	var body struct {
		MetadataXML string `json:"metadataXml"`
		MetadataURL string `json:"metadataUrl"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	res, err := h.Svc.ImportSAMLMetadata(r.Context(), idp, body.MetadataXML, body.MetadataURL)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "SAML_METADATA_INVALID", err.Error())
		return
	}
	h.Svc.audit(r.Context(), idp.OrgID, cc.Identity.User.Username, "provider.saml_import_metadata", "provider", idp.ID, "SUCCESS", clientIP(r), r.UserAgent(), res)
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleDiscoverProviders(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email   string `json:"email"`
		OrgSlug string `json:"orgSlug"`
	}
	if r.Method == http.MethodGet {
		body.Email = r.URL.Query().Get("email")
		body.OrgSlug = r.URL.Query().Get("orgSlug")
	} else if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	matches, err := h.Svc.DiscoverProviders(r.Context(), body.Email, body.OrgSlug, h.issuerFor(r))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DISCOVERY_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": matches})
}
