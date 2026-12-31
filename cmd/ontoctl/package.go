package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/tenant"
)

func newPackageCmd(stdout, stderr io.Writer) *cobra.Command {
	pkgCmd := &cobra.Command{
		Use:   "package",
		Short: "Export, sign, verify, publish, resolve dependencies, install, upgrade, and roll back Ontology Packages (.ontopkg.tar.gz)",
	}
	pkgCmd.AddCommand(
		newPackageKeygenCmd(stdout),
		newPackageSignCmd(stdout),
		newPackageVerifyCmd(stdout, stderr),
		newPackageExportCmd(stdout, stderr),
		newPackageInspectCmd(stdout),
		newPackageImportCmd(stdout, stderr),
		newPackagePublishCmd(stdout, stderr),
		newPackageReleasesCmd(stdout),
		newPackagePlanCmd(stdout, stderr),
		newPackagePreflightCmd(stdout, stderr),
		newPackageUpgradeCmd(stdout, stderr),
		newPackageRollbackCmd(stdout, stderr),
		newPackageUninstallCmd(stdout, stderr),
		newPackageTreeCmd(stdout),
	)
	return pkgCmd
}

func newPackageKeygenCmd(stdout io.Writer) *cobra.Command {
	var (
		alg     string
		outPriv string
		outPub  string
		asJSON  bool
	)
	cmd := &cobra.Command{
		Use:   "keygen",
		Short: "Generate an Ed25519 or SM2-SM3 (GM/T 0009) signing keypair for .ontopkg.tar.gz bundles",
		RunE: func(_ *cobra.Command, _ []string) error {
			if strings.TrimSpace(outPriv) == "" || strings.TrimSpace(outPub) == "" {
				return fmt.Errorf("--out-priv and --out-pub are required")
			}
			privPEM, pubPEM, keyID, resolvedAlg, err := pkgbundle.GenerateSigningKeyPair(alg)
			if err != nil {
				return err
			}
			if err := os.WriteFile(outPriv, privPEM, 0o600); err != nil {
				return fmt.Errorf("write private key %s: %w", outPriv, err)
			}
			if err := os.WriteFile(outPub, pubPEM, 0o644); err != nil {
				return fmt.Errorf("write public key %s: %w", outPub, err)
			}
			if asJSON {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(map[string]any{
					"algorithm":  resolvedAlg,
					"keyId":      keyID,
					"privateKey": outPriv,
					"publicKey":  outPub,
				})
			}
			fmt.Fprintf(stdout, "generated %s package signing keypair (keyId=%s)\n  private: %s (0600)\n  public:  %s (0644)\n",
				resolvedAlg, keyID, outPriv, outPub)
			return nil
		},
	}
	cmd.Flags().StringVar(&alg, "alg", "", "signing algorithm: ed25519 or sm2-sm3 (defaults to ONTO_CRYPTO_PROFILE)")
	cmd.Flags().StringVar(&outPriv, "out-priv", "", "output PKCS#8 private key PEM path (required)")
	cmd.Flags().StringVar(&outPub, "out-pub", "", "output SPKI public key PEM path (required)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output keypair metadata as JSON")
	return cmd
}

func newPackageSignCmd(stdout io.Writer) *cobra.Command {
	var (
		keyPath  string
		outFile  string
		signedBy string
		asJSON   bool
	)
	cmd := &cobra.Command{
		Use:   "sign <file.ontopkg.tar.gz>",
		Short: "Sign an .ontopkg.tar.gz archive with an Ed25519 or SM2-SM3 private key PEM",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if strings.TrimSpace(keyPath) == "" {
				return fmt.Errorf("--key is required")
			}
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			privPEM, err := os.ReadFile(keyPath)
			if err != nil {
				return fmt.Errorf("read signing key %s: %w", keyPath, err)
			}
			signed, sig, err := pkgbundle.SignArchive(raw, privPEM, pkgbundle.SignOptions{SignedBy: signedBy})
			if err != nil {
				return err
			}
			target := strings.TrimSpace(outFile)
			if target == "" {
				target = args[0]
			}
			if err := os.WriteFile(target, signed, 0o644); err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(map[string]any{
					"output":    target,
					"signature": sig,
				})
			}
			fmt.Fprintf(stdout, "signed %s (%s keyId=%s digest=%s)\n", target, sig.Algorithm, sig.KeyID, sig.ManifestDigest)
			return nil
		},
	}
	cmd.Flags().StringVar(&keyPath, "key", "", "PKCS#8 private key PEM file (Ed25519 or SM2, required)")
	cmd.Flags().StringVarP(&outFile, "out", "o", "", "output signed .ontopkg.tar.gz path (defaults to in-place)")
	cmd.Flags().StringVar(&signedBy, "signed-by", envOr("ONTO_ACTOR", "ontoctl"), "signer identity recorded in signature.json")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output signature metadata as JSON")
	return cmd
}

func newPackageVerifyCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		pubSpecs []string
		modeFlag string
		asJSON   bool
	)
	cmd := &cobra.Command{
		Use:   "verify <file.ontopkg.tar.gz>",
		Short: "Verify archive SHA-256 checksums and detached Ed25519 / SM2-SM3 signature against trusted public keys",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			parsed, err := pkgbundle.ReadAndVerifyArchive(raw)
			if err != nil {
				return fmt.Errorf("archive verification failed: %w", err)
			}
			policy, err := pkgbundle.VerifyPolicyFromEnv()
			if err != nil {
				return err
			}
			if len(pubSpecs) > 0 {
				var trusted []pkgbundle.TrustedPublicKey
				for _, spec := range pubSpecs {
					spec = strings.TrimSpace(spec)
					if spec == "" {
						continue
					}
					if _, statErr := os.Stat(spec); statErr == nil {
						spec = "@" + spec
					}
					keys, kerr := pkgbundle.ParseTrustedPublicKeys(spec)
					if kerr != nil {
						return fmt.Errorf("parse --pub %q: %w", spec, kerr)
					}
					trusted = append(trusted, keys...)
				}
				policy.TrustedKeys = trusted
				if strings.TrimSpace(modeFlag) == "" {
					policy.Mode = pkgbundle.VerifyModeRequired
				}
			}
			if strings.TrimSpace(modeFlag) != "" {
				mode, merr := pkgbundle.ParseVerifyMode(modeFlag)
				if merr != nil {
					return merr
				}
				policy.Mode = mode
			}
			res, verr := pkgbundle.VerifyPackageSignature(parsed, policy)
			if asJSON {
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				_ = enc.Encode(res)
			} else {
				fmt.Fprintf(stdout, "Package:   %s@%s\n", parsed.Manifest.Name, parsed.Manifest.Version)
				fmt.Fprintf(stdout, "Signature: %s (mode=%s, trusted=%v)\n", res.Status, res.VerifyMode, res.Trusted)
				if res.Algorithm != "" {
					fmt.Fprintf(stdout, "Algorithm: %s\nKeyID:     %s\n", res.Algorithm, res.KeyID)
				}
				if res.SignedBy != "" {
					fmt.Fprintf(stdout, "SignedBy:  %s\n", res.SignedBy)
				}
				if res.Reason != "" {
					fmt.Fprintf(stdout, "Reason:    %s\n", res.Reason)
				}
			}
			if verr != nil {
				fmt.Fprintf(stderr, "package signature verification failed: %v\n", verr)
				return errFailed
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&pubSpecs, "pub", nil, "trusted public key PEM path or base64 SPKI (repeatable; defaults to $ONTO_PACKAGE_TRUSTED_PUBKEYS)")
	cmd.Flags().StringVar(&modeFlag, "mode", "", "verification mode: optional or required (defaults to required when --pub is set)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output verification result as JSON")
	return cmd
}

func parseDepFlags(raw []string) ([]pkgbundle.PackageDependency, error) {
	deps := make([]pkgbundle.PackageDependency, 0, len(raw))
	for _, spec := range raw {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		idx := strings.LastIndex(spec, "@")
		if idx <= 0 || idx >= len(spec)-1 {
			return nil, fmt.Errorf("invalid --dep %q: expected <packageName>@<semverRange> (e.g. core-assets@^1.0.0)", spec)
		}
		name := strings.TrimSpace(spec[:idx])
		rng := strings.TrimSpace(spec[idx+1:])
		if _, err := pkgbundle.ParseVersionRange(rng); err != nil {
			return nil, fmt.Errorf("invalid --dep %q: %w", spec, err)
		}
		deps = append(deps, pkgbundle.PackageDependency{Name: name, VersionRange: rng})
	}
	return deps, nil
}

func newPackageExportCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		outFile     string
		pkgName     string
		pkgVersion  string
		description string
		minPlatform string
		depFlags    []string
		omsURL      string
		ontology    string
		actor       string
		orgID       string
		signKey     string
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
			deps, err := parseDepFlags(depFlags)
			if err != nil {
				return err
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
					"ontology":           ontName,
					"packageName":        pkgName,
					"packageVersion":     pkgVersion,
					"description":        description,
					"minPlatformVersion": minPlatform,
					"dependencies":       deps,
				})
				if err != nil {
					return err
				}
				ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
				defer cancel()
				endpoint := fmt.Sprintf("%s/api/v1/packages/export", strings.TrimRight(omsURL, "/"))
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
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
				sigNote := ""
				if strings.TrimSpace(signKey) != "" {
					privPEM, kerr := os.ReadFile(signKey)
					if kerr != nil {
						return fmt.Errorf("read --sign-key %s: %w", signKey, kerr)
					}
					signedRaw, sig, serr := pkgbundle.SignArchive(raw, privPEM, pkgbundle.SignOptions{SignedBy: actor})
					if serr != nil {
						return fmt.Errorf("sign exported archive: %w", serr)
					}
					raw = signedRaw
					sigNote = fmt.Sprintf(", signed=%s:%s", sig.Algorithm, sig.KeyID)
				}
				if err := os.WriteFile(outFile, raw, 0o644); err != nil {
					return err
				}
				fmt.Fprintf(stdout, "exported %s@%s (%d files, %d deps, sha256=%s%s) -> %s\n",
					parsed.Manifest.Name, parsed.Manifest.Version, len(parsed.Manifest.Files), len(parsed.Manifest.Dependencies), parsed.Manifest.ChecksumSHA256[:16], sigNote, outFile)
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
				Name:               pkgName,
				Version:            pkgVersion,
				Description:        description,
				MinPlatformVersion: minPlatform,
				Dependencies:       deps,
				CreatedBy:          actor,
				Compiled:           ont,
			}, entries)
			if err != nil {
				return err
			}
			sigNote := ""
			if strings.TrimSpace(signKey) != "" {
				privPEM, kerr := os.ReadFile(signKey)
				if kerr != nil {
					return fmt.Errorf("read --sign-key %s: %w", signKey, kerr)
				}
				signedArchive, sig, serr := pkgbundle.SignArchive(archive, privPEM, pkgbundle.SignOptions{SignedBy: actor})
				if serr != nil {
					return fmt.Errorf("sign exported archive: %w", serr)
				}
				archive = signedArchive
				sigNote = fmt.Sprintf(", signed=%s:%s", sig.Algorithm, sig.KeyID)
			}
			if err := os.WriteFile(outFile, archive, 0o644); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "exported %s@%s (%d files, %d bindings, %d deps, sha256=%s%s) -> %s\n",
				manifest.Name, manifest.Version, len(manifest.Files), len(manifest.Bindings), len(manifest.Dependencies), manifest.ChecksumSHA256[:16], sigNote, outFile)
			return nil
		},
	}
	cmd.Flags().StringVarP(&outFile, "out", "o", "", "output .ontopkg.tar.gz path (required)")
	cmd.Flags().StringVar(&pkgName, "name", "", "override package name")
	cmd.Flags().StringVar(&pkgVersion, "version", "", "package semantic version (default 1.0.0)")
	cmd.Flags().StringVar(&description, "description", "", "package description")
	cmd.Flags().StringVar(&minPlatform, "min-platform", "", "minimum platform SemVer")
	cmd.Flags().StringArrayVar(&depFlags, "dep", nil, "package dependency in name@semverRange format (repeatable)")
	cmd.Flags().StringVar(&omsURL, "oms", "", "optional OMS base URL to export from a live server")
	cmd.Flags().StringVar(&ontology, "ontology", "", "source ontology apiName when using --oms")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().StringVar(&signKey, "sign-key", "", "optional PKCS#8 Ed25519 or SM2 private key PEM to sign the exported package")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newPackageInspectCmd(stdout io.Writer) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "inspect <file.ontopkg.tar.gz>",
		Short: "Verify SHA-256 checksums and inspect manifest, dependencies, ownership, and binding slots",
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
			if parsed.Signature != nil {
				policy, _ := pkgbundle.VerifyPolicyFromEnv()
				ver, _ := pkgbundle.VerifyPackageSignature(parsed, policy)
				fmt.Fprintf(stdout, "Signature: %s (%s keyId=%s signedBy=%q)\n", ver.Status, parsed.Signature.Algorithm, parsed.Signature.KeyID, parsed.Signature.SignedBy)
			} else {
				fmt.Fprintf(stdout, "Signature: UNSIGNED\n")
			}
			fmt.Fprintf(stdout, "Files:     %d\n", len(m.Files))
			if len(m.Dependencies) > 0 {
				fmt.Fprintln(stdout, "Dependencies:")
				for _, d := range m.Dependencies {
					opt := ""
					if d.Optional {
						opt = " (optional)"
					}
					fmt.Fprintf(stdout, "  - %s %s%s\n", d.Name, d.VersionRange, opt)
				}
			}
			if len(m.OwnedAssets.ObjectTypes) > 0 || len(m.OwnedAssets.ActionTypes) > 0 {
				fmt.Fprintf(stdout, "Owned:     objects=%v actions=%v links=%v\n",
					m.OwnedAssets.ObjectTypes, m.OwnedAssets.ActionTypes, m.OwnedAssets.LinkTypes)
			}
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
		omsURL              string
		targetOntology      string
		pkgName             string
		pkgVersion          string
		bindPairs           []string
		actor               string
		orgID               string
		installDependencies bool
		resolveDeps         bool
		dryRun              bool
		allowTighten        bool
		asJSON              bool
		timeout             time.Duration
	)
	cmd := &cobra.Command{
		Use:     "import [file.ontopkg.tar.gz]",
		Aliases: []string{"install"},
		Short:   "Install an .ontopkg.tar.gz archive or tenant registry release into OMS with SemVer dependency resolution",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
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
				"targetOntology":            targetOntology,
				"bindings":                  bindings,
				"installDependencies":       installDependencies || resolveDeps,
				"resolveDependencies":       installDependencies || resolveDeps,
				"dryRun":                    dryRun,
				"allowConstraintTightening": allowTighten,
			}
			var labelName, labelVer, fallbackOnt string
			if len(args) == 1 {
				raw, err := os.ReadFile(args[0])
				if err != nil {
					return err
				}
				parsed, err := pkgbundle.ReadAndVerifyArchive(raw)
				if err != nil {
					return fmt.Errorf("package verification failed: %w", err)
				}
				payload["archiveBase64"] = base64.StdEncoding.EncodeToString(raw)
				labelName, labelVer, fallbackOnt = parsed.Manifest.Name, parsed.Manifest.Version, parsed.Manifest.SourceOntology
			} else {
				if strings.TrimSpace(pkgName) == "" {
					return fmt.Errorf("provide <file.ontopkg.tar.gz> or --package <name>")
				}
				payload["packageName"] = pkgName
				payload["packageVersion"] = pkgVersion
				labelName, labelVer = pkgName, pkgVersion
			}

			body, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			endpoint := fmt.Sprintf("%s/api/v1/packages/install", strings.TrimRight(omsURL, "/"))
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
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
					PackageName      string `json:"packageName"`
					PackageVersion   string `json:"packageVersion"`
					TargetOntology   string `json:"targetOntology"`
					InstalledVersion int64  `json:"installedVersion"`
				} `json:"install"`
				InstalledSteps []struct {
					PackageName    string `json:"packageName"`
					PackageVersion string `json:"packageVersion"`
				} `json:"installedSteps"`
				Publish struct {
					Version int64  `json:"version"`
					Status  string `json:"status"`
				} `json:"publish"`
			}
			_ = json.Unmarshal(respBytes, &out)
			target := targetOntology
			if target == "" {
				target = fallbackOnt
			}
			if out.Install != nil {
				labelName, labelVer, target = out.Install.PackageName, out.Install.PackageVersion, out.Install.TargetOntology
			}
			if dryRun {
				fmt.Fprintf(stdout, "dry-run succeeded for %s@%s -> target=%s (status=%s)\n",
					labelName, labelVer, target, out.Publish.Status)
				return nil
			}
			installID := ""
			org := orgID
			if out.Install != nil {
				installID = out.Install.ID
				org = out.Install.OrgID
			}
			fmt.Fprintf(stdout, "installed %s@%s (%d step(s)) -> org=%s ontology=%s v%d (installId=%s)\n",
				labelName, labelVer, len(out.InstalledSteps), org, target, out.Publish.Version, installID)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&targetOntology, "target-ontology", "", "target ontology apiName (default sourceOntology)")
	cmd.Flags().StringVar(&pkgName, "package", "", "install from tenant registry by packageName instead of local file")
	cmd.Flags().StringVar(&pkgVersion, "version", "", "optional registry packageVersion (defaults to latest)")
	cmd.Flags().StringArrayVar(&bindPairs, "bind", nil, "parameter binding override in key=value format (repeatable)")
	cmd.Flags().BoolVar(&installDependencies, "install-dependencies", false, "automatically install/upgrade required dependencies in topological order")
	cmd.Flags().BoolVar(&resolveDeps, "resolve-deps", false, "resolve and atomically install required SemVer dependencies in topological order")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "validate and preview changes without installing")
	cmd.Flags().BoolVar(&allowTighten, "allow-constraint-tightening", false, "allow constraint tightening on target upgrade")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 45*time.Second, "HTTP timeout")
	return cmd
}

func newPackagePublishCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "publish <file.ontopkg.tar.gz>",
		Short: "Publish an immutable package release into the tenant OMS registry",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			if _, err := pkgbundle.ReadAndVerifyArchive(raw); err != nil {
				return fmt.Errorf("local package verification failed: %w", err)
			}
			body, _ := json.Marshal(map[string]any{"archiveBase64": base64.StdEncoding.EncodeToString(raw)})
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			endpoint := fmt.Sprintf("%s/api/v1/packages/releases", strings.TrimRight(omsURL, "/"))
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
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
			respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			if resp.StatusCode >= 300 {
				fmt.Fprintf(stderr, "OMS publish release failed (%s): %s\n", resp.Status, strings.TrimSpace(string(respBytes)))
				return errFailed
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var rec struct {
				ID             string `json:"id"`
				PackageName    string `json:"packageName"`
				PackageVersion string `json:"packageVersion"`
				ChecksumSHA256 string `json:"checksumSha256"`
			}
			_ = json.Unmarshal(respBytes, &rec)
			sum := rec.ChecksumSHA256
			if len(sum) > 16 {
				sum = sum[:16]
			}
			fmt.Fprintf(stdout, "published %s@%s (id=%s, sha256=%s)\n", rec.PackageName, rec.PackageVersion, rec.ID, sum)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 45*time.Second, "HTTP timeout")
	return cmd
}

func newPackageReleasesCmd(stdout io.Writer) *cobra.Command {
	var omsURL, pkgName, actor, orgID string
	var includeYanked, asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "releases",
		Short: "List published package releases in the tenant registry",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required")
			}
			q := url.Values{}
			if strings.TrimSpace(pkgName) != "" {
				q.Set("packageName", strings.TrimSpace(pkgName))
			}
			if includeYanked {
				q.Set("includeYanked", "true")
			}
			endpoint := fmt.Sprintf("%s/api/v1/packages/releases", strings.TrimRight(omsURL, "/"))
			if qs := q.Encode(); qs != "" {
				endpoint += "?" + qs
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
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
				return fmt.Errorf("OMS list releases failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Releases []struct {
					PackageName    string                        `json:"packageName"`
					PackageVersion string                        `json:"packageVersion"`
					Yanked         bool                          `json:"yanked"`
					Dependencies   []pkgbundle.PackageDependency `json:"dependencies"`
					ChecksumSHA256 string                        `json:"checksumSha256"`
				} `json:"releases"`
			}
			_ = json.Unmarshal(raw, &out)
			for _, r := range out.Releases {
				flag := ""
				if r.Yanked {
					flag = " [YANKED]"
				}
				fmt.Fprintf(stdout, "%-24s v%-10s deps=%d%s\n", r.PackageName, r.PackageVersion, len(r.Dependencies), flag)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&pkgName, "package", "", "filter by packageName")
	cmd.Flags().BoolVar(&includeYanked, "include-yanked", false, "include yanked releases")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newPackagePlanCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, targetOntology, pkgName, pkgVersion, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "plan [file.ontopkg.tar.gz]",
		Short: "Preview topological dependency resolution and asset ownership checks before installing",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required")
			}
			payload := map[string]any{"targetOntology": targetOntology}
			if len(args) == 1 {
				raw, err := os.ReadFile(args[0])
				if err != nil {
					return err
				}
				payload["archiveBase64"] = base64.StdEncoding.EncodeToString(raw)
			} else {
				if strings.TrimSpace(pkgName) == "" {
					return fmt.Errorf("provide <file.ontopkg.tar.gz> or --package <name>")
				}
				payload["packageName"] = pkgName
				payload["packageVersion"] = pkgVersion
			}
			body, _ := json.Marshal(payload)
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			endpoint := fmt.Sprintf("%s/api/v1/packages/plan", strings.TrimRight(omsURL, "/"))
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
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
				fmt.Fprintf(stderr, "OMS plan failed (%s): %s\n", resp.Status, strings.TrimSpace(string(raw)))
				return errFailed
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				TargetOntology     string                        `json:"targetOntology"`
				Steps              []pkgbundle.InstallPlanStep   `json:"steps"`
				OwnershipConflicts []pkgbundle.OwnershipConflict `json:"ownershipConflicts"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Install plan for ontology %s:\n", out.TargetOntology)
			for i, st := range out.Steps {
				fmt.Fprintf(stdout, "  %d. [%s] %s@%s (source=%s)\n", i+1, st.Action, st.PackageName, st.Version, st.Source)
			}
			if len(out.OwnershipConflicts) > 0 {
				fmt.Fprintf(stdout, "Ownership conflicts (%d):\n", len(out.OwnershipConflicts))
				for _, c := range out.OwnershipConflicts {
					fmt.Fprintf(stdout, "  ! %s %q owned by %s\n", c.AssetKind, c.AssetName, c.OwnerPackage)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&targetOntology, "target-ontology", "", "target ontology apiName")
	cmd.Flags().StringVar(&pkgName, "package", "", "registry packageName")
	cmd.Flags().StringVar(&pkgVersion, "version", "", "registry packageVersion")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newPackagePreflightCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL         string
		targetOntology string
		pkgName        string
		pkgVersion     string
		bindPairs      []string
		actor          string
		orgID          string
		asJSON         bool
		timeout        time.Duration
	)
	cmd := &cobra.Command{
		Use:   "preflight [file.ontopkg.tar.gz]",
		Short: "Run a zero-side-effect cross-environment promotion preflight check (semantic diff, secrets/connectors, OSDK & federation compatibility)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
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
				"targetOntology": targetOntology,
				"bindings":       bindings,
			}
			if len(args) == 1 {
				raw, err := os.ReadFile(args[0])
				if err != nil {
					return err
				}
				if _, err := pkgbundle.ReadAndVerifyArchive(raw); err != nil {
					return fmt.Errorf("package verification failed: %w", err)
				}
				payload["archiveBase64"] = base64.StdEncoding.EncodeToString(raw)
			} else {
				if strings.TrimSpace(pkgName) == "" {
					return fmt.Errorf("provide <file.ontopkg.tar.gz> or --package <name>")
				}
				payload["packageName"] = pkgName
				payload["packageVersion"] = pkgVersion
			}

			body, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			endpoint := fmt.Sprintf("%s/api/v1/packages/preflight-diff", strings.TrimRight(omsURL, "/"))
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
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
				return fmt.Errorf("package preflight request failed: %w", err)
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			if resp.StatusCode >= 300 {
				fmt.Fprintf(stderr, "OMS preflight failed (%s): %s\n", resp.Status, strings.TrimSpace(string(raw)))
				return errFailed
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}

			var res oms.PackagePreflightResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("decode preflight response: %w", err)
			}
			verdict := "READY"
			if !res.ReadyToInstall {
				verdict = "BLOCKED"
			}
			fmt.Fprintf(stdout, "Promotion Preflight [%s]: %s@%s -> %s (targetExists=%v v%d)\n",
				verdict, res.Manifest.Name, res.Manifest.Version, res.TargetOntology, res.TargetExists, res.ExistingVersion)
			fmt.Fprintf(stdout, "  Signature:     %s (allowed=%v)\n", res.Signature.Status, res.Signature.Allowed)
			fmt.Fprintf(stdout, "  Semantic Diff: %d total (%d breaking, %d non-breaking)\n",
				res.SemanticDiffSummary.TotalChanges, res.SemanticDiffSummary.BreakingChanges, res.SemanticDiffSummary.NonBreakingChanges)
			fmt.Fprintf(stdout, "  Environment:   %d connector(s), %d webhook(s), %d secretRef(s), %d missing vault secret(s)\n",
				len(res.RequiredConnectors), len(res.RequiredWebhooks), len(res.RequiredSecretRefs), len(res.MissingSecrets))
			fmt.Fprintf(stdout, "  Compatibility: OSDK=%v (%d impacted app(s)), Federation=%v (%d impacted consumer(s))\n",
				res.SDKCompatible, len(res.ImpactedSDKApps), res.FederationCompatible, len(res.ImpactedFederatedConsumers))
			for _, m := range res.MissingSecrets {
				fmt.Fprintf(stdout, "  ! MISSING SECRET: %s\n", m)
			}
			for _, app := range res.ImpactedSDKApps {
				fmt.Fprintf(stdout, "  ! OSDK DRIFT: %s (%s) — %d issue(s)\n", app.APIName, app.LatestSDKVersion, app.DriftCount)
			}
			for _, fc := range res.ImpactedFederatedConsumers {
				fmt.Fprintf(stdout, "  ! FEDERATED CONSUMER BROKEN: %s (v%d): %s\n", fc.ConsumerOntology, fc.ConsumerVersion, strings.Join(fc.Reasons, "; "))
			}
			for _, b := range res.PromotionBlockers {
				fmt.Fprintf(stdout, "  BLOCKER: %s\n", b)
			}
			for _, w := range res.PromotionWarnings {
				fmt.Fprintf(stdout, "  WARNING: %s\n", w)
			}
			if !res.ReadyToInstall {
				return errFailed
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&targetOntology, "target-ontology", "", "target ontology apiName (default sourceOntology)")
	cmd.Flags().StringVar(&pkgName, "package", "", "registry packageName instead of local file")
	cmd.Flags().StringVar(&pkgVersion, "version", "", "optional registry packageVersion")
	cmd.Flags().StringArrayVar(&bindPairs, "bind", nil, "parameter binding override in key=value format (repeatable)")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 45*time.Second, "HTTP timeout")
	return cmd
}

func newPackageUpgradeCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, targetOntology, targetVersion, actor, orgID string
	var installDeps, allowTighten, asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "upgrade <packageName>",
		Short: "Upgrade an installed package to a newer release from the tenant registry",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPackageLifecycleCmd(cmd, stdout, stderr, omsURL, "/api/v1/packages/upgrade", actor, orgID, asJSON, timeout, map[string]any{
				"packageName":               args[0],
				"targetOntology":            targetOntology,
				"targetVersion":             targetVersion,
				"installDependencies":       installDeps,
				"allowConstraintTightening": allowTighten,
			})
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&targetOntology, "target-ontology", "", "target ontology apiName (required)")
	cmd.Flags().StringVar(&targetVersion, "version", "", "target SemVer release (defaults to latest)")
	cmd.Flags().BoolVar(&installDeps, "install-dependencies", true, "install/upgrade required dependencies")
	cmd.Flags().BoolVar(&allowTighten, "allow-constraint-tightening", false, "allow constraint tightening")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 45*time.Second, "HTTP timeout")
	return cmd
}

func newPackageRollbackCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, targetOntology, targetVersion, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "rollback <packageName>",
		Short: "Roll back an installed package to its previous or specified release",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPackageLifecycleCmd(cmd, stdout, stderr, omsURL, "/api/v1/packages/rollback", actor, orgID, asJSON, timeout, map[string]any{
				"packageName":    args[0],
				"targetOntology": targetOntology,
				"targetVersion":  targetVersion,
			})
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&targetOntology, "target-ontology", "", "target ontology apiName (required)")
	cmd.Flags().StringVar(&targetVersion, "version", "", "optional historical SemVer (defaults to previous install)")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 45*time.Second, "HTTP timeout")
	return cmd
}

func newPackageUninstallCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, targetOntology, actor, orgID string
	var allowBreaking, asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "uninstall <packageName>",
		Short: "Uninstall an installed package (blocked with PACKAGE_STILL_REQUIRED if depended upon)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPackageLifecycleCmd(cmd, stdout, stderr, omsURL, "/api/v1/packages/uninstall", actor, orgID, asJSON, timeout, map[string]any{
				"packageName":    args[0],
				"targetOntology": targetOntology,
				"allowBreaking":  allowBreaking,
			})
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&targetOntology, "target-ontology", "", "target ontology apiName (required)")
	cmd.Flags().BoolVar(&allowBreaking, "allow-breaking", false, "confirm removal of package-owned object/link types from composed ontology")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 45*time.Second, "HTTP timeout")
	return cmd
}

func runPackageLifecycleCmd(cmd *cobra.Command, stdout, stderr io.Writer, omsURL, apiPath, actor, orgID string, asJSON bool, timeout time.Duration, payload map[string]any) error {
	if strings.TrimSpace(omsURL) == "" {
		return fmt.Errorf("--oms is required")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
	defer cancel()
	endpoint := strings.TrimRight(omsURL, "/") + apiPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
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
		fmt.Fprintf(stderr, "OMS %s failed (%s): %s\n", apiPath, resp.Status, strings.TrimSpace(string(raw)))
		return errFailed
	}
	if asJSON {
		_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
		return err
	}
	var res struct {
		Action         string `json:"action"`
		PackageName    string `json:"packageName"`
		FromVersion    string `json:"fromVersion"`
		ToVersion      string `json:"toVersion"`
		TargetOntology string `json:"targetOntology"`
	}
	_ = json.Unmarshal(raw, &res)
	if res.ToVersion != "" {
		fmt.Fprintf(stdout, "%s %s: %s -> %s (ontology=%s)\n", res.Action, res.PackageName, res.FromVersion, res.ToVersion, res.TargetOntology)
	} else {
		fmt.Fprintf(stdout, "%s %s@%s (ontology=%s)\n", res.Action, res.PackageName, res.FromVersion, res.TargetOntology)
	}
	return nil
}

func newPackageTreeCmd(stdout io.Writer) *cobra.Command {
	var omsURL, targetOntology, actor, orgID string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "tree",
		Short: "Display installed packages and their resolved dependency tree",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required")
			}
			endpoint := fmt.Sprintf("%s/api/v1/packages", strings.TrimRight(omsURL, "/"))
			if strings.TrimSpace(targetOntology) != "" {
				endpoint += "?targetOntology=" + url.QueryEscape(strings.TrimSpace(targetOntology))
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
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
				return fmt.Errorf("OMS list packages failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			var out struct {
				Packages []struct {
					PackageName    string `json:"packageName"`
					PackageVersion string `json:"packageVersion"`
					TargetOntology string `json:"targetOntology"`
					Status         string `json:"status"`
					Manifest       struct {
						Dependencies []pkgbundle.PackageDependency `json:"dependencies"`
					} `json:"manifest"`
				} `json:"packages"`
			}
			_ = json.Unmarshal(raw, &out)
			for _, p := range out.Packages {
				if p.Status != "" && p.Status != "ACTIVE" {
					continue
				}
				fmt.Fprintf(stdout, "%s@%s [ontology=%s]\n", p.PackageName, p.PackageVersion, p.TargetOntology)
				for _, d := range p.Manifest.Dependencies {
					fmt.Fprintf(stdout, "  └── %s %s\n", d.Name, d.VersionRange)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL")
	cmd.Flags().StringVar(&targetOntology, "target-ontology", "", "filter by target ontology")
	cmd.Flags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "actor identity header")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}
