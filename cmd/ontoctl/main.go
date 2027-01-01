// Command ontoctl validates, diffs and publishes Ontology definitions.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	_ "time/tzdata" // definitions name time zones, and the machine that checks them may have no list of them

	"github.com/spf13/cobra"

	_ "github.com/acme/ontology/internal/expr" // registers CEL validators with spec via init
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

var version = "dev"

// errFailed signals exit code 1 after diagnostics were already printed.
var errFailed = errors.New("validation failed")

func main() {
	if err := newRootCmd(os.Stdout, os.Stderr).Execute(); err != nil {
		if !errors.Is(err, errFailed) {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		os.Exit(1)
	}
}

func newRootCmd(stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{
		Use:           "ontoctl",
		Short:         "Ontology definition tooling",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.PersistentFlags().StringVar(&profileName, "profile", "",
		"login profile for OMS and OpenFGA calls (default $ONTOCTL_PROFILE or \"default\")")
	root.AddCommand(
		newLoginCmd(stdout, stderr),
		newLogoutCmd(stdout),
		newWhoamiCmd(stdout),
		newValidateCmd(stdout),
		newExportCmd(stdout, stderr),
		newDDLCmd(stdout, stderr),
		newDiffCmd(stdout, stderr),
		newPublishCmd(stdout, stderr),
		newIndexesCmd(stdout, stderr),
		newBranchCmd(stdout, stderr),
		newProposalCmd(stdout, stderr),
		newFnCmd(stdout, stderr),
		newComputeCmd(stdout, stderr),
		newRuntimeCmd(stdout, stderr),
		newFGACmd(stdout, stderr),
		newSDKCmd(stdout, stderr),
		newOpenAPICmd(stdout, stderr),
		newEvalCmd(stdout, stderr),
		newAgentCmd(stdout, stderr),
		newPackageCmd(stdout, stderr),
		newSecretCmd(stdout, stderr),
		newEraseCmd(stdout, stderr),
		newActionCmd(stdout, stderr),
		newImportCmd(stdout, stderr),
		newWritebackCmd(stdout, stderr),
		newObjectSetCmd(stdout, stderr),
		newQuiverCmd(stdout, stderr),
		newNotifyCmd(stdout, stderr),
		newMaterializeCmd(stdout, stderr),
		newComplianceCmd(stdout, stderr),
		newCompassCmd(stdout, stderr),
		newScenarioCmd(stdout, stderr),
		newApprovalCmd(stdout, stderr),
		newHealthCmd(stdout, stderr),
		newUsageCmd(stdout, stderr),
		newReportCmd(stdout, stderr),
		newScheduledActionsCmd(stdout, stderr),
		newSavedViewsCmd(stdout, stderr),
		newCipherCmd(stdout, stderr),
		newSecurityCmd(stdout, stderr),
		newPurposeCmd(stdout, stderr),
		newEmergencyCmd(stdout, stderr),
		newRecertCmd(stdout, stderr),
		newMigrationsCmd(stdout, stderr),
		newFederationCmd(stdout, stderr),
		newHyperAutoCmd(stdout, stderr),
		newStorageCmd(stdout, stderr),
		newEventsCmd(stdout, stderr),
		newQuarantineCmd(stdout, stderr),
		newMDMCmd(stdout, stderr),
		newGraphCmd(stdout, stderr),
		newProcessCmd(stdout, stderr),
		newFinOpsCmd(stdout, stderr),
		newMediaCmd(stdout, stderr),
		&cobra.Command{
			Use:   "version",
			Short: "Print version",
			Run:   func(*cobra.Command, []string) { fmt.Fprintln(stdout, version) },
		},
	)
	return root
}

func dirArg(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	return "ontology"
}

func compileDir(dir string) (*spec.CompiledOntology, spec.Diagnostics) {
	ont, diags, _ := loadAndCompileWithImports(dir, nil, false)
	return ont, diags
}

// loadAndCompile loads and compiles dir; with schema it also checks every file against the JSON
// Schemas (SCH001). It returns the loaded files for callers that report locations.
func loadAndCompile(dir string, schema bool) (*spec.CompiledOntology, spec.Diagnostics, []*spec.File) {
	return loadAndCompileWithImports(dir, nil, schema)
}

// loadAndCompileWithImports compiles optional --import upstream directories first and passes
// them to spec.CompileWithOptions for cross-ontology contract validation (FD001/FD002).
func loadAndCompileWithImports(dir string, importDirs []string, schema bool) (*spec.CompiledOntology, spec.Diagnostics, []*spec.File) {
	var all spec.Diagnostics
	upstream := map[string]*spec.CompiledOntology{}
	for _, impDir := range importDirs {
		upFiles, upLoadDiags := spec.LoadFS(os.DirFS(impDir), filepath.ToSlash(filepath.Clean(impDir)))
		upOnt, upCompDiags := spec.CompileWithOptions(upFiles, spec.CompileOptions{Upstream: upstream})
		all = append(all, upLoadDiags...)
		all = append(all, upCompDiags...)
		if upOnt != nil && upOnt.APIName != "" {
			if upOnt.Version <= 0 {
				upOnt.Version = 1
			}
			upstream[upOnt.APIName] = upOnt
		}
	}
	files, diags := spec.LoadFS(os.DirFS(dir), filepath.ToSlash(filepath.Clean(dir)))
	ont, cdiags := spec.CompileWithOptions(files, spec.CompileOptions{Upstream: upstream})
	all = append(all, diags...)
	all = append(all, cdiags...)
	if schema {
		v, err := schemacheck.New()
		if err != nil {
			all = append(all, spec.Diagnostic{Code: schemacheck.Code, Severity: spec.SevError,
				Message: "cannot compile the embedded JSON Schemas: " + err.Error()})
		} else {
			all = append(all, v.Check(files)...)
		}
	}
	all.Sort()
	return ont, all, files
}

func newValidateCmd(out io.Writer) *cobra.Command {
	var format string
	var strict, schema bool
	var importDirs []string
	cmd := &cobra.Command{
		Use:   "validate [dir]",
		Short: "Compile and validate ontology YAML (exit 1 on errors)",
		Long: "Compile and validate ontology YAML (exit 1 on errors).\n\n" +
			"--schema also checks every file against the JSON Schemas in schemas/ (SCH001).\n" +
			"--import <dir> loads upstream exported ontology directories for FD001/FD002 federation validation (repeatable).\n" +
			"--format sarif writes SARIF 2.1.0 for GitHub code scanning.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			dir := dirArg(args)
			_, diags, files := loadAndCompileWithImports(dir, importDirs, schema)
			var err error
			if format == "sarif" {
				err = writeSARIF(out, diags, sarifFallback(dir, files))
			} else {
				err = printDiagnostics(out, diags, format)
			}
			if err != nil {
				return err
			}
			if diags.HasErrors(strict) {
				return errFailed
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "text", "output format: text|json|sarif")
	cmd.Flags().BoolVar(&strict, "strict", false, "treat warnings as errors")
	cmd.Flags().BoolVar(&schema, "schema", false, "also validate every file against the JSON Schemas (schemas/*.schema.json)")
	cmd.Flags().StringArrayVar(&importDirs, "import", nil, "upstream ontology directory to resolve cross-ontology imports (repeatable)")
	return cmd
}

func newExportCmd(stdout, stderr io.Writer) *cobra.Command {
	var importDirs []string
	cmd := &cobra.Command{
		Use:   "export [dir]",
		Short: "Print the compiled ontology as JSON",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			ont, diags, _ := loadAndCompileWithImports(dirArg(args), importDirs, false)
			if diags.HasErrors(false) {
				if err := printDiagnostics(stderr, diags, "text"); err != nil {
					return err
				}
				return errFailed
			}
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(ont)
		},
	}
	cmd.Flags().StringArrayVar(&importDirs, "import", nil, "upstream ontology directory to resolve cross-ontology imports (repeatable)")
	return cmd
}

func newDDLCmd(stdout, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "ddl [dir]",
		Short: "Print idempotent PostgreSQL DDL for the object tables",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			ont, diags := compileDir(dirArg(args))
			if diags.HasErrors(false) {
				if err := printDiagnostics(stderr, diags, "text"); err != nil {
					return err
				}
				return errFailed
			}
			stmts, err := objstore.GenerateDDL(ont)
			if err != nil {
				return err
			}
			for _, st := range stmts {
				fmt.Fprintln(stdout, st+";")
			}
			indexes, err := objstore.DeclaredIndexes(ont)
			if err != nil {
				return err
			}
			if len(indexes) > 0 {
				fmt.Fprintln(stdout, "\n-- Declared indexes. Run them one by one, outside a transaction; OMS does so after a publish.")
			}
			for _, ix := range indexes {
				fmt.Fprintln(stdout, ix.Create+";")
			}
			return nil
		},
	}
}

func newDiffCmd(stdout, stderr io.Writer) *cobra.Command {
	var against, againstServer, format, actor string
	var allowTighten bool
	var serverVersion int64
	cmd := &cobra.Command{
		Use:   "diff [dir]",
		Short: "Diff an ontology against a compiled baseline (--against file.json or --against-server OMS)",
		Long: "Diff an ontology against a compiled baseline and check its migrations.\n\n" +
			"The baseline is a compiled JSON file (--against, from `ontoctl export`) or the active (or\n" +
			"--version) version on an OMS (--against-server, authenticated with ONTO_TOKEN or the\n" +
			"`ontoctl login` profile). Exit 1 when a breaking change lacks a migration (PUB002) or a\n" +
			"declared migration does not match the change (MG001).",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			newOnt, diags := compileDir(dirArg(args))
			if diags.HasErrors(false) {
				if err := printDiagnostics(stderr, diags, "text"); err != nil {
					return err
				}
				return errFailed
			}
			if against != "" && againstServer != "" {
				return fmt.Errorf("use either --against or --against-server")
			}
			var oldOnt *spec.CompiledOntology
			switch {
			case against != "":
				data, err := os.ReadFile(against)
				if err != nil {
					return fmt.Errorf("read --against: %w", err)
				}
				oldOnt = &spec.CompiledOntology{}
				if err := json.Unmarshal(data, oldOnt); err != nil {
					return fmt.Errorf("parse --against JSON: %w", err)
				}
			case againstServer != "":
				var err error
				oldOnt, err = fetchCompiled(cmd.Context(), againstServer, newOnt.APIName, serverVersion, actor)
				if err != nil {
					return err
				}
				if oldOnt == nil {
					fmt.Fprintf(stderr, "%s has no active version on %s: comparing against an empty ontology\n", newOnt.APIName, againstServer)
				}
			}
			cs := spec.Diff(oldOnt, newOnt)
			missing := spec.MigrationCoverage(cs, newOnt.Migrations)
			plan := spec.PlanMigrations(oldOnt, newOnt)
			if err := printChangeSet(stdout, cs, missing, plan, format); err != nil {
				return err
			}
			// PUB002: breaking changes without migrations fail the command (CI gate); so do MG001.
			blocking := 0
			for _, c := range missing {
				if c.Kind == spec.TightenConstraint && allowTighten {
					continue
				}
				blocking++
			}
			if blocking > 0 || plan.Diagnostics.HasErrors(false) {
				return errFailed
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&against, "against", "", "path to a previously compiled ontology JSON (from `ontoctl export`)")
	cmd.Flags().StringVar(&againstServer, "against-server", "", "OMS base URL: compare with its active version (or --version)")
	cmd.Flags().Int64Var(&serverVersion, "version", 0, "with --against-server: compare with this version instead of the active one")
	cmd.Flags().StringVar(&actor, "actor", "", "identity for a development OMS (X-Actor; default $ONTO_ACTOR)")
	cmd.Flags().StringVar(&format, "format", "text", "output format: text|json|markdown")
	cmd.Flags().BoolVar(&allowTighten, "allow-constraint-tightening", false, "do not fail on tightened constraints")
	return cmd
}

func printChangeSet(w io.Writer, cs spec.ChangeSet, missing []spec.Change, plan spec.MigrationPlan, format string) error {
	switch format {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Changes        []spec.Change      `json:"changes"`
			MissingMigrate []spec.Change      `json:"missingMigrations"`
			Migrations     spec.MigrationPlan `json:"migrations"`
		}{cs.Changes, missing, plan})
	case "markdown":
		fmt.Fprintln(w, "| Change | Path | Breaking |")
		fmt.Fprintln(w, "|---|---|---|")
		for _, c := range cs.Changes {
			fmt.Fprintf(w, "| %s | %s | %t |\n", c.Kind, c.Path, c.Breaking)
		}
		if len(missing) > 0 {
			fmt.Fprintln(w, "\n**Breaking changes missing a migration:**")
			for _, c := range missing {
				fmt.Fprintf(w, "- %s %s: %s\n", c.Kind, c.Path, c.Detail)
			}
		}
		if len(plan.Apply) > 0 {
			fmt.Fprintln(w, "\n**Migrations applied by this version:**")
			for _, m := range plan.Apply {
				fmt.Fprintf(w, "- %s\n", describeMigration(m))
			}
		}
		for _, d := range plan.Diagnostics {
			fmt.Fprintf(w, "- %s %s: %s\n", d.Code, d.Path, d.Message)
		}
		return nil
	case "text":
		for _, c := range cs.Changes {
			tag := " "
			if c.Breaking {
				tag = "!"
			}
			fmt.Fprintf(w, "[%s] %s %s", tag, c.Kind, c.Path)
			if c.Detail != "" {
				fmt.Fprintf(w, " — %s", c.Detail)
			}
			fmt.Fprintln(w)
		}
		if len(missing) > 0 {
			fmt.Fprintf(w, "\n%d breaking change(s) without a migration:\n", len(missing))
			for _, c := range missing {
				fmt.Fprintf(w, "  PUB002 %s %s\n", c.Kind, c.Path)
			}
		}
		if len(plan.Apply) > 0 {
			fmt.Fprintln(w, "\nmigrations applied by this version:")
			for _, m := range plan.Apply {
				fmt.Fprintf(w, "  %s\n", describeMigration(m))
			}
		}
		for _, d := range plan.Diagnostics {
			fmt.Fprintf(w, "  %s %s %s: %s\n", d.Severity, d.Code, d.Path, d.Message)
		}
		return nil
	default:
		return fmt.Errorf("unsupported format %q (want text|json|markdown)", format)
	}
}

// describeMigration renders a migration on one line, e.g. "renameProperty WorkOrder.tailNo -> tailNumber".
func describeMigration(m spec.Migration) string {
	switch m.Type {
	case spec.MigRenameProperty:
		return fmt.Sprintf("%s %s.%s -> %s", m.Type, m.ObjectType, m.From, m.To)
	case spec.MigDropObjectType, spec.MigDropAllEdits:
		if m.ID != "" {
			return fmt.Sprintf("%s %s (id %s)", m.Type, m.ObjectType, m.ID)
		}
		return fmt.Sprintf("%s %s", m.Type, m.ObjectType)
	case spec.MigBackfill:
		return fmt.Sprintf("%s %s.%s = %v", m.Type, m.ObjectType, m.Property, m.Default)
	}
	return fmt.Sprintf("%s %s.%s", m.Type, m.ObjectType, m.Property)
}

func printDiagnostics(w io.Writer, diags spec.Diagnostics, format string) error {
	switch format {
	case "text":
		for _, d := range diags {
			fmt.Fprintln(w, d.String())
		}
		e, wn := diags.Count()
		fmt.Fprintf(w, "%d error(s), %d warning(s)\n", e, wn)
		return nil
	case "json":
		if diags == nil {
			diags = spec.Diagnostics{}
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Diagnostics spec.Diagnostics `json:"diagnostics"`
		}{diags})
	default:
		return fmt.Errorf("unsupported format %q (want text|json)", format)
	}
}
