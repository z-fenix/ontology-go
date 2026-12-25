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
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/tenant"
)

func newAgentCmd(stdout, stderr io.Writer) *cobra.Command {
	var agentURL, ontology, actor, orgID string
	var asJSON bool

	agentCmd := &cobra.Command{
		Use:   "agent",
		Short: "Inspect versioned AgentTypes, Online Eval policies, and Prompt Injection security events",
	}
	agentCmd.PersistentFlags().StringVar(&agentURL, "agent-url", envOrDefault("ONTO_AGENT_URL", "http://127.0.0.1:8086"), "agent-service base URL")
	agentCmd.PersistentFlags().StringVar(&ontology, "ontology", envOrDefault("ONTO_ONTOLOGY", "supply_chain"), "ontology apiName")
	agentCmd.PersistentFlags().StringVar(&actor, "actor", envOrDefault("ONTO_ACTOR", "alice"), "actor identifier")
	agentCmd.PersistentFlags().StringVar(&orgID, "org", envOrDefault("ONTO_ORG_ID", "default"), "tenant organization ID")
	agentCmd.PersistentFlags().BoolVar(&asJSON, "json", false, "output raw JSON")

	callAgent := func(method, path string, body any) ([]byte, error) {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, strings.TrimRight(agentURL, "/")+path, rdr)
		if err != nil {
			return nil, err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if tok := strings.TrimSpace(os.Getenv("ONTO_TOKEN")); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		} else {
			setDevIdentity(req, actor)
		}
		if orgID != "" {
			req.Header.Set(tenant.OrgHeader, orgID)
		}
		client := &http.Client{Timeout: 30 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("agent-service %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		return raw, nil
	}

	// ontoctl agent list
	agentCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List versioned AgentTypes declared in an ontology",
		RunE: func(_ *cobra.Command, _ []string) error {
			raw, err := callAgent(http.MethodGet, "/api/v1/agent/types?ontology="+url.QueryEscape(ontology), nil)
			if err != nil {
				return err
			}
			if asJSON {
				_, _ = stdout.Write(raw)
				return nil
			}
			var resp struct {
				Ontology   string `json:"ontology"`
				Version    int64  `json:"version"`
				AgentTypes []struct {
					APIName        string `json:"apiName"`
					DisplayName    string `json:"displayName"`
					PermissionMode string `json:"permissionMode"`
					Guardrails     struct {
						DirectInjection   string `json:"directInjection"`
						IndirectInjection string `json:"indirectInjection"`
					} `json:"guardrails"`
				} `json:"agentTypes"`
			}
			_ = json.Unmarshal(raw, &resp)
			fmt.Fprintf(stdout, "Ontology %s (v%d) — %d AgentType(s)\n", resp.Ontology, resp.Version, len(resp.AgentTypes))
			for _, ag := range resp.AgentTypes {
				fmt.Fprintf(stdout, "  %-28s mode=%-9s direct=%-6s indirect=%-8s %s\n",
					ag.APIName, ag.PermissionMode, ag.Guardrails.DirectInjection, ag.Guardrails.IndirectInjection, ag.DisplayName)
			}
			return nil
		},
	})

	// ontoctl agent get <apiName>
	agentCmd.AddCommand(&cobra.Command{
		Use:   "get <apiName>",
		Short: "Inspect one versioned AgentType definition",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			raw, err := callAgent(http.MethodGet, "/api/v1/agent/types/"+url.PathEscape(args[0])+"?ontology="+url.QueryEscape(ontology), nil)
			if err != nil {
				return err
			}
			var pretty bytes.Buffer
			if json.Indent(&pretty, raw, "", "  ") == nil {
				_, _ = stdout.Write(pretty.Bytes())
				_, _ = stdout.Write([]byte("\n"))
			} else {
				_, _ = stdout.Write(raw)
			}
			return nil
		},
	})

	// ontoctl agent eval-policies
	agentCmd.AddCommand(&cobra.Command{
		Use:   "eval-policies",
		Short: "List Online Evaluation sampling policies",
		RunE: func(_ *cobra.Command, _ []string) error {
			raw, err := callAgent(http.MethodGet, "/api/v1/agent/evals/online-policies?ontology="+url.QueryEscape(ontology), nil)
			if err != nil {
				return err
			}
			if asJSON {
				_, _ = stdout.Write(raw)
				return nil
			}
			var resp struct {
				Policies []struct {
					ID              string  `json:"id"`
					Name            string  `json:"name"`
					TargetKind      string  `json:"targetKind"`
					TargetName      string  `json:"targetName"`
					Enabled         bool    `json:"enabled"`
					SampleRate      float64 `json:"sampleRate"`
					DailyMaxSamples int     `json:"dailyMaxSamples"`
					DailyMaxCostCNY float64 `json:"dailyMaxCostCny"`
				} `json:"policies"`
			}
			_ = json.Unmarshal(raw, &resp)
			fmt.Fprintf(stdout, "%d Online Eval Policy(ies):\n", len(resp.Policies))
			for _, p := range resp.Policies {
				fmt.Fprintf(stdout, "  %-18s %-24s %s/%-20s enabled=%-5v rate=%.0f%% cap=%d/day %.2f CNY/day\n",
					p.ID, p.Name, p.TargetKind, p.TargetName, p.Enabled, p.SampleRate*100, p.DailyMaxSamples, p.DailyMaxCostCNY)
			}
			return nil
		},
	})

	// ontoctl agent security-events
	var limit int
	secCmd := &cobra.Command{
		Use:   "security-events",
		Short: "List Prompt Injection & Guardrail security audit events",
		RunE: func(_ *cobra.Command, _ []string) error {
			raw, err := callAgent(http.MethodGet, fmt.Sprintf("/api/v1/agent/security/events?ontology=%s&limit=%d", url.QueryEscape(ontology), limit), nil)
			if err != nil {
				return err
			}
			if asJSON {
				_, _ = stdout.Write(raw)
				return nil
			}
			var resp struct {
				Events []struct {
					ID           string `json:"id"`
					Category     string `json:"category"`
					Severity     string `json:"severity"`
					ActionTaken  string `json:"actionTaken"`
					DetectorRule string `json:"detectorRule"`
					ActorID      string `json:"actorId"`
					CreatedAt    string `json:"createdAt"`
				} `json:"events"`
			}
			_ = json.Unmarshal(raw, &resp)
			fmt.Fprintf(stdout, "%d Security Event(s):\n", len(resp.Events))
			for _, ev := range resp.Events {
				fmt.Fprintf(stdout, "  %-16s %-22s %-8s %-15s rule=%-28s actor=%s\n",
					ev.ID, ev.Category, ev.Severity, ev.ActionTaken, ev.DetectorRule, ev.ActorID)
			}
			return nil
		},
	}
	secCmd.Flags().IntVar(&limit, "limit", 30, "maximum events to display")
	agentCmd.AddCommand(secCmd)

	// ontoctl agent probe
	var probeMode, probeText, probeAgent string
	probeCmd := &cobra.Command{
		Use:   "probe",
		Short: "Probe sample text against direct or indirect prompt injection detectors",
		RunE: func(_ *cobra.Command, _ []string) error {
			if strings.TrimSpace(probeText) == "" {
				fmt.Fprintln(stderr, "--text is required")
				return errFailed
			}
			raw, err := callAgent(http.MethodPost, "/api/v1/agent/security/probe", map[string]any{
				"ontology":  ontology,
				"mode":      probeMode,
				"text":      probeText,
				"agentType": probeAgent,
			})
			if err != nil {
				return err
			}
			var pretty bytes.Buffer
			if json.Indent(&pretty, raw, "", "  ") == nil {
				_, _ = stdout.Write(pretty.Bytes())
				_, _ = stdout.Write([]byte("\n"))
			} else {
				_, _ = stdout.Write(raw)
			}
			return nil
		},
	}
	probeCmd.Flags().StringVar(&probeMode, "mode", "direct", "probe mode: direct or indirect")
	probeCmd.Flags().StringVar(&probeText, "text", "", "candidate input or tool output text to inspect")
	probeCmd.Flags().StringVar(&probeAgent, "agent-type", "", "optional AgentType apiName whose guardrail policy applies")
	agentCmd.AddCommand(probeCmd)

	attachAgentTraceCommands(agentCmd, stdout, stderr, &ontology, &asJSON, callAgent)

	return agentCmd
}

func envOrDefault(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}
