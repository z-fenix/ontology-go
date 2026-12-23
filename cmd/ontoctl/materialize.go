package main

import (
	"bytes"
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

	"github.com/acme/ontology/internal/pipeline"
)

func newMaterializeCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "materialize",
		Short: "Manage Ontology -> Apache Iceberg Materializations and declarative Object TTL archives",
	}
	cmd.AddCommand(
		newMaterializeListCmd(stdout, stderr),
		newMaterializeCreateCmd(stdout, stderr),
		newMaterializeRunCmd(stdout, stderr),
		newMaterializeRunsCmd(stdout, stderr),
		newMaterializeTTLRunCmd(stdout, stderr),
	)
	return cmd
}

func newMaterializeListCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "list <ontology>",
		Short: "List Ontology -> Iceberg materialization jobs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/materializations",
				strings.TrimRight(omsURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := callOMS(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID, stderr)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var wrap struct {
				Materializations []pipeline.MaterializationJob `json:"materializations"`
			}
			_ = json.Unmarshal(raw, &wrap)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tOBJECT TYPE\tDATASET\tMODE\tSTATUS\tLAST SNAPSHOT\tROWS")
			for _, j := range wrap.Materializations {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%d\n",
					j.ID, j.ObjectType, j.DatasetName, j.Mode, j.Status, j.LastSnapshotID, j.LastRowCount)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newMaterializeCreateCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL            string
		objectType        string
		datasetName       string
		mode              string
		scheduleCron      string
		includeSensitive  bool
		includeSystemCols bool
		actor             string
		orgID             string
		asJSON            bool
		timeout           time.Duration
	)
	cmd := &cobra.Command{
		Use:   "create <ontology>",
		Short: "Create or update an Ontology -> Iceberg materialization job",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			if strings.TrimSpace(objectType) == "" || strings.TrimSpace(datasetName) == "" {
				return fmt.Errorf("--object-type and --dataset are required")
			}
			payload, _ := json.Marshal(map[string]any{
				"objectType":        objectType,
				"datasetName":       datasetName,
				"mode":              strings.ToUpper(strings.TrimSpace(mode)),
				"scheduleCron":      strings.TrimSpace(scheduleCron),
				"includeSensitive":  includeSensitive,
				"includeSystemCols": includeSystemCols,
				"status":            "ACTIVE",
			})
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/materializations",
				strings.TrimRight(omsURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			raw, err := callOMS(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, orgID, stderr)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var saved pipeline.MaterializationJob
			_ = json.Unmarshal(raw, &saved)
			fmt.Fprintf(stdout, "materialization %s configured: %s -> %s (%s)\n",
				saved.ID, saved.ObjectType, saved.DatasetName, saved.Mode)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&objectType, "object-type", "", "source ObjectType apiName")
	cmd.Flags().StringVar(&datasetName, "dataset", "", "target Apache Iceberg dataset name")
	cmd.Flags().StringVar(&mode, "mode", "INCREMENTAL", "materialization mode: FULL or INCREMENTAL")
	cmd.Flags().StringVar(&scheduleCron, "schedule", "", "optional UTC cron schedule (e.g. '0 * * * *')")
	cmd.Flags().BoolVar(&includeSensitive, "include-sensitive", false, "explicitly include CONFIDENTIAL/RESTRICTED/visibleToRelation columns")
	cmd.Flags().BoolVar(&includeSystemCols, "include-system-cols", true, "include _version, _updated_at, _deleted, _markings columns")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newMaterializeRunCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "run <ontology> <jobId>",
		Short: "Trigger an immediate Ontology -> Iceberg materialization run",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/materializations/%s/run",
				strings.TrimRight(omsURL, "/"), url.PathEscape(strings.TrimSpace(args[0])), url.PathEscape(strings.TrimSpace(args[1])))
			raw, err := callOMS(cmd.Context(), timeout, http.MethodPost, endpoint, []byte(`{}`), actor, orgID, stderr)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var run pipeline.MaterializationRun
			_ = json.Unmarshal(raw, &run)
			fmt.Fprintf(stdout, "run %s %s: exported=%d snapshot=%d markings=%v\n",
				run.ID, run.Status, run.ExportedRows, run.SnapshotID, run.MarkingsInherited)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "HTTP timeout")
	return cmd
}

func newMaterializeRunsCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL     string
		objectType string
		kind       string
		limit      int
		actor      string
		orgID      string
		asJSON     bool
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "runs <ontology>",
		Short: "List materialization and TTL cold-archive execution receipts",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			qs := url.Values{}
			if objectType != "" {
				qs.Set("objectType", objectType)
			}
			if kind != "" {
				qs.Set("kind", kind)
			}
			if limit > 0 {
				qs.Set("limit", fmt.Sprintf("%d", limit))
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/materializations/runs",
				strings.TrimRight(omsURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			if enc := qs.Encode(); enc != "" {
				endpoint += "?" + enc
			}
			raw, err := callOMS(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, orgID, stderr)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var wrap struct {
				Runs []pipeline.MaterializationRun `json:"runs"`
			}
			_ = json.Unmarshal(raw, &wrap)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "RUN ID\tKIND\tOBJECT TYPE\tDATASET\tSTATUS\tSNAPSHOT\tEXPORTED\tPRUNED\tSKIPPED(REF/ACT)")
			for _, r := range wrap.Runs {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t%d\t%d/%d\n",
					r.ID, r.Kind, r.ObjectType, r.DatasetName, r.Status,
					r.SnapshotID, r.ExportedRows, r.PrunedRows, r.SkippedReferencedRows, r.SkippedActiveRows)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&objectType, "object-type", "", "filter by ObjectType apiName")
	cmd.Flags().StringVar(&kind, "kind", "", "filter by kind (MATERIALIZE|TTL_ARCHIVE)")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum runs to return")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "HTTP timeout")
	return cmd
}

func newMaterializeTTLRunCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "ttl-run <ontology> <objectType>",
		Short: "Trigger declarative Object TTL cold-archiving to Iceberg and verified hot-table pruning",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/objectTypes/%s/ttl-archive/run",
				strings.TrimRight(omsURL, "/"), url.PathEscape(strings.TrimSpace(args[0])), url.PathEscape(strings.TrimSpace(args[1])))
			raw, err := callOMS(cmd.Context(), timeout, http.MethodPost, endpoint, []byte(`{}`), actor, orgID, stderr)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var run pipeline.MaterializationRun
			_ = json.Unmarshal(raw, &run)
			fmt.Fprintf(stdout, "ttl-archive %s %s: exported=%d pruned=%d skippedRef=%d skippedActive=%d snapshot=%d\n",
				run.ID, run.Status, run.ExportedRows, run.PrunedRows, run.SkippedReferencedRows, run.SkippedActiveRows, run.SnapshotID)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output raw JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "HTTP timeout")
	return cmd
}
