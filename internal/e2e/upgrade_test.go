//go:build integration

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/recovery"
)

// firstSupported is the oldest version that docs/upgrading.md covers. The test starts there until something is released.
const firstSupported = "a154a31"

// TestUpgrade installs the previous release, works with it, and upgrades it as docs/upgrading.md says: first the
// database, while the old services still run, then the services, and then the ontologies.
func TestUpgrade(t *testing.T) {
	dsn, fga := os.Getenv("ONTO_TEST_DSN"), os.Getenv("ONTO_TEST_FGA_URL")
	if dsn == "" || fga == "" {
		t.Skip("ONTO_TEST_DSN or ONTO_TEST_FGA_URL not set")
	}
	from := previousRelease(t)
	t.Logf("upgrading from %s", from)
	old := t.TempDir()
	run(t, "sh", "-c", fmt.Sprintf("git -C %s archive %s | tar -x -C %s", repo, from, old))
	if from == firstSupported { // which refuses names of secrets with a slash
		webhooks := old + "/examples/ontology/webhooks.yaml"
		if err := os.WriteFile(webhooks, bytes.ReplaceAll(must(os.ReadFile(webhooks)), []byte("vault://mro/client"), []byte("vault://mro-client")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := startPlatformOn(t, infrastructure{dsn: dsn, sources: dsn, fga: fga, source: old})

	// Some things are finished, others only begun.
	assign := func(order, note string) {
		t.Helper()
		if res := p.apply(t, "alice", "mro", "assignWorkOrder", map[string]any{"workOrder": order, "technician": "engineer_li", "note": note}); res["status"] != "COMMITTED" {
			t.Fatalf("assignWorkOrder = %v", res)
		}
		if got := p.mro.received("/api/work-orders/" + order + "/assign"); len(got) != 1 || !has(got[0], map[string]any{"note": note}) {
			t.Errorf("the maintenance system received %v", got)
		}
	}
	assign("WO-20261201-0001", "before the upgrade")
	p.review(t, "before-the-upgrade")
	const order = "ORD-8804"
	approval, _ := p.apply(t, "alice", "supply_chain", "expediteSupplyOrder", map[string]any{"order": order, "riskScore": 5, "expediteJustification": "line down"})["approvalId"].(string)
	scenario, _ := p.must(t, "alice", http.MethodPost, "action-service", "/api/v1/ontologies/mro/scenarios", map[string]any{"name": "ground 9V-SKB"})["scenarioId"].(string)
	inside := []string{"X-Onto-Scenario", scenario}
	p.apply(t, "alice", "mro", "groundAircraft", map[string]any{"aircraft": "9V-SKB", "reason": "borescope finding"}, inside...)
	p.must(t, "alice", http.MethodPost, "action-service", "/api/v1/ontologies/mro/scenarios/"+scenario+"/propose", nil)
	before := p.seen(t)

	binaries := t.TempDir()
	build(t, repo, binaries)
	p.migrate(t)
	sameView(t, p.seen(t), before) // with the old services
	p.review(t, "after-the-migrations")
	before = p.seen(t)

	p.stopServices(t)
	p.dir = binaries
	p.report(t, "WO-20261219-0001") // during the upgrade
	p.startAgain(t)
	sameView(t, p.seen(t), before)
	var found recovery.Report
	if err := p.recovery(t, "check", &found); err != nil || len(found.Problems) > 0 {
		t.Errorf("recovery check = %s, %v", must(json.Marshal(found)), err)
	}

	p.sync(t)
	assign("WO-20261219-0001", "after the upgrade")
	p.refused(t, http.StatusForbidden, "PERMISSION_DENIED", "bob", "action-service", applyPath("mro", "assignWorkOrder"),
		map[string]any{"parameters": map[string]any{"workOrder": "WO-20261219-0001", "technician": "engineer_li", "note": "no"}})
	p.review(t, "after-the-upgrade")
	for _, user := range []string{"reviewer_chen", "sys_admin_lin"} {
		p.must(t, user, http.MethodPost, "action-service", "/api/v1/ontologies/supply_chain/approvals/"+approval+"/approve", map[string]any{"comment": "ok"})
	}
	expect(t, "order", p.object(t, "alice", "supply_chain", "SupplyOrder", order), map[string]any{"status": "EXPEDITED", "shortageRiskScore": 5})
	if res := p.must(t, "reviewer_chen", http.MethodPost, "action-service", "/api/v1/ontologies/mro/scenarios/"+scenario+"/commit", nil); at(res, "commit", "status") != "COMMITTED" {
		t.Errorf("commit = %v", res)
	}
	expect(t, "aircraft", p.object(t, "alice", "mro", "Aircraft", "9V-SKB"), map[string]any{"status": "GROUNDED"})

	// The current versions of the ontologies replace the ones of the previous release.
	changed := func() {
		t.Helper()
		expect(t, "work order", p.object(t, "alice", "mro", "WorkOrder", "WO-20261201-0001"), map[string]any{"status": "IN_PROGRESS", "technicianId": "engineer_li"})
		expect(t, "order", p.object(t, "alice", "supply_chain", "SupplyOrder", order), map[string]any{"status": "EXPEDITED", "shortageRiskScore": 5})
		expect(t, "item", p.object(t, "reviewer_chen", "enterprise_agent", "ReconciliationItem", "REC-P001"), map[string]any{"dispositionNote": "after-the-upgrade"})
	}
	changed()
	p.source = repo
	p.stopServices(t)
	p.createSources(t, dsn) // there may be new ones, new tables and new columns
	p.startAgain(t)
	p.publish(t)
	p.sync(t)
	changed()
	if got := p.objects(t, "alice", "supply_chain", "SupplyOrder", nil); len(got) != 8 {
		t.Errorf("alice sees the orders %s", keysOf(got))
	}
	p.evaluationSuites(t)
	p.apply(t, "alice", "supply_chain", "reallocateWarehouseStock", map[string]any{"sourcePosition": "INV-SG-MCU", "order": "ORD-8801", "quantity": 500})
	p.written(t, "ERP_DB", `SELECT * FROM public.erp_order_writeback WHERE order_id = 'ORD-8801'`, map[string]any{"status_code": "EXPEDITED"})
	p.apply(t, "reviewer_chen", "enterprise_agent", "reviewKnowledgeProposal", map[string]any{"proposal": "PROP-001", "decision": "APPROVED", "reviewComment": "certificate checked"})
	p.written(t, "WORKBENCH_DB", `SELECT * FROM public.knowledge_portal_entries WHERE status = 'PUBLISHED'`, map[string]any{"version_number": 2})
}

// previousRelease is the latest release before the checked out version.
func previousRelease(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "describe", "--tags", "--abbrev=0", "--match", "v[0-9]*", "--exclude", "*-*", "HEAD^").Output()
	if err != nil {
		return firstSupported
	}
	return strings.TrimSpace(string(out))
}

// migrate brings the database of the platform to the current version, with the tool and the files of the image.
func (p *platform) migrate(t *testing.T) {
	t.Helper()
	files := must(filepath.Glob(p.source + "/migrations/*.up.sql"))
	last, _, _ := strings.Cut(filepath.Base(slices.Max(files)), "_")
	image := regexp.MustCompile(`FROM (migrate/migrate:\S+)`).FindSubmatch(must(os.ReadFile(repo + "/Dockerfile")))
	tool := func(args ...string) {
		t.Helper()
		run(t, "docker", append([]string{"run", "--rm", "--network", "host", "-v", must(filepath.Abs(repo+"/migrations")) + ":/migrations:ro", string(image[1]),
			"-path=/migrations", "-database", p.env["ONTO_DB_DSN"]}, args...)...)
	}
	tool("force", strings.TrimLeft(last, "0")) // what the tool would have noted in the previous release
	tool("up")
}
