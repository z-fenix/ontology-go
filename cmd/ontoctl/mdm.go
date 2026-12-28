package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/tenant"
)

func newMDMCmd(stdout, _ io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mdm",
		Short: "Run scalable master data entity resolution scans, triage queues, dismissals, and survivorship merge previews",
	}
	cmd.AddCommand(
		newMDMScanCmd(stdout),
		newMDMCandidatesCmd(stdout),
		newMDMDismissCmd(stdout),
		newMDMPreviewCmd(stdout),
	)
	return cmd
}

func newMDMScanCmd(stdout io.Writer) *cobra.Command {
	var queryURL, ontology, actor, orgID string
	var maxObjects int
	var minScore float64
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "scan <objectType>",
		Short: "Trigger SQL-blocked incremental duplicate scan and update candidate triage ledger",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			typ := strings.TrimSpace(args[0])
			payload := map[string]any{}
			if maxObjects > 0 {
				payload["maxObjects"] = maxObjects
			}
			if minScore > 0 {
				payload["minScore"] = minScore
			}
			raw, err := mdmCall(cmd.Context(), timeout, http.MethodPost,
				fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/duplicates/scan",
					strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(ontology)), url.PathEscape(typ)),
				payload, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ObjectType              string  `json:"objectType"`
				Threshold               float64 `json:"threshold"`
				ScannedObjects          int     `json:"scannedObjects"`
				CandidatePairsEvaluated int     `json:"candidatePairsEvaluated"`
				MatchedPairs            int     `json:"matchedPairs"`
				NewlyCreated            int     `json:"newlyCreated"`
				Reactivated             int     `json:"reactivated"`
				SuppressedDismissed     int     `json:"suppressedDismissed"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "MDM Scan %s (threshold=%.2f): scanned=%d evaluated=%d matched=%d created=%d reactivated=%d suppressed=%d\n",
				out.ObjectType, out.Threshold, out.ScannedObjects, out.CandidatePairsEvaluated,
				out.MatchedPairs, out.NewlyCreated, out.Reactivated, out.SuppressedDismissed)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query-url", envOrDefault("ONTO_QUERY_URL", "http://localhost:8082"), "Query Service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", "mro"), "Ontology apiName")
	cmd.Flags().IntVar(&maxObjects, "max-objects", 100000, "Maximum active objects to scan")
	cmd.Flags().Float64Var(&minScore, "min-score", 0, "Optional similarity threshold override in (0, 1]")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "HTTP request timeout")
	return cmd
}

func newMDMCandidatesCmd(stdout io.Writer) *cobra.Command {
	var queryURL, ontology, status, actor, orgID string
	var minScore float64
	var limit, offset int
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "candidates <objectType>",
		Short: "List security-trimmed duplicate candidate triage queue",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			typ := strings.TrimSpace(args[0])
			vals := url.Values{}
			if strings.TrimSpace(status) != "" {
				vals.Set("status", strings.TrimSpace(status))
			}
			if minScore > 0 {
				vals.Set("minScore", strconv.FormatFloat(minScore, 'f', -1, 64))
			}
			if limit > 0 {
				vals.Set("limit", strconv.Itoa(limit))
			}
			if offset > 0 {
				vals.Set("offset", strconv.Itoa(offset))
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/duplicates/candidates",
				strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(ontology)), url.PathEscape(typ))
			if enc := vals.Encode(); enc != "" {
				endpoint += "?" + enc
			}
			raw, err := mdmCall(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ObjectType string `json:"objectType"`
				Status     string `json:"status"`
				Candidates []struct {
					Left struct {
						PK string `json:"pk"`
					} `json:"left"`
					Right struct {
						PK string `json:"pk"`
					} `json:"right"`
					Score  float64 `json:"score"`
					Status string  `json:"status"`
				} `json:"candidates"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "MDM Candidates %s [%s]: %d pair(s)\n", out.ObjectType, out.Status, len(out.Candidates))
			for _, c := range out.Candidates {
				fmt.Fprintf(stdout, "  %s <-> %s  score=%.4f  status=%s\n", c.Left.PK, c.Right.PK, c.Score, c.Status)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query-url", envOrDefault("ONTO_QUERY_URL", "http://localhost:8082"), "Query Service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", "mro"), "Ontology apiName")
	cmd.Flags().StringVar(&status, "status", "PENDING_REVIEW", "Candidate status filter (PENDING_REVIEW|DISMISSED|MERGED|ALL)")
	cmd.Flags().Float64Var(&minScore, "min-score", 0, "Optional minimum score filter")
	cmd.Flags().IntVar(&limit, "limit", 50, "Page size (1..200)")
	cmd.Flags().IntVar(&offset, "offset", 0, "Offset into candidate queue")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newMDMDismissCmd(stdout io.Writer) *cobra.Command {
	var queryURL, ontology, leftPK, rightPK, reason, actor, orgID string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "dismiss <objectType>",
		Short: "Dismiss a duplicate candidate pair and lock its pair_fingerprint",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			typ := strings.TrimSpace(args[0])
			if strings.TrimSpace(leftPK) == "" || strings.TrimSpace(rightPK) == "" {
				return fmt.Errorf("--left and --right are required")
			}
			payload := map[string]any{
				"leftPk":  strings.TrimSpace(leftPK),
				"rightPk": strings.TrimSpace(rightPK),
			}
			if strings.TrimSpace(reason) != "" {
				payload["reason"] = strings.TrimSpace(reason)
			}
			raw, err := mdmCall(cmd.Context(), timeout, http.MethodPost,
				fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/duplicates/candidates/dismiss",
					strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(ontology)), url.PathEscape(typ)),
				payload, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				LeftPK          string `json:"leftPk"`
				RightPK         string `json:"rightPk"`
				Status          string `json:"status"`
				PairFingerprint string `json:"pairFingerprint"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "Dismissed %s <-> %s (%s) fingerprint=%s\n", out.LeftPK, out.RightPK, out.Status, out.PairFingerprint)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query-url", envOrDefault("ONTO_QUERY_URL", "http://localhost:8082"), "Query Service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", "mro"), "Ontology apiName")
	cmd.Flags().StringVar(&leftPK, "left", "", "First object primary key")
	cmd.Flags().StringVar(&rightPK, "right", "", "Second object primary key")
	cmd.Flags().StringVar(&reason, "reason", "", "Optional dismissal reason")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func newMDMPreviewCmd(stdout io.Writer) *cobra.Command {
	var queryURL, ontology, targetPK, actor, orgID string
	var sourcePKs []string
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "preview <objectType>",
		Short: "Preview entity merge survivorship decisions without writing",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			typ := strings.TrimSpace(args[0])
			if strings.TrimSpace(targetPK) == "" || len(sourcePKs) == 0 {
				return fmt.Errorf("--target and at least one --source are required")
			}
			payload := map[string]any{
				"targetPk":  strings.TrimSpace(targetPK),
				"sourcePks": sourcePKs,
			}
			raw, err := mdmCall(cmd.Context(), timeout, http.MethodPost,
				fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/duplicates/preview-merge",
					strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(ontology)), url.PathEscape(typ)),
				payload, actor, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var out struct {
				ObjectType string `json:"objectType"`
				Fields     []struct {
					Property      string `json:"property"`
					Strategy      string `json:"strategy"`
					WinnerPK      string `json:"winnerPk"`
					ResolvedValue any    `json:"resolvedValue"`
					Redacted      bool   `json:"redacted"`
					Cipher        bool   `json:"cipher"`
					Explanation   string `json:"explanation"`
				} `json:"fields"`
			}
			_ = json.Unmarshal(raw, &out)
			fmt.Fprintf(stdout, "MDM Merge Preview %s target=%s sources=%s\n", out.ObjectType, targetPK, strings.Join(sourcePKs, ","))
			for _, f := range out.Fields {
				val := fmt.Sprint(f.ResolvedValue)
				if f.Redacted {
					val = "<redacted>"
				}
				fmt.Fprintf(stdout, "  %-20s [%-24s] winner=%-12s value=%s (%s)\n", f.Property, f.Strategy, f.WinnerPK, val, f.Explanation)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query-url", envOrDefault("ONTO_QUERY_URL", "http://localhost:8082"), "Query Service base URL")
	cmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", "mro"), "Ontology apiName")
	cmd.Flags().StringVar(&targetPK, "target", "", "Surviving master target primary key")
	cmd.Flags().StringArrayVar(&sourcePKs, "source", nil, "Duplicate source primary key (repeatable)")
	cmd.Flags().StringVar(&actor, "actor", "", "Actor header when using development auth")
	cmd.Flags().StringVar(&orgID, "org", "", "Organization ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP request timeout")
	return cmd
}

func mdmCall(ctx context.Context, timeout time.Duration, method, endpoint string, payload any, actor, orgID string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if payload != nil {
		raw, _ := json.Marshal(payload)
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	if payload != nil {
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
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mdm request failed (%s): %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}
