package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/tenant"
)

func newCipherCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cipher",
		Short: "Manage Cipher column encryption licenses and execute audited single-field decryptions",
	}
	cmd.AddCommand(
		newCipherLicensesCmd(stdout, stderr),
		newCipherDecryptCmd(stdout),
	)
	return cmd
}

func newCipherLicensesCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "licenses",
		Short: "List, grant, and revoke Cipher channel ENCRYPT/DECRYPT licenses",
	}
	cmd.AddCommand(
		newCipherLicensesListCmd(stdout),
		newCipherLicensesGrantCmd(stdout),
		newCipherLicensesRevokeCmd(stdout, stderr),
	)
	return cmd
}

func newCipherLicensesListCmd(stdout io.Writer) *cobra.Command {
	var iamURL, ontology, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List Cipher channel licenses in the active organization",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(iamURL) == "" {
				return fmt.Errorf("--iam-url (or $ONTO_IAM_URL) is required")
			}
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/cipher/licenses"
			if strings.TrimSpace(ontology) != "" {
				endpoint += "?ontology=" + url.QueryEscape(strings.TrimSpace(ontology))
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
				return fmt.Errorf("list cipher licenses failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Licenses []struct {
					ID            string   `json:"id"`
					Ontology      string   `json:"ontology"`
					Channel       string   `json:"channel"`
					PrincipalKind string   `json:"principalKind"`
					PrincipalID   string   `json:"principalId"`
					Permissions   []string `json:"permissions"`
					ExpiresAt     string   `json:"expiresAt,omitempty"`
				} `json:"licenses"`
			}
			_ = json.Unmarshal(raw, &out)
			if len(out.Licenses) == 0 {
				fmt.Fprintln(stdout, "No Cipher licenses found.")
				return nil
			}
			for _, lic := range out.Licenses {
				exp := lic.ExpiresAt
				if exp == "" {
					exp = "never"
				}
				fmt.Fprintf(stdout, "%s\t%s/%s\t%s:%s\t[%s]\texpires=%s\n",
					lic.ID, lic.Ontology, lic.Channel, lic.PrincipalKind, lic.PrincipalID,
					strings.Join(lic.Permissions, ","), exp)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", "", "Optional ontology apiName filter")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newCipherLicensesGrantCmd(stdout io.Writer) *cobra.Command {
	var iamURL, ontology, channel, principalKind, principalID, permissionsCSV, expiresAt, justification, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "grant",
		Short: "Grant a Cipher channel ENCRYPT/DECRYPT license (honoring Four-Eyes approval when enabled)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(iamURL) == "" || strings.TrimSpace(ontology) == "" || strings.TrimSpace(channel) == "" || strings.TrimSpace(principalID) == "" {
				return fmt.Errorf("--iam-url, --ontology, --channel, and --principal-id are required")
			}
			var perms []string
			for _, p := range strings.Split(permissionsCSV, ",") {
				if p = strings.ToUpper(strings.TrimSpace(p)); p != "" {
					perms = append(perms, p)
				}
			}
			if len(perms) == 0 {
				return fmt.Errorf("--permissions must include ENCRYPT and/or DECRYPT")
			}
			payload := map[string]any{
				"ontology":      strings.TrimSpace(ontology),
				"channel":       strings.TrimSpace(channel),
				"principalKind": strings.ToUpper(strings.TrimSpace(principalKind)),
				"principalId":   strings.TrimSpace(principalID),
				"permissions":   perms,
			}
			if strings.TrimSpace(expiresAt) != "" {
				payload["expiresAt"] = strings.TrimSpace(expiresAt)
			}
			if strings.TrimSpace(justification) != "" {
				payload["justification"] = strings.TrimSpace(justification)
			}
			body, _ := json.Marshal(payload)
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/cipher/licenses"
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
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
				return fmt.Errorf("grant cipher license failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			if resp.StatusCode == http.StatusAccepted {
				var pending struct {
					Status    string `json:"status"`
					RequestID string `json:"requestId"`
				}
				_ = json.Unmarshal(raw, &pending)
				fmt.Fprintf(stdout, "Cipher license grant queued for Four-Eyes approval: requestId=%s status=%s\n", pending.RequestID, pending.Status)
				return nil
			}
			var wrapped struct {
				License *struct {
					ID          string   `json:"id"`
					Ontology    string   `json:"ontology"`
					Channel     string   `json:"channel"`
					Permissions []string `json:"permissions"`
				} `json:"license"`
				ID          string   `json:"id"`
				Ontology    string   `json:"ontology"`
				Channel     string   `json:"channel"`
				Permissions []string `json:"permissions"`
			}
			_ = json.Unmarshal(raw, &wrapped)
			id, ont, ch, perms := wrapped.ID, wrapped.Ontology, wrapped.Channel, wrapped.Permissions
			if wrapped.License != nil {
				id, ont, ch, perms = wrapped.License.ID, wrapped.License.Ontology, wrapped.License.Channel, wrapped.License.Permissions
			}
			fmt.Fprintf(stdout, "Granted Cipher license %s (%s/%s [%s])\n", id, ont, ch, strings.Join(perms, ","))
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", "", "Target ontology apiName")
	cmd.Flags().StringVar(&channel, "channel", "", "Target Cipher channel apiName")
	cmd.Flags().StringVar(&principalKind, "principal-kind", "USER", "Principal kind: USER or GROUP")
	cmd.Flags().StringVar(&principalID, "principal-id", "", "User ID or group name")
	cmd.Flags().StringVar(&permissionsCSV, "permissions", "ENCRYPT,DECRYPT", "Comma-separated permissions (ENCRYPT,DECRYPT)")
	cmd.Flags().StringVar(&expiresAt, "expires-at", "", "Optional RFC3339 expiration timestamp")
	cmd.Flags().StringVar(&justification, "justification", "", "Governance justification")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newCipherLicensesRevokeCmd(stdout, _ io.Writer) *cobra.Command {
	var iamURL, justification, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "revoke <license-id>",
		Short: "Revoke a Cipher channel license",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(iamURL) == "" {
				return fmt.Errorf("--iam-url (or $ONTO_IAM_URL) is required")
			}
			endpoint := fmt.Sprintf("%s/api/v1/iam/cipher/licenses/%s", strings.TrimRight(iamURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			if strings.TrimSpace(justification) != "" {
				endpoint += "?justification=" + url.QueryEscape(strings.TrimSpace(justification))
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodDelete, endpoint, nil)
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
				return fmt.Errorf("revoke cipher license failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON && len(bytes.TrimSpace(raw)) > 0 {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			if resp.StatusCode == http.StatusAccepted {
				var pending struct {
					RequestID string `json:"requestId"`
				}
				_ = json.Unmarshal(raw, &pending)
				fmt.Fprintf(stdout, "Cipher license revocation queued for Four-Eyes approval: requestId=%s\n", pending.RequestID)
				return nil
			}
			fmt.Fprintf(stdout, "Revoked Cipher license %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&justification, "justification", "", "Governance justification")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newCipherDecryptCmd(stdout io.Writer) *cobra.Command {
	var queryURL, ontology, objectType, pk, property, justification, actor, orgID, scenarioID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "decrypt",
		Short: "Execute an audited single-field Cipher decryption on one object property",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(queryURL) == "" || strings.TrimSpace(ontology) == "" ||
				strings.TrimSpace(objectType) == "" || strings.TrimSpace(pk) == "" || strings.TrimSpace(property) == "" {
				return fmt.Errorf("--query-url, --ontology, --type, --pk, and --property are required")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/%s/cipher/%s/decrypt",
				strings.TrimRight(queryURL, "/"),
				url.PathEscape(strings.TrimSpace(ontology)),
				url.PathEscape(strings.TrimSpace(objectType)),
				url.PathEscape(strings.TrimSpace(pk)),
				url.PathEscape(strings.TrimSpace(property)),
			)
			body, _ := json.Marshal(map[string]string{"justification": strings.TrimSpace(justification)})
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
			if err != nil {
				return err
			}
			req.Header.Set("Content-Type", "application/json")
			if strings.TrimSpace(orgID) != "" {
				req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
			}
			if strings.TrimSpace(scenarioID) != "" {
				req.Header.Set("X-Onto-Scenario", strings.TrimSpace(scenarioID))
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
				return fmt.Errorf("cipher decrypt failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ObjectType   string `json:"objectType"`
				PK           string `json:"pk"`
				Property     string `json:"property"`
				Channel      string `json:"channel"`
				Value        any    `json:"value"`
				AuditEventID string `json:"auditEventId"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "%s/%s.%s (%s) = %v\t[auditEventId=%s]\n",
				out.ObjectType, out.PK, out.Property, out.Channel, out.Value, out.AuditEventID)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query-url", envOrDefault("ONTO_QUERY_URL", "http://localhost:8082"), "Query Service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", "mro"), "Ontology apiName")
	cmd.Flags().StringVar(&objectType, "type", "", "Object type apiName")
	cmd.Flags().StringVar(&pk, "pk", "", "Object primary key")
	cmd.Flags().StringVar(&property, "property", "", "Cipher property apiName")
	cmd.Flags().StringVar(&justification, "justification", "", "Mandatory audit justification")
	cmd.Flags().StringVar(&scenarioID, "scenario", "", "Optional Scenario ID header")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}
