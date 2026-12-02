package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/codegen"
)

func newOpenAPICmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "openapi", Short: "Generate an OpenAPI document for an ontology"}
	cmd.AddCommand(newOpenAPIGenerateCmd(stdout, stderr))
	return cmd
}

func newOpenAPIGenerateCmd(stdout, stderr io.Writer) *cobra.Command {
	var out, format, queryURL, actionURL, header string
	var version int64
	cmd := &cobra.Command{
		Use:   "generate [dir]",
		Short: "Generate a typed OpenAPI 3.1 document (object reads and action parameters) from the ontology",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			ont, diags := compileDir(dirArg(args))
			if diags.HasErrors(false) {
				if err := printDiagnostics(stderr, diags, "text"); err != nil {
					return err
				}
				return errFailed
			}
			ont.Version = version
			src, err := codegen.OpenAPI(ont, codegen.OpenAPIOptions{QueryURL: queryURL, ActionURL: actionURL, Header: header}, format)
			if err != nil {
				return err
			}
			if out == "" || out == "-" {
				_, err = stdout.Write(src)
				return err
			}
			if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(out, src, 0o644); err != nil {
				return err
			}
			fmt.Fprintf(stderr, "wrote %s (%d bytes)\n", out, len(src))
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "out", "o", "", "output file (default stdout)")
	cmd.Flags().StringVar(&format, "format", "json", "json or yaml")
	cmd.Flags().StringVar(&queryURL, "query-url", "http://localhost:8082", "query-service base URL")
	cmd.Flags().StringVar(&actionURL, "action-url", "http://localhost:8081", "action-service base URL")
	cmd.Flags().StringVar(&header, "header", "", "extra text for info.description, e.g. the source commit")
	cmd.Flags().Int64Var(&version, "ontology-version", 0, "OMS version the document describes")
	return cmd
}
