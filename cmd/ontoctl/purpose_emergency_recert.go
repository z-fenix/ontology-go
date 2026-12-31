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
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/tenant"
)

func callIAMJSON(ctx context.Context, timeout time.Duration, method, endpoint string, body any, actor, orgID string) ([]byte, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(cctx, method, endpoint, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(orgID) != "" {
		req.Header.Set(tenant.OrgHeader, strings.TrimSpace(orgID))
	}
	if err := authorize(req, actor); err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func splitCSVFlags(items []string) []string {
	out := make([]string, 0, len(items))
	for _, raw := range items {
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// ---------- ontoctl purpose ----------

func newPurposeCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "purpose",
		Short: "Manage Purpose-Based Access Control (PBAC) compliance purposes and time-bounded grants",
	}
	cmd.AddCommand(
		newPurposeListCmd(stdout),
		newPurposeMyCmd(stdout),
		newPurposeUpsertCmd(stdout),
		newPurposeDeleteCmd(stdout),
		newPurposeGrantsCmd(stdout),
		newPurposeGrantCmd(stdout),
		newPurposeRevokeCmd(stdout, stderr),
	)
	return cmd
}

func newPurposeListCmd(stdout io.Writer) *cobra.Command {
	var iamURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all PBAC compliance purposes registered in the organization",
		RunE: func(cmd *cobra.Command, _ []string) error {
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/purposes"
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Purposes []struct {
					Code              string   `json:"code"`
					DisplayName       string   `json:"displayName"`
					Status            string   `json:"status"`
					AllowedOntologies []string `json:"allowedOntologies"`
					AllowedMarkings   []string `json:"allowedMarkings"`
				} `json:"purposes"`
			}
			_ = json.Unmarshal(raw, &out)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "CODE\tSTATUS\tONTOLOGIES\tMARKINGS\tNAME")
			for _, p := range out.Purposes {
				onts := "*"
				if len(p.AllowedOntologies) > 0 {
					onts = strings.Join(p.AllowedOntologies, ",")
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
					p.Code, p.Status, onts, strings.Join(p.AllowedMarkings, ","), p.DisplayName)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newPurposeMyCmd(stdout io.Writer) *cobra.Command {
	var iamURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "my",
		Short: "List PBAC compliance purposes currently authorized for the signed-in caller",
		RunE: func(cmd *cobra.Command, _ []string) error {
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/purposes/my"
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Codes            []string `json:"codes"`
				EmergencySession *struct {
					ID             string `json:"id"`
					IncidentTicket string `json:"incidentTicket"`
					ExpiresAt      string `json:"expiresAt"`
				} `json:"emergencySession"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Authorized Purposes: %s\n", strings.Join(out.Codes, ", "))
			if out.EmergencySession != nil {
				fmt.Fprintf(stdout, "Active Break-Glass : %s (ticket=%s, expiresAt=%s)\n",
					out.EmergencySession.ID, out.EmergencySession.IncidentTicket, out.EmergencySession.ExpiresAt)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newPurposeUpsertCmd(stdout io.Writer) *cobra.Command {
	var iamURL, code, displayName, description, status, actor, orgID string
	var ontologies, markings []string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "upsert",
		Short: "Create or update a PBAC compliance purpose definition",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(code) == "" {
				return fmt.Errorf("--code is required")
			}
			payload := map[string]any{
				"code":              strings.TrimSpace(code),
				"displayName":       strings.TrimSpace(displayName),
				"description":       strings.TrimSpace(description),
				"allowedOntologies": splitCSVFlags(ontologies),
				"allowedMarkings":   splitCSVFlags(markings),
				"status":            strings.TrimSpace(status),
			}
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/purposes"
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "Upserted compliance purpose %s\n", strings.TrimSpace(code))
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&code, "code", "", "Purpose code (e.g. CLINICAL_CARE, SAFETY_AUDIT)")
	cmd.Flags().StringVar(&displayName, "name", "", "Display name")
	cmd.Flags().StringVar(&description, "description", "", "Description")
	cmd.Flags().StringSliceVar(&ontologies, "ontology", nil, "Allowed ontology apiNames (repeatable or comma-separated)")
	cmd.Flags().StringSliceVar(&markings, "marking", nil, "Allowed markings (repeatable or comma-separated)")
	cmd.Flags().StringVar(&status, "status", "ACTIVE", "Status: ACTIVE|DISABLED")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newPurposeDeleteCmd(stdout io.Writer) *cobra.Command {
	var iamURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "delete <code>",
		Short: "Delete a PBAC compliance purpose definition",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			code := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/iam/purposes/%s", strings.TrimRight(iamURL, "/"), url.PathEscape(code))
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodDelete, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "Deleted compliance purpose %s\n", code)
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newPurposeGrantsCmd(stdout io.Writer) *cobra.Command {
	var iamURL, purposeCode, subjectID, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "grants",
		Short: "List PBAC compliance purpose grants in the organization",
		RunE: func(cmd *cobra.Command, _ []string) error {
			q := url.Values{}
			if strings.TrimSpace(purposeCode) != "" {
				q.Set("purposeCode", strings.TrimSpace(purposeCode))
			}
			if strings.TrimSpace(subjectID) != "" {
				q.Set("subjectId", strings.TrimSpace(subjectID))
			}
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/purpose-grants"
			if encoded := q.Encode(); encoded != "" {
				endpoint += "?" + encoded
			}
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Grants []struct {
					ID          string `json:"id"`
					PurposeCode string `json:"purposeCode"`
					SubjectType string `json:"subjectType"`
					SubjectID   string `json:"subjectId"`
					SubjectName string `json:"subjectName"`
					ExpiresAt   string `json:"expiresAt"`
					ApprovalRef string `json:"approvalRef"`
				} `json:"grants"`
			}
			_ = json.Unmarshal(raw, &out)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tPURPOSE\tSUBJECT\tEXPIRES_AT\tAPPROVAL_REF")
			for _, g := range out.Grants {
				sub := g.SubjectType + ":" + g.SubjectID
				if g.SubjectName != "" {
					sub += " (" + g.SubjectName + ")"
				}
				exp := g.ExpiresAt
				if exp == "" {
					exp = "never"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", g.ID, g.PurposeCode, sub, exp, g.ApprovalRef)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&purposeCode, "purpose", "", "Filter by purpose code")
	cmd.Flags().StringVar(&subjectID, "subject", "", "Filter by subject ID")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newPurposeGrantCmd(stdout io.Writer) *cobra.Command {
	var iamURL, purposeCode, subjectType, subjectID, expiresAt, approvalRef, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "grant",
		Short: "Grant a PBAC compliance purpose to a user or group",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(purposeCode) == "" || strings.TrimSpace(subjectID) == "" {
				return fmt.Errorf("--purpose and --subject are required")
			}
			payload := map[string]any{
				"purposeCode": strings.TrimSpace(purposeCode),
				"subjectType": strings.TrimSpace(subjectType),
				"subjectId":   strings.TrimSpace(subjectID),
				"approvalRef": strings.TrimSpace(approvalRef),
			}
			if strings.TrimSpace(expiresAt) != "" {
				payload["expiresAt"] = strings.TrimSpace(expiresAt)
			}
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/purpose-grants"
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Grant struct {
					ID string `json:"id"`
				} `json:"grant"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Granted purpose %s to %s:%s (grantId=%s)\n", purposeCode, subjectType, subjectID, out.Grant.ID)
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&purposeCode, "purpose", "", "Compliance purpose code")
	cmd.Flags().StringVar(&subjectType, "subject-type", "user", "Subject type: user|group")
	cmd.Flags().StringVar(&subjectID, "subject", "", "User ID/username or Group ID/name")
	cmd.Flags().StringVar(&expiresAt, "expires-at", "", "Optional RFC3339 expiration timestamp")
	cmd.Flags().StringVar(&approvalRef, "approval-ref", "", "Optional approval ticket reference")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newPurposeRevokeCmd(stdout, _ io.Writer) *cobra.Command {
	var iamURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "revoke <grantId>",
		Short: "Revoke a PBAC compliance purpose grant",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/iam/purpose-grants/%s", strings.TrimRight(iamURL, "/"), url.PathEscape(id))
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodDelete, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "Revoked purpose grant %s\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

// ---------- ontoctl emergency ----------

func newEmergencyCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "emergency",
		Short: "Operate Break-Glass time-bounded emergency access sessions and post-incident reviews",
	}
	cmd.AddCommand(
		newEmergencyListCmd(stdout),
		newEmergencyGetCmd(stdout),
		newEmergencyActivateCmd(stdout),
		newEmergencyRevokeCmd(stdout, stderr),
		newEmergencyReviewCmd(stdout),
	)
	return cmd
}

func newEmergencyListCmd(stdout io.Writer) *cobra.Command {
	var iamURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List Break-Glass emergency access sessions",
		RunE: func(cmd *cobra.Command, _ []string) error {
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/emergency-access"
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Sessions []struct {
					ID                string   `json:"id"`
					ResponderUsername string   `json:"responderUsername"`
					IncidentTicket    string   `json:"incidentTicket"`
					Status            string   `json:"status"`
					ExpiresAt         string   `json:"expiresAt"`
					GrantedRoles      []string `json:"grantedRoles"`
					GrantedPurposes   []string `json:"grantedPurposes"`
				} `json:"sessions"`
			}
			_ = json.Unmarshal(raw, &out)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tRESPONDER\tTICKET\tSTATUS\tEXPIRES_AT\tROLES\tPURPOSES")
			for _, s := range out.Sessions {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					s.ID, s.ResponderUsername, s.IncidentTicket, s.Status, s.ExpiresAt,
					strings.Join(s.GrantedRoles, ","), strings.Join(s.GrantedPurposes, ","))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newEmergencyGetCmd(stdout io.Writer) *cobra.Command {
	var iamURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "get <sessionId>",
		Short: "Inspect a Break-Glass emergency session and its audited read/action summary",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/iam/emergency-access/%s", strings.TrimRight(iamURL, "/"), url.PathEscape(id))
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Session struct {
					ID                string `json:"id"`
					ResponderUsername string `json:"responderUsername"`
					IncidentTicket    string `json:"incidentTicket"`
					Justification     string `json:"justification"`
					Status            string `json:"status"`
					ExpiresAt         string `json:"expiresAt"`
					ReviewerUsername  string `json:"reviewerUsername"`
				} `json:"session"`
				Audit struct {
					ReadEventCount   int `json:"readEventCount"`
					ActionEventCount int `json:"actionEventCount"`
				} `json:"audit"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Session %s [%s]\n  Responder : %s\n  Ticket    : %s\n  ExpiresAt : %s\n  Audited   : %d reads, %d actions\n",
				out.Session.ID, out.Session.Status, out.Session.ResponderUsername, out.Session.IncidentTicket,
				out.Session.ExpiresAt, out.Audit.ReadEventCount, out.Audit.ActionEventCount)
			if out.Session.ReviewerUsername != "" {
				fmt.Fprintf(stdout, "  ReviewedBy: %s\n", out.Session.ReviewerUsername)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newEmergencyActivateCmd(stdout io.Writer) *cobra.Command {
	var iamURL, ticket, justification, mfaCode, actor, orgID string
	var durationMinutes int
	var markings, roles, purposes []string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "activate",
		Short: "Activate a time-bounded Break-Glass emergency session (requires emergency_responder roster + MFA + ticket + >=12-char justification)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			payload := map[string]any{
				"incidentTicket":  strings.TrimSpace(ticket),
				"justification":   strings.TrimSpace(justification),
				"mfaCode":         strings.TrimSpace(mfaCode),
				"durationMinutes": durationMinutes,
				"grantedMarkings": splitCSVFlags(markings),
				"grantedRoles":    splitCSVFlags(roles),
				"grantedPurposes": splitCSVFlags(purposes),
			}
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/emergency-access/activate"
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Session struct {
					ID        string `json:"id"`
					ExpiresAt string `json:"expiresAt"`
				} `json:"session"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Activated Break-Glass session %s (expiresAt=%s)\n", out.Session.ID, out.Session.ExpiresAt)
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&ticket, "ticket", "", "Incident ticket reference (required)")
	cmd.Flags().StringVar(&justification, "justification", "", "Emergency justification (>=12 characters, required)")
	cmd.Flags().StringVar(&mfaCode, "mfa-code", "", "Current 6-digit TOTP or recovery code (required)")
	cmd.Flags().IntVar(&durationMinutes, "duration", 30, "Duration in minutes (15..120)")
	cmd.Flags().StringSliceVar(&markings, "marking", nil, "Temporary markings to grant")
	cmd.Flags().StringSliceVar(&roles, "role", nil, "Temporary roles to grant")
	cmd.Flags().StringSliceVar(&purposes, "purpose", nil, "Temporary compliance purposes to grant")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newEmergencyRevokeCmd(stdout, _ io.Writer) *cobra.Command {
	var iamURL, reason, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "revoke <sessionId>",
		Short: "Immediately revoke (kill-switch) an active Break-Glass emergency session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/iam/emergency-access/%s/revoke", strings.TrimRight(iamURL, "/"), url.PathEscape(id))
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodPost, endpoint, map[string]any{"reason": strings.TrimSpace(reason)}, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "Revoked Break-Glass session %s\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&reason, "reason", "", "Revocation reason")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newEmergencyReviewCmd(stdout io.Writer) *cobra.Command {
	var iamURL, note, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "review <sessionId>",
		Short: "Sign off mandatory post-incident review for an expired or revoked Break-Glass session (second security admin required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/iam/emergency-access/%s/review", strings.TrimRight(iamURL, "/"), url.PathEscape(id))
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodPost, endpoint, map[string]any{"reviewNote": strings.TrimSpace(note)}, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "Completed post-incident review for Break-Glass session %s\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&note, "note", "", "Post-incident audit review note (>=12 characters, required)")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

// ---------- ontoctl recert ----------

func newRecertCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recert",
		Short: "Operate periodic access recertification campaigns (including PBAC PURPOSE_GRANT items)",
	}
	cmd.AddCommand(
		newRecertListCmd(stdout),
		newRecertGetCmd(stdout),
		newRecertCreateCmd(stdout),
		newRecertDecideCmd(stdout),
		newRecertSealCmd(stdout, stderr),
	)
	return cmd
}

func newRecertListCmd(stdout io.Writer) *cobra.Command {
	var iamURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List access recertification campaigns",
		RunE: func(cmd *cobra.Command, _ []string) error {
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/access-reviews/campaigns"
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Campaigns []struct {
					ID           string `json:"id"`
					Name         string `json:"name"`
					ScopeKind    string `json:"scopeKind"`
					Status       string `json:"status"`
					TotalItems   int    `json:"totalItems"`
					PendingItems int    `json:"pendingItems"`
				} `json:"campaigns"`
			}
			_ = json.Unmarshal(raw, &out)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tSCOPE\tSTATUS\tPENDING/TOTAL\tNAME")
			for _, c := range out.Campaigns {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%d/%d\t%s\n", c.ID, c.ScopeKind, c.Status, c.PendingItems, c.TotalItems, c.Name)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newRecertGetCmd(stdout io.Writer) *cobra.Command {
	var iamURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "get <campaignId>",
		Short: "Inspect an access recertification campaign and its review items",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/iam/access-reviews/campaigns/%s", strings.TrimRight(iamURL, "/"), url.PathEscape(id))
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Campaign struct {
					ID        string `json:"id"`
					Name      string `json:"name"`
					ScopeKind string `json:"scopeKind"`
					Status    string `json:"status"`
				} `json:"campaign"`
				Items []struct {
					ID          string `json:"id"`
					GrantKind   string `json:"grantKind"`
					TargetLabel string `json:"targetLabel"`
					SubjectType string `json:"subjectType"`
					SubjectID   string `json:"subjectId"`
					Decision    string `json:"decision"`
				} `json:"items"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Campaign %s [%s / %s]: %s\n", out.Campaign.ID, out.Campaign.ScopeKind, out.Campaign.Status, out.Campaign.Name)
			tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ITEM_ID\tGRANT_KIND\tTARGET\tSUBJECT\tDECISION")
			for _, it := range out.Items {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s:%s\t%s\n", it.ID, it.GrantKind, it.TargetLabel, it.SubjectType, it.SubjectID, it.Decision)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newRecertCreateCmd(stdout io.Writer) *cobra.Command {
	var iamURL, name, titleAlias, description, scopeKind, scopeTarget, dueAt, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new access recertification campaign (scope: ALL_HIGH_SENSITIVITY|ROLE|MARKING|GROUP|CIPHER_LICENSE|PURPOSE_GRANT)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			campName := strings.TrimSpace(name)
			if campName == "" {
				campName = strings.TrimSpace(titleAlias)
			}
			if campName == "" {
				return fmt.Errorf("--name is required")
			}
			payload := map[string]any{
				"name":      campName,
				"scopeKind": strings.TrimSpace(scopeKind),
			}
			if strings.TrimSpace(description) != "" {
				payload["description"] = strings.TrimSpace(description)
			}
			if strings.TrimSpace(scopeTarget) != "" {
				payload["scopeTarget"] = strings.TrimSpace(scopeTarget)
			}
			if strings.TrimSpace(dueAt) != "" {
				payload["dueAt"] = strings.TrimSpace(dueAt)
			}
			endpoint := strings.TrimRight(iamURL, "/") + "/api/v1/iam/access-reviews/campaigns"
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				Campaign struct {
					ID         string `json:"id"`
					TotalItems int    `json:"totalItems"`
				} `json:"campaign"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Created recertification campaign %s (%d items)\n", out.Campaign.ID, out.Campaign.TotalItems)
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&name, "name", "", "Campaign name")
	cmd.Flags().StringVar(&titleAlias, "title", "", "Alias for --name")
	cmd.Flags().StringVar(&description, "description", "", "Optional campaign description")
	cmd.Flags().StringVar(&scopeKind, "scope", "ALL_HIGH_SENSITIVITY", "Scope kind: ALL_HIGH_SENSITIVITY|ROLE|MARKING|GROUP|CIPHER_LICENSE|PURPOSE_GRANT")
	cmd.Flags().StringVar(&scopeTarget, "target", "", "Optional scope target filter")
	cmd.Flags().StringVar(&dueAt, "due-at", "", "Optional RFC3339 due timestamp")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newRecertDecideCmd(stdout io.Writer) *cobra.Command {
	var iamURL, decision, note, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "decide <campaignId> <itemId>",
		Short: "Certify (KEEP) or revoke (REVOKE) one access recertification item",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			campID := strings.TrimSpace(args[0])
			itemID := strings.TrimSpace(args[1])
			endpoint := fmt.Sprintf("%s/api/v1/iam/access-reviews/campaigns/%s/items/%s/decide",
				strings.TrimRight(iamURL, "/"), url.PathEscape(campID), url.PathEscape(itemID))
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodPost, endpoint, map[string]any{
				"decision": strings.ToUpper(strings.TrimSpace(decision)),
				"note":     strings.TrimSpace(note),
			}, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "Recorded decision %s on item %s\n", strings.ToUpper(strings.TrimSpace(decision)), itemID)
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&decision, "decision", "KEEP", "Decision: KEEP|REVOKE")
	cmd.Flags().StringVar(&note, "note", "", "Reviewer rationale note")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}

func newRecertSealCmd(stdout, _ io.Writer) *cobra.Command {
	var iamURL, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "seal <campaignId>",
		Short: "Atomically execute all REVOKE decisions and seal the campaign with a tamper-evident receipt",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			campID := strings.TrimSpace(args[0])
			endpoint := fmt.Sprintf("%s/api/v1/iam/access-reviews/campaigns/%s/seal",
				strings.TrimRight(iamURL, "/"), url.PathEscape(campID))
			raw, err := callIAMJSON(cmd.Context(), timeout, http.MethodPost, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "Sealed recertification campaign %s\n", campID)
			return nil
		},
	}
	cmd.Flags().StringVar(&iamURL, "iam-url", envOrDefault("ONTO_IAM_URL", "http://localhost:8087"), "IAM Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "Request timeout")
	return cmd
}
