//go:build integration

package iam

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

// Requires ONTO_TEST_DSN with migrations applied.
func TestApprovedRequestsAreReadFromPostgreSQL(t *testing.T) {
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
	run := strconv.FormatInt(time.Now().UnixNano(), 36)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM edits.approval_request WHERE id LIKE $1`, "%-"+run)
		_, _ = pool.Exec(ctx, `DELETE FROM agent.session WHERE session_id = $1`, "s-"+run)
	})
	for id, status := range map[string]string{"approved-": "APPROVED", "applied-": "APPLIED", "pending-": "PENDING_APPROVAL"} {
		exec(`INSERT INTO edits.approval_request (id, rid, org_id, ontology, action_type, actor, status, ontology_version)
VALUES ($1, 'ri.' || $1, 'default', 'sales', 'act', '{"ID":"agent:helper","Kind":"AGENT","OnBehalfOf":"bob"}', $2, 1)`, id+run, status)
	}
	exec(`INSERT INTO edits.approval_decision (org_id, request_id, stage_index, approver_id, decision) VALUES ('default', $1, 0, 'alice', 'APPROVE')`, "approved-"+run)
	exec(`INSERT INTO agent.session (session_id, org_id, ontology, actor_id) VALUES ($1, 'default', 'sales', 'bob')`, "s-"+run)
	exec(`INSERT INTO agent.approval (approval_id, session_id, org_id, ontology, requester_id, kind, title, status, decided_by, decided_at)
VALUES ($1, $2, 'default', 'sales', 'bob', 'ACTION_EXECUTION', 'Update', 'APPROVED', 'alice', now())`, "agent-"+run, "s-"+run)

	src := pgApprovedRequests{pool}
	ar, err := src.Approved(tenant.WithOrg(ctx, "default"), auth.ApprovalOfAction, "approved-"+run)
	if err != nil || ar.Requester != "bob" || ar.Agent != "agent:helper" || ar.Ontology != "sales" || ar.DecidedBy != "alice" || time.Since(ar.DecidedAt) > time.Minute {
		t.Errorf("action approval: %+v, %v", ar, err)
	}
	ar, err = src.Approved(tenant.WithOrg(ctx, "default"), auth.ApprovalOfAgent, "agent-"+run)
	if err != nil || ar.Requester != "bob" || ar.Agent != "" || ar.Ontology != "sales" || ar.DecidedBy != "alice" {
		t.Errorf("agent approval: %+v, %v", ar, err)
	}
	for _, tc := range [][3]string{
		{"default", auth.ApprovalOfAction, "pending-"},
		{"default", auth.ApprovalOfAction, "applied-"}, // a token is for one execution
		{"acme", auth.ApprovalOfAction, "approved-"},
		{"acme", auth.ApprovalOfAgent, "agent-"},
		{"default", auth.ApprovalOfAgent, "approved-"},
	} {
		if ar, err := src.Approved(tenant.WithOrg(ctx, tc[0]), tc[1], tc[2]+run); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%v: %+v, %v, want no request", tc, ar, err)
		}
	}
}
