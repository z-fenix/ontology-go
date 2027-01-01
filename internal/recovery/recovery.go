// Package recovery checks a platform whose databases and attachments were restored from backups, and rebuilds what
// only follows from them. See docs/backup-and-restore.md.
package recovery

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/authz"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

// maxExamples is how many of the things that are missing a report names.
const maxExamples = 20

// Platform is what was restored. What is nil or empty is not checked, and the report says so.
type Platform struct {
	DB *pgxpool.Pool

	Attachments *attachment.S3Client
	// AttachmentPrefix is where the attachments begin in the bucket, if it is not the platform's own but a backup.
	AttachmentPrefix string

	FGA    *authz.OpenFGA
	Search *search.Client

	IAMMasterKey, IAMMasterKeyPrevious         string
	SecretsMasterKey, SecretsMasterKeyPrevious string
	CryptoProfile                              ontocrypto.Profile
	KMS                                        ontocrypto.KeyWrapper
	FallbackKMS                                ontocrypto.KeyWrapper
}

func (p *Platform) activeCryptoProfile() ontocrypto.Profile {
	if p != nil && p.CryptoProfile != "" {
		return p.CryptoProfile
	}
	return ontocrypto.CurrentProfile()
}

// Report is what Check found.
type Report struct {
	// Problems have to be solved before people work with the platform again.
	Problems []string `json:"problems"`
	// Unchecked names what could not be checked, because the configuration does not say where it is.
	Unchecked []string `json:"unchecked,omitempty"`

	// LastChange is when the last transaction that was restored was committed. It is missing if PostgreSQL has been
	// restarted since the restore.
	LastChange      *time.Time           `json:"lastChange,omitempty"`
	SchemaVersion   int64                `json:"schemaVersion,omitempty"`
	Attachments     *AttachmentReport    `json:"attachments,omitempty"`
	MediaDocuments  *AttachmentReport    `json:"mediaDocuments,omitempty"`
	ReportArchives  *AttachmentReport    `json:"reportArchives,omitempty"`
	ExportArchives  *AttachmentReport    `json:"exportArchives,omitempty"`
	Permissions     *PermissionsReport   `json:"permissions,omitempty"`
	ExpiredGrants   *ExpiredGrantsReport `json:"expiredGrants,omitempty"`
	LegacyEncrypted *LegacyKeyReport     `json:"legacyEncrypted,omitempty"`
}

// ExpiredGrantsReport counts time-bounded grants and Break-Glass sessions whose expires_at has elapsed
// in the restored database and will be revoked + reconciled in OpenFGA by `recovery rebuild`.
type ExpiredGrantsReport struct {
	GroupMembers      int `json:"groupMembers"`
	RoleAssignments   int `json:"roleAssignments"`
	PrincipalMarkings int `json:"principalMarkings"`
	DeclassifyGrants  int `json:"declassifyGrants"`
	CipherLicenses    int `json:"cipherLicenses"`
	PurposeGrants     int `json:"purposeGrants"`
	EmergencySessions int `json:"emergencySessions"`
	Total             int `json:"total"`
}

// LegacyKeyReport counts encrypted rows that still require *_PREVIOUS keys for decryption.
// Once Total == 0, operators can safely drop ONTO_IAM_MASTER_KEY_PREVIOUS / ONTO_SECRETS_MASTER_KEY_PREVIOUS.
type LegacyKeyReport struct {
	IAMSigningKeys int `json:"iamSigningKeys"`
	IAMMFASecrets  int `json:"iamMfaSecrets"`
	IAMIdPSecrets  int `json:"iamIdpSecrets"`
	TenantSecrets  int `json:"tenantSecrets"`
	Total          int `json:"total"`
}

// AttachmentReport compares the attachments of objects with the object store.
type AttachmentReport struct {
	Bound    int      `json:"bound"`
	Missing  int      `json:"missing"`
	Examples []string `json:"examples,omitempty"`
}

// PermissionsReport compares the permissions derived from objects, and those of groups, roles and grants, with OpenFGA.
type PermissionsReport struct {
	Recorded int `json:"recorded"`
	// Missing are on record, but not in OpenFGA. Rebuild has fga-sync and iam-service write them again.
	Missing         int      `json:"missing"`
	MissingExamples []string `json:"missingExamples,omitempty"`
	// Unrecorded are in OpenFGA and of the same kinds as those on record, but are not on record. They were granted by
	// hand, or are left over from a time after the one that the database was restored to.
	Unrecorded         int      `json:"unrecorded"`
	UnrecordedExamples []string `json:"unrecordedExamples,omitempty"`
}

func (r *Report) problem(format string, args ...any) {
	r.Problems = append(r.Problems, fmt.Sprintf(format, args...))
}

func example(list *[]string, format string, args ...any) {
	if len(*list) < maxExamples {
		*list = append(*list, fmt.Sprintf(format, args...))
	}
}

// Check compares the parts of the platform with each other. It changes nothing.
func (p *Platform) Check(ctx context.Context) (*Report, error) {
	r := &Report{Problems: []string{}}
	if err := p.checkDatabase(ctx, r); err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	orgs, err := p.organizations(ctx)
	if err != nil {
		return nil, fmt.Errorf("organizations: %w", err)
	}
	if err := p.checkKeys(ctx, r, orgs); err != nil {
		return nil, fmt.Errorf("master keys: %w", err)
	}
	if err := p.checkAttachments(ctx, r, orgs); err != nil {
		return nil, fmt.Errorf("attachments: %w", err)
	}
	if err := p.checkPermissions(ctx, r, orgs); err != nil {
		return nil, fmt.Errorf("permissions: %w", err)
	}
	if err := p.checkExpiredGrants(ctx, r, orgs); err != nil {
		return nil, fmt.Errorf("expired grants: %w", err)
	}
	if err := p.checkComputeModules(ctx, r, orgs); err != nil {
		return nil, fmt.Errorf("compute modules: %w", err)
	}
	if err := p.checkMediaEvalGatesAndEpisodicMemory(ctx, r, orgs); err != nil {
		return nil, fmt.Errorf("media evals and episodic memory: %w", err)
	}
	return r, nil
}

func (p *Platform) checkDatabase(ctx context.Context, r *Report) error {
	var recovering, versioned bool
	if err := p.DB.QueryRow(ctx, `SELECT pg_is_in_recovery(), pg_last_xact_replay_timestamp(), to_regclass('public.schema_migrations') IS NOT NULL`).
		Scan(&recovering, &r.LastChange, &versioned); err != nil {
		return err
	}
	if recovering {
		r.problem("PostgreSQL is still replaying the archive, or waits to be promoted")
	}
	if !versioned {
		r.Unchecked = append(r.Unchecked, "the version of the schema: there is no table schema_migrations")
		return nil
	}
	var dirty bool
	err := p.DB.QueryRow(ctx, `SELECT version, dirty FROM public.schema_migrations`).Scan(&r.SchemaVersion, &dirty)
	if errors.Is(err, pgx.ErrNoRows) {
		r.problem("the database has no schema")
		return nil
	}
	if dirty {
		r.problem("migration %d was interrupted", r.SchemaVersion)
	}
	return err
}

// organizations returns all of them, also those that are not active: they have data, too.
func (p *Platform) organizations(ctx context.Context) ([]string, error) {
	rows, err := p.DB.Query(ctx, `SELECT id FROM iam.organization UNION SELECT $1 ORDER BY 1`, tenant.DefaultOrgID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// checkKeys tries the master keys. They are not part of the database: with others than before, nobody can sign in and
// the stored secrets are lost.
func (p *Platform) checkKeys(ctx context.Context, r *Report, orgs []string) error {
	const signing, stored = "ONTO_IAM_MASTER_KEY", "ONTO_SECRETS_MASTER_KEY"
	legacy := &LegacyKeyReport{}

	rows, err := p.DB.Query(ctx, `SELECT private_pem_enc FROM iam.signing_key WHERE status <> 'RETIRED'`)
	if err != nil {
		return err
	}
	encrypted, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return err
	}
	var mfaRows [][]byte
	if mr, merr := p.DB.Query(ctx, `SELECT mfa_secret_enc FROM iam.user WHERE mfa_secret_enc IS NOT NULL AND octet_length(mfa_secret_enc) > 0`); merr == nil {
		mfaRows, _ = pgx.CollectRows(mr, pgx.RowTo[[]byte])
	}
	var idpRows [][]byte
	if ir, ierr := p.DB.Query(ctx, `SELECT secret_enc FROM iam.identity_provider WHERE secret_enc IS NOT NULL AND octet_length(secret_enc) > 0`); ierr == nil {
		idpRows, _ = pgx.CollectRows(ir, pgx.RowTo[[]byte])
	}

	switch {
	case len(encrypted) == 0 && len(mfaRows) == 0 && len(idpRows) == 0:
	case p.IAMMasterKey == "":
		r.Unchecked = append(r.Unchecked, signing+": it is not set")
	default:
		key, err := iam.LoadOrInitMasterKey(p.IAMMasterKey, false, "")
		if err != nil {
			return err
		}
		prevKeys, err := iam.ParsePreviousKeys(p.IAMMasterKeyPrevious)
		if err != nil {
			return err
		}
		box, err := iam.NewSecretBoxWithProfile(p.activeCryptoProfile(), key, prevKeys)
		if err != nil {
			return err
		}
		badSigning := false
		for _, b := range encrypted {
			needs, _, derr := box.NeedsReencrypt(b)
			if derr != nil {
				badSigning = true
			} else if needs {
				legacy.IAMSigningKeys++
			}
		}
		if badSigning {
			r.problem("%s is not the one that the signing keys in the database are encrypted with", signing)
		}
		badMFA := 0
		for _, b := range mfaRows {
			needs, _, derr := box.NeedsReencrypt(b)
			if derr != nil {
				badMFA++
			} else if needs {
				legacy.IAMMFASecrets++
			}
		}
		if badMFA > 0 {
			r.problem("%s cannot decrypt %d of %d IAM MFA secrets", signing, badMFA, len(mfaRows))
		}
		badIdP := 0
		for _, b := range idpRows {
			needs, _, derr := box.NeedsReencrypt(b)
			if derr != nil {
				badIdP++
			} else if needs {
				legacy.IAMIdPSecrets++
			}
		}
		if badIdP > 0 {
			r.problem("%s cannot decrypt %d of %d IAM IdP client secrets", signing, badIdP, len(idpRows))
		}
	}

	var secretKey []byte
	var prevSecretKeys [][]byte
	if p.SecretsMasterKey != "" {
		if secretKey, err = secrets.ParseMasterKey(p.SecretsMasterKey); err != nil {
			return err
		}
		if prevSecretKeys, err = secrets.ParsePreviousMasterKeys(p.SecretsMasterKeyPrevious); err != nil {
			return err
		}
	}
	count, unreadable := 0, 0
	for _, org := range orgs {
		if err := p.read(ctx, org, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT ciphertext, nonce FROM oms.tenant_secret WHERE org_id = $1`, org)
			if err != nil {
				return err
			}
			var ciphertext, nonce []byte
			_, err = pgx.ForEachRow(rows, []any{&ciphertext, &nonce}, func() error {
				count++
				if secretKey == nil {
					return nil
				}
				_, usedLegacy, derr := secrets.DecryptWithKeyringProfile(p.activeCryptoProfile(), secretKey, prevSecretKeys, ciphertext, nonce)
				if derr != nil {
					unreadable++
				} else if usedLegacy {
					legacy.TenantSecrets++
				}
				return nil
			})
			return err
		}); err != nil {
			return err
		}
	}
	if count > 0 && secretKey == nil {
		r.Unchecked = append(r.Unchecked, stored+": it is not set")
	} else if unreadable > 0 {
		r.problem("%s is not the one that %d of %d stored secrets are encrypted with", stored, unreadable, count)
	}
	legacy.Total = legacy.IAMSigningKeys + legacy.IAMMFASecrets + legacy.IAMIdPSecrets + legacy.TenantSecrets
	if legacy.Total > 0 || p.IAMMasterKeyPrevious != "" || p.SecretsMasterKeyPrevious != "" {
		r.LegacyEncrypted = legacy
	}
	return nil
}

func (p *Platform) read(ctx context.Context, org string, fn func(pgx.Tx) error) error {
	return tenant.WithReadTx(tenant.WithOrg(ctx, org), p.DB, fn)
}

func (p *Platform) checkAttachments(ctx context.Context, r *Report, orgs []string) error {
	if p.Attachments == nil {
		r.Unchecked = append(r.Unchecked, "attachments: ONTO_S3_ENDPOINT and ONTO_S3_BUCKET are not set")
		return nil
	}
	sizes := map[string]int64{}
	if err := p.Attachments.EachObject(ctx, p.AttachmentPrefix, func(key string, size int64) {
		sizes[strings.TrimPrefix(key, p.AttachmentPrefix)] = size
	}); err != nil {
		return err
	}
	rep := &AttachmentReport{}
	r.Attachments = rep
	for _, org := range orgs {
		if err := p.read(ctx, org, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `
SELECT attachment_id, s3_key, size_bytes, ontology, COALESCE(bound_object_type, ''), COALESCE(bound_object_pk, '')
FROM edits.attachment WHERE org_id = $1 AND status = 'BOUND' ORDER BY bound_at DESC`, org)
			if err != nil {
				return err
			}
			var id, key, ontology, typ, pk string
			var want int64
			_, err = pgx.ForEachRow(rows, []any{&id, &key, &want, &ontology, &typ, &pk}, func() error {
				rep.Bound++
				size, ok := sizes[strings.TrimLeft(key, "/")]
				if ok && (want <= 0 || size == want) {
					return nil
				}
				rep.Missing++
				state := "missing"
				if ok {
					state = fmt.Sprintf("%d bytes instead of %d", size, want)
				}
				example(&rep.Examples, "%s of %s %s/%s in organization %s: %s", id, ontology, typ, pk, org, state)
				return nil
			})
			return err
		}); err != nil {
			return err
		}
	}
	if rep.Missing > 0 {
		r.problem("%d of %d attachments are missing or incomplete in the object store", rep.Missing, rep.Bound)
	}

	// Verify MediaSet documents stored in S3 (media.document.storage_key <> '').
	var hasMediaDoc bool
	if err := p.DB.QueryRow(ctx, `SELECT to_regclass('media.document') IS NOT NULL`).Scan(&hasMediaDoc); err == nil && hasMediaDoc {
		mediaRep := &AttachmentReport{}
		r.MediaDocuments = mediaRep
		for _, org := range orgs {
			if err := p.read(ctx, org, func(tx pgx.Tx) error {
				rows, err := tx.Query(ctx, `
SELECT id, storage_key, byte_size, ontology, filename
FROM media.document WHERE org_id = $1 AND storage_key <> '' ORDER BY created_at DESC`, org)
				if err != nil {
					return err
				}
				var id, key, ontology, filename string
				var want int64
				_, err = pgx.ForEachRow(rows, []any{&id, &key, &want, &ontology, &filename}, func() error {
					mediaRep.Bound++
					size, ok := sizes[strings.TrimLeft(key, "/")]
					if ok && (want <= 0 || size == want) {
						return nil
					}
					mediaRep.Missing++
					state := "missing"
					if ok {
						state = fmt.Sprintf("%d bytes instead of %d", size, want)
					}
					example(&mediaRep.Examples, "%s (%s) of %s in organization %s: %s", id, filename, ontology, org, state)
					return nil
				})
				return err
			}); err != nil {
				return err
			}
		}
		if mediaRep.Missing > 0 {
			r.problem("%d of %d MediaSet documents are missing or incomplete in the object store", mediaRep.Missing, mediaRep.Bound)
		}
	}

	// Verify persisted Live Report & Dossier PDF archives (query.live_report_snapshot.s3_key <> '').
	var hasReportSnap bool
	if err := p.DB.QueryRow(ctx, `SELECT to_regclass('query.live_report_snapshot') IS NOT NULL`).Scan(&hasReportSnap); err == nil && hasReportSnap {
		archRep := &AttachmentReport{}
		r.ReportArchives = archRep
		for _, org := range orgs {
			if err := p.read(ctx, org, func(tx pgx.Tx) error {
				rows, err := tx.Query(ctx, `
SELECT id, s3_key, size_bytes, ontology, report_id
FROM query.live_report_snapshot WHERE org_id = $1 AND s3_key <> '' ORDER BY rendered_at DESC`, org)
				if err != nil {
					return err
				}
				var id, key, ontology, reportID string
				var want int64
				_, err = pgx.ForEachRow(rows, []any{&id, &key, &want, &ontology, &reportID}, func() error {
					archRep.Bound++
					size, ok := sizes[strings.TrimLeft(key, "/")]
					if ok && (want <= 0 || size == want) {
						return nil
					}
					archRep.Missing++
					state := "missing"
					if ok {
						state = fmt.Sprintf("%d bytes instead of %d", size, want)
					}
					example(&archRep.Examples, "%s of %s report %s in organization %s: %s", id, ontology, reportID, org, state)
					return nil
				})
				return err
			}); err != nil {
				return err
			}
		}
		if archRep.Missing > 0 {
			r.problem("%d of %d report archives are missing or incomplete in the object store", archRep.Missing, archRep.Bound)
		}
	}

	// Verify persisted async streaming S3 exports (query.export_job.s3_key <> '').
	var hasExportS3 bool
	if err := p.DB.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM information_schema.columns
  WHERE table_schema = 'query' AND table_name = 'export_job' AND column_name = 's3_key'
)`).Scan(&hasExportS3); err == nil && hasExportS3 {
		expRep := &AttachmentReport{}
		r.ExportArchives = expRep
		for _, org := range orgs {
			if err := p.read(ctx, org, func(tx pgx.Tx) error {
				rows, err := tx.Query(ctx, `
SELECT id, s3_key, byte_size, ontology, object_type
FROM query.export_job WHERE org_id = $1 AND status = 'COMPLETED' AND s3_key <> '' ORDER BY created_at DESC`, org)
				if err != nil {
					return err
				}
				var id, key, ontology, objType string
				var want int64
				_, err = pgx.ForEachRow(rows, []any{&id, &key, &want, &ontology, &objType}, func() error {
					expRep.Bound++
					size, ok := sizes[strings.TrimLeft(key, "/")]
					if ok && (want <= 0 || size == want) {
						return nil
					}
					expRep.Missing++
					state := "missing"
					if ok {
						state = fmt.Sprintf("%d bytes instead of %d", size, want)
					}
					example(&expRep.Examples, "%s of %s %s in organization %s: %s", id, ontology, objType, org, state)
					return nil
				})
				return err
			}); err != nil {
				return err
			}
		}
		if expRep.Missing > 0 {
			r.problem("%d of %d async export archives are missing or incomplete in the object store", expRep.Missing, expRep.Bound)
		}
	}

	return nil
}

func (p *Platform) checkExpiredGrants(ctx context.Context, r *Report, orgs []string) error {
	now := time.Now().UTC()
	eg := &ExpiredGrantsReport{}

	countGlobal := func(table, query string, dst *int) error {
		var exists bool
		if err := p.DB.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil || !exists {
			return err
		}
		return p.DB.QueryRow(ctx, query, now).Scan(dst)
	}
	if err := countGlobal("iam.user_group", `SELECT count(*) FROM iam.user_group WHERE expires_at IS NOT NULL AND expires_at <= $1`, &eg.GroupMembers); err != nil {
		return err
	}
	if err := countGlobal("iam.role_assignment", `SELECT count(*) FROM iam.role_assignment WHERE expires_at IS NOT NULL AND expires_at <= $1`, &eg.RoleAssignments); err != nil {
		return err
	}
	if err := countGlobal("iam.principal_marking", `SELECT count(*) FROM iam.principal_marking WHERE expires_at IS NOT NULL AND expires_at <= $1`, &eg.PrincipalMarkings); err != nil {
		return err
	}

	countPerOrg := func(table, query string, dst *int) error {
		var exists bool
		if err := p.DB.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil || !exists {
			return err
		}
		for _, org := range orgs {
			var n int
			if err := p.read(ctx, org, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, query, org, now).Scan(&n)
			}); err != nil {
				return err
			}
			*dst += n
		}
		return nil
	}
	if err := countPerOrg("iam.cipher_license", `SELECT count(*) FROM iam.cipher_license WHERE org_id = $1 AND expires_at IS NOT NULL AND expires_at <= $2`, &eg.CipherLicenses); err != nil {
		return err
	}
	if err := countPerOrg("iam.purpose_grant", `SELECT count(*) FROM iam.purpose_grant WHERE org_id = $1 AND expires_at IS NOT NULL AND expires_at <= $2`, &eg.PurposeGrants); err != nil {
		return err
	}
	if err := countPerOrg("iam.marking_declassify_grant", `SELECT count(*) FROM iam.marking_declassify_grant WHERE org_id = $1 AND expires_at IS NOT NULL AND expires_at <= $2`, &eg.DeclassifyGrants); err != nil {
		return err
	}
	if err := countPerOrg("iam.emergency_access_session", `SELECT count(*) FROM iam.emergency_access_session WHERE org_id = $1 AND status = 'ACTIVE' AND expires_at <= $2`, &eg.EmergencySessions); err != nil {
		return err
	}

	eg.Total = eg.GroupMembers + eg.RoleAssignments + eg.PrincipalMarkings + eg.DeclassifyGrants + eg.CipherLicenses + eg.PurposeGrants + eg.EmergencySessions
	if eg.Total > 0 {
		r.ExpiredGrants = eg
	}
	return nil
}

// record is a permission that fga-sync derived from an object, or that iam-service wrote for a group, role or grant.
type record struct {
	ontology, objectType, pk string // empty for iam-service
	store                    string
	tuple                    authz.Tuple
	confirmed                bool
}

func (p *Platform) eachRecord(ctx context.Context, org string, fn func(record) error) error {
	return p.read(ctx, org, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT ontology, object_type, object_pk, fga_user, relation, fga_object, confirmed
FROM authz.derived_tuple WHERE org_id = $1`, org)
		if err != nil {
			return err
		}
		var rec record
		_, err = pgx.ForEachRow(rows, []any{&rec.ontology, &rec.objectType, &rec.pk, &rec.tuple.User, &rec.tuple.Relation, &rec.tuple.Object, &rec.confirmed},
			func() error {
				rec.store = p.FGA.StoreOf(rec.ontology)
				return fn(rec)
			})
		return err
	})
}

// eachIAMRecord calls fn with what iam-service has on record for the stores that are still in use.
func (p *Platform) eachIAMRecord(ctx context.Context, fn func(record) error) error {
	rows, err := p.DB.Query(ctx, `SELECT store_id, fga_user, relation, fga_object, confirmed FROM authz.iam_tuple WHERE store_id = ANY($1)`,
		append(slices.Collect(maps.Values(p.FGA.StoreOverrides)), p.FGA.StoreID))
	if err != nil {
		return err
	}
	var rec record
	_, err = pgx.ForEachRow(rows, []any{&rec.store, &rec.tuple.User, &rec.tuple.Relation, &rec.tuple.Object, &rec.confirmed}, func() error { return fn(rec) })
	return err
}

// everyRecord calls fn with the records of all organizations and those of iam-service.
func (p *Platform) everyRecord(ctx context.Context, orgs []string, fn func(record) error) error {
	for _, org := range orgs {
		if err := p.eachRecord(ctx, org, fn); err != nil {
			return err
		}
	}
	return p.eachIAMRecord(ctx, fn)
}

// recorded are the permissions on record, as hashes: there can be tens of millions.
type recorded struct {
	seed maphash.Seed
	// inStore tells whether one was found in OpenFGA. The state of those that are not confirmed does not matter, the
	// services settle them themselves.
	inStore map[uint64]bool
}

type storedTuple struct {
	store string
	tuple authz.Tuple
}

func (r *recorded) hash(store string, t authz.Tuple) uint64 {
	return maphash.Comparable(r.seed, storedTuple{store, t})
}

func (r *recorded) missing(rec record) bool {
	found, ok := r.inStore[r.hash(rec.store, rec.tuple)]
	return ok && !found
}

// compare reads the permissions on record and those in OpenFGA. unrecorded gets the tuples of OpenFGA that are of the
// same kind as derived ones but not on record.
func (p *Platform) compare(ctx context.Context, orgs []string, unrecorded func(authz.Tuple)) (*recorded, error) {
	known := &recorded{seed: maphash.MakeSeed(), inStore: map[uint64]bool{}}
	type kind struct{ store, objectType, relation string }
	kinds, stores := map[kind]bool{}, map[string]bool{p.FGA.StoreID: true}
	if err := p.everyRecord(ctx, orgs, func(rec record) error {
		stores[rec.store] = true
		objectType, _, _ := strings.Cut(rec.tuple.Object, ":")
		kinds[kind{rec.store, objectType, rec.tuple.Relation}] = true
		h := known.hash(rec.store, rec.tuple)
		known.inStore[h] = known.inStore[h] || !rec.confirmed
		return nil
	}); err != nil {
		return nil, err
	}
	for store := range stores {
		if err := p.FGA.EachTuple(ctx, store, func(t authz.Tuple) {
			h := known.hash(store, t)
			if _, ok := known.inStore[h]; ok {
				known.inStore[h] = true
				return
			}
			objectType, _, _ := strings.Cut(t.Object, ":")
			if kinds[kind{store, objectType, t.Relation}] {
				unrecorded(t)
			}
		}); err != nil {
			return nil, fmt.Errorf("store %s: %w", store, err)
		}
	}
	return known, nil
}

func (p *Platform) checkPermissions(ctx context.Context, r *Report, orgs []string) error {
	if p.FGA == nil {
		r.Unchecked = append(r.Unchecked, "permissions: ONTO_FGA_URL and ONTO_FGA_STORE_ID are not set")
		return nil
	}
	rep := &PermissionsReport{}
	r.Permissions = rep
	known, err := p.compare(ctx, orgs, func(t authz.Tuple) {
		rep.Unrecorded++
		example(&rep.UnrecordedExamples, "%s %s %s", t.User, t.Relation, t.Object)
	})
	if err != nil {
		return err
	}
	if err := p.everyRecord(ctx, orgs, func(rec record) error {
		rep.Recorded++
		if known.missing(rec) {
			rep.Missing++
			example(&rep.MissingExamples, "%s %s %s", rec.tuple.User, rec.tuple.Relation, rec.tuple.Object)
		}
		return nil
	}); err != nil {
		return err
	}
	if rep.Missing > 0 {
		r.problem("%d of %d recorded permissions are missing in OpenFGA; `recovery rebuild` has them written again", rep.Missing, rep.Recorded)
	}
	return nil
}

// Rebuilt is what Rebuild did.
type Rebuilt struct {
	// Permissions is how many fga-sync and iam-service will write again.
	Permissions int `json:"permissions"`
	// ExpiredGrantsPruned is how many expired time-bounded grants and Break-Glass sessions were revoked and reconciled.
	ExpiredGrantsPruned int `json:"expiredGrantsPruned,omitempty"`
	// SearchIndexes are those that were deleted. The indexer fills new ones.
	SearchIndexes []string `json:"searchIndexes"`
	// NextChange is the number after which the changes of objects are counted from now on.
	NextChange int64 `json:"nextChange"`
}

// skippedChanges is more than a platform makes in the time that a restore can take it back.
const skippedChanges = 1_000_000_000

// Rebuild prepares the platform for going on from an earlier state. It has the services derive again what does not
// match the database: permissions that are missing in OpenFGA, and the whole search index, which may know of changes
// that the database no longer does.
//
// It also skips the numbers of changes that were made and lost. External systems may have seen them in idempotency
// keys, and would take new changes with the same numbers for repetitions.
func (p *Platform) Rebuild(ctx context.Context) (*Rebuilt, error) {
	out := &Rebuilt{SearchIndexes: []string{}}
	if err := p.DB.QueryRow(ctx, `SELECT setval('edits.outbox_id_seq', last_value + $1) FROM edits.outbox_id_seq`, skippedChanges).Scan(&out.NextChange); err != nil {
		return nil, fmt.Errorf("numbers of changes: %w", err)
	}
	orgs, err := p.organizations(ctx)
	if err != nil {
		return nil, err
	}
	var hasGrantTables bool
	if err := p.DB.QueryRow(ctx, `SELECT to_regclass('iam.user_group') IS NOT NULL AND to_regclass('iam.emergency_access_session') IS NOT NULL AND to_regclass('iam.purpose_grant') IS NOT NULL`).Scan(&hasGrantTables); err == nil && hasGrantTables {
		iamSvc := &iam.Service{
			Store:           iam.NewPGStore(p.DB),
			CipherLicenses:  iam.NewPGCipherLicenseStore(p.DB),
			Purposes:        iam.NewPGPurposeStore(p.DB),
			EmergencyAccess: iam.NewPGEmergencyAccessStore(p.DB),
		}
		if p.FGA != nil {
			iamSvc.FGA = &iam.FGABridge{Client: p.FGA}
		}
		swept, serr := iamSvc.SweepExpiredGrants(ctx, "")
		if serr != nil {
			return out, fmt.Errorf("prune expired grants: %w", serr)
		}
		if swept != nil {
			out.ExpiredGrantsPruned = swept.TotalRevoked
		}
	}
	if p.FGA != nil {
		known, err := p.compare(ctx, orgs, func(authz.Tuple) {})
		if err != nil {
			return nil, fmt.Errorf("permissions: %w", err)
		}
		for _, org := range orgs {
			n, err := p.doubt(ctx, org, known)
			if out.Permissions += n; err != nil {
				return out, fmt.Errorf("permissions: %w", err)
			}
		}
		n, err := p.doubtIAM(ctx, known)
		if out.Permissions += n; err != nil {
			return out, fmt.Errorf("permissions of groups, roles and grants: %w", err)
		}
	}
	if p.Search != nil {
		indexes, err := p.Search.Indexes(ctx)
		if err != nil {
			return out, fmt.Errorf("search indexes: %w", err)
		}
		for _, name := range indexes {
			if err := p.Search.DeleteIndex(ctx, name); err != nil {
				return out, fmt.Errorf("search index %s: %w", name, err)
			}
			out.SearchIndexes = append(out.SearchIndexes, name)
		}
		for _, org := range orgs {
			if err := tenant.WithTx(tenant.WithOrg(ctx, org), p.DB, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `DELETE FROM indexer.search_state WHERE org_id = $1`, org)
				return err
			}); err != nil {
				return out, fmt.Errorf("search indexes: %w", err)
			}
		}
	}
	return out, nil
}

// doubt records that the missing permissions of an organization may or may not exist, as fga-sync does before it
// writes them. It settles such records when it starts.
func (p *Platform) doubt(ctx context.Context, org string, known *recorded) (n int, err error) {
	const batch = 5000
	var columns [6][]string
	flush := func() error {
		if len(columns[0]) == 0 {
			return nil
		}
		defer func() { columns = [6][]string{} }()
		return tenant.WithTx(tenant.WithOrg(ctx, org), p.DB, func(tx pgx.Tx) error {
			b := &pgx.Batch{}
			for i := range columns[0] {
				b.Queue(`UPDATE authz.derived_tuple SET confirmed = false WHERE org_id = $1 AND ontology = $2 AND object_type = $3
AND object_pk = $4 AND fga_user = $5 AND relation = $6 AND fga_object = $7`, org, columns[0][i], columns[1][i], columns[2][i], columns[3][i], columns[4][i], columns[5][i])
			}
			return tx.SendBatch(ctx, b).Close()
		})
	}
	err = p.eachRecord(ctx, org, func(rec record) error {
		if !known.missing(rec) {
			return nil
		}
		n++
		for i, v := range []string{rec.ontology, rec.objectType, rec.pk, rec.tuple.User, rec.tuple.Relation, rec.tuple.Object} {
			columns[i] = append(columns[i], v)
		}
		if len(columns[0]) < batch {
			return nil
		}
		return flush()
	})
	if err != nil {
		return n, err
	}
	return n, flush()
}

// checkComputeModules verifies that every RUNNING or DEGRADED Compute Module in a restored
// database still references an ACTIVE SERVICE principal granted to its ontology.
func (p *Platform) checkComputeModules(ctx context.Context, r *Report, orgs []string) error {
	var hasTable bool
	if err := p.DB.QueryRow(ctx, `SELECT to_regclass('oms.compute_module') IS NOT NULL AND to_regclass('iam.service_principal_grant') IS NOT NULL`).Scan(&hasTable); err != nil || !hasTable {
		return err
	}
	for _, org := range orgs {
		orgCtx := tenant.WithOrg(ctx, org)
		if err := tenant.WithReadTx(orgCtx, p.DB, func(tx pgx.Tx) error {
			rows, err := tx.Query(orgCtx, `
SELECT cm.ontology, cm.module_name, cm.principal_id
FROM oms.compute_module cm
WHERE cm.org_id = $1
  AND cm.status IN ('RUNNING', 'DEGRADED')
  AND NOT EXISTS (
    SELECT 1
    FROM iam."user" u
    JOIN iam.service_principal_grant g
      ON g.org_id = u.org_id AND g.principal_id = u.id AND g.ontology = cm.ontology
    WHERE u.org_id = cm.org_id
      AND u.kind = 'SERVICE'
      AND u.status = 'ACTIVE'
      AND (u.id = cm.principal_id OR u.username = cm.principal_id)
  )
ORDER BY cm.ontology, cm.module_name`, org)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var ont, mod, pid string
				if err := rows.Scan(&ont, &mod, &pid); err != nil {
					return err
				}
				r.problem("compute module %s/%s (org %s) references inactive or ungranted service principal %q", ont, mod, org, pid)
			}
			return rows.Err()
		}); err != nil {
			return err
		}
	}
	return nil
}

// checkMediaEvalGatesAndEpisodicMemory verifies that enabled MediaSet extraction pipelines
// with an explicit eval_suite_id reference an existing evaluation suite and that agent.episodic_memory
// is readable under tenant isolation after recovery.
func (p *Platform) checkMediaEvalGatesAndEpisodicMemory(ctx context.Context, r *Report, orgs []string) error {
	var hasMediaEval, hasEpisodic bool
	if err := p.DB.QueryRow(ctx, `
SELECT to_regclass('media.extraction_eval_suite') IS NOT NULL
   AND to_regclass('media.extraction_pipeline') IS NOT NULL,
       to_regclass('agent.episodic_memory') IS NOT NULL`).Scan(&hasMediaEval, &hasEpisodic); err != nil {
		return err
	}
	for _, org := range orgs {
		orgCtx := tenant.WithOrg(ctx, org)
		if hasMediaEval {
			if err := tenant.WithReadTx(orgCtx, p.DB, func(tx pgx.Tx) error {
				rows, err := tx.Query(orgCtx, `
SELECT p.ontology, p.name, p.eval_suite_id
FROM media.extraction_pipeline p
WHERE p.org_id = $1
  AND p.enabled = true
  AND p.min_eval_f1 > 0
  AND p.eval_suite_id <> ''
  AND NOT EXISTS (
    SELECT 1 FROM media.extraction_eval_suite s
    WHERE s.org_id = p.org_id AND s.id = p.eval_suite_id
  )
ORDER BY p.ontology, p.name`, org)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var ont, name, suiteID string
					if err := rows.Scan(&ont, &name, &suiteID); err != nil {
						return err
					}
					r.problem("media extraction pipeline %s/%s (org %s) references missing eval suite %q", ont, name, org, suiteID)
				}
				return rows.Err()
			}); err != nil {
				return err
			}
		}
		if hasEpisodic {
			if err := tenant.WithReadTx(orgCtx, p.DB, func(tx pgx.Tx) error {
				var count int64
				return tx.QueryRow(orgCtx, `SELECT count(*) FROM agent.episodic_memory WHERE org_id = $1`, org).Scan(&count)
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// doubtIAM is doubt for what iam-service has on record. It settles such records within seconds.
func (p *Platform) doubtIAM(ctx context.Context, known *recorded) (int, error) {
	b := &pgx.Batch{}
	if err := p.eachIAMRecord(ctx, func(rec record) error {
		if known.missing(rec) {
			b.Queue(`UPDATE authz.iam_tuple SET confirmed = false WHERE store_id = $1 AND fga_user = $2 AND relation = $3 AND fga_object = $4`,
				rec.store, rec.tuple.User, rec.tuple.Relation, rec.tuple.Object)
		}
		return nil
	}); err != nil || b.Len() == 0 {
		return 0, err
	}
	return b.Len(), pgx.BeginFunc(ctx, p.DB, func(tx pgx.Tx) error { return tx.SendBatch(ctx, b).Close() })
}
