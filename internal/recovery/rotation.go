package recovery

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

// RotateKeysOptions controls batch transactional re-encryption under new master keys.
type RotateKeysOptions struct {
	Scope  string // iam | secrets | all
	DryRun bool
	Actor  string
}

// TableRotationStats summarizes re-encryption counts for one database table.
type TableRotationStats struct {
	Total          int `json:"total"`
	AlreadyCurrent int `json:"alreadyCurrent"`
	Rotated        int `json:"rotated"`
}

// RotateKeysReport is the JSON result of `recovery rotate-keys`.
type RotateKeysReport struct {
	Scope          string             `json:"scope"`
	CryptoProfile  string             `json:"cryptoProfile"`
	KMSProvider    string             `json:"kmsProvider"`
	DryRun         bool               `json:"dryRun"`
	IAMSigningKeys TableRotationStats `json:"iamSigningKeys"`
	IAMMFASecrets  TableRotationStats `json:"iamMfaSecrets"`
	IAMIdPSecrets  TableRotationStats `json:"iamIdpSecrets"`
	TenantSecrets  TableRotationStats `json:"tenantSecrets"`
	TotalRotated   int                `json:"totalRotated"`
}

// RotateKeys re-encrypts database ciphertexts encrypted under *_PREVIOUS keys with the active primary KEK.
// Already-current rows are skipped idempotently so interrupted runs can be safely retried.
func (p *Platform) RotateKeys(ctx context.Context, opts RotateKeysOptions) (*RotateKeysReport, error) {
	scope := strings.ToLower(strings.TrimSpace(opts.Scope))
	if scope == "" {
		scope = "all"
	}
	if scope != "iam" && scope != "secrets" && scope != "all" {
		return nil, fmt.Errorf("invalid --scope %q (must be iam, secrets, or all)", opts.Scope)
	}
	actor := strings.TrimSpace(opts.Actor)
	if actor == "" {
		actor = "recovery-cli"
	}
	if p == nil || p.DB == nil {
		return nil, errors.New("recovery database pool is required")
	}

	profile := p.activeCryptoProfile()
	kmsProv := string(ontocrypto.KMSProviderLocal)
	if p.KMS != nil {
		kmsProv = string(p.KMS.Provider())
	}
	rep := &RotateKeysReport{Scope: scope, CryptoProfile: string(profile), KMSProvider: kmsProv, DryRun: opts.DryRun}

	if scope == "iam" || scope == "all" {
		if err := p.rotateIAMKeys(ctx, profile, opts.DryRun, actor, rep); err != nil {
			return rep, fmt.Errorf("rotate iam keys: %w", err)
		}
	}
	if scope == "secrets" || scope == "all" {
		if err := p.rotateTenantSecrets(ctx, profile, opts.DryRun, actor, rep); err != nil {
			return rep, fmt.Errorf("rotate tenant secrets: %w", err)
		}
	}
	rep.TotalRotated = rep.IAMSigningKeys.Rotated + rep.IAMMFASecrets.Rotated + rep.IAMIdPSecrets.Rotated + rep.TenantSecrets.Rotated
	return rep, nil
}

func (p *Platform) rotateIAMKeys(ctx context.Context, profile ontocrypto.Profile, dryRun bool, actor string, rep *RotateKeysReport) error {
	if strings.TrimSpace(p.IAMMasterKey) == "" {
		return errors.New("ONTO_IAM_MASTER_KEY is required for scope=iam")
	}
	primary, err := iam.LoadOrInitMasterKey(p.IAMMasterKey, false, "")
	if err != nil {
		return err
	}
	prevKeys, err := iam.ParsePreviousKeys(p.IAMMasterKeyPrevious)
	if err != nil {
		return err
	}
	box, err := iam.NewSecretBoxWithProfile(profile, primary, prevKeys)
	if err != nil {
		return err
	}
	box.SetKMS(p.KMS)
	box.SetFallbackKMS(p.FallbackKMS)

	tx, err := p.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 1. iam.signing_key.private_pem_enc
	type keyRow struct {
		id  string
		enc []byte
	}
	var signingRows []keyRow
	rows, err := tx.Query(ctx, `SELECT kid, private_pem_enc FROM iam.signing_key WHERE private_pem_enc IS NOT NULL AND octet_length(private_pem_enc) > 0 FOR UPDATE`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r keyRow
		if err := rows.Scan(&r.id, &r.enc); err != nil {
			rows.Close()
			return err
		}
		signingRows = append(signingRows, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range signingRows {
		rep.IAMSigningKeys.Total++
		needs, pt, err := box.NeedsReencrypt(r.enc)
		if err != nil {
			return fmt.Errorf("decrypt iam.signing_key %s: %w", r.id, err)
		}
		if !needs {
			rep.IAMSigningKeys.AlreadyCurrent++
			continue
		}
		rep.IAMSigningKeys.Rotated++
		if !dryRun {
			reEnc, err := box.Encrypt(pt)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE iam.signing_key SET private_pem_enc = $1 WHERE kid = $2`, reEnc, r.id); err != nil {
				return err
			}
		}
	}

	// 2. iam.user.mfa_secret_enc
	var mfaRows []keyRow
	rows, err = tx.Query(ctx, `SELECT id, mfa_secret_enc FROM iam.user WHERE mfa_secret_enc IS NOT NULL AND octet_length(mfa_secret_enc) > 0 FOR UPDATE`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r keyRow
		if err := rows.Scan(&r.id, &r.enc); err != nil {
			rows.Close()
			return err
		}
		mfaRows = append(mfaRows, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range mfaRows {
		rep.IAMMFASecrets.Total++
		needs, pt, err := box.NeedsReencrypt(r.enc)
		if err != nil {
			return fmt.Errorf("decrypt iam.user.mfa_secret_enc %s: %w", r.id, err)
		}
		if !needs {
			rep.IAMMFASecrets.AlreadyCurrent++
			continue
		}
		rep.IAMMFASecrets.Rotated++
		if !dryRun {
			reEnc, err := box.Encrypt(pt)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE iam.user SET mfa_secret_enc = $1, updated_at = now() WHERE id = $2`, reEnc, r.id); err != nil {
				return err
			}
		}
	}

	// 3. iam.identity_provider.secret_enc
	var idpRows []keyRow
	rows, err = tx.Query(ctx, `SELECT id, secret_enc FROM iam.identity_provider WHERE secret_enc IS NOT NULL AND octet_length(secret_enc) > 0 FOR UPDATE`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r keyRow
		if err := rows.Scan(&r.id, &r.enc); err != nil {
			rows.Close()
			return err
		}
		idpRows = append(idpRows, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range idpRows {
		rep.IAMIdPSecrets.Total++
		needs, pt, err := box.NeedsReencrypt(r.enc)
		if err != nil {
			return fmt.Errorf("decrypt iam.identity_provider.secret_enc %s: %w", r.id, err)
		}
		if !needs {
			rep.IAMIdPSecrets.AlreadyCurrent++
			continue
		}
		rep.IAMIdPSecrets.Rotated++
		if !dryRun {
			reEnc, err := box.Encrypt(pt)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE iam.identity_provider SET secret_enc = $1, updated_at = now() WHERE id = $2`, reEnc, r.id); err != nil {
				return err
			}
		}
	}

	if dryRun {
		return nil
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	totalIAM := rep.IAMSigningKeys.Rotated + rep.IAMMFASecrets.Rotated + rep.IAMIdPSecrets.Rotated
	if totalIAM > 0 {
		_ = iam.NewPGStore(p.DB).InsertAuditLog(ctx, &iam.AuditLog{
			OrgID:      tenant.DefaultOrgID,
			ActorID:    actor,
			Action:     "crypto.rotate_kek",
			TargetType: "iam_master_key",
			TargetID:   "iam",
			Outcome:    "SUCCESS",
			Detail: map[string]any{
				"cryptoProfile":      string(profile),
				"signingKeysRotated": rep.IAMSigningKeys.Rotated,
				"mfaSecretsRotated":  rep.IAMMFASecrets.Rotated,
				"idpSecretsRotated":  rep.IAMIdPSecrets.Rotated,
			},
		})
	}
	return nil
}

func (p *Platform) rotateTenantSecrets(ctx context.Context, profile ontocrypto.Profile, dryRun bool, actor string, rep *RotateKeysReport) error {
	if strings.TrimSpace(p.SecretsMasterKey) == "" && p.KMS == nil {
		return errors.New("ONTO_SECRETS_MASTER_KEY (or external ONTO_KMS_PROVIDER) is required for scope=secrets")
	}
	var primary []byte
	var prevKeys [][]byte
	if strings.TrimSpace(p.SecretsMasterKey) != "" {
		var err error
		primary, err = secrets.ParseMasterKey(p.SecretsMasterKey)
		if err != nil {
			return err
		}
		prevKeys, err = secrets.ParsePreviousMasterKeys(p.SecretsMasterKeyPrevious)
		if err != nil {
			return err
		}
	}
	secStore := &secrets.Store{
		Pool:         p.DB,
		MasterKey:    primary,
		PreviousKeys: prevKeys,
		Profile:      profile,
		KMS:          p.KMS,
		FallbackKMS:  p.FallbackKMS,
	}
	orgs, err := p.organizations(ctx)
	if err != nil {
		return err
	}

	for _, org := range orgs {
		orgCtx := tenant.WithOrg(ctx, org)
		err := tenant.WithTx(orgCtx, p.DB, func(tx pgx.Tx) error {
			type secRow struct {
				id    string
				ct    []byte
				nonce []byte
			}
			var items []secRow
			rows, err := tx.Query(orgCtx, `SELECT id, ciphertext, nonce FROM oms.tenant_secret WHERE org_id = $1 FOR UPDATE`, org)
			if err != nil {
				return err
			}
			for rows.Next() {
				var it secRow
				if err := rows.Scan(&it.id, &it.ct, &it.nonce); err != nil {
					rows.Close()
					return err
				}
				items = append(items, it)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			orgRotated := 0
			for _, it := range items {
				rep.TenantSecrets.Total++
				pt, needsRotate, derr := secStore.DecryptSecret(orgCtx, it.ct, it.nonce)
				if derr != nil {
					return fmt.Errorf("decrypt oms.tenant_secret %s/%s: %w", org, it.id, derr)
				}
				if !needsRotate {
					rep.TenantSecrets.AlreadyCurrent++
					continue
				}
				rep.TenantSecrets.Rotated++
				orgRotated++
				if !dryRun {
					newCT, newNonce, err := secStore.EncryptSecret(orgCtx, pt)
					if err != nil {
						return err
					}
					if _, err := tx.Exec(orgCtx, `
UPDATE oms.tenant_secret
SET ciphertext = $1, nonce = $2, updated_at = now()
WHERE org_id = $3 AND id = $4`, newCT, newNonce, org, it.id); err != nil {
						return err
					}
				}
			}
			if !dryRun && orgRotated > 0 {
				if err := secrets.InsertSecretAudit(orgCtx, tx, org, "_kek_rotation", "ROTATE_KEK", actor, "recovery-cli",
					fmt.Sprintf("profile=%s kms=%s rotated=%d", profile, rep.KMSProvider, orgRotated)); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
