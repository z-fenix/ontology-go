package secrets

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// CipherEnvelopePrefix identifies a sealed Cipher column envelope stored in obj.* / edits.* / scenarios.
	// Wire format: CIPHER::v1::<channel>::<b64url(mask)>::<b64url(nonce)>::<b64url(ciphertext)>
	CipherEnvelopePrefix = "CIPHER::v1::"

	CipherPermEncrypt = "ENCRYPT"
	CipherPermDecrypt = "DECRYPT"
)

// ErrInvalidCipherEnvelope indicates a malformed or channel-mismatched Cipher envelope.
var ErrInvalidCipherEnvelope = errors.New("invalid or mismatched cipher envelope")

// FormatCipherMask returns an irreversible deterministic display mask for plaintext.
// It never leaks raw plaintext or weak hashes.
func FormatCipherMask(pattern, plaintext string) string {
	s := strings.TrimSpace(plaintext)
	if s == "" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(pattern)) {
	case spec.CipherMaskLast4:
		r := []rune(s)
		if len(r) < 6 {
			return "********"
		}
		return "****" + string(r[len(r)-4:])
	case spec.CipherMaskEmail:
		local, domain, ok := strings.Cut(s, "@")
		if !ok || strings.TrimSpace(local) == "" || strings.TrimSpace(domain) == "" {
			return "********"
		}
		lr := []rune(local)
		return string(lr[0]) + "***@" + domain
	default:
		return "********"
	}
}

// ParseCipherEnvelope parses a CIPHER::v1 envelope without touching encryption keys,
// returning its bound channel, irreversible display mask, nonce, and ciphertext.
func ParseCipherEnvelope(raw string) (channel, mask string, nonce, ciphertext []byte, ok bool) {
	if !strings.HasPrefix(raw, CipherEnvelopePrefix) {
		return "", "", nil, nil, false
	}
	rest := raw[len(CipherEnvelopePrefix):]
	parts := strings.Split(rest, "::")
	if len(parts) != 4 {
		return "", "", nil, nil, false
	}
	channel = parts[0]
	if strings.TrimSpace(channel) == "" {
		return "", "", nil, nil, false
	}
	maskBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", "", nil, nil, false
	}
	nonce, err = base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", "", nil, nil, false
	}
	ciphertext, err = base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil || len(ciphertext) == 0 {
		return "", "", nil, nil, false
	}
	return channel, string(maskBytes), nonce, ciphertext, true
}

// IsCipherEnvelopeForChannel reports whether raw is already a valid sealed envelope for channel.
func IsCipherEnvelopeForChannel(raw, channel string) bool {
	ch, _, _, _, ok := ParseCipherEnvelope(raw)
	return ok && ch == channel
}

// SealCipherValue encrypts plaintext for channel using the active cryptographic profile
// (AES-256-GCM or GB/T 32907 SM4-GCM) and optional external KMS/HSM envelope key wrapper,
// binding the channel name inside the authenticated payload to prevent cross-channel transplant.
func (s *Store) SealCipherValue(ctx context.Context, channel, maskPattern, plaintext string) (envelope, mask string, err error) {
	if s == nil {
		return "", "", ErrMasterKeyNotConfigured
	}
	channel = strings.TrimSpace(channel)
	if channel == "" {
		return "", "", errors.New("cipher channel is required")
	}
	mask = FormatCipherMask(maskPattern, plaintext)
	boundPayload := append([]byte("cipher-channel:"+channel+"\x00"), []byte(plaintext)...)
	ct, nonce, err := s.EncryptSecret(ctx, boundPayload)
	if err != nil {
		return "", "", err
	}
	env := CipherEnvelopePrefix + channel + "::" +
		base64.RawURLEncoding.EncodeToString([]byte(mask)) + "::" +
		base64.RawURLEncoding.EncodeToString(nonce) + "::" +
		base64.RawURLEncoding.EncodeToString(ct)
	return env, mask, nil
}

// SealCipherEnvelopeOnly encrypts plaintext for channel and returns the CIPHER::v1 envelope string,
// matching objstore.Store.CipherSealer.
func (s *Store) SealCipherEnvelopeOnly(ctx context.Context, channel, maskPattern, plaintext string) (string, error) {
	env, _, err := s.SealCipherValue(ctx, channel, maskPattern, plaintext)
	return env, err
}

// OpenCipherValue verifies channel binding and decrypts a CIPHER::v1 envelope using the Store's
// active key, previous retired keys, or configured KMS/HSM wrapper.
func (s *Store) OpenCipherValue(ctx context.Context, expectedChannel, envelope string) (plaintext, mask string, err error) {
	if s == nil {
		return "", "", ErrMasterKeyNotConfigured
	}
	ch, parsedMask, nonce, ct, ok := ParseCipherEnvelope(envelope)
	if !ok || ch != strings.TrimSpace(expectedChannel) {
		return "", "", ErrInvalidCipherEnvelope
	}
	raw, _, err := s.DecryptSecret(ctx, ct, nonce)
	if err != nil {
		return "", "", err
	}
	header := "cipher-channel:" + ch + "\x00"
	if !strings.HasPrefix(string(raw), header) {
		return "", "", ErrInvalidCipherEnvelope
	}
	return string(raw[len(header):]), parsedMask, nil
}

// CheckCipherLicense reports whether userID or any group in groups holds an active (non-expired)
// Cipher license granting perm ("ENCRYPT" or "DECRYPT") on (ontology, channel) in the caller's org.
func CheckCipherLicense(ctx context.Context, pool *pgxpool.Pool, ontology, channel, userID string, groups []string, perm string) (bool, error) {
	if pool == nil {
		return false, nil
	}
	perm = strings.ToUpper(strings.TrimSpace(perm))
	if perm != CipherPermEncrypt && perm != CipherPermDecrypt {
		return false, fmt.Errorf("invalid cipher permission %q", perm)
	}
	orgID := tenant.OrgFrom(ctx)
	if groups == nil {
		groups = []string{}
	}
	var allowed bool
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1
  FROM iam.cipher_license
  WHERE org_id = $1
    AND ontology = $2
    AND channel = $3
    AND $4 = ANY(permissions)
    AND (expires_at IS NULL OR expires_at > now())
    AND (
      (principal_kind = 'USER' AND principal_id = $5)
      OR (principal_kind = 'GROUP' AND principal_id = ANY($6::text[]))
    )
)`, orgID, ontology, channel, perm, userID, groups).Scan(&allowed)
	})
	return allowed, err
}

// AllowedCipherChannels returns the set of Cipher channels in ontology for which (userID, groups)
// holds an active license granting perm ("ENCRYPT" or "DECRYPT").
func AllowedCipherChannels(ctx context.Context, pool *pgxpool.Pool, ontology, userID string, groups []string, perm string) (map[string]bool, error) {
	out := map[string]bool{}
	if pool == nil {
		return out, nil
	}
	perm = strings.ToUpper(strings.TrimSpace(perm))
	orgID := tenant.OrgFrom(ctx)
	if groups == nil {
		groups = []string{}
	}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT DISTINCT channel
FROM iam.cipher_license
WHERE org_id = $1
  AND ontology = $2
  AND $3 = ANY(permissions)
  AND (expires_at IS NULL OR expires_at > now())
  AND (
    (principal_kind = 'USER' AND principal_id = $4)
    OR (principal_kind = 'GROUP' AND principal_id = ANY($5::text[]))
  )`, orgID, ontology, perm, userID, groups)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ch string
			if err := rows.Scan(&ch); err != nil {
				return err
			}
			out[ch] = true
		}
		return rows.Err()
	})
	return out, err
}
