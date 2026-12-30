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

func newFnCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, ont, token, actor string
	cmd := &cobra.Command{
		Use:   "fn",
		Short: "Manage hosted function packages, versioned releases, canary rollouts, logs, and rollbacks",
	}
	cmd.PersistentFlags().StringVar(&omsURL, "oms", envOr("ONTO_OMS_URL", "http://127.0.0.1:8080"), "OMS base URL")
	cmd.PersistentFlags().StringVar(&ont, "ontology", envOr("ONTO_ONTOLOGY", ""), "ontology apiName")
	cmd.PersistentFlags().StringVar(&token, "token", "", "bearer token for OMS")
	cmd.PersistentFlags().StringVar(&actor, "actor", envOr("ONTO_ACTOR", "ontoctl"), "dev X-Actor header when token is empty")

	requireOnt := func() error {
		if strings.TrimSpace(ont) == "" {
			return fmt.Errorf("--ontology is required")
		}
		return nil
	}

	// ontoctl fn list
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List hosted function packages for an ontology",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/packages", strings.TrimRight(omsURL, "/"), url.PathEscape(ont))
			raw, err := omsRuntimeReq(http.MethodGet, u, token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	// ontoctl fn get <runtimeName>
	getCmd := &cobra.Command{
		Use:   "get <runtimeName>",
		Short: "Show package details, releases, and audit trail",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/packages/%s",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(args[0]))
			raw, err := omsRuntimeReq(http.MethodGet, u, token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	// ontoctl fn release <runtimeName>
	var relVersion, relDriver, relLang, relImage, relExtURL, relNotes, relBranch string
	var relPort, relReplicas, relCPU, relMem, relPIDs int
	var relPromote, relSkipContract bool
	releaseCmd := &cobra.Command{
		Use:   "release <runtimeName>",
		Short: "Deploy a new immutable versioned function release (Docker image or external endpoint)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			if strings.TrimSpace(relImage) == "" && strings.TrimSpace(relExtURL) == "" {
				return fmt.Errorf("either --image (DOCKER / KUBERNETES) or --external-url (EXTERNAL) is required")
			}
			drv := strings.ToUpper(strings.TrimSpace(relDriver))
			if drv == "" {
				if strings.TrimSpace(relImage) != "" {
					drv = "DOCKER"
				} else {
					drv = "EXTERNAL"
				}
			}
			body := map[string]any{
				"version":            strings.TrimSpace(relVersion),
				"driver":             drv,
				"language":           strings.TrimSpace(relLang),
				"imageRef":           strings.TrimSpace(relImage),
				"externalUrl":        strings.TrimSpace(relExtURL),
				"containerPort":      relPort,
				"replicas":           relReplicas,
				"cpuMillicores":      relCPU,
				"memoryMb":           relMem,
				"pidsLimit":          relPIDs,
				"notes":              strings.TrimSpace(relNotes),
				"promoteImmediately": relPromote,
				"skipContractCheck":  relSkipContract,
				"branch":             strings.TrimSpace(relBranch),
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/packages/%s/releases",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(args[0]))
			raw, err := omsRuntimeReq(http.MethodPost, u, token, actor, body)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}
	releaseCmd.Flags().StringVar(&relVersion, "version", "", "release version label (auto-allocated vN if omitted)")
	releaseCmd.Flags().StringVar(&relDriver, "driver", "", "host driver: DOCKER, KUBERNETES, or EXTERNAL")
	releaseCmd.Flags().StringVar(&relLang, "language", "go", "function language: go | typescript | python | custom")
	releaseCmd.Flags().StringVar(&relImage, "image", "", "OCI container image reference (DOCKER / KUBERNETES driver)")
	releaseCmd.Flags().StringVar(&relExtURL, "external-url", "", "external runtime base URL (EXTERNAL driver)")
	releaseCmd.Flags().IntVar(&relPort, "port", 9100, "container HTTP listen port")
	releaseCmd.Flags().IntVar(&relReplicas, "replicas", 1, "container replica count (1..16)")
	releaseCmd.Flags().IntVar(&relCPU, "cpu", 500, "CPU limit in millicores")
	releaseCmd.Flags().IntVar(&relMem, "memory", 256, "memory limit in MiB")
	releaseCmd.Flags().IntVar(&relPIDs, "pids", 128, "maximum container PIDs")
	releaseCmd.Flags().StringVar(&relNotes, "notes", "", "release notes")
	releaseCmd.Flags().StringVar(&relBranch, "branch", "main", "ontology branch for /functions contract verification")
	releaseCmd.Flags().BoolVar(&relPromote, "promote", false, "immediately promote to ACTIVE (100% traffic) after passing gates")
	releaseCmd.Flags().BoolVar(&relSkipContract, "skip-contract", false, "skip ontology ref contract check")

	// ontoctl fn rollout <runtimeName>
	var canaryVer string
	var canaryWeight int
	var ruleGroups, ruleHeaders, ruleBranches []string
	rolloutCmd := &cobra.Command{
		Use:   "rollout <runtimeName>",
		Short: "Configure canary traffic split and targeted group/header/branch routing rules",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			rules := []map[string]any{}
			addRules := func(kind string, vals []string) {
				for _, v := range vals {
					v = strings.TrimSpace(v)
					if v == "" {
						continue
					}
					mv, tv := v, canaryVer
					if left, right, ok := strings.Cut(v, "="); ok {
						mv, tv = strings.TrimSpace(left), strings.TrimSpace(right)
					}
					if mv != "" && tv != "" {
						rules = append(rules, map[string]any{
							"kind":          kind,
							"matchValue":    mv,
							"targetVersion": tv,
						})
					}
				}
			}
			addRules("GROUP", ruleGroups)
			addRules("HEADER", ruleHeaders)
			addRules("BRANCH", ruleBranches)

			body := map[string]any{
				"canaryVersion": strings.TrimSpace(canaryVer),
				"canaryWeight":  canaryWeight,
				"rolloutRules":  rules,
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/packages/%s/rollout",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(args[0]))
			raw, err := omsRuntimeReq(http.MethodPut, u, token, actor, body)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}
	rolloutCmd.Flags().StringVar(&canaryVer, "canary", "", "canary release version (blank clears canary)")
	rolloutCmd.Flags().IntVar(&canaryWeight, "weight", 0, "canary traffic percentage (0..100)")
	rolloutCmd.Flags().StringSliceVar(&ruleGroups, "group", nil, "targeted caller group rule (group or group=version)")
	rolloutCmd.Flags().StringSliceVar(&ruleHeaders, "header", nil, "targeted X-Onto-Function-Version header alias (alias or alias=version)")
	rolloutCmd.Flags().StringSliceVar(&ruleBranches, "branch", nil, "targeted draft branch rule (branch or branch=version)")

	// ontoctl fn promote <runtimeName>
	var promoteVer string
	promoteCmd := &cobra.Command{
		Use:   "promote <runtimeName>",
		Short: "Promote a READY or CANARY release to ACTIVE (100% traffic)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			if strings.TrimSpace(promoteVer) == "" {
				return fmt.Errorf("--version is required")
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/packages/%s/promote",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(args[0]))
			raw, err := omsRuntimeReq(http.MethodPost, u, token, actor, map[string]any{"version": strings.TrimSpace(promoteVer)})
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}
	promoteCmd.Flags().StringVar(&promoteVer, "version", "", "release version to promote")

	// ontoctl fn rollback <runtimeName>
	var rollbackTo, rollbackReason string
	rollbackCmd := &cobra.Command{
		Use:   "rollback <runtimeName>",
		Short: "Instantly roll back canary or cut traffic back to a warm standby release",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/packages/%s/rollback",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(args[0]))
			raw, err := omsRuntimeReq(http.MethodPost, u, token, actor, map[string]any{
				"targetVersion": strings.TrimSpace(rollbackTo),
				"reason":        strings.TrimSpace(rollbackReason),
			})
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}
	rollbackCmd.Flags().StringVar(&rollbackTo, "to", "", "optional standby version to roll back to")
	rollbackCmd.Flags().StringVar(&rollbackReason, "reason", "", "audit reason for rollback")

	// ontoctl fn logs <runtimeName>
	var logsVer string
	var logsTail int
	logsCmd := &cobra.Command{
		Use:   "logs <runtimeName>",
		Short: "Fetch container stdout/stderr logs for a DOCKER-hosted release",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			if strings.TrimSpace(logsVer) == "" {
				return fmt.Errorf("--version is required")
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/packages/%s/releases/%s/logs?tail=%d",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(args[0]), url.PathEscape(strings.TrimSpace(logsVer)), logsTail)
			raw, err := omsRuntimeReq(http.MethodGet, u, token, actor, nil)
			if err != nil {
				return err
			}
			var parsed struct {
				Logs string `json:"logs"`
			}
			if json.Unmarshal(raw, &parsed) == nil && parsed.Logs != "" {
				fmt.Fprint(stdout, parsed.Logs)
				if !strings.HasSuffix(parsed.Logs, "\n") {
					fmt.Fprintln(stdout)
				}
				return nil
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}
	logsCmd.Flags().StringVar(&logsVer, "version", "", "release version")
	logsCmd.Flags().IntVar(&logsTail, "tail", 200, "number of trailing log lines")

	// ontoctl fn retire <runtimeName>
	var retireVer string
	retireCmd := &cobra.Command{
		Use:   "retire <runtimeName>",
		Short: "Stop containers and retire a non-active release",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			if strings.TrimSpace(retireVer) == "" {
				return fmt.Errorf("--version is required")
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/packages/%s/releases/%s/retire",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(args[0]), url.PathEscape(strings.TrimSpace(retireVer)))
			raw, err := omsRuntimeReq(http.MethodPost, u, token, actor, map[string]any{})
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}
	retireCmd.Flags().StringVar(&retireVer, "version", "", "release version to retire")

	// ontoctl fn rotate-token <runtimeName>
	rotateCmd := &cobra.Command{
		Use:   "rotate-token <runtimeName>",
		Short: "Rotate the per-package encrypted runtime bearer token",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/packages/%s/rotate-token",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont), url.PathEscape(args[0]))
			raw, err := omsRuntimeReq(http.MethodPost, u, token, actor, map[string]any{})
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	// ontoctl fn test [--branch <branch>] [--test <apiName>]
	var testBranch string
	var testNames []string
	testCmd := &cobra.Command{
		Use:   "test",
		Short: "Run declarative functionTests contract regression suite against branch or main runtimes",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			body := map[string]any{}
			if strings.TrimSpace(testBranch) != "" {
				body["branch"] = strings.TrimSpace(testBranch)
			}
			if len(testNames) > 0 {
				body["tests"] = testNames
			}
			u := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/tests/run",
				strings.TrimRight(omsURL, "/"), url.PathEscape(ont))
			raw, err := omsRuntimeReq(http.MethodPost, u, token, actor, body)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			var parsed struct {
				Failed int `json:"failed"`
			}
			if json.Unmarshal(raw, &parsed) == nil && parsed.Failed > 0 {
				return fmt.Errorf("%d function contract test(s) failed", parsed.Failed)
			}
			return nil
		},
	}
	testCmd.Flags().StringVar(&testBranch, "branch", "", "ontology branch to test (default main)")
	testCmd.Flags().StringArrayVar(&testNames, "test", nil, "specific functionTest apiName to run (repeatable)")

	cmd.AddCommand(listCmd, getCmd, releaseCmd, rolloutCmd, promoteCmd, rollbackCmd, logsCmd, retireCmd, rotateCmd, testCmd)
	return cmd
}
