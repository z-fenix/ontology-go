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

	"github.com/acme/ontology/internal/query"
)

func newQuiverCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "quiver",
		Short: "Manage server-persisted and shared Quiver analysis boards",
	}
	cmd.AddCommand(
		newQuiverListCmd(stdout),
		newQuiverGetCmd(stdout),
		newQuiverCreateCmd(stdout),
		newQuiverShareCmd(stdout),
		newQuiverDeleteCmd(stdout),
	)
	return cmd
}

func newQuiverListCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL   string
		search     string
		visibility string
		actor      string
		groups     string
		orgID      string
		asJSON     bool
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "list <ontology>",
		Short: "List Quiver analysis boards visible to the caller",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			qs := url.Values{}
			if search != "" {
				qs.Set("q", search)
			}
			if visibility != "" {
				qs.Set("visibility", visibility)
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quiverBoards", strings.TrimRight(queryURL, "/"), url.PathEscape(strings.TrimSpace(args[0])))
			if enc := qs.Encode(); enc != "" {
				endpoint += "?" + enc
			}
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var wrap struct {
				Data []query.QuiverBoard `json:"data"`
			}
			_ = json.Unmarshal(raw, &wrap)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tCARDS\tVISIBILITY\tROLE\tOWNER")
			for _, b := range wrap.Data {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%s\t%s\n", b.ID, b.Name, len(b.Cards), b.Visibility, b.MyRole, b.CreatedBy)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&search, "q", "", "search board name or description")
	cmd.Flags().StringVar(&visibility, "visibility", "", "filter by visibility (PRIVATE|SHARED|ORG)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newQuiverGetCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL string
		actor    string
		groups   string
		orgID    string
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "get <ontology> <boardId>",
		Short: "Get one server-persisted Quiver board as JSON",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quiverBoards/%s",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newQuiverCreateCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL    string
		name        string
		description string
		visibility  string
		cardsFile   string
		actor       string
		groups      string
		orgID       string
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "create <ontology>",
		Short: "Create a server-persisted Quiver analysis board",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("--name is required")
			}
			var cards []map[string]any
			if cardsFile != "" {
				rawCards, err := os.ReadFile(cardsFile)
				if err != nil {
					return fmt.Errorf("read --cards-file: %w", err)
				}
				if err := json.Unmarshal(rawCards, &cards); err != nil {
					return fmt.Errorf("parse --cards-file JSON array: %w", err)
				}
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quiverBoards", strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]))
			req := query.CreateQuiverBoardRequest{
				Name:        name,
				Description: description,
				Visibility:  visibility,
				Cards:       cards,
			}
			payload, err := json.Marshal(req)
			if err != nil {
				return err
			}
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&name, "name", "", "board name (required)")
	cmd.Flags().StringVar(&description, "description", "", "board description")
	cmd.Flags().StringVar(&visibility, "visibility", "PRIVATE", "visibility (PRIVATE|SHARED|ORG)")
	cmd.Flags().StringVar(&cardsFile, "cards-file", "", "optional JSON file containing cards array")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newQuiverShareCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL   string
		visibility string
		grants     []string
		actor      string
		groups     string
		orgID      string
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "share <ontology> <boardId>",
		Short: "Replace share ACL entries and visibility on a Quiver board",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			shares := make([]query.QuiverBoardShare, 0, len(grants))
			for _, g := range grants {
				parts := strings.Split(g, ":")
				if len(parts) != 3 {
					return fmt.Errorf("invalid --grant %q (expected USER|GROUP:principalId:VIEWER|EDITOR|OWNER)", g)
				}
				shares = append(shares, query.QuiverBoardShare{
					PrincipalKind: parts[0],
					PrincipalID:   parts[1],
					Role:          parts[2],
				})
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quiverBoards/%s/shares",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			body := map[string]any{
				"shares":     shares,
				"visibility": visibility,
			}
			payload, err := json.Marshal(body)
			if err != nil {
				return err
			}
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPut, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&visibility, "visibility", "SHARED", "visibility (PRIVATE|SHARED|ORG)")
	cmd.Flags().StringArrayVar(&grants, "grant", nil, "share entry as USER|GROUP:principalId:VIEWER|EDITOR|OWNER (repeatable)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newQuiverDeleteCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL string
		actor    string
		groups   string
		orgID    string
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "delete <ontology> <boardId>",
		Short: "Delete a server-persisted Quiver board",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/quiverBoards/%s",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			if _, err := callServiceJSON(cmd.Context(), timeout, http.MethodDelete, endpoint, nil, actor, groups, orgID); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "deleted quiver board %s\n", args[1])
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}
