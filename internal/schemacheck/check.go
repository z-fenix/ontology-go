// Package schemacheck validates ontology YAML files against the JSON Schemas in schemas/ and
// reports violations as SCH001 diagnostics at the offending YAML node.
//
// The compiler (internal/spec) remains the authority: it checks everything the schemas check and
// more (references, CEL, types). The schemas give editors completion and early errors, and
// `ontoctl validate --schema` keeps them honest against the same files.
package schemacheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/schemas"
)

// Code is the diagnostic code of schema violations.
const Code = "SCH001"

// baseURL names the embedded schemas; it is never fetched (every resource is added up front).
const baseURL = "https://ontology.invalid/schemas/"

// Validator holds the compiled root schema.
type Validator struct {
	root    *jsonschema.Schema
	printer *message.Printer
}

// New compiles the embedded schemas.
func New() (*Validator, error) {
	return NewFS(schemas.FS)
}

// NewFS compiles the schemas in fsys (the *.schema.json files, with schemas.Root among them).
func NewFS(fsys fs.FS) (*Validator, error) {
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	names, err := fs.Glob(fsys, "*.schema.json")
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, err
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if err := c.AddResource(baseURL+name, doc); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	root, err := c.Compile(baseURL + schemas.Root)
	if err != nil {
		return nil, err
	}
	return &Validator{root: root, printer: message.NewPrinter(language.English)}, nil
}

// Check validates each file and returns SCH001 diagnostics, sorted.
func (v *Validator) Check(files []*spec.File) spec.Diagnostics {
	var out spec.Diagnostics
	for _, f := range files {
		out = append(out, v.checkFile(f)...)
	}
	out.Sort()
	return out
}

func (v *Validator) checkFile(f *spec.File) spec.Diagnostics {
	diag := func(n *yaml.Node, path, msg string) spec.Diagnostic {
		pos := spec.SourcePos{File: f.Path}
		if n != nil {
			pos.Line, pos.Col = n.Line, n.Column
		}
		return spec.Diagnostic{Code: Code, Severity: spec.SevError, Message: msg, Path: path, Pos: pos}
	}
	inst, err := instance(f.Root)
	if err != nil {
		return spec.Diagnostics{diag(f.Root, "", err.Error())}
	}
	err = v.root.Validate(inst)
	if err == nil {
		return nil
	}
	var ve *jsonschema.ValidationError
	if !errors.As(err, &ve) {
		return spec.Diagnostics{diag(f.Root, "", err.Error())}
	}
	seen := map[string]bool{}
	var out spec.Diagnostics
	for _, leaf := range leaves(ve) {
		msg := leaf.ErrorKind.LocalizedString(v.printer)
		path := strings.Join(leaf.InstanceLocation, ".")
		if seen[path+"\x00"+msg] {
			continue
		}
		seen[path+"\x00"+msg] = true
		out = append(out, diag(locate(f.Root, leaf.InstanceLocation), path, msg))
	}
	return out
}

// leaves returns the errors without causes: the individual keyword failures.
func leaves(e *jsonschema.ValidationError) []*jsonschema.ValidationError {
	if len(e.Causes) == 0 {
		return []*jsonschema.ValidationError{e}
	}
	var out []*jsonschema.ValidationError
	for _, c := range e.Causes {
		out = append(out, leaves(c)...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.Join(out[i].InstanceLocation, "/") < strings.Join(out[j].InstanceLocation, "/")
	})
	return out
}

// locate returns the node at a JSON-pointer-like location; for a mapping entry it returns the key
// node, which is where an editor should point. It stops at the deepest node that exists.
func locate(n *yaml.Node, loc []string) *yaml.Node {
	cur, at := n, n
	for _, tok := range loc {
		for cur != nil && cur.Kind == yaml.AliasNode {
			cur = cur.Alias
		}
		if cur == nil {
			return at
		}
		switch cur.Kind {
		case yaml.MappingNode:
			var next *yaml.Node
			for i := 0; i+1 < len(cur.Content); i += 2 {
				if cur.Content[i].Value == tok {
					at, next = cur.Content[i], cur.Content[i+1]
					break
				}
			}
			if next == nil {
				return at
			}
			cur = next
		case yaml.SequenceNode:
			var idx int
			if _, err := fmt.Sscanf(tok, "%d", &idx); err != nil || idx < 0 || idx >= len(cur.Content) {
				return at
			}
			cur = cur.Content[idx]
			at = cur
		default:
			return at
		}
	}
	return at
}

// instance converts a YAML node into the JSON value the validator expects (numbers as
// json.Number, via jsonschema.UnmarshalJSON). Mapping keys are taken verbatim, so YAML 1.1
// spellings such as `on:` stay strings, as they do for the compiler.
func instance(n *yaml.Node) (any, error) {
	v, err := plain(n, 0)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("cannot represent the document as JSON: %w", err)
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(raw))
}

func plain(n *yaml.Node, depth int) (any, error) {
	if depth > 100 {
		return nil, errors.New("document is nested too deeply")
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return plain(n.Content[0], depth+1)
	case yaml.AliasNode:
		return plain(n.Alias, depth+1)
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			v, err := plain(n.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			m[n.Content[i].Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := plain(c, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	switch n.ShortTag() {
	case "!!int", "!!float", "!!bool", "!!null":
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, err
		}
		return v, nil
	}
	return n.Value, nil
}
