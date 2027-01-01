package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/spec"
)

type indexStatus struct {
	Name          string            `json:"name"`
	ObjectType    string            `json:"objectType"`
	Fields        []spec.IndexField `json:"fields"`
	Status        string            `json:"status"`
	Attempts      int               `json:"attempts"`
	Error         string            `json:"error"`
	NextAttemptAt *time.Time        `json:"nextAttemptAt"`
	Progress      *struct {
		Phase string `json:"phase"`
		Unit  string `json:"unit"`
		Done  int64  `json:"done"`
		Total int64  `json:"total"`
	} `json:"progress"`
}

// detail says how far a running build is, or why the last one failed.
func (st indexStatus) detail() string {
	var parts []string
	if p := st.Progress; p != nil {
		parts = append(parts, p.Phase)
		if p.Total > 0 {
			parts = append(parts, fmt.Sprintf("%d%% of %d %s", p.Done*100/p.Total, p.Total, p.Unit))
		}
	}
	if st.Error != "" {
		parts = append(parts, st.Error)
	}
	if st.Status == "FAILED" && st.NextAttemptAt != nil {
		parts = append(parts, "next attempt at "+st.NextAttemptAt.Local().Format(time.DateTime))
	}
	return strings.Join(parts, "; ")
}

func newIndexesCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL, actor, orgID, retry string
		asJSON                      bool
		timeout                     time.Duration
	)
	cmd := &cobra.Command{
		Use:     "indexes <ontology>",
		Aliases: []string{"index"},
		Short:   "Show index build progress and manage resumable vector backfill jobs",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if omsURL == "" {
				return fmt.Errorf("--oms (or ONTO_OMS_URL) is required")
			}
			base := strings.TrimRight(omsURL, "/") + "/api/v1/ontologies/" + args[0] + "/indexes"
			if retry != "" {
				if _, err := callOMS(cmd.Context(), timeout, http.MethodPost, base+"/"+retry+"/retry", nil, actor, orgID, stderr); err != nil {
					return err
				}
			}
			raw, err := callOMS(cmd.Context(), timeout, http.MethodGet, base, nil, actor, orgID, stderr)
			if err != nil {
				return err
			}
			var out struct {
				Indexes []indexStatus `json:"indexes"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return fmt.Errorf("decode OMS response: %w", err)
			}
			if asJSON {
				if _, err := stdout.Write(append(bytes.TrimSpace(raw), '\n')); err != nil {
					return err
				}
			} else {
				tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "NAME\tOBJECT_TYPE\tFIELDS\tSTATUS\tDETAIL")
				for _, st := range out.Indexes {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", st.Name, st.ObjectType, spec.ObjectIndex{Fields: st.Fields}, st.Status, st.detail())
				}
				if err := tw.Flush(); err != nil {
					return err
				}
			}
			for _, st := range out.Indexes {
				if st.Status == "FAILED" {
					return errFailed
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&retry, "retry", "", "try this failed index again now")
	cmd.Flags().StringVar(&actor, "actor", "", "caller identity for dev OMS (default $ONTO_ACTOR)")
	cmd.Flags().StringVar(&orgID, "org", "", "organization (X-Org-Id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "request timeout")
	cmd.AddCommand(newVectorBackfillCmd(stdout, stderr))
	return cmd
}

func newVectorBackfillCmd(stdout, stderr io.Writer) *cobra.Command {
	var (
		omsURL, actor, orgID, ontology, objectType, property, mode string
		batchSize, rateLimit                                       int
		asJSON                                                     bool
		timeout                                                    time.Duration
	)
	baseCmd := &cobra.Command{
		Use:   "backfill-vectors",
		Short: "Start, list, inspect, pause, resume, or cancel resumable vector backfill jobs",
	}
	addCommon := func(c *cobra.Command) {
		c.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (default $ONTO_OMS_URL)")
		c.Flags().StringVar(&ontology, "ontology", "", "target ontology apiName")
		c.Flags().StringVar(&actor, "actor", "", "caller identity for dev OMS (default $ONTO_ACTOR)")
		c.Flags().StringVar(&orgID, "org", "", "organization (X-Org-Id)")
		c.Flags().BoolVar(&asJSON, "json", false, "print raw JSON")
		c.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "request timeout")
	}

	startCmd := &cobra.Command{
		Use:   "start",
		Short: "Start a resumable background vector re-embedding job",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if omsURL == "" || ontology == "" || objectType == "" {
				return fmt.Errorf("--oms, --ontology, and --type are required")
			}
			body := map[string]any{
				"objectType":    objectType,
				"property":      property,
				"embeddingMode": mode,
				"batchSize":     batchSize,
				"rateLimitRps":  rateLimit,
			}
			rawBody, err := json.Marshal(body)
			if err != nil {
				return err
			}
			raw, err := callOMS(cmd.Context(), timeout, http.MethodPost,
				strings.TrimRight(omsURL, "/")+"/api/v1/ontologies/"+ontology+"/indexes/vector-backfill",
				rawBody, actor, orgID, stderr)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	addCommon(startCmd)
	startCmd.Flags().StringVar(&objectType, "type", "", "object type apiName")
	startCmd.Flags().StringVar(&property, "property", "_default", "target property name or _default")
	startCmd.Flags().StringVar(&mode, "mode", "live", "embedding mode: live | deterministic | text")
	startCmd.Flags().IntVar(&batchSize, "batch-size", 200, "rows per keyset batch (1..5000)")
	startCmd.Flags().IntVar(&rateLimit, "rate-limit-rps", 50, "max rows per second (0 = unlimited)")

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List vector backfill jobs for an ontology",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if omsURL == "" || ontology == "" {
				return fmt.Errorf("--oms and --ontology are required")
			}
			raw, err := callOMS(cmd.Context(), timeout, http.MethodGet,
				strings.TrimRight(omsURL, "/")+"/api/v1/ontologies/"+ontology+"/indexes/vector-backfill",
				nil, actor, orgID, stderr)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	addCommon(listCmd)

	getCmd := &cobra.Command{
		Use:   "get <jobId>",
		Short: "Inspect one vector backfill job",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if omsURL == "" || ontology == "" {
				return fmt.Errorf("--oms and --ontology are required")
			}
			raw, err := callOMS(cmd.Context(), timeout, http.MethodGet,
				strings.TrimRight(omsURL, "/")+"/api/v1/ontologies/"+ontology+"/indexes/vector-backfill/"+args[0],
				nil, actor, orgID, stderr)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	addCommon(getCmd)

	makeAction := func(verb string) *cobra.Command {
		c := &cobra.Command{
			Use:   verb + " <jobId>",
			Short: fmt.Sprintf("%s a vector backfill job", strings.ToUpper(verb[:1])+verb[1:]),
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				if omsURL == "" || ontology == "" {
					return fmt.Errorf("--oms and --ontology are required")
				}
				raw, err := callOMS(cmd.Context(), timeout, http.MethodPost,
					strings.TrimRight(omsURL, "/")+"/api/v1/ontologies/"+ontology+"/indexes/vector-backfill/"+args[0]+"/"+verb,
					nil, actor, orgID, stderr)
				if err != nil {
					return err
				}
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			},
		}
		addCommon(c)
		return c
	}

	baseCmd.AddCommand(startCmd, listCmd, getCmd, makeAction("pause"), makeAction("resume"), makeAction("cancel"))
	return baseCmd
}
