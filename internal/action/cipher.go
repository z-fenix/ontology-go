package action

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
)

// CipherLicenseChecker checks whether a principal holds an active Cipher license (ENCRYPT / DECRYPT)
// on a given (ontology, channel).
type CipherLicenseChecker interface {
	HasCipherPermission(ctx context.Context, ontology, channel, userID string, groups []string, perm string) (bool, error)
}

// PGCipherLicenseChecker evaluates iam.cipher_license in PostgreSQL under strict tenant RLS.
type PGCipherLicenseChecker struct {
	Pool *pgxpool.Pool
}

// HasCipherPermission checks whether userID or any group in groups holds perm on (ontology, channel).
func (c *PGCipherLicenseChecker) HasCipherPermission(ctx context.Context, ontology, channel, userID string, groups []string, perm string) (bool, error) {
	if c == nil || c.Pool == nil {
		return false, nil
	}
	return secrets.CheckCipherLicense(ctx, c.Pool, ontology, channel, userID, groups, perm)
}

// sealCipherEdits enforces ENCRYPT Cipher licenses and seals every plaintext write to a
// Cipher-protected property into a CIPHER::v1 envelope before edits reach PostgreSQL,
// edits.object_edit, obj_history.object_snapshot, edits.outbox, or CoW Scenario overlays.
// It returns a map of plaintext -> irreversible display mask so audit action parameters
// can be masked as well.
func (e *Engine) sealCipherEdits(
	ctx context.Context,
	ont *spec.CompiledOntology,
	edits []objstore.Edit,
	objs map[objstore.ObjectRef]*objstore.Object,
	actor Actor,
) (map[string]string, error) {
	var sealedMasks map[string]string
	checkedChannels := map[string]bool{}

	for i := range edits {
		ed := &edits[i]
		if ed.Op != objstore.OpCreate && ed.Op != objstore.OpModify && ed.Op != objstore.OpCreateOrModify {
			continue
		}
		if len(ed.Changes) == 0 {
			continue
		}
		ot := ont.ObjectTypes[ed.Ref.Type]
		if ot == nil {
			continue
		}
		cur := objs[ed.Ref]
		for propName, val := range ed.Changes {
			p := ot.Properties[propName]
			if p == nil || p.Cipher == nil || val == nil {
				continue
			}
			str, ok := val.(string)
			if !ok {
				str = fmt.Sprintf("%v", val)
			}
			channel := strings.TrimSpace(p.Cipher.Channel)
			// Skip untouched existing ciphertext envelopes carried through on MODIFY / Undo.
			if ed.Op == objstore.OpModify && cur != nil {
				if curStr, ok := cur.Props[propName].(string); ok && curStr == str && secrets.IsCipherEnvelopeForChannel(curStr, channel) {
					continue
				}
			}
			// Enforce active ENCRYPT license (fail closed if missing, expired, or store unconfigured).
			if !checkedChannels[channel] {
				userID, ok := permissionsOf(actor)
				if !ok || e.CipherLicenses == nil {
					return nil, apperr.New(http.StatusForbidden, "CIPHER_ENCRYPT_DENIED",
						"principal lacks ENCRYPT license for cipher channel %q on %s.%s", channel, ot.APIName, propName).
						WithDetails(map[string]any{"channel": channel, "objectType": ot.APIName, "property": propName})
				}
				allowed, err := e.CipherLicenses.HasCipherPermission(ctx, ont.APIName, channel, userID, actor.Groups, secrets.CipherPermEncrypt)
				if err != nil {
					return nil, apperr.New(http.StatusServiceUnavailable, "CIPHER_LICENSE_UNAVAILABLE",
						"cipher license verification failed for channel %q", channel).Wrap(err)
				}
				if !allowed {
					return nil, apperr.New(http.StatusForbidden, "CIPHER_ENCRYPT_DENIED",
						"principal %q lacks ENCRYPT license for cipher channel %q on %s.%s", userID, channel, ot.APIName, propName).
						WithDetails(map[string]any{"channel": channel, "objectType": ot.APIName, "property": propName})
				}
				checkedChannels[channel] = true
			}
			if str == "" || secrets.IsCipherEnvelopeForChannel(str, channel) {
				continue
			}
			if e.CipherStore == nil {
				return nil, apperr.New(http.StatusServiceUnavailable, "CIPHER_KEY_UNAVAILABLE",
					"cipher encryption store is not configured")
			}
			env, mask, err := e.CipherStore.SealCipherValue(ctx, channel, p.Cipher.EffectiveMaskPattern(), str)
			if err != nil {
				return nil, apperr.New(http.StatusServiceUnavailable, "CIPHER_KEY_UNAVAILABLE",
					"failed to encrypt cipher property %s.%s", ot.APIName, propName).Wrap(err)
			}
			ed.Changes[propName] = env
			if sealedMasks == nil {
				sealedMasks = map[string]string{}
			}
			sealedMasks[str] = mask
		}
	}
	return sealedMasks, nil
}

// maskCipherAuditParams returns a shallow-masked copy of action parameters so edits.action_run
// never persists plaintext values that were sealed into Cipher envelopes.
func maskCipherAuditParams(params map[string]any, sealedMasks map[string]string) map[string]any {
	if len(params) == 0 || len(sealedMasks) == 0 {
		return params
	}
	out := make(map[string]any, len(params))
	for k, v := range params {
		out[k] = maskCipherAuditValue(v, sealedMasks)
	}
	return out
}

func maskCipherAuditValue(v any, sealedMasks map[string]string) any {
	switch x := v.(type) {
	case string:
		if mask, ok := sealedMasks[x]; ok {
			return mask
		}
		return x
	case []any:
		cp := make([]any, len(x))
		for i, item := range x {
			cp[i] = maskCipherAuditValue(item, sealedMasks)
		}
		return cp
	case map[string]any:
		cp := make(map[string]any, len(x))
		for k, item := range x {
			cp[k] = maskCipherAuditValue(item, sealedMasks)
		}
		return cp
	default:
		return v
	}
}
