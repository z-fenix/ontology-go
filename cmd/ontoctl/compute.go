package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"
)

func newComputeCmd(stdout, stderr io.Writer) *cobra.Command {
	var omsURL, ont, token, actor string
	cmd := &cobra.Command{
		Use:   "compute",
		Short: "Manage persistent Compute Modules (containers, replicas, short-lived JWT rotation, logs)",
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
	baseURL := func(suffix string) string {
		return fmt.Sprintf("%s/api/v1/ontologies/%s/compute-modules%s", strings.TrimRight(omsURL, "/"), url.PathEscape(ont), suffix)
	}

	// ontoctl compute list
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List persistent Compute Modules in an ontology",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			raw, err := omsRuntimeReq(http.MethodGet, baseURL(""), token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	// ontoctl compute get <moduleName>
	getCmd := &cobra.Command{
		Use:   "get <moduleName>",
		Short: "Show Compute Module details, replicas, token expiry, and audit trail",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			raw, err := omsRuntimeReq(http.MethodGet, baseURL("/"+url.PathEscape(args[0])), token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	// ontoctl compute apply <moduleName>
	var displayName, description, driver, imageRef, externalURL, healthPath, principalID string
	var port, replicas, cpu, mem, pids int
	var envSecretRefs []string
	var startNow bool
	applyCmd := &cobra.Command{
		Use:   "apply <moduleName>",
		Short: "Create or update a persistent Compute Module definition",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			if strings.TrimSpace(principalID) == "" {
				return fmt.Errorf("--principal is required (an active SERVICE account granted to the ontology)")
			}
			drv := strings.ToUpper(strings.TrimSpace(driver))
			if drv == "" {
				if strings.TrimSpace(externalURL) != "" && strings.TrimSpace(imageRef) == "" {
					drv = "EXTERNAL"
				} else {
					drv = "DOCKER"
				}
			}
			secretMap := map[string]string{}
			for _, item := range envSecretRefs {
				k, v, ok := strings.Cut(item, "=")
				if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
					return fmt.Errorf("invalid --env-secret %q (expected KEY=vault://name)", item)
				}
				secretMap[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
			body := map[string]any{
				"displayName":      strings.TrimSpace(displayName),
				"description":      strings.TrimSpace(description),
				"driver":           drv,
				"imageRef":         strings.TrimSpace(imageRef),
				"externalUrl":      strings.TrimSpace(externalURL),
				"containerPort":    port,
				"healthPath":       strings.TrimSpace(healthPath),
				"desiredReplicas":  replicas,
				"cpuMillicores":    cpu,
				"memoryMb":         mem,
				"pidsLimit":        pids,
				"principalId":      strings.TrimSpace(principalID),
				"envSecretRefs":    secretMap,
				"startImmediately": startNow,
			}
			raw, err := omsRuntimeReq(http.MethodPut, baseURL("/"+url.PathEscape(args[0])), token, actor, body)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}
	applyCmd.Flags().StringVar(&displayName, "display-name", "", "human-readable display name")
	applyCmd.Flags().StringVar(&description, "description", "", "module description")
	applyCmd.Flags().StringVar(&driver, "driver", "", "host driver: DOCKER, KUBERNETES, or EXTERNAL")
	applyCmd.Flags().StringVar(&imageRef, "image", "", "OCI image reference (DOCKER / KUBERNETES)")
	applyCmd.Flags().StringVar(&externalURL, "external-url", "", "external service base URL (EXTERNAL)")
	applyCmd.Flags().IntVar(&port, "port", 8080, "container HTTP listen port")
	applyCmd.Flags().StringVar(&healthPath, "health-path", "/healthz", "replica HTTP health probe path")
	applyCmd.Flags().IntVar(&replicas, "replicas", 1, "desired replica count (0..16)")
	applyCmd.Flags().IntVar(&cpu, "cpu", 500, "CPU limit in millicores")
	applyCmd.Flags().IntVar(&mem, "memory", 512, "memory limit in MiB")
	applyCmd.Flags().IntVar(&pids, "pids", 128, "maximum container PIDs")
	applyCmd.Flags().StringVar(&principalID, "principal", "", "bound SERVICE principal ID or username")
	applyCmd.Flags().StringArrayVar(&envSecretRefs, "env-secret", nil, "secret env mapping KEY=vault://secret (repeatable)")
	applyCmd.Flags().BoolVar(&startNow, "start", false, "start the Compute Module immediately after saving")

	// ontoctl compute start <moduleName>
	startCmd := &cobra.Command{
		Use:   "start <moduleName>",
		Short: "Start a Compute Module and mint its initial 15-minute RS256 JWT",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			raw, err := omsRuntimeReq(http.MethodPost, baseURL("/"+url.PathEscape(args[0])+"/start"), token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	// ontoctl compute stop <moduleName>
	stopCmd := &cobra.Command{
		Use:   "stop <moduleName>",
		Short: "Stop all replicas of a Compute Module",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			raw, err := omsRuntimeReq(http.MethodPost, baseURL("/"+url.PathEscape(args[0])+"/stop"), token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	// ontoctl compute scale <moduleName> --replicas N
	var scaleReplicas int
	var startIfStopped bool
	scaleCmd := &cobra.Command{
		Use:   "scale <moduleName>",
		Short: "Scale desired replicas (0..16) of a Compute Module",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			body := map[string]any{"replicas": scaleReplicas, "startIfStopped": startIfStopped}
			raw, err := omsRuntimeReq(http.MethodPost, baseURL("/"+url.PathEscape(args[0])+"/scale"), token, actor, body)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}
	scaleCmd.Flags().IntVar(&scaleReplicas, "replicas", 1, "desired replica count (0..16)")
	scaleCmd.Flags().BoolVar(&startIfStopped, "start", false, "start if currently stopped")

	// ontoctl compute restart <moduleName>
	restartCmd := &cobra.Command{
		Use:   "restart <moduleName>",
		Short: "Restart a Compute Module with a fresh 15-minute RS256 JWT",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			raw, err := omsRuntimeReq(http.MethodPost, baseURL("/"+url.PathEscape(args[0])+"/restart"), token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	// ontoctl compute rotate-token <moduleName>
	rotateCmd := &cobra.Command{
		Use:   "rotate-token <moduleName>",
		Short: "Immediately rotate the short-lived 15-minute JWT mounted into running replicas",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			raw, err := omsRuntimeReq(http.MethodPost, baseURL("/"+url.PathEscape(args[0])+"/rotate-token"), token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	// ontoctl compute logs <moduleName>
	var tailLines int
	logsCmd := &cobra.Command{
		Use:   "logs <moduleName>",
		Short: "Fetch container logs from a Compute Module's replicas",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			u := fmt.Sprintf("%s?tail=%d", baseURL("/"+url.PathEscape(args[0])+"/logs"), tailLines)
			raw, err := omsRuntimeReq(http.MethodGet, u, token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}
	logsCmd.Flags().IntVar(&tailLines, "tail", 200, "number of trailing log lines to retrieve")

	// ontoctl compute delete <moduleName>
	deleteCmd := &cobra.Command{
		Use:   "delete <moduleName>",
		Short: "Stop and delete a Compute Module",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireOnt(); err != nil {
				return err
			}
			raw, err := omsRuntimeReq(http.MethodDelete, baseURL("/"+url.PathEscape(args[0])), token, actor, nil)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(raw))
			return nil
		},
	}

	cmd.AddCommand(listCmd, getCmd, applyCmd, startCmd, stopCmd, scaleCmd, restartCmd, rotateCmd, logsCmd, deleteCmd)
	_ = stderr
	return cmd
}
