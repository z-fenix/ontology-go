package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"
)

type cliMigrationBackfillJob struct {
	ID                string `json:"id"`
	Ontology          string `json:"ontology"`
	OntologyVersion   int64  `json:"ontologyVersion"`
	ObjectType        string `json:"objectType"`
	Property          string `json:"property"`
	Mode              string `json:"mode"`
	Status            string `json:"status"`
	TotalEstimated    int64  `json:"totalEstimated"`
	ProcessedRows     int64  `json:"processedRows"`
	SkippedEditedRows int64  `json:"skippedEditedRows"`
	LastPK            string `json:"lastPk"`
	LastError         string `json:"lastError"`
}

func newMigrationsCmd(out, _ io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:   "migrations",
		Short: "Inspect and resume online schema migration backfill jobs",
	}

	var (
		omsURL   string
		ontology string
		token    string
		actor    string
		resumeID string
		asJSON   bool
	)
	statusCmd := &cobra.Command{
		Use:   "backfill-status",
		Short: "List batched migration backfill jobs or resume a failed job",
		RunE: func(_ *cobra.Command, _ []string) error {
			if strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--ontology is required")
			}
			base := strings.TrimRight(omsURL, "/")
			if strings.TrimSpace(resumeID) != "" {
				endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/migrations/backfills/%s/resume",
					base, url.PathEscape(ontology), url.PathEscape(resumeID))
				raw, err := doOMSRequest(http.MethodPost, endpoint, token, actor)
				if err != nil {
					return err
				}
				if asJSON {
					fmt.Fprintln(out, string(raw))
					return nil
				}
				var resp struct {
					Job cliMigrationBackfillJob `json:"job"`
				}
				if err := json.Unmarshal(raw, &resp); err != nil {
					return err
				}
				fmt.Fprintf(out, "Resumed backfill job %s (%s.%s) -> status=%s lastPk=%q processed=%d skippedEdited=%d\n",
					resp.Job.ID, resp.Job.ObjectType, resp.Job.Property, resp.Job.Status, resp.Job.LastPK, resp.Job.ProcessedRows, resp.Job.SkippedEditedRows)
				return nil
			}

			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/migrations/backfills", base, url.PathEscape(ontology))
			raw, err := doOMSRequest(http.MethodGet, endpoint, token, actor)
			if err != nil {
				return err
			}
			if asJSON {
				fmt.Fprintln(out, string(raw))
				return nil
			}
			var resp struct {
				Jobs []cliMigrationBackfillJob `json:"jobs"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return err
			}
			if len(resp.Jobs) == 0 {
				fmt.Fprintf(out, "No migration backfill jobs for ontology %q\n", ontology)
				return nil
			}
			for _, j := range resp.Jobs {
				line := fmt.Sprintf("%-14s %-10s v%-3d %s.%s [%s] processed=%d/%d skippedEdited=%d lastPk=%q",
					j.ID, j.Status, j.OntologyVersion, j.ObjectType, j.Property, j.Mode,
					j.ProcessedRows, j.TotalEstimated, j.SkippedEditedRows, j.LastPK)
				if j.LastError != "" {
					line += " err=" + j.LastError
				}
				fmt.Fprintln(out, line)
			}
			return nil
		},
	}
	statusCmd.Flags().StringVar(&omsURL, "oms", envOrDefault("ONTO_OMS_URL", "http://localhost:8080"), "OMS base URL")
	statusCmd.Flags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", "mro"), "Ontology apiName")
	statusCmd.Flags().StringVar(&token, "token", envOrDefault("ONTO_TOKEN", ""), "Bearer token")
	statusCmd.Flags().StringVar(&actor, "actor", envOrDefault("ONTO_ACTOR", "alice"), "Actor header when no bearer token is set")
	statusCmd.Flags().StringVar(&resumeID, "resume", "", "Resume a FAILED migration backfill job by ID")
	statusCmd.Flags().BoolVar(&asJSON, "json", false, "Print raw JSON response")

	root.AddCommand(statusCmd)
	return root
}

func doOMSRequest(method, endpoint, token, actor string) ([]byte, error) {
	req, err := http.NewRequest(method, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	} else if strings.TrimSpace(actor) != "" {
		req.Header.Set("X-Actor", strings.TrimSpace(actor))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}
