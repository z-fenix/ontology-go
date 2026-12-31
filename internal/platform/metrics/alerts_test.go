package metrics

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"gopkg.in/yaml.v3"
)

type alertRuleFile struct {
	Groups []struct {
		Name  string `yaml:"name"`
		Rules []struct {
			Alert       string            `yaml:"alert"`
			Expr        string            `yaml:"expr"`
			For         string            `yaml:"for"`
			Labels      map[string]string `yaml:"labels"`
			Annotations map[string]string `yaml:"annotations"`
		} `yaml:"rules"`
	} `yaml:"groups"`
}

type grafanaDashboard struct {
	Panels []struct {
		ID      int    `json:"id"`
		Title   string `json:"title"`
		Targets []struct {
			Expr string `json:"expr"`
		} `json:"targets"`
	} `json:"panels"`
}

var ontoMetricIdentRe = regexp.MustCompile(`\bonto_[a-z0-9_]+\b`)

func registeredMetricNames(t *testing.T) map[string]bool {
	t.Helper()
	ch := make(chan *prometheus.Desc, 256)
	// Every collector in Registry implements Describe via Prometheus Collectors.
	// Gather only returns non-empty Vecs, so we inspect Desc strings from all registered collectors.
	for _, col := range []prometheus.Collector{
		HTTPRequests, HTTPDuration, HTTPClientRequests, HTTPClientDuration, DBQueryDuration,
		ActionRuns, ActionDuration, EffectDuration, SweeperItems, RateLimited,
		IndexerSyncDuration, IndexerRows, IndexerCursorLag, IndexerLastSuccess, WorkLeaseHeld,
		FGACheckDuration, QueryScanned,
		QueryVisibility, QueryPushdownFallbacks, FGAListDuration, FGAListResults, FGAListCache,
		RateLimitStoreErrors, RuntimeCallDuration, RuntimeRejections, RuntimeCircuitOpen,
		SearchDuration, EmbeddingDuration, AutomateCycleBreaks,
		IAMAuthAttempts, IAMAccountLockouts, IAMMFAVerifications, IAMTokensIssued, IAMTokensRevoked, IAMEmergencyAccessActivations,
		WorkbenchOperations, WorkbenchDuration,
		AgentLLMRequests, AgentLLMDuration, AgentQuotaRejections, AgentWorkflowRuns,
		AutomateRuns, AutomateDeadLetters, WritebackDeadLetters,
		PipelineRuns, PipelineQuarantinedRows, PipelineCircuitOpenBlocks, DataHealthInvariantViolations, QuarantineBacklogRows, FinOpsBudgetUtilization,
		FGASyncErrors, FGASyncUnconfirmed,
		CryptoLegacyDecrypts,
		FunctionReleaseCalls, FunctionCanaryRollbacks,
		AgentSecurityEvents, AgentModelFailovers, AgentOnlineEvalScore, AgentOnlineEvalRuns,
		NotifyDeliveries, NotifyDeadLetters,
		AuditArchiveRuns, AuditArchiveRows, AuditArchiveBytes,
		AuditSIEMDeliveries, AuditSIEMLagSeconds,
		TenantRateLimited, TenantQuotaExceeded, TenantSuspendedBlocked,
	} {
		col.Describe(ch)
	}
	close(ch)
	fqNameRe := regexp.MustCompile(`fqName: "([^"]+)"`)
	names := map[string]bool{}
	for d := range ch {
		if m := fqNameRe.FindStringSubmatch(d.String()); len(m) == 2 {
			names[m[1]] = true
		}
	}
	return names
}

func baseMetricName(exprMetric string) string {
	for _, suf := range []string{"_bucket", "_sum", "_count"} {
		if strings.HasSuffix(exprMetric, suf) {
			return strings.TrimSuffix(exprMetric, suf)
		}
	}
	return exprMetric
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", "..", ".."))
}

func TestAlertRulesAndDashboardMatchRegistry(t *testing.T) {
	root := repoRoot(t)
	known := registeredMetricNames(t)

	// 1. Validate deploy/observability/alerts.yaml
	rawAlerts, err := os.ReadFile(filepath.Join(root, "deploy", "observability", "alerts.yaml"))
	if err != nil {
		t.Fatalf("read alerts.yaml: %v", err)
	}
	var af alertRuleFile
	if err := yaml.Unmarshal(rawAlerts, &af); err != nil {
		t.Fatalf("parse alerts.yaml: %v", err)
	}
	if len(af.Groups) < 6 {
		t.Fatalf("expected at least 6 alert groups, got %d", len(af.Groups))
	}
	seenAlerts := map[string]bool{}
	totalRules := 0
	for _, g := range af.Groups {
		if g.Name == "" {
			t.Errorf("alert group with empty name")
		}
		for _, r := range g.Rules {
			totalRules++
			if r.Alert == "" || strings.TrimSpace(r.Expr) == "" {
				t.Errorf("group %s contains rule with empty alert or expr", g.Name)
			}
			if seenAlerts[r.Alert] {
				t.Errorf("duplicate alert name %q", r.Alert)
			}
			seenAlerts[r.Alert] = true
			if r.Labels["severity"] == "" {
				t.Errorf("alert %q missing severity label", r.Alert)
			}
			if r.Annotations["summary"] == "" || r.Annotations["description"] == "" {
				t.Errorf("alert %q missing summary or description annotation", r.Alert)
			}
			for _, m := range ontoMetricIdentRe.FindAllString(r.Expr, -1) {
				base := baseMetricName(m)
				if !known[base] {
					t.Errorf("alert %q references unregistered metric %q (base %q)", r.Alert, m, base)
				}
			}
		}
	}
	if totalRules < 25 {
		t.Errorf("expected comprehensive alert suite (>=25 rules), got %d", totalRules)
	}

	// 2. Validate deploy/observability/grafana/dashboards/ontology.json & Helm copy parity
	obsDashPath := filepath.Join(root, "deploy", "observability", "grafana", "dashboards", "ontology.json")
	helmDashPath := filepath.Join(root, "deploy", "helm", "ontology", "files", "grafana-ontology-dashboard.json")
	rawObsDash, err := os.ReadFile(obsDashPath)
	if err != nil {
		t.Fatalf("read observability dashboard: %v", err)
	}
	rawHelmDash, err := os.ReadFile(helmDashPath)
	if err != nil {
		t.Fatalf("read helm dashboard copy: %v", err)
	}
	if !bytes.Equal(rawObsDash, rawHelmDash) {
		t.Errorf("Helm Grafana dashboard copy (%s) drifted from %s", helmDashPath, obsDashPath)
	}
	var dash grafanaDashboard
	if err := json.Unmarshal(rawObsDash, &dash); err != nil {
		t.Fatalf("parse dashboard JSON: %v", err)
	}
	for _, p := range dash.Panels {
		for _, tgt := range p.Targets {
			for _, m := range ontoMetricIdentRe.FindAllString(tgt.Expr, -1) {
				base := baseMetricName(m)
				if !known[base] {
					t.Errorf("dashboard panel %q references unregistered metric %q (base %q)", p.Title, m, base)
				}
			}
		}
	}

	// 3. Validate deploy/observability/prometheus.yaml covers all 11 services and loads alerts.yaml
	rawProm, err := os.ReadFile(filepath.Join(root, "deploy", "observability", "prometheus.yaml"))
	if err != nil {
		t.Fatalf("read prometheus.yaml: %v", err)
	}
	promStr := string(rawProm)
	if !strings.Contains(promStr, "alerts.yaml") {
		t.Errorf("prometheus.yaml must load alerts.yaml via rule_files")
	}
	for _, job := range []string{
		"oms", "action-service", "query-service", "mcp-server", "graphql-gateway",
		"workbench-service", "agent-service", "iam-service", "indexer", "fga-sync", "automate-service",
	} {
		if !strings.Contains(promStr, "job_name: "+job) {
			t.Errorf("prometheus.yaml missing scrape job %q", job)
		}
	}

	// 4. Validate every onto_* metric in Helm prometheusrule.yaml template is registered
	rawHelmRule, err := os.ReadFile(filepath.Join(root, "deploy", "helm", "ontology", "templates", "prometheusrule.yaml"))
	if err != nil {
		t.Fatalf("read helm prometheusrule.yaml: %v", err)
	}
	for _, m := range ontoMetricIdentRe.FindAllString(string(rawHelmRule), -1) {
		base := baseMetricName(m)
		if !known[base] {
			t.Errorf("Helm prometheusrule.yaml references unregistered metric %q (base %q)", m, base)
		}
	}
}
