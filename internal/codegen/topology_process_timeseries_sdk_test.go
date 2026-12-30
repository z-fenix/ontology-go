package codegen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFiveLanguageSDKTopologyProcessAndTimeseriesAnalytics(t *testing.T) {
	ont := loadMROCompiled(t)

	// 1. TypeScript
	tsOut, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	tsStr := string(tsOut)
	for _, want := range []string{
		"export interface GraphAnalyticsRequest",
		"export interface GraphAnalyticsResult",
		"export interface GraphMotifRequest",
		"export interface GraphMotifResult",
		"export class GraphClient",
		"readonly graph: GraphClient;",
		"graph: new GraphClient(t),",
		"export interface ProcessStageSpec",
		"export interface ProcessStageFunnelStep",
		"export interface ProcessRootCauseAttribution",
		"stageFunnel?: ProcessStageFunnelStep[];",
		"rootCauseAttributions?: ProcessRootCauseAttribution[];",
		"export interface TimeSeriesCorrelateRequest",
		"export interface TimeSeriesCorrelateResult",
		"export interface TimeSeriesEventsOverlayRequest",
		"export interface TimeSeriesEventsOverlayResult",
		"correlate(req: TimeSeriesCorrelateRequest)",
		"eventsOverlay(req: TimeSeriesEventsOverlayRequest)",
		"lower80?: number;",
		"upper95?: number;",
	} {
		if !strings.Contains(tsStr, want) {
			t.Errorf("TypeScript SDK missing %q", want)
		}
	}

	// 2. Go
	goOut, err := Go(ont, Options{GoPackage: "mroanalytics"})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	goStr := string(goOut)
	for _, want := range []string{
		"type GraphAnalyticsRequest struct",
		"type GraphAnalyticsResult struct",
		"type GraphMotifRequest struct",
		"type GraphMotifResult struct",
		"type GraphClient struct",
		"Graph            *GraphClient",
		"type ProcessStageSpec struct",
		"type ProcessStageFunnelStep struct",
		"type ProcessRootCauseAttribution struct",
		"type TimeSeriesCorrelateRequest struct",
		"type TimeSeriesCorrelateResult struct",
		"type TimeSeriesEventsOverlayRequest struct",
		"type TimeSeriesEventsOverlayResult struct",
		"func (c *TimeSeriesClient) Correlate(",
		"func (c *TimeSeriesClient) EventsOverlay(",
		"Lower80",
		"Upper95",
	} {
		if !strings.Contains(goStr, want) {
			t.Errorf("Go SDK missing %q", want)
		}
	}

	// 3. Python
	pyOut, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	pyStr := string(pyOut)
	for _, want := range []string{
		"class ProcessStageSpec:",
		"class ProcessStageFunnelStep:",
		"class ProcessRootCauseAttribution:",
		"class GraphAnalyticsResult:",
		"class GraphMotifHop:",
		"class GraphMotifResult:",
		"class GraphAPI:",
		"self.graph = GraphAPI(t)",
		"class TimeSeriesCorrelateResult:",
		"class TimeSeriesEventsOverlayResult:",
		"def correlate(",
		"def events_overlay(",
		"lower_80: Optional[float] = None",
		"upper_95: Optional[float] = None",
	} {
		if !strings.Contains(pyStr, want) {
			t.Errorf("Python SDK missing %q", want)
		}
	}

	// 4. Java
	javaOut, err := Java(ont, Options{JavaPackage: "com.acme.mroanalytics", JavaClass: "MroAnalyticsClient"})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	javaStr := string(javaOut)
	for _, want := range []string{
		"public record ProcessStageSpec(",
		"public record ProcessStageFunnelStep(",
		"public record ProcessRootCauseAttribution(",
		"public record GraphAnalyticsRequest(",
		"public record GraphAnalyticsResult(",
		"public record GraphMotifHop(",
		"public record GraphMotifRequest(",
		"public record GraphMotifResult(",
		"public static final class GraphApi",
		"public final GraphApi graph;",
		"public GraphApi graph()",
		"public record TimeSeriesCorrelateRequest(",
		"public record TimeSeriesCorrelateResult(",
		"public record TimeSeriesEventsOverlayRequest(",
		"public record TimeSeriesEventsOverlayResult(",
		"public TimeSeriesCorrelateResult correlate(",
		"public TimeSeriesEventsOverlayResult eventsOverlay(",
		"Double lower80",
		"Double upper95",
	} {
		if !strings.Contains(javaStr, want) {
			t.Errorf("Java SDK missing %q", want)
		}
	}

	// Strict external compiler checks when toolchains are available on host.
	dir := t.TempDir()

	// Python strict mypy (local mypy or uvx mypy==1.13.0)
	pyFile := filepath.Join(dir, "mro_analytics_client.py")
	if err := os.WriteFile(pyFile, pyOut, 0o600); err != nil {
		t.Fatal(err)
	}
	if mypy, err := exec.LookPath("mypy"); err == nil {
		cmd := exec.Command(mypy, "--strict", "--no-incremental", "--cache-dir=/dev/null", pyFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mypy --strict failed:\n%s", out)
		}
	} else if uvx, err := exec.LookPath("uvx"); err == nil {
		cmd := exec.Command(uvx, "--from", "mypy==1.13.0", "mypy", "--strict", "--no-incremental", "--cache-dir=/dev/null", pyFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("uvx mypy --strict failed:\n%s", out)
		}
	}

	// Java 17 strict javac -Xlint:all -Werror
	if javac, err := exec.LookPath("javac"); err == nil {
		pkgDir := filepath.Join(dir, "com", "acme", "mroanalytics")
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		javaFile := filepath.Join(pkgDir, "MroAnalyticsClient.java")
		if err := os.WriteFile(javaFile, javaOut, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(javac, "-Xlint:all", "-Werror", javaFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("javac -Xlint:all -Werror failed:\n%s", out)
		}
	}
}
