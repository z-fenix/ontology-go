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

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/query"
)

func newObjectSetCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "objectset",
		Short: "Manage permanent saved and shared ObjectSets",
	}
	cmd.AddCommand(
		newObjectSetListCmd(stdout),
		newObjectSetGetCmd(stdout),
		newObjectSetCreateCmd(stdout),
		newObjectSetDeleteCmd(stdout),
		newObjectSetShareCmd(stdout),
		newObjectSetSearchCmd(stdout),
	)
	return cmd
}

func newObjectSetListCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL   string
		search     string
		kind       string
		visibility string
		actor      string
		groups     string
		orgID      string
		asJSON     bool
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "list <ontology>",
		Short: "List saved ObjectSets visible to the caller",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			ont := strings.TrimSpace(args[0])
			qs := url.Values{}
			if search != "" {
				qs.Set("q", search)
			}
			if kind != "" {
				qs.Set("kind", kind)
			}
			if visibility != "" {
				qs.Set("visibility", visibility)
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/savedObjectSets", strings.TrimRight(queryURL, "/"), url.PathEscape(ont))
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
				Data []query.SavedObjectSet `json:"data"`
			}
			_ = json.Unmarshal(raw, &wrap)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tKIND\tTARGET\tVISIBILITY\tROLE")
			for _, it := range wrap.Data {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", it.ID, it.Name, it.Kind, it.ResultType, it.Visibility, it.MyRole)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL (or $ONTO_QUERY_URL)")
	cmd.Flags().StringVar(&search, "q", "", "search query")
	cmd.Flags().StringVar(&kind, "kind", "", "filter by kind (DYNAMIC|STATIC)")
	cmd.Flags().StringVar(&visibility, "visibility", "", "filter by visibility (PRIVATE|SHARED|ORG)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newObjectSetGetCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL string
		actor    string
		groups   string
		orgID    string
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "get <ontology> <objectSetId>",
		Short: "Get one saved ObjectSet as JSON",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/savedObjectSets/%s",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newObjectSetCreateCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL    string
		name        string
		description string
		kind        string
		astJSON     string
		targetType  string
		staticPKs   string
		visibility  string
		actor       string
		groups      string
		orgID       string
		asJSON      bool
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "create <ontology>",
		Short: "Create a DYNAMIC or STATIC saved ObjectSet",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			req := query.CreateSavedObjectSetRequest{
				Name:             name,
				Description:      description,
				Kind:             kind,
				StaticTargetType: targetType,
				Visibility:       visibility,
			}
			if strings.TrimSpace(astJSON) != "" {
				var def objstore.ObjectSetDef
				if err := json.Unmarshal([]byte(astJSON), &def); err != nil {
					return fmt.Errorf("invalid --ast JSON: %w", err)
				}
				req.ObjectSet = &def
			}
			if strings.TrimSpace(staticPKs) != "" {
				for _, pk := range strings.Split(staticPKs, ",") {
					if p := strings.TrimSpace(pk); p != "" {
						req.StaticPKs = append(req.StaticPKs, p)
					}
				}
			}
			payload, _ := json.Marshal(req)
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/savedObjectSets",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var rec query.SavedObjectSet
			_ = json.Unmarshal(raw, &rec)
			fmt.Fprintf(stdout, "created %s (%s, kind=%s, target=%s, visibility=%s)\n",
				rec.ID, rec.Name, rec.Kind, rec.ResultType, rec.Visibility)
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL")
	cmd.Flags().StringVar(&name, "name", "", "saved ObjectSet name")
	cmd.Flags().StringVar(&description, "description", "", "description")
	cmd.Flags().StringVar(&kind, "kind", "DYNAMIC", "DYNAMIC or STATIC")
	cmd.Flags().StringVar(&astJSON, "ast", "", "ObjectSetDef JSON for DYNAMIC sets")
	cmd.Flags().StringVar(&targetType, "type", "", "target object type for STATIC sets")
	cmd.Flags().StringVar(&staticPKs, "pks", "", "comma-separated primary keys for STATIC sets")
	cmd.Flags().StringVar(&visibility, "visibility", "PRIVATE", "PRIVATE, SHARED, or ORG")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newObjectSetDeleteCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL string
		actor    string
		groups   string
		orgID    string
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "delete <ontology> <objectSetId>",
		Short: "Delete a saved ObjectSet (OWNER only)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/savedObjectSets/%s",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			if _, err := callServiceJSON(cmd.Context(), timeout, http.MethodDelete, endpoint, nil, actor, groups, orgID); err != nil {
				return err
			}
			fmt.Fprintf(stdout, "deleted %s\n", args[1])
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newObjectSetShareCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL   string
		entries    []string
		visibility string
		actor      string
		groups     string
		orgID      string
		asJSON     bool
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "share <ontology> <objectSetId>",
		Short: "Replace share ACL entries on a saved ObjectSet (format: USER:bob:VIEWER or GROUP:ops:EDITOR)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			shares := make([]query.SavedObjectSetShare, 0, len(entries))
			for _, e := range entries {
				parts := strings.Split(strings.TrimSpace(e), ":")
				if len(parts) != 3 {
					return fmt.Errorf("invalid --grant %q: expected <USER|GROUP>:<principalId>:<VIEWER|EDITOR|OWNER>", e)
				}
				shares = append(shares, query.SavedObjectSetShare{
					PrincipalKind: parts[0],
					PrincipalID:   parts[1],
					Role:          parts[2],
				})
			}
			payload, _ := json.Marshal(map[string]any{
				"shares":     shares,
				"visibility": visibility,
			})
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/savedObjectSets/%s/shares",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPut, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintf(stdout, "updated %d share(s) on %s\n", len(shares), args[1])
			return nil
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL")
	cmd.Flags().StringArrayVar(&entries, "grant", nil, "share grant <USER|GROUP>:<id>:<VIEWER|EDITOR|OWNER> (repeatable)")
	cmd.Flags().StringVar(&visibility, "visibility", "", "optional visibility update (PRIVATE|SHARED|ORG)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newObjectSetSearchCmd(stdout io.Writer) *cobra.Command {
	var (
		queryURL string
		pageSize int
		actor    string
		groups   string
		orgID    string
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "search <ontology> <objectSetId>",
		Short: "Evaluate a saved ObjectSet and output matching objects as JSON",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(queryURL) == "" {
				return fmt.Errorf("--query is required (or set $ONTO_QUERY_URL)")
			}
			payload, _ := json.Marshal(map[string]any{"pageSize": pageSize})
			endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/savedObjectSets/%s/search",
				strings.TrimRight(queryURL, "/"), url.PathEscape(args[0]), url.PathEscape(args[1]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
			return err
		},
	}
	cmd.Flags().StringVar(&queryURL, "query", os.Getenv("ONTO_QUERY_URL"), "Query Service base URL")
	cmd.Flags().IntVar(&pageSize, "page-size", 50, "page size")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}
