package iam

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/tenant"
)

// ErasureFailure names a category of an organization's data that is not erased, and why.
type ErasureFailure struct {
	Category string `json:"category"`
	Reason   string `json:"reason"`
}

// OrganizationErasure is the outcome of one run over all categories of an organization's data. A category is erased
// completely or not at all, so another run has only the failed ones left to do.
type OrganizationErasure struct {
	Erased map[string]int64 `json:"erased"` // removed records by category, 0 where there were none
	Failed []ErasureFailure `json:"failed"`
}

// Complete reports whether nothing of the organization's data is left.
func (e *OrganizationErasure) Complete() bool { return len(e.Failed) == 0 }

// OffboardIncompleteError is returned while a category of the organization's data could not be erased. The
// organization keeps its status, and offboarding can be run again.
type OffboardIncompleteError struct {
	OrgID   string
	Erasure OrganizationErasure
}

func (e *OffboardIncompleteError) Error() string {
	left := make([]string, len(e.Erasure.Failed))
	for i, f := range e.Erasure.Failed {
		left[i] = f.Category
	}
	return fmt.Sprintf("organization %q is not offboarded, data is left in: %s; run offboarding again to erase it",
		e.OrgID, strings.Join(left, ", "))
}

// erasureCategory is data of an organization that is erased in one transaction: what erase removes, then its rows in
// tables, those that refer to others first.
type erasureCategory struct {
	name    string
	tables  []string
	check   func(ctx context.Context, tx pgx.Tx, orgID string) error
	erase   func(ctx context.Context, tx pgx.Tx, orgID string) (int64, error)
	foundBy []string // later categories whose rows erase needs; they are kept while this one cannot be erased
}

// erasureCategories is what offboarding erases, in this order. Every table with an org_id column belongs either here
// or in retainedTables, which an integration test compares with the database: add the tables of new migrations.
var erasureCategories = []erasureCategory{
	// First, because indexer and fga-sync cannot write without their lease.
	{name: "workLeases", tables: []string{"ops.work_lease"}},
	{name: "auditSinks", tables: []string{"iam.audit_siem_cursor", "iam.audit_siem_sink"}},

	{name: "objects", erase: eraseObjectTables},
	{name: "objectHistory", tables: []string{"obj_history.object_snapshot", "obj_history.link_snapshot"}},
	{name: "embeddings", tables: []string{"obj_vector.object_embedding"}},
	{name: "entityMerges", tables: []string{"edits.object_merge_source", "edits.object_merge_ledger"}},
	{name: "attachments", tables: []string{"edits.attachment"}},
	{name: "media", tables: []string{"media.chunk", "media.extraction_draft", "media.extraction_eval_run", "media.extraction_eval_case", "media.extraction_eval_suite", "media.document_version", "media.document",
		"media.s3_watch_cursor", "media.extraction_pipeline", "media.media_set"}},
	{name: "mcpSubscriptions", tables: []string{"mcp.resource_subscription"}},
	{name: "scenarios", tables: []string{"edits.workshop_action_cart", "edits.scenario_share", "edits.scenario_action", "edits.scenario_link_overlay", "edits.scenario_object_overlay", "edits.scenario"}},
	{name: "changeEvents", tables: []string{"edits.outbox", "edits.held_event", "edits.object_writeback_status", "edits.writeback_drift_report", "edits.writeback_dlq", "edits.writeback_sink_cursor", "edits.action_job", "edits.event_subscription_dlq", "edits.event_subscription_cursor", "eventsub.consumer_cursor", "edits.entity_resolution_candidate"}},
	{name: "actionRuns", tables: []string{"edits.scheduled_action", "edits.object_edit", "edits.side_effect_run", "edits.action_run"}},
	{name: "approvals", tables: []string{"edits.approval_decision", "edits.approval_request", "edits.approval_delegation"}},
	{name: "erasureTombstones", tables: []string{"edits.erased_object"}},
	{name: "authorizationSync", tables: []string{"authz.derived_tuple", "authz.sync_cursor"}},

	{name: "pipelines", tables: []string{"pipeline.run_output", "pipeline.quarantine_row", "pipeline.watermark_object", "pipeline.watermark_row", "pipeline.run",
		"pipeline.backfill_job", "pipeline.orchestration_event", "pipeline.trigger_subscription", "pipeline.dataset", "pipeline.definition"}},
	{name: "dataSync", tables: []string{"indexer.file_reconcile_stage", "indexer.sync_epoch_pk", "indexer.sync_state", "indexer.search_state", "indexer.kafka_offset",
		"indexer.push_ingest_receipt", "indexer.sync_quarantine", "indexer.file_sync_manifest", "oms.sync_run"}},
	{name: "automations", tables: []string{"automate.geofence_membership", "automate.mute_window", "automate.digest_bucket", "automate.dead_letter", "automate.partition_cursor", "automate.run", "automate.run_history",
		"automate.schedule_object_run", "automate.schedule_tick", "automate.trigger_state", "automate.trigger_watch"}},
	{name: "healthChecks", tables: []string{"ops.health_alert", "ops.health_check_result", "ops.health_circuit_override"}},
	{name: "finopsBudgets", tables: []string{"ops.finops_budget_alert", "ops.finops_budget"}},
	{name: "agentSessions", tables: []string{"agent.approval", "agent.event", "agent.message_feedback", "agent.message", "agent.tool_call",
		"agent.tool_spill", "agent.turn", "agent.session", "agent.autonomous_run", "agent.execution_span", "agent.execution_trace"}},
	{name: "agentMemory", tables: []string{"agent.memory", "agent.domain_memory", "agent.episodic_memory"}},
	{name: "agentConfiguration", tables: []string{"agent.online_eval_result", "agent.online_eval_policy", "agent.eval_matrix_run", "agent.eval_run", "agent.eval_suite",
		"agent.workflow_run", "agent.workflow_def", "agent.prompt_version", "agent.quota_policy"}},
	{name: "analyses", tables: []string{"query.object_set", "query.saved_object_set_acl", "query.saved_object_set", "query.quiver_board_share",
		"query.quiver_board", "query.vertex_graph_view_share", "query.vertex_graph_view", "query.live_report_share",
		"query.live_report_dossier_job",
		"query.live_report_snapshot", "query.live_report_subscription_tick", "query.live_report_subscription", "query.live_report",
		"query.workshop_saved_view_share", "query.workshop_saved_view"}},
	{name: "exports", tables: []string{"query.export_job"}},
	{name: "notifications", tables: []string{"notify.delivery", "notify.inbox_item", "notify.user_preference", "notify.channel"}},

	{name: "secrets", tables: []string{"oms.tenant_secret"}},
	{name: "functions", tables: []string{"oms.compute_module_replica", "oms.compute_module", "oms.function_release", "oms.function_package", "oms.function_runtime"}},
	{name: "materializations", tables: []string{"oms.materialization_run", "oms.materialization_job"}},
	{name: "comments", tables: []string{"oms.object_comment"}},
	{name: "projects", tables: []string{"oms.project_resource", "oms.project"}},
	{name: "portals", tables: []string{"oms.portal_workspace"}},
	{name: "sdkApplications", tables: []string{"oms.sdk_application_release", "oms.sdk_application"}},
	{name: "packages", tables: []string{"oms.package_asset_lock", "oms.package_install", "oms.package_release"}},
	{name: "ontologies", check: noSharedOntologies, tables: []string{"oms.asset_usage_daily", "oms.ontology_import_ref", "oms.proposal_comment", "oms.proposal_review", "oms.change_proposal",
		"oms.branch_protection", "oms.code_rule", "oms.code_sequence", "oms.type_registry", "oms.vector_backfill_job", "oms.migration_backfill_job", "oms.applied_migration", "oms.branch",
		"oms.ontology_version_file", "oms.ontology_version", "oms.ontology"}},

	{name: "securityPolicies", tables: []string{"oms.egress_policy", "iam.checkpoint_policy", "iam.security_governance_policy", "iam.access_review_item", "iam.access_review_campaign", "iam.cipher_license", "iam.service_principal_grant", "iam.emergency_access_session", "iam.marking_declassify_grant", "iam.purpose_grant", "iam.access_purpose"}},
	{name: "quotas", tables: []string{"iam.organization_quota"}},
	{name: "scimTokens", tables: []string{"iam.scim_token"}},
	{name: "samlAssertions", tables: []string{"iam.saml_consumed_assertion"}},
	{name: "sessions", tables: []string{"iam.session"}},
	{name: "pats", tables: []string{"iam.personal_access_token"}},
	{name: "providers", tables: []string{"iam.identity_provider"}},
	{name: "applications", tables: []string{"iam.application"}},
	{name: "grants", erase: eraseGrants, foundBy: []string{"roles", "users", "groups"}, tables: []string{"iam.permission_grant"}},
	{name: "markings", erase: eraseMarkingAssignments, foundBy: []string{"users", "groups"}, tables: []string{"iam.principal_marking", "iam.marking"}},
	{name: "roleAssignments", erase: eraseRoleAssignments, foundBy: []string{"roles", "users", "groups"}},
	{name: "roles", tables: []string{"iam.role"}},
	{name: "users", tables: []string{`iam."user"`}},
	{name: "groups", tables: []string{`iam."group"`}},
}

// retainedTables are the tables whose rows outlive the organization, and why.
var retainedTables = map[string]string{
	"iam.audit_log":                      "audit ledger: append-only, kept for the organization's retention period",
	"audit.read_log":                     "audit ledger: append-only, kept for the organization's retention period",
	"iam.checkpoint_event":               "audit ledger: append-only, kept for the organization's retention period",
	"oms.secret_audit":                   "audit ledger: append-only, kept for the organization's retention period",
	"iam.audit_archive_receipt":          "append-only proof of what was archived from the ledgers and where it is",
	"iam.erasure_receipt":                "append-only proof of erasure",
	"iam.organization_lifecycle_receipt": "append-only proof of offboarding",
	"iam.audit_retention_policy":         "sets how long the ledgers are kept; without it the period falls back to the minimum of 180 days",
	"oms.studio_audit":                   "governance record: who changed the ontology and its branches",
	"oms.function_host_audit":            "governance record: who deployed and rolled back functions",
	"agent.security_event":               "security record: attacks on agents and what was done about them",
	"iam.security_change_request":        "security record: who requested and decided changes of security settings",
	"iam.jit_elevation":                  "security record: who got additional rights for how long, and why",
	"agent.usage_ledger":                 "usage and cost of models, for billing",
}

// EraseOrganizationData erases every category of the organization's data. One that fails does not keep the others
// from being erased, except those that the next run finds its rows by.
func (s *PGStore) EraseOrganizationData(ctx context.Context, orgID string) OrganizationErasure {
	out := OrganizationErasure{Erased: map[string]int64{}, Failed: []ErasureFailure{}}
	ctx = tenant.WithOrg(ctx, orgID)
	neededFor := map[string][]string{} // category -> the failed ones that are found by it
	for _, c := range erasureCategories {
		var n int64
		var err error
		if failed := neededFor[c.name]; len(failed) > 0 {
			err = fmt.Errorf("kept, because it is needed to find what is left in: %s", strings.Join(failed, ", "))
		} else {
			err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) (err error) {
				n, err = c.run(ctx, tx, orgID)
				return err
			})
		}
		if err != nil {
			slog.ErrorContext(ctx, "iam: cannot erase organization data", "org", orgID, "category", c.name, "err", err)
			out.Failed = append(out.Failed, ErasureFailure{Category: c.name, Reason: err.Error()})
			for _, name := range c.foundBy {
				neededFor[name] = append(neededFor[name], c.name)
			}
			continue
		}
		out.Erased[c.name] = n
	}
	return out
}

func (c *erasureCategory) run(ctx context.Context, tx pgx.Tx, orgID string) (int64, error) {
	if c.check != nil {
		if err := c.check(ctx, tx, orgID); err != nil {
			return 0, err
		}
	}
	var n int64
	if c.erase != nil {
		var err error
		if n, err = c.erase(ctx, tx, orgID); err != nil {
			return 0, err
		}
	}
	for _, table := range c.tables {
		tag, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE org_id = $1`, orgID)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", table, err)
		}
		n += tag.RowsAffected()
	}
	return n, nil
}

// eraseObjectTables empties the tables of objects and links, which follow the published ontologies. They are listed
// from the catalog, because information_schema hides a table that the current role has no rights to.
func eraseObjectTables(ctx context.Context, tx pgx.Tx, orgID string) (int64, error) {
	rows, err := tx.Query(ctx, `
SELECT c.relname FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'obj'
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = '_org_id' AND NOT a.attisdropped
WHERE c.relkind IN ('r', 'p') ORDER BY c.relname`)
	if err != nil {
		return 0, err
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	var n int64
	for _, table := range tables {
		tag, err := tx.Exec(ctx, `DELETE FROM `+pgx.Identifier{"obj", table}.Sanitize()+` WHERE "_org_id" = $1`, orgID)
		if err != nil {
			return 0, fmt.Errorf("obj.%s: %w", table, err)
		}
		n += tag.RowsAffected()
	}
	return n, nil
}

// eraseRoleAssignments removes the assignments of the organization's roles, and those of roles of other organizations
// to its users and groups: no foreign key removes these together with the user.
func eraseRoleAssignments(ctx context.Context, tx pgx.Tx, orgID string) (int64, error) {
	tag, err := tx.Exec(ctx, `
DELETE FROM iam.role_assignment
WHERE role_id IN (SELECT id FROM iam.role WHERE org_id = $1)
   OR subject_type = 'user' AND subject_id IN (SELECT id FROM iam."user" WHERE org_id = $1)
   OR subject_type = 'group' AND subject_id IN (SELECT id FROM iam."group" WHERE org_id = $1)`, orgID)
	return tag.RowsAffected(), err
}

// eraseGrants takes all grants from the organization's users, groups and roles, also those of other organizations: no
// foreign key removes these together with the user.
func eraseGrants(ctx context.Context, tx pgx.Tx, orgID string) (int64, error) {
	tag, err := tx.Exec(ctx, `
DELETE FROM iam.permission_grant
WHERE subject_type = 'user' AND subject_id IN (SELECT id FROM iam."user" WHERE org_id = $1)
   OR subject_type = 'group' AND subject_id IN (SELECT id FROM iam."group" WHERE org_id = $1)
   OR subject_type = 'role' AND subject_id IN (SELECT id FROM iam.role WHERE org_id = $1)`, orgID)
	return tag.RowsAffected(), err
}

// eraseMarkingAssignments takes all markings from the organization's users and groups, also those of other
// organizations: no foreign key removes these together with the user.
func eraseMarkingAssignments(ctx context.Context, tx pgx.Tx, orgID string) (int64, error) {
	tag, err := tx.Exec(ctx, `
DELETE FROM iam.principal_marking
WHERE subject_type = 'user' AND subject_id IN (SELECT id FROM iam."user" WHERE org_id = $1)
   OR subject_type = 'group' AND subject_id IN (SELECT id FROM iam."group" WHERE org_id = $1)`, orgID)
	return tag.RowsAffected(), err
}

// noSharedOntologies keeps ontologies that other organizations work with from being erased.
func noSharedOntologies(ctx context.Context, tx pgx.Tx, orgID string) error {
	var shared []string
	if err := tx.QueryRow(ctx, `SELECT array_agg(api_name ORDER BY api_name) FROM oms.ontology WHERE org_id = $1 AND shared`, orgID).Scan(&shared); err != nil {
		return err
	}
	if len(shared) > 0 {
		return errors.New("shared with other organizations: " + strings.Join(shared, ", "))
	}
	return nil
}
