package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/codegen"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func newSDKCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "sdk", Short: "Generate typed client SDKs and manage per-application SDK definitions"}
	cmd.AddCommand(
		newSDKGenerateCmd(stdout, stderr),
		newSDKAppsCmd(stdout, stderr),
	)
	return cmd
}

func newSDKGenerateCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		lang, out, header, javaPackage, javaClass, goPackage       string
		appRef, omsURL, ontology, branch, actor, orgID, sdkVersion string
		version                                                    int64
		timeout                                                    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "generate [dir]",
		Short: "Generate a typed client (TypeScript, React Hooks, React npm package, Python, Java or Go), optionally scoped to an application or draft branch",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			branch = strings.TrimSpace(branch)
			// Online mode: fetch application-scoped SDK directly from live OMS.
			if strings.TrimSpace(omsURL) != "" {
				if strings.TrimSpace(ontology) == "" {
					return fmt.Errorf("--ontology is required with --oms")
				}
				if strings.TrimSpace(appRef) == "" {
					return fmt.Errorf("--app <appId|apiName> is required with --oms")
				}
				payload := map[string]any{
					"lang":        lang,
					"branch":      branch,
					"sdkVersion":  sdkVersion,
					"javaPackage": javaPackage,
					"javaClass":   javaClass,
					"goPackage":   goPackage,
				}
				rawBody, err := json.Marshal(payload)
				if err != nil {
					return err
				}
				ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
				defer cancel()
				url := fmt.Sprintf("%s/api/v1/ontologies/%s/sdkApps/%s/generate",
					strings.TrimRight(omsURL, "/"), ontology, appRef)
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(rawBody))
				if err != nil {
					return err
				}
				req.Header.Set("Content-Type", "application/json")
				if strings.TrimSpace(orgID) != "" {
					req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
				}
				if branch != "" && branch != "main" {
					req.Header.Set(tenant.BranchHeader, branch)
				}
				if err := authorize(req, actor); err != nil {
					return err
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					return fmt.Errorf("sdk generate request failed: %w", err)
				}
				defer resp.Body.Close()
				src, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
				if err != nil {
					return err
				}
				if resp.StatusCode >= 300 {
					return fmt.Errorf("OMS sdk generate failed (%s): %s", resp.Status, strings.TrimSpace(string(src)))
				}
				return writeSDKOutput(stdout, stderr, out, src)
			}

			// Offline mode: compile local ontology directory and optional --app manifest.yaml.
			var gen func(*spec.CompiledOntology, codegen.Options) ([]byte, error)
			switch strings.ToLower(strings.TrimSpace(lang)) {
			case "ts", "typescript":
				gen = codegen.TypeScript
			case "react", "react-hooks":
				gen = codegen.React
			case "react-package", "react-pkg":
				gen = codegen.ReactPackage
			case "py", "python":
				gen = codegen.Python
			case "java":
				gen = codegen.Java
			case "go", "golang":
				gen = codegen.Go
			default:
				return fmt.Errorf("unsupported --lang %q (supported: ts, react, react-package, python, java, go)", lang)
			}
			ont, diags := compileDir(dirArg(args))
			if diags.HasErrors(false) {
				if err := printDiagnostics(stderr, diags, "text"); err != nil {
					return err
				}
				return errFailed
			}
			ont.Version = version
			effectiveSDKVer := strings.TrimSpace(sdkVersion)
			if branch != "" && branch != "main" && !strings.Contains(effectiveSDKVer, "-branch.") {
				base := effectiveSDKVer
				if base == "" {
					base = "0.1.0"
				}
				if idx := strings.IndexAny(base, "-+"); idx > 0 {
					base = base[:idx]
				}
				vNum := version
				if vNum <= 0 {
					vNum = 1
				}
				effectiveSDKVer = fmt.Sprintf("%s-branch.%s.v%d", base, sanitizeBranchSlugCLI(branch), vNum)
			}
			opts := codegen.Options{
				Header:      header,
				SDKVersion:  effectiveSDKVer,
				JavaPackage: javaPackage,
				JavaClass:   javaClass,
				GoPackage:   goPackage,
			}
			if strings.TrimSpace(appRef) != "" {
				rawManifest, err := os.ReadFile(appRef)
				if err != nil {
					return fmt.Errorf("read --app manifest %q: %w", appRef, err)
				}
				subSpec, err := codegen.ParseAppManifest(rawManifest)
				if err != nil {
					return fmt.Errorf("parse --app manifest %q: %w", appRef, err)
				}
				if effectiveSDKVer != "" {
					subSpec.SDKVersion = effectiveSDKVer
				} else if branch != "" && branch != "main" && !strings.Contains(subSpec.SDKVersion, "-branch.") {
					base := strings.TrimSpace(subSpec.SDKVersion)
					if base == "" {
						base = "0.1.0"
					}
					if idx := strings.IndexAny(base, "-+"); idx > 0 {
						base = base[:idx]
					}
					vNum := version
					if vNum <= 0 {
						vNum = 1
					}
					subSpec.SDKVersion = fmt.Sprintf("%s-branch.%s.v%d", base, sanitizeBranchSlugCLI(branch), vNum)
				}
				_, report, err := codegen.Subset(ont, subSpec)
				if err != nil {
					return err
				}
				if len(report.Drift) > 0 {
					for _, d := range report.Drift {
						fmt.Fprintf(stderr, "warning: app scope drift [%s] %s: %s\n", d.AssetKind, d.AssetName, d.Message)
					}
				}
				opts.Subset = subSpec
			}
			src, err := gen(ont, opts)
			if err != nil {
				return err
			}
			return writeSDKOutput(stdout, stderr, out, src)
		},
	}
	cmd.Flags().StringVar(&lang, "lang", "ts", "target language: ts, react, react-package, python, java or go")
	cmd.Flags().StringVarP(&out, "out", "o", "", "output file (default stdout)")
	cmd.Flags().StringVar(&header, "header", "", "extra comment line, e.g. the source commit")
	cmd.Flags().Int64Var(&version, "ontology-version", 0, "OMS version the SDK targets (recorded as ONTOLOGY_VERSION)")
	cmd.Flags().StringVar(&appRef, "app", "", "local app manifest YAML (offline) or registered OMS appId/apiName (with --oms)")
	cmd.Flags().StringVar(&sdkVersion, "sdk-version", "", "override SDK SemVer label recorded in generated headers")
	cmd.Flags().StringVar(&omsURL, "oms", "", "optional OMS base URL to generate directly from a registered SDK application")
	cmd.Flags().StringVar(&ontology, "ontology", "", "target ontology apiName when using --oms")
	cmd.Flags().StringVar(&branch, "branch", "", "optional draft branch name (emits pre-release SemVer <ver>-branch.<slug>.v<head>)")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	cmd.Flags().StringVar(&javaPackage, "java-package", "", "Java package (default com.acme.ontology.<ontology>)")
	cmd.Flags().StringVar(&javaClass, "java-class", "", "Java class name (default <Ontology>Ontology; the file must be named <class>.java)")
	cmd.Flags().StringVar(&goPackage, "go-package", "", "Go package name (default derived from ontology apiName)")
	return cmd
}

func writeSDKOutput(stdout, stderr io.Writer, out string, src []byte) error {
	if out == "" || out == "-" {
		_, err := stdout.Write(src)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(out, src, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "wrote %s (%d bytes)\n", out, len(src))
	return nil
}

func newSDKAppsCmd(stdout, stderr io.Writer) *cobra.Command {
	appsCmd := &cobra.Command{Use: "apps", Short: "List, register, and release OMS per-application SDK scopes"}
	appsCmd.AddCommand(
		newSDKAppsListCmd(stdout),
		newSDKAppsCreateCmd(stdout, stderr),
		newSDKAppsReleasesCmd(stdout),
	)
	return appsCmd
}

func sanitizeBranchSlugCLI(branch string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(branch)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	s := strings.TrimRight(b.String(), "-")
	if s == "" {
		return "draft"
	}
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	return s
}

func newSDKAppsListCmd(stdout io.Writer) *cobra.Command {
	var omsURL, ontology, branch, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List registered SDK applications and drift status for an ontology (main or draft branch)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" || strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--oms and --ontology are required")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			url := fmt.Sprintf("%s/api/v1/ontologies/%s/sdkApps", strings.TrimRight(omsURL, "/"), ontology)
			if br := strings.TrimSpace(branch); br != "" && br != "main" {
				url += "?branch=" + br
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return err
			}
			if strings.TrimSpace(orgID) != "" {
				req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
			}
			if br := strings.TrimSpace(branch); br != "" && br != "main" {
				req.Header.Set(tenant.BranchHeader, br)
			}
			if err := authorize(req, actor); err != nil {
				return err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode >= 300 {
				return fmt.Errorf("OMS list sdkApps failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Applications []struct {
					ID               string `json:"id"`
					APIName          string `json:"apiName"`
					DisplayName      string `json:"displayName"`
					LatestSDKVersion string `json:"latestSdkVersion"`
					DriftCount       int    `json:"driftCount"`
					OAuthClientID    string `json:"oauthClientId"`
				} `json:"applications"`
			}
			_ = json.Unmarshal(raw, &out)
			for _, a := range out.Applications {
				fmt.Fprintf(stdout, "%-24s v%-10s drift=%d oauth=%-16s (%s)\n",
					a.APIName, a.LatestSDKVersion, a.DriftCount, a.OAuthClientID, a.DisplayName)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&ontology, "ontology", "", "target ontology apiName")
	cmd.Flags().StringVar(&branch, "branch", "", "optional draft branch name to evaluate closure and drift against")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newSDKAppsCreateCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL, ontology, apiName, displayName, description, oauthClientID, sdkVersion, actor, orgID string
		objects, ifaces, links, actions, functions, agents                                           []string
		includeMediaSets                                                                             bool
		asJSON                                                                                       bool
		timeout                                                                                      time.Duration
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Register a new least-privilege SDK application on OMS",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" || strings.TrimSpace(ontology) == "" || strings.TrimSpace(apiName) == "" {
				return fmt.Errorf("--oms, --ontology, and --name are required")
			}
			payload := map[string]any{
				"apiName":          apiName,
				"displayName":      displayName,
				"description":      description,
				"oauthClientId":    oauthClientID,
				"objectTypes":      objects,
				"interfaces":       ifaces,
				"linkTypes":        links,
				"actionTypes":      actions,
				"functionTypes":    functions,
				"agentTypes":       agents,
				"includeMediaSets": includeMediaSets,
				"latestSdkVersion": sdkVersion,
			}
			rawBody, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			url := fmt.Sprintf("%s/api/v1/ontologies/%s/sdkApps", strings.TrimRight(omsURL, "/"), ontology)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(rawBody))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			if strings.TrimSpace(orgID) != "" {
				req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
			}
			if err := authorize(req, actor); err != nil {
				return err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode >= 300 {
				fmt.Fprintf(stderr, "OMS create sdkApp failed (%s): %s\n", resp.Status, strings.TrimSpace(string(raw)))
				return errFailed
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ID               string `json:"id"`
				APIName          string `json:"apiName"`
				LatestSDKVersion string `json:"latestSdkVersion"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "created SDK app %s (id=%s, version=%s)\n", out.APIName, out.ID, out.LatestSDKVersion)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&ontology, "ontology", "", "target ontology apiName")
	cmd.Flags().StringVar(&apiName, "name", "", "application apiName")
	cmd.Flags().StringVar(&displayName, "display-name", "", "human-readable application display name")
	cmd.Flags().StringVar(&description, "description", "", "application description")
	cmd.Flags().StringVar(&oauthClientID, "oauth-client-id", "", "optional public IAM OAuth clientId for PKCE")
	cmd.Flags().StringVar(&sdkVersion, "sdk-version", "0.1.0", "initial SDK SemVer")
	cmd.Flags().StringSliceVar(&objects, "object", nil, "allowed objectTypes (repeatable or comma-separated)")
	cmd.Flags().StringSliceVar(&ifaces, "interface", nil, "allowed interfaceTypes")
	cmd.Flags().StringSliceVar(&links, "link", nil, "allowed linkTypes")
	cmd.Flags().StringSliceVar(&actions, "action", nil, "allowed actionTypes")
	cmd.Flags().StringSliceVar(&functions, "function", nil, "allowed functionTypes")
	cmd.Flags().StringSliceVar(&agents, "agent", nil, "allowed agentTypes")
	cmd.Flags().BoolVar(&includeMediaSets, "include-media-sets", false, "include Media Sets upload and hybrid search client")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newSDKAppsReleasesCmd(stdout io.Writer) *cobra.Command {
	var omsURL, ontology, appID, publishVer, notes, actor, orgID string
	var langs []string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "releases",
		Short: "List or publish immutable SDK releases for an application",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" || strings.TrimSpace(ontology) == "" || strings.TrimSpace(appID) == "" {
				return fmt.Errorf("--oms, --ontology, and --app are required")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			url := fmt.Sprintf("%s/api/v1/ontologies/%s/sdkApps/%s/releases", strings.TrimRight(omsURL, "/"), ontology, appID)
			var req *http.Request
			var err error
			if strings.TrimSpace(publishVer) != "" {
				body, _ := json.Marshal(map[string]any{
					"sdkVersion": publishVer,
					"languages":  langs,
					"notes":      notes,
				})
				req, err = http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
				if err == nil {
					req.Header.Set("Content-Type", "application/json")
				}
			} else {
				req, err = http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			}
			if err != nil {
				return err
			}
			if strings.TrimSpace(orgID) != "" {
				req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
			}
			if err := authorize(req, actor); err != nil {
				return err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode >= 300 {
				return fmt.Errorf("OMS sdkApps releases failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON || strings.TrimSpace(publishVer) != "" {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Releases []struct {
					SDKVersion      string `json:"sdkVersion"`
					OntologyVersion int64  `json:"ontologyVersion"`
					ChecksumSHA256  string `json:"checksumSha256"`
					CreatedBy       string `json:"createdBy"`
				} `json:"releases"`
			}
			_ = json.Unmarshal(raw, &out)
			for _, rel := range out.Releases {
				sum := rel.ChecksumSHA256
				if len(sum) > 12 {
					sum = sum[:12]
				}
				fmt.Fprintf(stdout, "v%-10s ontology=v%-4d sha256=%-12s by=%s\n", rel.SDKVersion, rel.OntologyVersion, sum, rel.CreatedBy)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&ontology, "ontology", "", "target ontology apiName")
	cmd.Flags().StringVar(&appID, "app", "", "application id or apiName")
	cmd.Flags().StringVar(&publishVer, "publish", "", "when set, publish a new immutable SemVer release instead of listing")
	cmd.Flags().StringSliceVar(&langs, "lang", nil, "languages recorded in the release")
	cmd.Flags().StringVar(&notes, "notes", "", "release notes")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}
