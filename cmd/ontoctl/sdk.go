package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/codegen"
	"github.com/acme/ontology/internal/spec"
)

func newSDKCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "sdk", Short: "Generate typed client SDKs"}
	cmd.AddCommand(newSDKGenerateCmd(stdout, stderr))
	return cmd
}

func newSDKGenerateCmd(stdout, stderr io.Writer) *cobra.Command {
	var lang, out, header, javaPackage, javaClass, goPackage string
	var version int64
	cmd := &cobra.Command{
		Use:   "generate [dir]",
		Short: "Generate a typed client (TypeScript, Python, Java or Go; one self-contained file, no dependencies)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			var gen func(*spec.CompiledOntology, codegen.Options) ([]byte, error)
			switch lang {
			case "ts", "typescript":
				gen = codegen.TypeScript
			case "py", "python":
				gen = codegen.Python
			case "java":
				gen = codegen.Java
			case "go", "golang":
				gen = codegen.Go
			default:
				return fmt.Errorf("unsupported --lang %q (supported: ts, python, java, go)", lang)
			}
			ont, diags := compileDir(dirArg(args))
			if diags.HasErrors(false) {
				if err := printDiagnostics(stderr, diags, "text"); err != nil {
					return err
				}
				return errFailed
			}
			ont.Version = version
			src, err := gen(ont, codegen.Options{Header: header, JavaPackage: javaPackage, JavaClass: javaClass, GoPackage: goPackage})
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
	cmd.Flags().StringVar(&lang, "lang", "ts", "target language: ts, python, java or go")
	cmd.Flags().StringVarP(&out, "out", "o", "", "output file (default stdout)")
	cmd.Flags().StringVar(&header, "header", "", "extra comment line, e.g. the source commit")
	cmd.Flags().Int64Var(&version, "ontology-version", 0, "OMS version the SDK targets (recorded as ONTOLOGY_VERSION)")
	cmd.Flags().StringVar(&javaPackage, "java-package", "", "Java package (default com.acme.ontology.<ontology>)")
	cmd.Flags().StringVar(&javaClass, "java-class", "", "Java class name (default <Ontology>Ontology; the file must be named <class>.java)")
	cmd.Flags().StringVar(&goPackage, "go-package", "", "Go package name (default derived from ontology apiName)")
	return cmd
}
