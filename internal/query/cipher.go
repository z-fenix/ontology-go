package query

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// CipherFieldMeta describes a Cipher-encrypted property returned on ObjectView.__cipherFields.
type CipherFieldMeta struct {
	Channel    string `json:"channel"`
	Masked     bool   `json:"masked"`
	CanDecrypt bool   `json:"canDecrypt"`
}

// CipherDecryptRequest is the JSON payload for POST /objects/{type}/{pk}/cipher/{prop}/decrypt.
type CipherDecryptRequest struct {
	Justification string `json:"justification,omitempty"`
}

// CipherDecryptResult is returned by single-field audited Cipher decryption.
type CipherDecryptResult struct {
	ObjectType   string `json:"objectType"`
	PK           string `json:"pk"`
	Property     string `json:"property"`
	Channel      string `json:"channel"`
	Value        any    `json:"value"`
	MaskedValue  string `json:"maskedValue,omitempty"`
	AuditEventID string `json:"auditEventId"`
}

// CipherLicenseResolver evaluates active Cipher licenses for query-time metadata and decryption.
type CipherLicenseResolver interface {
	HasCipherPermission(ctx context.Context, ontology, channel, userID string, groups []string, perm string) (bool, error)
	AllowedCipherChannels(ctx context.Context, ontology, userID string, groups []string, perm string) (map[string]bool, error)
}

// PGCipherLicenseResolver resolves Cipher licenses from PostgreSQL iam.cipher_license under strict RLS.
type PGCipherLicenseResolver struct {
	Pool *pgxpool.Pool
}

// HasCipherPermission checks whether userID or any group in groups holds perm on (ontology, channel).
func (r *PGCipherLicenseResolver) HasCipherPermission(ctx context.Context, ontology, channel, userID string, groups []string, perm string) (bool, error) {
	if r == nil || r.Pool == nil {
		return false, nil
	}
	return secrets.CheckCipherLicense(ctx, r.Pool, ontology, channel, userID, groups, perm)
}

// AllowedCipherChannels returns all channels in ontology where userID/groups holds perm.
func (r *PGCipherLicenseResolver) AllowedCipherChannels(ctx context.Context, ontology, userID string, groups []string, perm string) (map[string]bool, error) {
	if r == nil || r.Pool == nil {
		return map[string]bool{}, nil
	}
	return secrets.AllowedCipherChannels(ctx, r.Pool, ontology, userID, groups, perm)
}

func (s *Service) allowedDecryptChannels(ctx context.Context, c Caller, ont *spec.CompiledOntology) map[string]bool {
	if s == nil || s.CipherLicenses == nil || ont == nil || len(ont.CipherChannels) == 0 {
		return nil
	}
	person, ok := c.person()
	if !ok {
		return nil
	}
	allowed, err := s.CipherLicenses.AllowedCipherChannels(ctx, ont.APIName, person, c.Groups, secrets.CipherPermDecrypt)
	if err != nil {
		return nil
	}
	return allowed
}

func maskCipherViewProps(ot *spec.ObjectType, props map[string]any, redactedSet map[string]bool, allowedDecrypt map[string]bool) map[string]CipherFieldMeta {
	if ot == nil {
		return nil
	}
	var meta map[string]CipherFieldMeta
	for _, pn := range ot.PropertyOrder {
		p := ot.Properties[pn]
		if p == nil || p.Cipher == nil || redactedSet[pn] {
			continue
		}
		if meta == nil {
			meta = map[string]CipherFieldMeta{}
		}
		meta[pn] = CipherFieldMeta{
			Channel:    p.Cipher.Channel,
			Masked:     true,
			CanDecrypt: allowedDecrypt != nil && allowedDecrypt[p.Cipher.Channel],
		}
		val, exists := props[pn]
		if !exists || val == nil {
			continue
		}
		raw, ok := val.(string)
		if !ok || raw == "" {
			continue
		}
		if _, parsedMask, _, _, parsed := secrets.ParseCipherEnvelope(raw); parsed {
			props[pn] = parsedMask
		} else {
			props[pn] = secrets.FormatCipherMask(p.Cipher.EffectiveMaskPattern(), raw)
		}
	}
	return meta
}

// DecryptCipherProperty decrypts a single Cipher-encrypted property on one visible object after
// checking visibility, markings/clearance, DECRYPT license, mandatory 428 justification, and
// fail-closed tamper-evident audit logging (audit.read_log with channel="cipher_decrypt").
func (s *Service) DecryptCipherProperty(
	ctx context.Context,
	c Caller,
	version *int64,
	typ, pk, prop, justification, ipAddr string,
) (*CipherDecryptResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	ref := objstore.ObjectRef{Type: typ, PK: pk}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return nil, notFound(ref)
	}
	found, err := s.getObjects(ctx, ont, ot, []string{pk}, nil)
	if err != nil {
		return nil, queryErr(err)
	}
	o := found[ref]
	if o == nil {
		return nil, notFound(ref)
	}
	ok, err := s.visibleObject(ctx, c, ot, o)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, notFound(ref)
	}

	p := ot.Properties[prop]
	if p == nil {
		return nil, apperr.NotFound("property %s.%s not found", ot.APIName, prop)
	}
	if p.Cipher == nil {
		return nil, apperr.BadRequest("NOT_A_CIPHER_PROPERTY", "property %s.%s is not configured with Cipher encryption", ot.APIName, prop)
	}

	// Enforce property-level CBAC Markings & sensitivity clearance (honoring visibleToRelation).
	if !authz.PropertyPermittedByMarkings(p, c.Markings) {
		return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
			"property %s.%s requires markings %v", ot.APIName, prop, p.Markings)
	}
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	if authz.NeedsRedaction(p, level) {
		unlocked := false
		if p.VisibleToRelation != "" && ot.Authz != nil {
			if person, ok := c.person(); ok {
				allowed, aerr := s.Authz.Check(ctx, authz.UserName(ctx, person), p.VisibleToRelation, authz.ObjectName(ctx, ot.Authz.FGAType, pk))
				if aerr != nil {
					return nil, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed").Wrap(aerr)
				}
				unlocked = allowed
			}
		}
		if !unlocked {
			return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
				"property %s.%s (%s) requires a higher clearance", ot.APIName, prop, p.Sensitivity)
		}
	}

	person, hasPerson := c.person()
	channel := strings.TrimSpace(p.Cipher.Channel)
	actorLabel := person
	if actorLabel == "" {
		actorLabel = c.ID
	}

	// Enforce active DECRYPT license on (ontology, channel).
	allowed := false
	if hasPerson && s.CipherLicenses != nil {
		var lerr error
		allowed, lerr = s.CipherLicenses.HasCipherPermission(ctx, ont.APIName, channel, person, c.Groups, secrets.CipherPermDecrypt)
		if lerr != nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "CIPHER_LICENSE_UNAVAILABLE",
				"cipher license check failed for channel %q", channel).Wrap(lerr)
		}
	}
	if !allowed {
		if s.ReadAudit != nil {
			_, _ = s.ReadAudit.RecordRead(ctx, audit.ReadAuditEvent{
				OrgID:         tenant.OrgFrom(ctx),
				Ontology:      ont.APIName,
				Channel:       "cipher_decrypt",
				Operation:     "CIPHER_DECRYPT",
				Actor:         actorLabel,
				ActorRoles:    append([]string(nil), c.Roles...),
				IPAddr:        ipAddr,
				ObjectType:    ot.APIName,
				ObjectPK:      pk,
				Sensitivity:   string(p.Sensitivity),
				Markings:      authz.ObjectEffectiveMarkings(ot, o.Markings),
				ReturnedCount: 0,
				SamplePKs:     []string{pk},
				Outcome:       "DENIED",
				Metadata: map[string]any{
					"property":      prop,
					"cipherChannel": channel,
					"reason":        "CIPHER_DECRYPT_DENIED",
				},
			})
		}
		return nil, apperr.New(http.StatusForbidden, "CIPHER_DECRYPT_DENIED",
			"principal %q lacks DECRYPT license for cipher channel %q on %s.%s", actorLabel, channel, ot.APIName, prop).
			WithDetails(map[string]any{"channel": channel, "objectType": ot.APIName, "property": prop})
	}

	// Require non-empty justification (428 Precondition Required) when channel demands it (default true).
	just := strings.TrimSpace(justification)
	chCfg := ont.CipherChannels[channel]
	if (chCfg == nil || chCfg.EffectiveRequireJustification()) && just == "" {
		return nil, apperr.New(http.StatusPreconditionRequired, "CIPHER_DECRYPT_JUSTIFICATION_REQUIRED",
			"decrypting cipher channel %q requires a non-empty justification", channel).
			WithDetails(map[string]any{"channel": channel, "objectType": ot.APIName, "property": prop})
	}

	// Fail-closed tamper-evident audit write BEFORE decrypting or returning plaintext.
	if s.ReadAudit == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "AUDIT_WRITE_FAILED",
			"read audit store is unavailable; refusing to decrypt cipher field")
	}
	auditEvt, err := s.ReadAudit.RecordRead(ctx, audit.ReadAuditEvent{
		OrgID:         tenant.OrgFrom(ctx),
		Ontology:      ont.APIName,
		Channel:       "cipher_decrypt",
		Operation:     "CIPHER_DECRYPT",
		Actor:         actorLabel,
		ActorRoles:    append([]string(nil), c.Roles...),
		IPAddr:        ipAddr,
		ObjectType:    ot.APIName,
		ObjectPK:      pk,
		Sensitivity:   string(p.Sensitivity),
		Markings:      authz.ObjectEffectiveMarkings(ot, o.Markings),
		ReturnedCount: 1,
		SamplePKs:     []string{pk},
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"property":      prop,
			"cipherChannel": channel,
			"justification": just,
		},
	})
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "AUDIT_WRITE_FAILED",
			"failed to write tamper-evident cipher decrypt audit record").Wrap(err)
	}
	auditID := ""
	if auditEvt != nil {
		auditID = auditEvt.ID
	}

	rawVal := o.Props[prop]
	if rawVal == nil {
		return &CipherDecryptResult{
			ObjectType:   ot.APIName,
			PK:           pk,
			Property:     prop,
			Channel:      channel,
			Value:        nil,
			AuditEventID: auditID,
		}, nil
	}
	rawStr, ok := rawVal.(string)
	if !ok || rawStr == "" {
		return &CipherDecryptResult{
			ObjectType:   ot.APIName,
			PK:           pk,
			Property:     prop,
			Channel:      channel,
			Value:        rawVal,
			AuditEventID: auditID,
		}, nil
	}
	if !strings.HasPrefix(rawStr, secrets.CipherEnvelopePrefix) {
		return &CipherDecryptResult{
			ObjectType:   ot.APIName,
			PK:           pk,
			Property:     prop,
			Channel:      channel,
			Value:        rawStr,
			MaskedValue:  secrets.FormatCipherMask(p.Cipher.EffectiveMaskPattern(), rawStr),
			AuditEventID: auditID,
		}, nil
	}
	if s.CipherStore == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "CIPHER_KEY_UNAVAILABLE",
			"cipher decryption key store is not configured")
	}
	plaintext, masked, err := s.CipherStore.OpenCipherValue(ctx, channel, rawStr)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "CIPHER_DECRYPT_FAILED",
			"failed to decrypt cipher property %s.%s", ot.APIName, prop).Wrap(err)
	}
	return &CipherDecryptResult{
		ObjectType:   ot.APIName,
		PK:           pk,
		Property:     prop,
		Channel:      channel,
		Value:        plaintext,
		MaskedValue:  masked,
		AuditEventID: auditID,
	}, nil
}

func (h *Handler) decryptObjectCipherProperty(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ver, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req CipherDecryptRequest
	if r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		if err := dec.Decode(&req); err != nil && err.Error() != "EOF" {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_JSON", "invalid request body: %v", err))
			return
		}
	}
	typ := chi.URLParam(r, "type")
	pk := chi.URLParam(r, "pk")
	prop := chi.URLParam(r, "prop")
	justification := strings.TrimSpace(req.Justification)
	if justification == "" {
		justification = strings.TrimSpace(r.Header.Get("X-Checkpoint-Justification"))
	}
	res, err := h.Service.DecryptCipherProperty(r.Context(), c, ver, typ, pk, prop, justification, requestClientIP(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
