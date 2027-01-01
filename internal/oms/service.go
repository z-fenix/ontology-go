package oms

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Service runs the publish state machine and serves metadata. Spec §5.3.
type Service struct {
	store                *Store
	codeGen              *idgen.Engine
	indexes              *IndexBuilder
	backfillWorker       *MigrationBackfillWorker
	vectorBackfillWorker *VectorBackfillWorker
	syncBackfillRowLimit int64
	backfillBatchSize    int
	pipelines            *pipeline.Executor
	notifySvc            *notify.Service
	pkgVerifyPolicy      pkgbundle.VerifyPolicy
	copilotGen           CopilotGenerator
	evalGate             EvalGateRunner
	functionTestInvoker  FunctionTestInvoker
	functionTestRuntimes *FunctionTestRuntimes
	discoverFn           ConnectorDiscoverer
	servicePrincipals    ServicePrincipalChecker
	ungrantedPrincipals  func(ctx context.Context, ontology string, principalIDs []string) ([]string, error)
}

// ServicePrincipalChecker returns those of the service accounts that are not active in the organization.
type ServicePrincipalChecker func(ctx context.Context, principalIDs []string) (missing []string, err error)

// SetServicePrincipalChecker attaches the check that service accounts are active (rules AT017 and ES001).
func (s *Service) SetServicePrincipalChecker(fn ServicePrincipalChecker) { s.servicePrincipals = fn }

// SetServicePrincipalGrants attaches the check that service accounts are granted to an ontology (rules AT017 and ES001).
// It returns those that are not.
func (s *Service) SetServicePrincipalGrants(ungranted func(ctx context.Context, ontology string, principalIDs []string) ([]string, error)) {
	s.ungrantedPrincipals = ungranted
}

// checkServiceAccounts refuses an ontology that reads as a service account which is not active or not granted to it.
func (s *Service) checkServiceAccounts(ctx context.Context, ont *spec.CompiledOntology) error {
	readers := map[string][]string{} // account -> action types
	for name, at := range ont.ActionTypes {
		if at.Function != nil && at.Function.SystemReader != nil {
			id := at.Function.SystemReader.PrincipalID
			readers[id] = append(readers[id], name)
		}
	}
	if err := s.checkAccountsOf(ctx, ont.APIName, "AT017", "function.systemReader", readers); err != nil {
		return err
	}
	subscribers := map[string][]string{} // account -> subscriptions
	for name, sub := range ont.EventSubscriptions {
		subscribers[sub.PrincipalID] = append(subscribers[sub.PrincipalID], name)
	}
	return s.checkAccountsOf(ctx, ont.APIName, "ES001", "eventSubscriptions", subscribers)
}

// checkAccountsOf checks the accounts that setting names. users has the members of the ontology that use each account.
func (s *Service) checkAccountsOf(ctx context.Context, ontology, rule, setting string, users map[string][]string) error {
	if len(users) == 0 {
		return nil
	}
	if s.servicePrincipals == nil || s.ungrantedPrincipals == nil {
		return apperr.New(http.StatusServiceUnavailable, "IAM_UNAVAILABLE", "the service accounts of %s cannot be checked", setting)
	}
	ids := slices.Sorted(maps.Keys(users))
	inactive, err := s.servicePrincipals(ctx, ids)
	if err != nil {
		return apperr.New(http.StatusServiceUnavailable, "IAM_UNAVAILABLE", "failed to check the service accounts of %s", setting).Wrap(err)
	}
	ungranted, err := s.ungrantedPrincipals(ctx, ontology, ids)
	if err != nil {
		return apperr.New(http.StatusServiceUnavailable, "IAM_UNAVAILABLE", "failed to check the grants of the service accounts of %s", setting).Wrap(err)
	}
	var problems []string
	for _, id := range ids {
		usedBy := strings.Join(slices.Sorted(slices.Values(users[id])), ", ")
		switch {
		case slices.Contains(inactive, id):
			problems = append(problems, fmt.Sprintf("%q (used by %s) is not an active service account of the organization", id, usedBy))
		case slices.Contains(ungranted, id):
			problems = append(problems, fmt.Sprintf("%q (used by %s) is not granted to ontology %s; an administrator has to grant it in IAM", id, usedBy, ontology))
		}
	}
	if len(problems) > 0 {
		return apperr.New(http.StatusUnprocessableEntity, rule, "%s: %s", setting, strings.Join(problems, "; "))
	}
	return nil
}

// ConnectorDiscoverer inspects source metadata for one connector without scanning business rows.
type ConnectorDiscoverer func(ctx context.Context, addr connector.Addresses, name string, conn spec.Connector, opts indexer.DiscoverOptions) (*indexer.DiscoveryReport, error)

// SetConnectorDiscoverer overrides the HyperAuto metadata discovery engine (used in tests).
func (s *Service) SetConnectorDiscoverer(fn ConnectorDiscoverer) { s.discoverFn = fn }

// SetMigrationBackfillWorker attaches the background worker woken when large tables enqueue backfill jobs.
func (s *Service) SetMigrationBackfillWorker(w *MigrationBackfillWorker) { s.backfillWorker = w }

// SetVectorBackfillWorker attaches the background resumable vector re-embedding worker.
func (s *Service) SetVectorBackfillWorker(w *VectorBackfillWorker) { s.vectorBackfillWorker = w }

// SetMigrationBackfillLimits overrides the sync row limit (default 10000) and batch size (default 5000).
func (s *Service) SetMigrationBackfillLimits(syncLimit int64, batchSize int) {
	s.syncBackfillRowLimit = syncLimit
	s.backfillBatchSize = batchSize
}

// NewService builds the OMS service.
func NewService(store *Store) *Service { return &Service{store: store} }

// SetPackageVerifyPolicy configures signature verification mode and trusted keys for .ontopkg.tar.gz packages.
func (s *Service) SetPackageVerifyPolicy(p pkgbundle.VerifyPolicy) { s.pkgVerifyPolicy = p }

// PackageVerifyPolicy returns the active package signature verification policy.
func (s *Service) PackageVerifyPolicy() pkgbundle.VerifyPolicy {
	if s.pkgVerifyPolicy.Mode == "" {
		return pkgbundle.VerifyPolicy{Mode: pkgbundle.VerifyModeOptional, TrustedKeys: s.pkgVerifyPolicy.TrustedKeys}
	}
	return s.pkgVerifyPolicy
}

// SetNotifications attaches the platform Notification Center service for proposal review events.
func (s *Service) SetNotifications(svc *notify.Service) { s.notifySvc = svc }

// SetCodeEngine attaches the business code rule engine so spec-declared codeRules are synced on publish.
func (s *Service) SetCodeEngine(eng *idgen.Engine) { s.codeGen = eng }

// SetPipelineExecutor attaches the pipeline executor/dataset store for Iceberg branch promotion on merge.
func (s *Service) SetPipelineExecutor(exec *pipeline.Executor) { s.pipelines = exec }

// PublishInput is a publish request: the source files and the committing identity.
type PublishInput struct {
	Ontology     string       `json:"ontology"`
	GitCommit    string       `json:"gitCommit"`
	Files        []SourceFile `json:"files"`
	DryRun       bool         `json:"dryRun"`
	Actor        string       `json:"-"`
	AllowTighten bool         `json:"allowConstraintTightening"`
	// ConfirmDropAllEdits lists the object types whose dropAllEdits migration may run in this
	// publish. Dropping user edits is irreversible, so it is never implied.
	ConfirmDropAllEdits []string `json:"confirmDropAllEdits,omitempty"`
	// ExpectedHeadVersion optionally guards branch publishes against overwriting concurrent remote commits.
	ExpectedHeadVersion *int64 `json:"expectedHeadVersion,omitempty"`
	// AllowPackageAssetRemoval permits explicit owner-confirmed removal of assets owned by an uninstalled package.
	AllowPackageAssetRemoval bool `json:"-"`
}

// SourceFile is one YAML source as sent by ontoctl.
type SourceFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// PublishResult reports the outcome.
type PublishResult struct {
	Version     int64            `json:"version"`
	Status      string           `json:"status"`
	ChangeSet   spec.ChangeSet   `json:"changeset"`
	Diagnostics spec.Diagnostics `json:"diagnostics,omitempty"`
	Reused      bool             `json:"reused"`
	Migrations  []MigrationStep  `json:"migrations,omitempty"`
}

// Publish runs the full state machine. The server re-compiles and re-validates — it never trusts
// the client's compiled output (Spec §5.5).
func (s *Service) Publish(ctx context.Context, in PublishInput) (*PublishResult, error) {
	// [1] compile + validate (with same-organization upstream imports for cross-ontology federation)
	ont, diags := s.compileFilesForOrg(ctx, in.Files)
	if diags.HasErrors(false) {
		return &PublishResult{Status: StatusFailed, Diagnostics: diags},
			apperr.BadRequest("VALIDATION_FAILED", "ontology failed validation").WithDetails(map[string]any{"diagnostics": diags})
	}
	if in.Ontology != "" && ont.APIName != in.Ontology {
		return nil, apperr.BadRequest("ONTOLOGY_MISMATCH", "request ontology %q does not match compiled apiName %q", in.Ontology, ont.APIName)
	}
	if err := s.checkServiceAccounts(ctx, ont); err != nil {
		return &PublishResult{Status: StatusFailed}, err
	}
	ont.GitCommit = in.GitCommit

	// Hold a per-org, per-ontology session advisory lock across PENDING -> DDL -> ACTIVE so concurrent
	// publishes for the same ontology never interleave diff/DDL/activation.
	orgID := tenant.OrgFrom(ctx)
	if pool, ok := s.store.db.(*pgxpool.Pool); ok {
		lockConn, lerr := pool.Acquire(ctx)
		if lerr != nil {
			return nil, lerr
		}
		defer lockConn.Release()
		if _, lerr := lockConn.Exec(ctx, `SELECT pg_advisory_lock(hashtext('oms_publish:' || $1 || ':' || $2))`, orgID, ont.APIName); lerr != nil {
			return nil, lerr
		}
		defer func() {
			_, _ = lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtext('oms_publish:' || $1 || ':' || $2))`, orgID, ont.APIName)
		}()
	}

	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}

	if err := s.store.EnsureOntology(ctx, tx, ont.APIName, ont.DisplayName); err != nil {
		return nil, err
	}
	activeVer, err := s.store.LockOntology(ctx, tx, ont.APIName)
	if err != nil {
		return nil, err
	}

	// [2] idempotent publish by checksum
	if existing, err := s.store.FindByChecksum(ctx, tx, ont.APIName, ont.Checksum); err != nil {
		return nil, err
	} else if existing != nil {
		_ = tx.Commit(ctx)
		return &PublishResult{Version: existing.Version, Status: existing.Status, Reused: true}, nil
	}

	// [4] diff against active, enforce migration coverage (PUB002)
	var oldOnt *spec.CompiledOntology
	if activeVer != nil {
		if oldOnt, err = s.store.GetCompiled(ctx, ont.APIName, *activeVer); err != nil {
			return nil, err
		}
	}
	cs := spec.Diff(oldOnt, ont)
	missing := spec.MigrationCoverage(cs, ont.Migrations)
	blocking := make([]spec.Change, 0, len(missing))
	for _, c := range missing {
		if c.Kind == spec.TightenConstraint && in.AllowTighten {
			continue
		}
		if in.AllowPackageAssetRemoval && (c.Kind == spec.DropObjectTypeC || c.Kind == spec.DropLinkType || c.Kind == spec.DropValueType || c.Kind == spec.DropProperty) {
			continue
		}
		blocking = append(blocking, c)
	}
	if len(blocking) > 0 {
		return &PublishResult{Status: StatusFailed, ChangeSet: cs},
			apperr.Conflict("PUB002", "%d breaking change(s) require a migration", len(blocking)).
				WithDetails(map[string]any{"missingMigrations": blocking})
	}

	// [4b] declared migrations must match the change (MG001/MG005); dropAllEdits needs confirmation
	plan := spec.PlanMigrations(oldOnt, ont)
	if plan.Diagnostics.HasErrors(false) {
		errs, _ := plan.Diagnostics.Count()
		code := "MG001"
		for _, d := range plan.Diagnostics {
			if d.Severity == spec.SevError && d.Code == "MG005" {
				code = "MG005"
				break
			}
		}
		return &PublishResult{Status: StatusFailed, ChangeSet: cs, Diagnostics: plan.Diagnostics},
			apperr.Conflict(code, "%d migration(s) do not match the change from the active version", errs).
				WithDetails(map[string]any{"diagnostics": plan.Diagnostics})
	}
	inheritObjectTypeStorage(oldOnt, ont, plan.Apply)
	done, err := s.store.AppliedMigrationKeys(ctx, tx, ont.APIName)
	if err != nil {
		return nil, err
	}
	steps, unconfirmed := planSteps(oldOnt, plan, done, in.ConfirmDropAllEdits)
	if err := s.checkTransforms(ctx, tx, ont.APIName, plan, steps); err != nil {
		return &PublishResult{Status: StatusFailed, ChangeSet: cs, Migrations: steps}, err
	}

	if in.DryRun {
		_ = tx.Rollback(ctx)
		return &PublishResult{Version: derefOr(activeVer, 0), Status: "DRY_RUN", ChangeSet: cs,
			Diagnostics: plan.Diagnostics, Migrations: steps}, nil
	}
	if len(unconfirmed) > 0 {
		return &PublishResult{Status: StatusFailed, ChangeSet: cs, Migrations: steps},
			apperr.Conflict("MIGRATION_CONFIRMATION_REQUIRED",
				"dropAllEdits permanently discards the user edits of %v; publish again confirming these object types", unconfirmed).
				WithDetails(map[string]any{"dropAllEdits": unconfirmed})
	}

	// [5] assign version + RIDs, persist PENDING
	version, err := s.store.NextVersion(ctx, tx, ont.APIName)
	if err != nil {
		return nil, err
	}
	ont.Version = version
	if err := s.store.ApplyTypeRenamesTx(ctx, tx, ont.APIName, ont, plan.Apply); err != nil {
		return nil, err
	}
	rids, err := s.store.AssignRIDs(ctx, tx, ont.APIName, version, ridItems(ont))
	if err != nil {
		return nil, err
	}
	stampRIDs(ont, rids)
	// recompute checksum excludes version/commit, so stamping RIDs is fine for the stored blob
	if err := s.store.InsertVersion(ctx, tx, &Version{
		Ontology: ont.APIName, Version: version, GitCommit: in.GitCommit, Checksum: ont.Checksum,
		Compiled: ont, ChangeSet: cs, PublishedBy: in.Actor,
	}); err != nil {
		return nil, err
	}
	// Saved so a branch (Spec 7.2) can later fork from this version; branching was added after
	// this table, so only versions published from here on can be forked from.
	if err := s.store.SaveFiles(ctx, tx, ont.APIName, MainBranch, version, in.Files); err != nil {
		return nil, err
	}
	// [6] commit the PENDING row so DDL runs against a durable version
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	// [7] apply DDL and the migrations' data steps in one transaction (recorded in
	// oms.applied_migration, so a retried or repeated publish never runs a migration twice)
	applied, err := s.applySchema(ctx, oldOnt, ont, plan, in.Actor)
	if err != nil {
		if msg, ok := objstore.ColumnTypeConflict(err); ok {
			_ = s.store.MarkStatus(ctx, ont.APIName, version, StatusFailed, map[string]any{"ddl": msg})
			return &PublishResult{Version: version, Status: StatusFailed}, apperr.Conflict("COLUMN_TYPE_CONFLICT", "%s", msg)
		}
		_ = s.store.MarkStatus(ctx, ont.APIName, version, StatusFailed, map[string]any{"ddl": err.Error()})
		return &PublishResult{Version: version, Status: StatusFailed},
			apperr.New(http.StatusInternalServerError, "PUB003", "failed to apply DDL").Wrap(err)
	}
	_ = s.store.MarkDDLApplied(ctx, ont.APIName, version)

	// [8] activate
	if err := s.activate(ctx, ont.APIName, version, nil); err != nil {
		return nil, err
	}
	// [9] sync spec-declared code rules into oms.code_rule
	if err := s.syncSpecCodeRules(ctx, ont, in.Actor); err != nil {
		return nil, err
	}
	return &PublishResult{Version: version, Status: StatusActive, ChangeSet: cs, Diagnostics: plan.Diagnostics,
		Migrations: applied}, nil
}

// activate makes version the active one. check may refuse that: it runs in the same transaction once the row of the
// ontology is locked, so that no storage reclamation can drop columns between the check and the commit.
func (s *Service) activate(ctx context.Context, apiName string, version int64, check func(pgx.Tx) error) error {
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	if err := s.store.Activate(ctx, tx, apiName, version); err != nil {
		return err
	}
	if check != nil {
		if err := check(tx); err != nil {
			return err
		}
	}
	if compiled, cerr := s.store.GetCompiled(ctx, apiName, version); cerr == nil && compiled != nil {
		if err := s.store.SyncOntologyImportsTx(ctx, tx, apiName, version, compiled); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.indexes.Wake()
	return nil
}

// ActivateVersion is used by the :activate endpoint for rollback. It changes no tables, so it refuses a version that
// does not fit them as they are.
func (s *Service) ActivateVersion(ctx context.Context, apiName string, version int64) error {
	target, err := s.store.GetCompiled(ctx, apiName, version)
	if err != nil {
		return err
	}
	if target == nil {
		return apperr.NotFound("version %d of ontology %q not found", version, apiName)
	}
	active, err := s.store.GetActiveCompiled(ctx, apiName)
	if err != nil && err != ErrNoActive {
		return err
	}
	// rollback must not need destructive DDL
	if _, err := objstore.PlanDDL(active, target); err != nil {
		return apperr.Conflict("ROLLBACK_INCOMPATIBLE", "cannot activate: %v", err)
	}
	// renamed and retyped columns no longer match an older version
	later, err := s.store.ListMigrations(ctx, apiName, version)
	if err != nil {
		return err
	}
	for _, m := range later {
		if m.Type == string(spec.MigRenameProperty) || m.Type == string(spec.MigCastProperty) || m.Type == string(spec.MigRenameObjectType) {
			return apperr.Conflict("ROLLBACK_INCOMPATIBLE",
				"cannot activate version %d: version %d applied %s %s, which changed the stored schema mapping", version, m.Version, m.Type, m.Key).
				WithDetails(map[string]any{"migration": m})
		}
	}
	return s.activate(ctx, apiName, version, func(tx pgx.Tx) error { return requireColumns(ctx, tx, target) })
}

// requireColumns refuses a rollback to target when the object tables lack columns that it reads. Creating them again
// here would hide that their values are lost.
func requireColumns(ctx context.Context, tx pgx.Tx, target *spec.CompiledOntology) error {
	missing, err := objstore.MissingColumns(ctx, tx, target)
	if err != nil {
		return fmt.Errorf("check the columns of version %d: %w", target.Version, err)
	}
	if len(missing) == 0 {
		return nil
	}
	names := make([]string, len(missing))
	for i, m := range missing {
		names[i] = fmt.Sprintf("%s.%s (%s.%s)", m.Table, m.Column, m.ObjectType, m.Property)
	}
	return apperr.Conflict("ROLLBACK_INCOMPATIBLE",
		"cannot activate version %d: these columns do not exist, for example because storage reclamation dropped them: %s; "+
			"to use the properties again, publish a new version that has them and differs from version %d",
		target.Version, strings.Join(names, ", "), target.Version).
		WithDetails(map[string]any{"missingColumns": missing})
}

func ridItems(o *spec.CompiledOntology) []RIDItem {
	var items []RIDItem
	add := func(kind string, names []string) {
		sort.Strings(names)
		for _, n := range names {
			it := RIDItem{Kind: kind, APIName: n}
			if kind == "object-type" {
				if ot := o.ObjectTypes[n]; ot != nil {
					it.StorageTable = ot.TableName
					it.PreviousAPINames = append([]string(nil), ot.PreviousAPINames...)
				}
			}
			items = append(items, it)
		}
	}
	add("object-type", keysOf(o.ObjectTypes))
	add("link-type", keysOf(o.LinkTypes))
	add("action-type", keysOf(o.ActionTypes))
	var localVTs []string
	for k := range o.ValueTypes {
		if !strings.Contains(k, ".") {
			localVTs = append(localVTs, k)
		}
	}
	add("value-type", localVTs)
	return items
}

// inheritObjectTypeStorage preserves physical obj.* table names and historical previousApiNames
// across subsequent publishes and zero-table-lock renameObjectType migrations.
func inheritObjectTypeStorage(oldOnt, nextOnt *spec.CompiledOntology, apply []spec.Migration) {
	if oldOnt == nil || nextOnt == nil {
		return
	}
	mergeAliases := func(base []string, extra ...string) []string {
		seen := map[string]bool{}
		var out []string
		add := func(v string) {
			v = strings.TrimSpace(v)
			if v == "" || seen[v] {
				return
			}
			seen[v] = true
			out = append(out, v)
		}
		for _, b := range base {
			add(b)
		}
		for _, e := range extra {
			add(e)
		}
		return out
	}
	// First preserve storage_table & previousApiNames for existing unchanged types (even if a prior
	// renameObjectType migration was cleaned up from migrations.yaml per MG002).
	for name, ot := range nextOnt.ObjectTypes {
		if ot == nil || !ot.HasMaterializedTable() {
			continue
		}
		if prev := oldOnt.ObjectTypes[name]; prev != nil && prev.HasMaterializedTable() {
			if prev.TableName != "" {
				ot.TableName = prev.TableName
			}
			if len(prev.PreviousAPINames) > 0 {
				ot.PreviousAPINames = mergeAliases(prev.PreviousAPINames, ot.PreviousAPINames...)
			}
		}
	}
	// Next apply newly planned renameObjectType migrations so the renamed type reuses the
	// exact physical obj.* table with zero table lock and carries forward all historical aliases.
	for _, m := range apply {
		if m.Type != spec.MigRenameObjectType || m.From == "" || m.To == "" {
			continue
		}
		oldOT := oldOnt.ObjectTypes[m.From]
		newOT := nextOnt.ObjectTypes[m.To]
		if oldOT == nil || newOT == nil || !oldOT.HasMaterializedTable() || !newOT.HasMaterializedTable() {
			continue
		}
		if oldOT.TableName != "" {
			newOT.TableName = oldOT.TableName
		}
		newOT.PreviousAPINames = mergeAliases(oldOT.PreviousAPINames, append([]string{m.From}, newOT.PreviousAPINames...)...)
	}
}

func stampRIDs(o *spec.CompiledOntology, rids map[string]string) {
	for n, ot := range o.ObjectTypes {
		ot.RID = rids["object-type/"+n]
	}
	for n, lt := range o.LinkTypes {
		lt.RID = rids["link-type/"+n]
	}
	for n, at := range o.ActionTypes {
		at.RID = rids["action-type/"+n]
	}
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func derefOr(p *int64, d int64) int64 {
	if p == nil {
		return d
	}
	return *p
}
