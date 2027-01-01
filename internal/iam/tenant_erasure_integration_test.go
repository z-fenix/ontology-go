//go:build integration

package iam

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// organizationSeed has rows for the data of an organization that is spread over the services' schemas, $1 being the
// organization: what customers would look for first, and every table that a foreign key makes hard to delete.
var organizationSeed = []string{
	`INSERT INTO obj.erasure_probe ("_org_id", "_pk", name) VALUES ($1, 'P-1', 'Jane Doe'), ($1, 'P-2', 'John Doe')`,
	`INSERT INTO obj_history.object_snapshot (org_id, ontology, object_type, pk, op, after_props) VALUES ($1, 'probe', 'Person', 'P-1', 'CREATE', '{"name":"Jane Doe"}')`,
	`INSERT INTO obj_history.link_snapshot (org_id, ontology, link_type, from_type, from_pk, to_type, to_pk, op) VALUES ($1, 'probe', 'knows', 'Person', 'P-1', 'Person', 'P-2', 'ADD')`,
	`INSERT INTO obj_vector.object_embedding (org_id, ontology, object_type, pk) VALUES ($1, 'probe', 'Person', 'P-1')`,
	`INSERT INTO edits.object_merge_ledger (id, org_id, ontology, object_type, target_pk, source_pks, target_before_props, actor) VALUES ($1 || '-merge', $1, 'probe', 'Person', 'P-1', ARRAY['P-2'], '{"name":"Jane Doe"}', 'alice')`,
	`INSERT INTO edits.object_merge_source (org_id, ontology, object_type, source_pk, merge_id, target_pk) VALUES ($1, 'probe', 'Person', 'P-2', $1 || '-merge', 'P-1')`,
	`INSERT INTO edits.attachment (org_id, attachment_id, ontology, s3_key, filename, status, uploader_id, expires_at) VALUES ($1, $1 || '-att', 'probe', $1 || '/probe/x', 'passport.pdf', 'STAGING', 'alice', now())`,
	`INSERT INTO edits.scenario (org_id, scenario_id, ontology, base_ontology_ver, status, created_by) VALUES ($1, $1 || '-scn', 'probe', 1, 'OPEN', 'alice')`,
	`INSERT INTO edits.scenario (org_id, scenario_id, ontology, parent_scenario_id, parent_ontology, is_cross_ontology_child, base_ontology_ver, status, created_by) VALUES ($1, $1 || '-scn-child', 'probe_upstream', $1 || '-scn', 'probe', TRUE, 1, 'OPEN', 'alice')`,
	`INSERT INTO edits.scenario_object_overlay (org_id, scenario_id, object_type, object_pk, op) VALUES ($1, $1 || '-scn', 'Person', 'P-1', 'MODIFY')`,
	`INSERT INTO edits.scenario_share (org_id, id, scenario_id, subject_type, subject_id, role, granted_by) VALUES ($1, $1 || '-share', $1 || '-scn', 'USER', 'bob', 'VIEWER', 'alice')`,
	`INSERT INTO edits.workshop_action_cart (id, org_id, ontology, branch, app_api_name, scenario_id, owner_id, collaborators, items_json, version) VALUES ($1 || '-cart', $1, 'probe', 'main', 'ops_app', '', 'alice', ARRAY['bob'], '[]'::jsonb, 1)`,
	`INSERT INTO edits.outbox (org_id, ontology, aggregate, aggregate_id, event_type, payload) VALUES ($1, 'probe', 'Person', 'P-1', 'ObjectEdited', '{"name":"Jane Doe"}')`,
	`INSERT INTO edits.object_writeback_status (org_id, ontology, object_type, pk, sink_name, status, last_outbox_id, attempts) VALUES ($1, 'probe', 'Person', 'P-1', 'erpSync', 'PENDING', 1, 0)`,
	`INSERT INTO edits.action_run (org_id, action_rid, ontology, ontology_ver, action_type, actor_id, actor_kind, request_hash, parameters, status) VALUES ($1, $1 || '-act', 'probe', 1, 'rename', 'alice', 'USER', '', '{"name":"Jane Doe"}', 'COMMITTED')`,
	`INSERT INTO edits.scheduled_action (id, org_id, ontology, action_type, actor_id, scheduled_at, status) VALUES ($1 || '-sched', $1, 'probe', 'rename', 'alice', now() + interval '1 hour', 'SCHEDULED')`,
	`INSERT INTO automate.mute_window (org_id, ontology, automation_name, scope_key, muted_until) VALUES ($1, 'probe', 'triage', 'obj:P-1', now() + interval '5 minutes')`,
	`INSERT INTO automate.digest_bucket (id, org_id, ontology, automation_name, scope_key, window_end, status) VALUES ($1 || '-dig', $1, 'probe', 'triage', 'auto:triage', now() + interval '5 minutes', 'OPEN')`,
	`INSERT INTO edits.object_edit (org_id, ontology, action_rid, object_type, object_pk, op, changes) VALUES ($1, 'probe', $1 || '-act', 'Person', 'P-1', 'MODIFY', '{"name":"Jane Doe"}')`,
	`INSERT INTO edits.side_effect_run (org_id, action_rid, kind, name, mode, status) VALUES ($1, $1 || '-act', 'webhook', 'crm', 'WRITEBACK', 'SUCCEEDED')`,
	`INSERT INTO edits.approval_request (org_id, id, rid, ontology, action_type, params) VALUES ($1, $1 || '-apr', $1 || '-apr', 'probe', 'rename', '{"name":"Jane Doe"}')`,
	`INSERT INTO edits.approval_decision (org_id, request_id, stage_index, approver_id, decision) VALUES ($1, $1 || '-apr', 0, 'bob', 'APPROVE')`,
	`INSERT INTO edits.approval_delegation (org_id, id, delegator_id, delegate_id, starts_at, ends_at) VALUES ($1, $1 || '-dlg', 'bob', 'carol', now(), now() + interval '1 day')`,
	`INSERT INTO media.media_set (org_id, id, ontology, api_name) VALUES ($1, $1 || '-set', 'probe', 'passports')`,
	`INSERT INTO media.s3_watch_cursor (id, org_id, ontology, media_set_id, object_key, etag, byte_size, document_id) VALUES ($1 || '-s3c', $1, 'probe', $1 || '-set', 'incoming/passport.pdf', 'etag-1', 1024, $1 || '-doc')`,
	`INSERT INTO media.document (org_id, id, media_set_id, ontology, filename) VALUES ($1, $1 || '-doc', $1 || '-set', 'probe', 'passport.pdf')`,
	`INSERT INTO media.extraction_eval_suite (id, org_id, ontology, media_set_id, name, extraction_mode, target_action_type) VALUES ($1 || '-mevs', $1, 'probe', $1 || '-set', 'golden_suite', 'SINGLE', 'createPerson')`,
	`INSERT INTO media.extraction_eval_case (id, org_id, suite_id, media_set_id, document_id, name, expected_fields) VALUES ($1 || '-mevc', $1, $1 || '-mevs', $1 || '-set', $1 || '-doc', 'case1', '{"name":"Jane Doe"}')`,
	`INSERT INTO media.extraction_eval_run (id, org_id, ontology, media_set_id, suite_id, provider_mode, overall_precision, overall_recall, overall_f1, status) VALUES ($1 || '-mevr', $1, 'probe', $1 || '-set', $1 || '-mevs', 'replay', 1.0, 1.0, 1.0, 'SUCCEEDED')`,
	`INSERT INTO mcp.resource_subscription (id, org_id, session_digest, principal_id, uri, resource_kind, ontology, object_type, pk, last_fingerprint, expires_at) VALUES ($1 || '-mcpsub', $1, 'digest-1', 'alice', 'ontology://probe/objects/Person/P-1', 'OBJECT', 'probe', 'Person', 'P-1', 'fp-1', now() + interval '1 hour')`,
	`INSERT INTO oms.tenant_secret (org_id, id, name, ciphertext, nonce) VALUES ($1, $1 || '-sec', 'erp', 'x', 'x')`,
	`INSERT INTO oms.ontology (org_id, api_name, display_name) VALUES ($1, 'probe', 'Probe')`,
	`INSERT INTO oms.ontology_version (org_id, ontology, version, git_commit, checksum, compiled, changeset, status, published_by) VALUES ($1, 'probe', 1, '', '', '{}', '{}', 'ACTIVE', 'alice')`,
	`INSERT INTO oms.ontology_version_file (org_id, ontology, branch, version, path, content) VALUES ($1, 'probe', 'main', 1, 'ontology.yaml', '')`,
	`INSERT INTO oms.branch (org_id, ontology, name, base_version, head_version, created_by) VALUES ($1, 'probe', 'draft', 1, 1, 'alice')`,
	`INSERT INTO oms.applied_migration (org_id, ontology, migration_key, kind, version, status, applied_by) VALUES ($1, 'probe', 'k', 'ddl', 1, 'APPLIED', 'alice')`,
	`INSERT INTO oms.migration_backfill_job (id, org_id, ontology, ontology_version, migration_key, object_type, property, mode, expr, status, created_by) VALUES ($1 || '-bf', $1, 'probe', 1, 'transformProperty:Person:name@1', 'Person', 'name', 'TRANSFORM_EXPR', 'object.name', 'PENDING', 'alice')`,
	`INSERT INTO oms.vector_backfill_job (id, org_id, ontology, ontology_version, object_type, property, embedding_mode, status, created_by) VALUES ($1 || '-vbf', $1, 'probe', 1, 'Person', '_default', 'deterministic', 'PENDING', 'alice')`,
	`INSERT INTO oms.project (org_id, id, slug, display_name, parent_id) VALUES ($1, $1 || '-a', 'a', 'A', NULL), ($1, $1 || '-b', 'b', 'B', $1 || '-a'), ($1, $1 || '-c', 'c', 'C', $1 || '-b')`,
	`INSERT INTO oms.package_install (id, org_id, package_name, package_version, source_ontology, target_ontology, installed_version, checksum_sha256, installed_by, status) VALUES ($1 || '-pkg', $1, 'probe-pkg', '1.0.0', 'probe', 'probe', 1, 'sha', 'alice', 'ACTIVE')`,
	`INSERT INTO oms.package_asset_lock (org_id, target_ontology, asset_kind, asset_name, package_name, package_version, install_id) VALUES ($1, 'probe', 'objectType', 'Person', 'probe-pkg', '1.0.0', $1 || '-pkg')`,
	`INSERT INTO pipeline.definition (org_id, id, ontology, api_name) VALUES ($1, $1 || '-pipe', 'probe', 'people')`,
	`INSERT INTO pipeline.run (org_id, id, pipeline_id, ontology, pipeline_name, mode, status) VALUES ($1, $1 || '-run', $1 || '-pipe', 'probe', 'people', 'RUN', 'SUCCEEDED')`,
	`INSERT INTO pipeline.run_output (id, org_id, run_id, pipeline_id, ontology, node_id, target_kind, target_name, status) VALUES ($1 || '-rout', $1, $1 || '-run', $1 || '-pipe', 'probe', 'out_1', 'OBJECT_TYPE', 'Person', 'SUCCEEDED')`,
	`INSERT INTO indexer.file_reconcile_stage (org_id, ontology, source, epoch, pk, props) VALUES ($1, 'probe', 'object:Person', 1, 'P-1', '{"name":"Jane Doe"}')`,
	`INSERT INTO indexer.sync_quarantine (org_id, id, ontology, object_type, row_pk, row_payload, failure_reason) VALUES ($1, $1 || '-quar', 'probe', 'Person', 'P-1', '{"name":"Jane Doe"}', 'state')`,
	`INSERT INTO ops.health_circuit_override (org_id, id, ontology, object_type, justification, overridden_by, expires_at) VALUES ($1, $1 || '-ovr', 'probe', 'Person', 'incident', 'alice', now())`,
	`INSERT INTO ops.finops_budget (id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent, enforcement_mode) VALUES ($1 || '-bud', $1, 'Probe Budget', 'ORGANIZATION', '*', 'MONTHLY', 'AI_COST_CNY', 100.0, 80, 'WARN_ONLY')`,
	`INSERT INTO ops.finops_budget_alert (id, org_id, budget_id, period_key, severity, used_value, limit_value, utilization_ratio) VALUES ($1 || '-balt', $1, $1 || '-bud', '2026-12', 'WARN', 85.0, 100.0, 0.85)`,
	`INSERT INTO agent.session (org_id, session_id, ontology, actor_id) VALUES ($1, $1 || '-agent', 'probe', 'alice')`,
	`INSERT INTO agent.message (org_id, message_id, session_id, seq, role, content_json) VALUES ($1, $1 || '-msg', $1 || '-agent', 1, 'user', '{"text":"Who is Jane Doe?"}')`,
	`INSERT INTO agent.execution_trace (org_id, id, ontology, kind, actor_id, status, input_json) VALUES ($1, $1 || '-trace', 'probe', 'AGENT_TURN', 'alice', 'SUCCEEDED', '{"text":"Who is Jane Doe?"}')`,
	`INSERT INTO agent.execution_span (org_id, id, trace_id, span_kind, name) VALUES ($1, $1 || '-span', $1 || '-trace', 'LLM_CALL', 'model')`,
	`INSERT INTO agent.episodic_memory (id, org_id, ontology, user_id, scope, anchor_object_type, anchor_object_pk, summary, content, markings) VALUES ($1 || '-emem', $1, 'probe', 'alice', 'OBJECT', 'Person', 'P-1', 'Prefers summary', 'User prefers concise checklist', ARRAY['COMPARTMENT:ALPHA'])`,
	`INSERT INTO query.saved_object_set (org_id, id, ontology, name, kind, result_kind, result_type, created_by) VALUES ($1, $1 || '-oset', 'probe', 'x', 'STATIC', 'OBJECT_TYPE', 'Person', 'alice')`,
	`INSERT INTO query.live_report (org_id, id, ontology, title, created_by) VALUES ($1, $1 || '-rep', 'probe', 'Staff', 'alice')`,
	`INSERT INTO query.live_report_subscription (org_id, id, report_id, ontology, name, cron_expr, created_by) VALUES ($1, $1 || '-sub', $1 || '-rep', 'probe', 'weekly', '0 8 * * 1', 'alice')`,
	`INSERT INTO query.live_report_subscription_tick (org_id, subscription_id, tick_minute) VALUES ($1, $1 || '-sub', now())`,
	`INSERT INTO query.live_report_snapshot (org_id, id, subscription_id, report_id, ontology, recipient_id, s3_key, watermark_text, sha256, expires_at) VALUES ($1, $1 || '-snap', $1 || '-sub', $1 || '-rep', 'probe', 'alice', $1 || '/snap.pdf', 'alice', 'x', now())`,
	`INSERT INTO query.workshop_saved_view (id, org_id, ontology, app_name, page_id, name, visibility, owner_id, state_json) VALUES ($1 || '-wsview', $1, 'probe', 'ops_app', 'main', 'My View', 'SHARED', 'alice', '{}')`,
	`INSERT INTO query.workshop_saved_view_share (view_id, org_id, grantee_kind, grantee_id, role) VALUES ($1 || '-wsview', $1, 'USER', 'bob', 'VIEWER')`,
	`INSERT INTO iam.audit_siem_sink (org_id, id, name, kind, endpoint, tls_ca_pem) VALUES ($1, $1 || '-sink', 'splunk', 'WEBHOOK', 'https://siem.customer.example', '')`,
	`INSERT INTO iam.audit_siem_cursor (org_id, sink_id, table_name) VALUES ($1, $1 || '-sink', 'iam.audit_log')`,
	`INSERT INTO iam.cipher_license (id, org_id, ontology, channel, principal_kind, principal_id, permissions, granted_by) VALUES ($1 || '-clic', $1, 'probe', 'piiVault', 'USER', 'alice', ARRAY['ENCRYPT','DECRYPT'], 'alice')`,
	`INSERT INTO iam.access_purpose (org_id, code, display_name, allowed_ontologies, status, created_by) VALUES ($1, 'PROBE_AUDIT', 'Probe Audit', ARRAY['probe'], 'ACTIVE', 'alice')`,
	`INSERT INTO iam.purpose_grant (id, org_id, purpose_code, subject_type, subject_id, granted_by) VALUES ($1 || '-pgr', $1, 'PROBE_AUDIT', 'user', $1 || '-user', 'alice')`,
	`INSERT INTO iam.emergency_access_session (id, org_id, responder_id, responder_username, incident_ticket, justification, duration_minutes, granted_purposes, expires_at, status) VALUES ($1 || '-emg', $1, $1 || '-user', $1 || '-user', 'INC-PROBE', 'Emergency offboarding erasure probe session', 30, ARRAY['PROBE_AUDIT'], now() + interval '30 minutes', 'ACTIVE')`,
	`INSERT INTO iam.access_review_campaign (id, org_id, name, scope_kind, created_by) VALUES ($1 || '-arc', $1, 'Q4 Review', 'MARKING', 'alice')`,
	`INSERT INTO iam.access_review_item (id, org_id, campaign_id, grant_kind, target_id, subject_type, subject_id) VALUES ($1 || '-ari', $1, $1 || '-arc', 'PRINCIPAL_MARKING', $1 || '-mark', 'user', $1 || '-user')`,
	`INSERT INTO iam.organization_quota (org_id) VALUES ($1)`,
	`INSERT INTO iam."group" (org_id, id, name, display_name, path) VALUES ($1, $1 || '-group', $1 || '-group', 'G', '/g')`,
	`INSERT INTO iam."user" (org_id, id, username, display_name, primary_group_id) VALUES ($1, $1 || '-user', $1 || '-user', 'Jane Doe', $1 || '-group')`,
	`INSERT INTO iam.service_principal_grant (org_id, id, ontology, principal_id) VALUES ($1, $1 || '-spg', 'probe', $1 || '-user')`,
	`INSERT INTO iam.role (org_id, id, name, display_name) VALUES ($1, $1 || '-role', 'r', 'R')`,
	`INSERT INTO iam.role_assignment (role_id, subject_type, subject_id) VALUES ($1 || '-role', 'group', $1 || '-group'), ('erasure-probe-shared-role', 'user', $1 || '-user')`,
	`INSERT INTO iam.identity_provider (org_id, id, name, display_name, provider_type) VALUES ($1, $1 || '-idp', $1 || '-idp', 'I', 'SAML')`,
	`INSERT INTO iam.user_identity (provider_id, external_subject, user_id) VALUES ($1 || '-idp', 'jane', $1 || '-user')`,
	`INSERT INTO iam.saml_consumed_assertion (org_id, provider_id, assertion_id, expires_at) VALUES ($1, $1 || '-idp', $1 || '-assertion', now())`,
	`INSERT INTO iam.marking (org_id, id, category, name, display_name) VALUES ($1, $1 || '-mark', 'COMPARTMENT', $1, 'M')`,
	`INSERT INTO iam.principal_marking (org_id, marking_id, subject_type, subject_id) VALUES ($1, $1 || '-mark', 'user', $1 || '-user')`,
	`INSERT INTO iam.marking_declassify_grant (id, org_id, marking_id, subject_type, subject_id, granted_by) VALUES ($1 || '-decl', $1, $1 || '-mark', 'user', $1 || '-user', 'alice')`,
	`INSERT INTO iam.session (org_id, id, user_id, expires_at) VALUES ($1, $1 || '-session', $1 || '-user', now() + interval '1 hour')`,
	`INSERT INTO oms.compute_module (id, org_id, ontology, module_name, driver, external_url, principal_id, status) VALUES ($1 || '-cmod', $1, 'probe', 'solver', 'EXTERNAL', 'http://127.0.0.1:9999', 'svc_probe', 'STOPPED')`,
	`INSERT INTO oms.compute_module_replica (id, org_id, module_id, ontology, module_name, replica_index, endpoint, status) VALUES ($1 || '-crep', $1, $1 || '-cmod', 'probe', 'solver', 0, 'http://127.0.0.1:9999', 'STOPPED')`,
	`INSERT INTO eventsub.consumer_cursor (org_id, ontology, subscription_name, consumer_group, last_outbox_id, acked_by) VALUES ($1, 'probe', 'sub_stream', 'cg_main', 10, 'alice')`,
	`INSERT INTO automate.schedule_object_run (org_id, ontology, automation, scheduled_at, object_type, object_pk, execution_mode, status) VALUES ($1, 'probe', 'sweep_auto', now(), 'WorkOrder', 'WO-1', 'FOR_EACH_OBJECT', 'SUCCEEDED')`,

	// records that must be kept
	`INSERT INTO iam.audit_log (org_id, action) VALUES ($1, 'user.create')`,
	`INSERT INTO oms.secret_audit (org_id, secret_name, action) VALUES ($1, 'erp', 'SET')`,
	`INSERT INTO audit.read_log (org_id, id, operation) VALUES ($1, $1 || '-read', 'GET')`,
	`INSERT INTO iam.checkpoint_event (org_id, id, scope_kind, actor, justification, entry_hash) VALUES ($1, $1 || '-check', 'EXPORT', 'alice', 'audit', 'x')`,
	`INSERT INTO iam.audit_retention_policy (org_id, retention_days, updated_by) VALUES ($1, 365, 'alice')`,
	`INSERT INTO oms.studio_audit (org_id, ontology, branch, action, actor) VALUES ($1, 'probe', 'draft', 'BRANCH_CREATE', 'alice')`,
	`INSERT INTO oms.function_host_audit (org_id, ontology, runtime_name, action, actor) VALUES ($1, 'probe', 'py', 'RELEASE_DEPLOY', 'alice')`,
	`INSERT INTO agent.security_event (org_id, id, ontology, category, severity, action_taken) VALUES ($1, $1 || '-sev', 'probe', 'DIRECT_INJECTION', 'HIGH', 'BLOCKED')`,
	`INSERT INTO iam.security_change_request (org_id, id, change_kind, requested_by) VALUES ($1, $1 || '-scr', 'EGRESS_POLICY', 'alice')`,
	`INSERT INTO iam.jit_elevation (org_id, id, requester_id, justification) VALUES ($1, $1 || '-jit', 'alice', 'incident')`,
	`INSERT INTO agent.usage_ledger (org_id, actor_id, source_kind) VALUES ($1, 'alice', 'AGENT_SESSION')`,
}

type erasureEnv struct {
	*Service
	t    *testing.T
	pool *pgxpool.Pool
}

func newErasureEnv(t *testing.T) erasureEnv {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	box, err := NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(ctx, NewPGStore(pool), box, nil, "http://127.0.0.1:8087", nil)
	if err != nil {
		t.Fatal(err)
	}
	e := erasureEnv{svc, t, pool}
	e.exec(`CREATE SCHEMA IF NOT EXISTS obj`)
	e.exec(`GRANT USAGE ON SCHEMA obj TO onto_tenant_rls`)
	e.exec(`DROP TABLE IF EXISTS obj.erasure_probe`)
	e.exec(`CREATE TABLE obj.erasure_probe ("_org_id" TEXT NOT NULL, "_pk" TEXT NOT NULL, name TEXT, "_deleted" BOOLEAN NOT NULL DEFAULT false)`)
	e.exec(`GRANT SELECT, INSERT, UPDATE, DELETE ON obj.erasure_probe TO onto_tenant_rls`)
	e.exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ('default', 'default', 'Default') ON CONFLICT DO NOTHING`)
	e.exec(`INSERT INTO iam.role (org_id, id, name, display_name) VALUES ('default', 'erasure-probe-shared-role', 'erasure-probe-shared-role', 'R') ON CONFLICT DO NOTHING`)
	t.Cleanup(func() {
		e.exec(`DROP TABLE IF EXISTS obj.erasure_probe`)
		e.exec(`DELETE FROM iam.role WHERE id = 'erasure-probe-shared-role'`)
	})
	return e
}

func (e erasureEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%v\n%s", err, sql)
	}
}

// organization creates an organization with the rows of organizationSeed.
func (e erasureEnv) organization(name string) string {
	e.t.Helper()
	org := name + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := e.Store.UpsertOrganization(context.Background(), &Organization{ID: org, Name: org, DisplayName: org, Status: OrgStatusActive, PasswordPolicy: DefaultPasswordPolicy()}); err != nil {
		e.t.Fatal(err)
	}
	for _, sql := range organizationSeed {
		e.exec(sql, org)
	}
	e.t.Cleanup(func() { // the append-only ledgers stay, nobody can delete them
		e.exec(`DELETE FROM oms.ontology_version_file WHERE org_id = $1`, org)
		for _, table := range []string{"obj_history.object_snapshot", "obj_history.link_snapshot", "obj_vector.object_embedding",
			"edits.object_merge_ledger", "edits.attachment", "edits.workshop_action_cart", "edits.scenario", "edits.outbox", "edits.object_writeback_status", "media.s3_watch_cursor", "media.media_set", "mcp.resource_subscription", "oms.tenant_secret",
			"oms.ontology_version", "oms.branch", "oms.migration_backfill_job", "oms.applied_migration", "oms.ontology", "oms.project", "oms.compute_module_replica", "oms.compute_module", "eventsub.consumer_cursor", "automate.schedule_object_run", "pipeline.run_output", "pipeline.definition",
			"agent.session", "agent.execution_trace", "agent.episodic_memory", "query.saved_object_set", "query.live_report", "indexer.file_reconcile_stage", "indexer.sync_quarantine", "ops.health_circuit_override",
			"edits.approval_delegation", "edits.object_edit", "edits.side_effect_run", "edits.action_run", "edits.approval_request",
			"oms.studio_audit", "oms.function_host_audit", "agent.security_event", "iam.security_change_request", "iam.jit_elevation", "agent.usage_ledger",
			"iam.emergency_access_session", "iam.purpose_grant", "iam.access_purpose"} {
			e.exec(`DELETE FROM `+table+` WHERE org_id = $1`, org)
		}
		e.exec(`DELETE FROM iam.role_assignment WHERE subject_id = $1 || '-user'`, org)
		e.exec(`DELETE FROM iam.organization WHERE id = $1`, org)
	})
	return org
}

// rows counts what the database has of an organization, by table and whatever the name of the column.
func (e erasureEnv) rows(org string) map[string]int64 {
	e.t.Helper()
	ctx := context.Background()
	out := map[string]int64{}
	for table, column := range organizationColumns(e.t, e.pool) {
		var n int64
		if err := e.pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s = $1`, table, column), org).Scan(&n); err != nil {
			e.t.Fatalf("%s: %v", table, err)
		}
		if n > 0 {
			out[table] = n
		}
	}
	for table, where := range map[string]string{
		"iam.role_assignment": `subject_id LIKE $1 || '-%'`,
		"iam.user_identity":   `user_id LIKE $1 || '-%'`,
	} {
		var n int64
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE `+where, org).Scan(&n); err != nil {
			e.t.Fatal(err)
		}
		if n > 0 {
			out[table] = n
		}
	}
	return out
}

// organizationColumns returns every table with rows of organizations and the column that names the organization.
func organizationColumns(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT format('%I.%I', n.nspname, c.relname), format('%I', a.attname)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_attribute a ON a.attrelid = c.oid
WHERE c.relkind IN ('r', 'p') AND a.attname IN ('org_id', '_org_id') AND NOT a.attisdropped`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var table, column string
	if _, err := pgx.ForEachRow(rows, []any{&table, &column}, func() error { out[table] = column; return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

func (e erasureEnv) status(org string) string {
	e.t.Helper()
	o, err := e.Store.GetOrganization(context.Background(), org)
	if err != nil {
		e.t.Fatal(err)
	}
	return o.Status
}

// kept are the seeded tables whose rows outlive the organization.
var kept = []string{"iam.audit_log", "oms.secret_audit", "audit.read_log", "iam.checkpoint_event", "iam.audit_retention_policy", "iam.organization_lifecycle_receipt",
	"oms.studio_audit", "oms.function_host_audit", "agent.security_event", "iam.security_change_request", "iam.jit_elevation", "agent.usage_ledger"}

// Offboarding erases all data of the organization but what must be kept, and nothing of another one, also when the
// service's database role is subject to row-level security.
func TestIntegrationOffboardingErasesEveryTable(t *testing.T) {
	e := newErasureEnv(t)
	for _, strict := range []bool{false, true} {
		t.Run(fmt.Sprintf("strict=%v", strict), func(t *testing.T) {
			ctx := tenant.WithStrictRLS(context.Background(), strict)
			e := erasureEnv{e.Service, t, e.pool}
			org, other := e.organization("erase"), e.organization("other")
			others := e.rows(other)
			if len(others) < 35 {
				t.Fatalf("only %d tables are seeded: %v", len(others), others)
			}
			_, receipt, err := e.OffboardOrganization(ctx, org, "contract ended", "alice", "", "")
			if err != nil {
				t.Fatal(err)
			}
			if s := e.status(org); s != OrgStatusOffboarded {
				t.Errorf("status %s", s)
			}
			left := e.rows(org)
			for _, table := range kept {
				if left[table] == 0 {
					t.Errorf("%s is erased, but must be kept", table)
				}
				delete(left, table)
			}
			if len(left) != 0 {
				t.Errorf("left of the organization: %v", left)
			}
			if got := e.rows(other); !maps.Equal(got, others) {
				t.Errorf("of the other organization:\n%v, want\n%v", got, others)
			}
			for category, want := range map[string]int64{"objects": 2, "objectHistory": 2, "entityMerges": 2, "auditSinks": 2,
				"secrets": 1, "projects": 3, "actionRuns": 4, "automations": 3, "approvals": 3, "users": 1, "roleAssignments": 2, "notifications": 0} {
				if got, ok := receipt.ErasedSummary[category]; !ok || got != want {
					t.Errorf("receipt: %s = %d (%v), want %d", category, got, ok, want)
				}
			}
		})
	}
}

// refuseDeletes makes the database refuse to delete the rows of the tables that match the condition, until repair is
// called.
func (e erasureEnv) refuseDeletes(when string, tables ...string) (repair func()) {
	e.t.Helper()
	e.exec(`CREATE OR REPLACE FUNCTION public.erasure_probe_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'could not write to disk'; END $$`)
	repair = func() {
		for _, table := range tables {
			e.exec(`DROP TRIGGER IF EXISTS erasure_probe_refuse ON ` + table)
		}
	}
	e.t.Cleanup(func() { repair(); e.exec(`DROP FUNCTION IF EXISTS public.erasure_probe_refuse()`) })
	for _, table := range tables {
		e.exec(`CREATE TRIGGER erasure_probe_refuse BEFORE DELETE ON ` + table + ` FOR EACH ROW WHEN (` + when + `) EXECUTE FUNCTION public.erasure_probe_refuse()`)
	}
	return repair
}

// When the database refuses to delete some data, the rest is erased, the organization is not offboarded, and the
// error names what is erased and what is left. The next run erases that.
func TestIntegrationOffboardingReportsWhatIsLeft(t *testing.T) {
	e := newErasureEnv(t)
	ctx := context.Background()
	org := e.organization("refuse")
	repair := e.refuseDeletes(`OLD.org_id = '`+org+`'`, "obj_history.link_snapshot", `iam."group"`)

	_, receipt, err := e.OffboardOrganization(ctx, org, "contract ended", "alice", "", "")
	var incomplete *OffboardIncompleteError
	if !errors.As(err, &incomplete) || receipt != nil {
		t.Fatalf("receipt %+v, error %v; want no receipt and an OffboardIncompleteError", receipt, err)
	}
	var failed []string
	for _, f := range incomplete.Erasure.Failed {
		failed = append(failed, f.Category)
		if !strings.Contains(f.Reason, "could not write to disk") {
			t.Errorf("%s: reason %q", f.Category, f.Reason)
		}
	}
	if !slices.Equal(failed, []string{"objectHistory", "groups"}) {
		t.Errorf("failed = %v", failed)
	}
	for _, category := range failed {
		if _, ok := incomplete.Erasure.Erased[category]; ok {
			t.Errorf("%s is listed as erased, too", category)
		}
	}
	if got := incomplete.Erasure.Erased; got["objects"] != 2 || got["entityMerges"] != 2 || got["users"] != 1 {
		t.Errorf("erased = %v", got)
	}
	if s := e.status(org); s != OrgStatusActive {
		t.Errorf("status %s, want it unchanged", s)
	}
	if got := lifecycleActions(t, e.Store, org); len(got) != 0 {
		t.Errorf("receipts %v, want none", got)
	}
	left := e.rows(org)
	for _, table := range kept {
		delete(left, table)
	}
	want := map[string]int64{"obj_history.object_snapshot": 1, "obj_history.link_snapshot": 1, `iam."group"`: 1}
	if !maps.Equal(left, want) {
		t.Errorf("left = %v, want the failed categories untouched: %v", left, want)
	}

	repair()
	_, receipt, err = e.OffboardOrganization(ctx, org, "contract ended", "alice", "", "")
	if err != nil {
		t.Fatalf("run again: %v", err)
	}
	if receipt.ErasedSummary["objectHistory"] != 2 || receipt.ErasedSummary["groups"] != 1 {
		t.Errorf("receipt of the second run: %v", receipt.ErasedSummary)
	}
	if s := e.status(org); s != OrgStatusOffboarded {
		t.Errorf("status %s after the second run", s)
	}
}

// What other organizations gave to the users, groups and roles of the organization is found by these. While it cannot be
// erased they are kept, so that the next run finds it. Otherwise the next one with the same ID would have those rights.
func TestIntegrationOffboardingAgainErasesWhatOthersGave(t *testing.T) {
	e := newErasureEnv(t)
	for _, tc := range []struct {
		category, table string
		kept            []string
	}{
		{"grants", "iam.permission_grant", []string{"roles", "users", "groups"}},
		{"markings", "iam.principal_marking", []string{"users", "groups"}},
		{"roleAssignments", "iam.role_assignment", []string{"roles", "users", "groups"}},
	} {
		t.Run(tc.category, func(t *testing.T) {
			ctx := context.Background()
			e := erasureEnv{e.Service, t, e.pool}
			org, other := e.organization("leaves"), e.organization("gives")
			grant := `INSERT INTO iam.permission_grant (org_id, id, subject_type, subject_id, object_type, object_id, relation) VALUES ($1, $1 || '-' || $2 || '-' || $3, $3, $2 || '-' || $3, 'organization', $1, 'viewer')`
			for _, subjectType := range []string{"user", "group", "role"} {
				e.exec(grant, other, other, subjectType)
			}
			others := e.rows(other)
			for _, subjectType := range []string{"user", "group", "role"} {
				e.exec(grant, other, org, subjectType)
			}
			e.exec(`INSERT INTO iam.principal_marking (org_id, marking_id, subject_type, subject_id) VALUES ($1, $1 || '-mark', 'user', $2 || '-user'), ($1, $1 || '-mark', 'group', $2 || '-group')`, other, org)
			e.exec(`INSERT INTO iam.role_assignment (role_id, subject_type, subject_id) VALUES ($1 || '-role', 'user', $2 || '-user'), ($1 || '-role', 'group', $2 || '-group')`, other, org)

			repair := e.refuseDeletes(`OLD.subject_id LIKE '`+org+`-%'`, tc.table)
			_, _, err := e.OffboardOrganization(ctx, org, "contract ended", "alice", "", "")
			var incomplete *OffboardIncompleteError
			if !errors.As(err, &incomplete) {
				t.Fatalf("error %v, want an OffboardIncompleteError", err)
			}
			var failed []string
			for _, f := range incomplete.Erasure.Failed {
				failed = append(failed, f.Category)
				reason := "could not write to disk"
				if f.Category != tc.category {
					reason = tc.category
				}
				if !strings.Contains(f.Reason, reason) {
					t.Errorf("%s: reason %q does not contain %q", f.Category, f.Reason, reason)
				}
			}
			if want := append([]string{tc.category}, tc.kept...); !slices.Equal(failed, want) {
				t.Errorf("failed = %v, want %v", failed, want)
			}
			if s := e.status(org); s != OrgStatusActive {
				t.Errorf("status %s, want it unchanged", s)
			}

			repair()
			if _, _, err := e.OffboardOrganization(ctx, org, "contract ended", "alice", "", ""); err != nil {
				t.Fatalf("run again: %v", err)
			}
			for _, table := range []string{"iam.permission_grant", "iam.principal_marking", "iam.role_assignment"} {
				var n int64
				if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE subject_id LIKE $1 || '-%'`, org).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n != 0 {
					t.Errorf("%s: %d rows are left for the users, groups and roles of the organization", table, n)
				}
			}
			left := e.rows(org)
			for _, table := range kept {
				delete(left, table)
			}
			if len(left) != 0 {
				t.Errorf("left of the organization: %v", left)
			}
			if got := e.rows(other); !maps.Equal(got, others) {
				t.Errorf("of the other organization:\n%v, want\n%v", got, others)
			}
		})
	}
}

// Every table with rows of organizations is either erased when one is offboarded or kept for a reason. A migration that
// adds a table has to decide which.
func TestIntegrationEveryOrganizationTableIsErasedOrRetained(t *testing.T) {
	e := newErasureEnv(t)
	columns := organizationColumns(t, e.pool)
	known := map[string]bool{}
	for _, c := range erasureCategories {
		for _, table := range c.tables {
			if known[table] {
				t.Errorf("%s is in two categories", table)
			}
			known[table] = true
		}
	}
	for table := range retainedTables {
		if known[table] {
			t.Errorf("%s is erased and retained", table)
		}
		known[table] = true
	}
	for table := range known {
		if columns[table] == "" {
			t.Errorf("%s does not exist or has no org_id", table)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(columns)) {
		if !known[table] && !strings.HasPrefix(table, "obj.") {
			t.Errorf("%s is neither erased nor retained", table)
		}
	}
}

// A table that the service has no rights to is reported, not passed over.
func TestIntegrationOffboardingReportsObjectTablesWithoutRights(t *testing.T) {
	e := newErasureEnv(t)
	org := e.organization("rights")
	e.exec(`REVOKE ALL ON obj.erasure_probe FROM onto_tenant_rls`)
	_, _, err := e.OffboardOrganization(tenant.WithStrictRLS(context.Background(), true), org, "contract ended", "alice", "", "")
	var incomplete *OffboardIncompleteError
	if !errors.As(err, &incomplete) || len(incomplete.Erasure.Failed) != 1 || incomplete.Erasure.Failed[0].Category != "objects" ||
		!strings.Contains(incomplete.Erasure.Failed[0].Reason, "erasure_probe") {
		t.Errorf("error %v, want the objects to be left", err)
	}
	if s := e.status(org); s != OrgStatusActive {
		t.Errorf("status %s", s)
	}
}

// An ontology that other organizations work with is not taken from them.
func TestIntegrationOffboardingKeepsSharedOntologies(t *testing.T) {
	e := newErasureEnv(t)
	org := e.organization("shares")
	e.exec(`UPDATE oms.ontology SET shared = true WHERE org_id = $1`, org)
	_, _, err := e.OffboardOrganization(context.Background(), org, "contract ended", "alice", "", "")
	var incomplete *OffboardIncompleteError
	if !errors.As(err, &incomplete) || len(incomplete.Erasure.Failed) != 1 || incomplete.Erasure.Failed[0] != (ErasureFailure{"ontologies", "shared with other organizations: probe"}) {
		t.Errorf("error %v, want the ontologies to be left", err)
	}
	if left := e.rows(org); left["oms.ontology"] != 1 || left["oms.ontology_version"] != 1 {
		t.Errorf("left = %v", left)
	}
}

// Both stores report the same categories, so that receipts and answers do not depend on the store.
func TestIntegrationStoresReportTheSameCategories(t *testing.T) {
	e := newErasureEnv(t)
	pg, mem := e.Store.EraseOrganizationData(context.Background(), "org-unknown"), NewMemStore().EraseOrganizationData(context.Background(), "org-unknown")
	if !maps.Equal(pg.Erased, mem.Erased) || len(pg.Failed)+len(mem.Failed) != 0 {
		t.Errorf("PostgreSQL: %+v\nin memory: %+v", pg, mem)
	}
}
