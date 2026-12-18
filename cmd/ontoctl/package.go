package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/tenant"
)

func newPackageCmd(stdout, stderr io.Writer) *cobra.Command {
	pkgCmd := &cobra.Command{
		Use:   "package",
		Short: "Export, inspect, and install portable Ontology Packages (.ontopkg.tar.gz)",
	}
	pkgCmd.AddCommand(
		newPackageExportCmd(stdout, stderr),
		newPackageInspectCmd(stdout),
		newPackageImportCmd(stdout, stderr),
	)
	return pkgCmd
}

func newPackageExportCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		outFile     string
		pkgName     string
		pkgVersion  string
		description string
		omsURL      string
		ontology    string
		actor       string
		orgID       string
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "export [dir]",
		Short: "Export a local ontology directory or live OMS ontology into an .ontopkg.tar.gz package",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(outFile) == "" {
				return fmt.Errorf("--out is required (e.g. --out mro-1.0.0.ontopkg.tar.gz)")
			}

			// Remote export from live OMS when --oms is specified.
			if strings.TrimSpace(omsURL) != "" {
				ontName := strings.TrimSpace(ontology)
				if ontName == "" && len(args) == 1 {
					ontName = args[0]
				}
				if ontName == "" {
					return fmt.Errorf("--ontology (or ontology apiName arg) is required with --oms")
				}
				body, err := json.Marshal(map[string]any{
					"ontology":       ontName,
					"packageName":    pkgName,
					"packageVersion": pkgVersion,
					"description":    description,
				})
				if err != nil {
					return err
				}
				ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
				defer cancel()
				url := fmt.Sprintf("%s/api/v1/packages/export", strings.TrimRight(omsURL, "/"))
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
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
					return fmt.Errorf("export package request failed: %w", err)
				}
				defer resp.Body.Close()
				raw, err := io.ReadAll(io.LimitReader(resp.Body, pkgbundle.MaxArchiveBytes+1))
				if err != nil {
					return err
				}
				if resp.StatusCode >= 300 {
					return fmt.Errorf("OMS export failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
				}
				parsed, err := pkgbundle.ReadAndVerifyArchive(raw)
				if err != nil {
					return fmt.Errorf("downloaded archive verification failed: %w", err)
				}
				if err := os.WriteFile(outFile, raw, 0o644); err != nil {
					return err
				}
				fmt.Fprintf(stdout, "exported %s@%s (%d files, sha256=%s) -> %s\n",
					parsed.Manifest.Name, parsed.Manifest.Version, len(parsed.Manifest.Files), parsed.Manifest.ChecksumSHA256[:16], outFile)
				return nil
			}

			// Local directory export (offline).
			dir := dirArg(args)
			ont, diags := compileDir(dir)
			if diags.HasErrors(false) {
				_ = printDiagnostics(stderr, diags, "text")
				return errFailed
			}
			srcFiles, err := readSources(dir)
			if err != nil {
				return err
			}
			entries := make([]pkgbundle.FileEntry, 0, len(srcFiles))
			for _, sf := range srcFiles {
				entries = append(entries, pkgbundle.FileEntry{Path: sf.Path, Content: sf.Content})
			}
			archive, manifest, err := pkgbundle.BuildArchive(pkgbundle.BuildOptions{
				Name:        pkgName,
				Version:     pkgVersion,
				Description: description,
				CreatedBy:   actor,
				Compiled:    ont,
			}, entries)
			if err != nil {
				return err
			}
			if err := os.WriteFile(outFile, archive, 0o644); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "exported %s@%s (%d files, %d bindings, sha256=%s) -> %s\n",
				manifest.Name, manifest.Version, len(manifest.Files), len(manifest.Bindings), manifest.ChecksumSHA256[:16], outFile)
			return nil
		},
	}
	cmd.Flags().StringVarP(&outFile, "out", "o", "", "output .ontopkg.tar.gz path (required)")
	cmd.Flags().StringVar(&pkgName, "name", "", "override package name")
	cmd.Flags().StringVar(&pkgVersion, "version", "", "package semantic version (default 1.0.0)")
	cmd.Flags().StringVar(&description, "description", "", "package description")
	cmd.Flags().StringVar(&omsURL, "oms", "", "optional OMS base URL to export from a live server")
	cmd.Flags().StringVar(&ontology, "ontology", "", "source ontology apiName when using --oms")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newPackageInspectCmd(stdout io.Writer) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "inspect <file.ontopkg.tar.gz>",
		Short: "Verify SHA-256 checksums and inspect manifest & binding slots of a package archive",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			parsed, err := pkgbundle.ReadAndVerifyArchive(raw)
			if err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(parsed.Manifest)
			}
			m := parsed.Manifest
			fmt.Fprintf(stdout, "Package:   %s@%s (format v%s)\n", m.Name, m.Version, m.FormatVersion)
			fmt.Fprintf(stdout, "Ontology:  %s (%s)\n", m.SourceOntology, m.DisplayName)
			fmt.Fprintf(stdout, "Checksum:  %s (VERIFIED)\n", m.ChecksumSHA256)
			fmt.Fprintf(stdout, "Files:     %d\n", len(m.Files))
			if len(m.Bindings) > 0 {
				fmt.Fprintln(stdout, "Bindings:")
				for _, b := range m.Bindings {
					req := "optional"
					if b.Required {
						req = "required"
					}
					fmt.Fprintf(stdout, "  - %-32s [%s, %s] default=%q\n", b.Key, b.Kind, req, b.DefaultValue)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output manifest as JSON")
	return cmd
}

func newPackageImportCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL         string
		targetOntology string
		bindPairs      []string
		actor          string
		orgID          string
		dryRun         bool
		allowTighten   bool
		asJSON         bool
		timeout        time.Duration
	)
	cmd := &cobra.Command{
		Use:   "import <file.ontopkg.tar.gz>",
		Short: "Install an .ontopkg.tar.gz package into OMS with parameterized target bindings",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			// Verify archive locally before transmitting to OMS.
			parsed, err := pkgbundle.ReadAndVerifyArchive(raw)
			if err != nil {
				return fmt.Errorf("package verification failed: %w", err)
			}
			bindings := map[string]string{}
			for _, pair := range bindPairs {
				idx := strings.Index(pair, "=")
				if idx <= 0 {
					return fmt.Errorf("invalid --bind %q: expected key=value", pair)
				}
				bindings[strings.TrimSpace(pair[:idx])] = strings.TrimSpace(pair[idx+1:])
			}
			payload := map[string]any{
				"archiveBase64":             base64.StdEncoding.EncodeToString(raw),
				"targetOntology":            targetOntology,
				"bindings":                  bindings,
				"dryRun":                    dryRun,
				"allowConstraintTightening": allowTighten,
			}
			body, err := json.Marshal(payload)
			if err != nil {
				return err
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			url := fmt.Sprintf("%s/api/v1/packages/install", strings.TrimRight(omsURL, "/"))
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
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
				return fmt.Errorf("install package request failed: %w", err)
			}
			defer resp.Body.Close()
			respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode >= 300 {
				var oe omsError
				if json.Unmarshal(respBytes, &oe) == nil && oe.ErrorCode != "" {
					printPublishError(stderr, oe, "text")
					return errFailed
				}
				return fmt.Errorf("OMS install failed (%s): %s", resp.Status, strings.TrimSpace(string(respBytes)))
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var out struct {
				Install *struct {
					ID               string `json:"id"`
					OrgID            string `json:"orgId"`
					TargetOntology   string `json:"targetOntology"`
					InstalledVersion int64  `json:"installedVersion"`
				} `json:"install"`
				Publish struct {
					Version int64  `json:"version"`
					Status  string `json:"status"`
				} `json:"publish"`
			}
			_ = json.Unmarshal(respBytes, &out)
			target := targetOntology
			if target == "" {
				target = parsed.Manifest.SourceOntology
			}
			if dryRun {
				fmt.Fprintf(stdout, "dry-run succeeded for %s@%s -> target=%s (status=%s)\n",
					parsed.Manifest.Name, parsed.Manifest.Version, target, out.Publish.Status)
				return nil
			}
			installID := ""
			org := orgID
			if out.Install != nil {
				installID = out.Install.ID
				org = out.Install.OrgID
			}
			fmt.Fprintf(stdout, "installed %s@%s -> org=%s ontology=%s v%d (installId=%s)\n",
				parsed.Manifest.Name, parsed.Manifest.Version, org, target, out.Publish.Version, installID)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&targetOntology, "target-ontology", "", "target ontology apiName (default sourceOntology)")
	cmd.Flags().StringArrayVar(&bindPairs, "bind", nil, "parameter binding override in key=value format (repeatable)")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "validate and preview changes without installing")
	cmd.Flags().BoolVar(&allowTighten, "allow-constraint-tightening", false, "allow constraint tightening on target upgrade")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 45*time.Second, "HTTP timeout")
	return cmd
}
