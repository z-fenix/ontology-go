package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newRuntimeCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, ont, token, actor string
	cmd := &cobra.Command{
		Use:   "runtime",
		Short: "Register and inspect pluggable function runtimes on OMS",
	}
	cmd.PersistentFlags().StringVar(&omsURL, "oms", envOr("ONTO_OMS_URL", "http://127.0.0.1:8080"), "OMS base URL")
	cmd.PersistentFlags().StringVar(&ont, "ontology", envOr("ONTO_ONTOLOGY", ""), "ontology apiName")
	cmd.PersistentFlags().StringVar(&token, "token", "", "bearer token for OMS")
	cmd.PersistentFlags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "dev X-Actor header when token is empty")

	var baseURL string
	var timeoutMs, maxConc int
	var skipProbe bool
	regCmd := &cobra.Command{
		Use:   "register <runtimeName>",
		Short: "Register or update a pluggable function runtime for an ontology",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if ont == "" {
				return fmt.Errorf("--ontology is required")
			}
			if baseURL == "" {
				return fmt.Errorf("--url is required")
			}
			body := map[string]any{
				"baseUrl":        baseURL,
				"timeoutMs":      timeoutMs,
				"maxConcurrency": maxConc,
				"status":         "ACTIVE",
				"skipProbe":      skipProbe,
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/runtimes/%s",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(args[0]))
			raw, err := omsRuntimeReq(http.MethodPut, u, token, actor, body)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}
	regCmd.Flags().StringVar(&baseURL, "url", "", "function runtime base URL (e.g. http://127.0.0.1:9101)")
	regCmd.Flags().IntVar(&timeoutMs, "timeout-ms", 10000, "per-call timeout in milliseconds")
	regCmd.Flags().IntVar(&maxConc, "max-concurrency", 0, "max concurrent in-flight calls (0 = unlimited)")
	regCmd.Flags().BoolVar(&skipProbe, "skip-probe", false, "skip probing GET /functions during registration")

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List registered function runtimes",
		RunE: func(cmd *cobra.Command, args []string) error {
			u := strings.TrimRight(omsURL, "/") + "/api/v1/runtimes"
			if ont != "" {
				u = fmt.Sprintf("%s/api/v1/ontologies/%s/runtimes", strings.TrimRight(omsURL, "/"), url.PathEscape(ont))
			}
			raw, err := omsRuntimeReq(http.MethodGet, u, token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	delCmd := &cobra.Command{
		Use:   "delete <runtimeName>",
		Short: "Remove a registered function runtime",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if ont == "" {
				return fmt.Errorf("--ontology is required")
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/runtimes/%s",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(args[0]))
			raw, err := omsRuntimeReq(http.MethodDelete, u, token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	cmd.AddCommand(regCmd, listCmd, delCmd)
	return cmd
}

func omsRuntimeReq(method, targetURL, token, actor string, body any) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, targetURL, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else if actor != "" {
		req.Header.Set("X-Actor", actor)
	}
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("OMS HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return bytes.TrimSpace(raw), nil
}
