package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/tenant"
)

func newImportCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		actionURL     string
		ontology      string
		actionType    string
		filePath      string
		sheet         string
		headerRow     int
		mappingJSON   string
		defaultsJSON  string
		chunkSize     int
		scenarioID    string
		purpose       string
		actor         string
		groups        string
		orgID         string
		wait          bool
		pollInterval  time.Duration
		errorsOutPath string
		asJSON        bool
		timeout       time.Duration
	)
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Stream a CSV or XLSX file (up to 64 MiB / 100,000 rows) into an asynchronous bulk import job",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(actionURL) == "" {
				return fmt.Errorf("--action-url is required (or set $ONTO_ACTION_URL)")
			}
			if strings.TrimSpace(ontology) == "" {
				return fmt.Errorf("--ontology is required")
			}
			if strings.TrimSpace(actionType) == "" {
				return fmt.Errorf("--action is required")
			}
			if strings.TrimSpace(filePath) == "" {
				return fmt.Errorf("--file is required")
			}

			job, rawResp, err := uploadStreamingImportJob(
				cmd.Context(), timeout, strings.TrimRight(actionURL, "/"),
				strings.TrimSpace(ontology), strings.TrimSpace(actionType), strings.TrimSpace(filePath),
				importUploadOpts{
					Sheet:      strings.TrimSpace(sheet),
					HeaderRow:  headerRow,
					Mapping:    strings.TrimSpace(mappingJSON),
					Defaults:   strings.TrimSpace(defaultsJSON),
					ChunkSize:  chunkSize,
					ScenarioID: strings.TrimSpace(scenarioID),
					Purpose:    strings.TrimSpace(purpose),
					Actor:      strings.TrimSpace(actor),
					Groups:     strings.TrimSpace(groups),
					OrgID:      strings.TrimSpace(orgID),
				},
			)
			if err != nil {
				return err
			}

			if wait {
				for job.Status == action.ActionJobStatusQueued || job.Status == action.ActionJobStatusRunning {
					select {
					case <-cmd.Context().Done():
						return cmd.Context().Err()
					case <-time.After(pollInterval):
					}
					statusURL := fmt.Sprintf("%s/api/v1/ontologies/%s/actions/jobs/%s",
						strings.TrimRight(actionURL, "/"), url.PathEscape(ontology), url.PathEscape(job.ID))
					b, err := callServiceJSONWithHeaders(cmd.Context(), timeout, http.MethodGet, statusURL, nil, actor, groups, orgID, scenarioID, purpose)
					if err != nil {
						return err
					}
					rawResp = b
					var latest action.ActionJob
					if err := json.Unmarshal(b, &latest); err != nil {
						return fmt.Errorf("decode job status: %w", err)
					}
					job = &latest
				}
				if strings.TrimSpace(errorsOutPath) != "" && job.FailedItems > 0 {
					errURL := fmt.Sprintf("%s/api/v1/ontologies/%s/actions/jobs/%s/errors.csv",
						strings.TrimRight(actionURL, "/"), url.PathEscape(ontology), url.PathEscape(job.ID))
					csvBytes, err := callServiceJSONWithHeaders(cmd.Context(), timeout, http.MethodGet, errURL, nil, actor, groups, orgID, scenarioID, purpose)
					if err != nil {
						return fmt.Errorf("download errors.csv: %w", err)
					}
					if err := os.WriteFile(strings.TrimSpace(errorsOutPath), csvBytes, 0o644); err != nil {
						return fmt.Errorf("write --errors-out: %w", err)
					}
					fmt.Fprintf(stderr, "wrote %d failed row(s) to %s\n", job.FailedItems, errorsOutPath)
				}
			}

			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(rawResp), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "job=%s action=%s status=%s total=%d processed=%d succeeded=%d failed=%d chunkSize=%d",
				job.ID, job.ActionType, job.Status, job.TotalItems, job.ProcessedItems, job.SucceededItems, job.FailedItems, job.ChunkSize)
			if job.ScenarioID != "" {
				fmt.Fprintf(stdout, " scenario=%s", job.ScenarioID)
			}
			fmt.Fprintln(stdout)
			return nil
		},
	}

	cmd.Flags().StringVar(&actionURL, "action-url", os.Getenv("ONTO_ACTION_URL"), "Action Service base URL (or $ONTO_ACTION_URL)")
	cmd.Flags().StringVar(&ontology, "ontology", "", "target ontology apiName")
	cmd.Flags().StringVar(&actionType, "action", "", "target ActionType apiName")
	cmd.Flags().StringVar(&filePath, "file", "", "path to .csv or .xlsx file (up to 64 MiB / 100,000 rows)")
	cmd.Flags().StringVar(&sheet, "sheet", "", "Excel worksheet name (defaults to first sheet)")
	cmd.Flags().IntVar(&headerRow, "header-row", 1, "1-based header row index")
	cmd.Flags().StringVar(&mappingJSON, "mapping", "", "JSON object mapping source column headers to action parameters")
	cmd.Flags().StringVar(&defaultsJSON, "defaults", "", "JSON object of default parameter values")
	cmd.Flags().IntVar(&chunkSize, "chunk-size", action.DefaultImportJobChunkSize, "rows processed per checkpointed chunk (1..1000)")
	cmd.Flags().StringVar(&scenarioID, "scenario", "", "optional CoW Scenario ID (X-Onto-Scenario)")
	cmd.Flags().StringVar(&purpose, "purpose", "", "optional PBAC compliance purpose code (X-Onto-Purpose)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID (X-Org-Id)")
	cmd.Flags().BoolVar(&wait, "wait", false, "poll until the import job reaches a terminal state")
	cmd.Flags().DurationVar(&pollInterval, "poll-interval", 500*time.Millisecond, "polling interval when --wait is enabled")
	cmd.Flags().StringVar(&errorsOutPath, "errors-out", "", "path to write re-uploadable errors.csv when --wait finishes with failed rows")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "HTTP upload and polling timeout")
	return cmd
}

type importUploadOpts struct {
	Sheet      string
	HeaderRow  int
	Mapping    string
	Defaults   string
	ChunkSize  int
	ScenarioID string
	Purpose    string
	Actor      string
	Groups     string
	OrgID      string
}

func uploadStreamingImportJob(
	ctx context.Context,
	timeout time.Duration,
	actionBase, ontology, actionType, filePath string,
	opts importUploadOpts,
) (*action.ActionJob, []byte, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, nil, fmt.Errorf("open --file %q: %w", filePath, err)
	}
	defer f.Close()

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		defer pw.Close()
		writeField := func(k, v string) error {
			if v == "" {
				return nil
			}
			return mw.WriteField(k, v)
		}
		if err := writeField("sheet", opts.Sheet); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if opts.HeaderRow > 0 {
			if err := writeField("headerRow", strconv.Itoa(opts.HeaderRow)); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
		if err := writeField("columnMapping", opts.Mapping); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if err := writeField("defaults", opts.Defaults); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if opts.ChunkSize > 0 {
			if err := writeField("chunkSize", strconv.Itoa(opts.ChunkSize)); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
		}
		part, err := mw.CreateFormFile("file", filepath.Base(filePath))
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, f); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if err := mw.Close(); err != nil {
			_ = pw.CloseWithError(err)
		}
	}()

	endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actions/%s/import/jobs",
		actionBase, url.PathEscape(ontology), url.PathEscape(actionType))
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, endpoint, pr)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	applyCLIRequestHeaders(req, opts.Actor, opts.Groups, opts.OrgID, opts.ScenarioID, opts.Purpose)

	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return nil, body, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var job action.ActionJob
	if err := json.Unmarshal(body, &job); err != nil {
		return nil, body, fmt.Errorf("decode import job response: %w", err)
	}
	return &job, body, nil
}

func callServiceJSONWithHeaders(
	ctx context.Context,
	timeout time.Duration,
	method, endpoint string,
	payload []byte,
	actor, groups, orgID, scenarioID, purpose string,
) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if len(payload) > 0 {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(cctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	if len(payload) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	applyCLIRequestHeaders(req, actor, groups, orgID, scenarioID, purpose)
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func applyCLIRequestHeaders(req *http.Request, actor, groups, orgID, scenarioID, purpose string) {
	if actor != "" {
		req.Header.Set("X-Actor", actor)
	}
	if groups != "" {
		req.Header.Set("X-Actor-Groups", groups)
	}
	if orgID != "" {
		req.Header.Set(tenant.OrgHeader, orgID)
	}
	if scenarioID != "" {
		req.Header.Set(action.ScenarioHeader, scenarioID)
	}
	if purpose != "" {
		req.Header.Set("X-Onto-Purpose", purpose)
	}
	if tok := strings.TrimSpace(os.Getenv("ONTO_AUTH_TOKEN")); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
}
