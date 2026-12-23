package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/iam"
)

func newComplianceCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "compliance",
		Short: "Offline compliance bundle verification and cryptographic audit tooling",
	}
	cmd.AddCommand(newComplianceVerifyBundleCmd(stdout, stderr))
	return cmd
}

func newComplianceVerifyBundleCmd(stdout, stderr io.Writer) *cobra.Command {
	var jwksSource string
	var format string
	cmd := &cobra.Command{
		Use:   "verify-bundle <bundle.zip>",
		Short: "Verify integrity, SHA-256/SM3 audit hash chains, and detached SM2/RS256/ES256 signature of a compliance ZIP archive",
		Long: "Verify an exported compliance audit ZIP archive completely offline.\n\n" +
			"Checks every JSONL file digest, recomputes manifest bundle digests (SHA-256 / SM3),\n" +
			"verifies all four tamper-evident audit hash chains, and validates the detached\n" +
			"signature.sm2 (SM2-with-SM3) or signature.sig (RS256/ES256) signature.\n" +
			"Pass --jwks <file-or-url> to pin verification against a trusted IAM JWKS key set.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			zipBytes, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("read bundle %s: %w", args[0], err)
			}
			var externalKeys []json.RawMessage
			if strings.TrimSpace(jwksSource) != "" {
				externalKeys, err = loadJWKSKeys(jwksSource)
				if err != nil {
					return fmt.Errorf("load --jwks %s: %w", jwksSource, err)
				}
			}
			report, err := iam.VerifyComplianceBundleZIP(zipBytes, externalKeys)
			if err != nil {
				return err
			}
			switch strings.ToLower(strings.TrimSpace(format)) {
			case "json":
				enc := json.NewEncoder(stdout)
				enc.SetIndent("", "  ")
				if err := enc.Encode(report); err != nil {
					return err
				}
			case "", "text":
				status := "VERIFIED"
				if !report.Valid {
					status = "FAILED"
				}
				fmt.Fprintf(stdout, "Compliance Bundle Verification: %s\n", status)
				fmt.Fprintf(stdout, "  Organization   : %s\n", report.OrgID)
				fmt.Fprintf(stdout, "  Exported By    : %s (%s)\n", report.ExportedBy, report.ExportedAt)
				fmt.Fprintf(stdout, "  Crypto Profile : %s (hash=%s)\n", report.CryptoProfile, report.HashAlg)
				fmt.Fprintf(stdout, "  Signature      : %s (alg=%s kid=%s valid=%t trustedJwks=%t)\n",
					report.SignatureFile, report.SignatureAlg, report.SignerKID, report.SignatureValid, report.TrustedByJWKS)
				fmt.Fprintf(stdout, "  Manifest       : valid=%t filesVerified=%d\n", report.ManifestValid, report.FilesVerified)
				fmt.Fprintf(stdout, "  Audit Chains   : valid=%t\n", report.ChainsValid)
				tables := make([]string, 0, len(report.ChainDetails))
				for tbl := range report.ChainDetails {
					tables = append(tables, tbl)
				}
				sort.Strings(tables)
				for _, tbl := range tables {
					fmt.Fprintf(stdout, "    - %-22s %t\n", tbl, report.ChainDetails[tbl])
				}
				if len(report.Errors) > 0 {
					fmt.Fprintln(stderr, "Verification errors:")
					for _, e := range report.Errors {
						fmt.Fprintf(stderr, "  - %s\n", e)
					}
				}
			default:
				return fmt.Errorf("unsupported --format %q (want text or json)", format)
			}
			if !report.Valid {
				return errFailed
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&jwksSource, "jwks", "", "path to a local JWKS JSON file or https://.../.well-known/jwks.json URL to pin trusted signing keys")
	cmd.Flags().StringVar(&format, "format", "text", "output format: text|json")
	return cmd
}

func loadJWKSKeys(src string) ([]json.RawMessage, error) {
	var raw []byte
	var err error
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		cli := &http.Client{Timeout: 10 * time.Second}
		resp, gerr := cli.Get(src)
		if gerr != nil {
			return nil, gerr
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %s", resp.Status)
		}
		raw, err = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	} else {
		raw, err = os.ReadFile(src)
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse JWKS JSON: %w", err)
	}
	if len(doc.Keys) == 0 {
		return nil, fmt.Errorf("JWKS contains no keys")
	}
	return doc.Keys, nil
}
