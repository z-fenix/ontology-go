package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/tenant"
)

func newSecretCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secret",
		Short: "Manage AES-256-GCM tenant secrets (vault://) and egress allowlist on OMS",
	}
	cmd.AddCommand(
		newSecretSetCmd(stdout, stderr),
		newSecretListCmd(stdout, stderr),
		newSecretDeleteCmd(stdout, stderr),
	)
	return cmd
}

func newSecretSetCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL      string
		value       string
		valueFile   string
		scope       string
		description string
		actor       string
		orgID       string
		asJSON      bool
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "set <name>",
		Short: "Create or rotate an encrypted tenant secret (referenced via vault://<name>)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			val := value
			if valueFile != "" {
				raw, err := os.ReadFile(valueFile)
				if err != nil {
					return err
				}
				val = strings.TrimRight(string(raw), "\r\n")
			}
			if val == "" {
				return fmt.Errorf("--value or --value-file is required")
			}
			name := strings.TrimSpace(args[0])
			body, _ := json.Marshal(map[string]any{
				"name":        name,
				"value":       val,
				"scope":       scope,
				"description": description,
			})
			endpoint := fmt.Sprintf("%s/api/v1/secrets/%s", strings.TrimRight(omsURL, "/"), url.PathEscape(name))
			respBytes, err := doSecretOMS(cmd.Context(), timeout, http.MethodPut, endpoint, body, actor, orgID, stderr)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var meta struct {
				Name          string `json:"name"`
				Scope         string `json:"scope"`
				KeyVersion    int    `json:"keyVersion"`
				MaskedPreview string `json:"maskedPreview"`
			}
			_ = json.Unmarshal(respBytes, &meta)
			fmt.Fprintf(stdout, "stored vault://%s (scope=%s, version=%d, preview=%s)\n",
				meta.Name, meta.Scope, meta.KeyVersion, meta.MaskedPreview)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&value, "value", "", "plaintext secret value to encrypt with AES-256-GCM")
	cmd.Flags().StringVar(&valueFile, "value-file", "", "read secret value from file")
	cmd.Flags().StringVar(&scope, "scope", "GLOBAL", "secret scope: GLOBAL, CONNECTOR, WEBHOOK, or LLM")
	cmd.Flags().StringVar(&description, "description", "", "human-readable secret description")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newSecretListCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List masked tenant secrets stored in OMS Secrets Vault",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/secrets", strings.TrimRight(omsURL, "/"))
			respBytes, err := doSecretOMS(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID, stderr)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(respBytes), '\n'))
				return err
			}
			var out struct {
				Secrets []struct {
					Name          string `json:"name"`
					Scope         string `json:"scope"`
					KeyVersion    int    `json:"keyVersion"`
					MaskedPreview string `json:"maskedPreview"`
					UpdatedBy     string `json:"updatedBy"`
				} `json:"secrets"`
			}
			_ = json.Unmarshal(respBytes, &out)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tSCOPE\tVERSION\tPREVIEW\tUPDATED_BY")
			for _, s := range out.Secrets {
				fmt.Fprintf(tw, "%s\t%s\tv%d\t%s\t%s\n", s.Name, s.Scope, s.KeyVersion, s.MaskedPreview, s.UpdatedBy)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newSecretDeleteCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		orgID   string
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete an encrypted tenant secret from OMS Secrets Vault",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			name := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/secrets/%s", strings.TrimRight(omsURL, "/"), url.PathEscape(name))
			if _, err := doSecretOMS(cmd.Context(), timeout, http.MethodDelete, endpoint, nil, actor, orgID, stderr); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "deleted vault://%s\n", name)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func doSecretOMS(parent context.Context, timeout time.Duration, method, endpoint string, body []byte, actor, orgID string, stderr io.Writer) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rdr)
	if err != nil {
		return nil, err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(orgID) != "" {
		req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
	}
	if err := authorize(req, actor); err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var oe omsError
		if json.Unmarshal(respBytes, &oe) == nil && oe.ErrorCode != "" {
			printPublishError(stderr, oe, "text")
			return nil, errFailed
		}
		return nil, fmt.Errorf("OMS %s %s failed (%s): %s", method, endpoint, resp.Status, strings.TrimSpace(string(respBytes)))
	}
	return respBytes, nil
}
