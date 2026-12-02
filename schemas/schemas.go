// Package schemas embeds the JSON Schemas (draft 2020-12) of the ontology YAML files, used by
// `ontoctl validate --schema` and by editors (yaml-language-server).
package schemas

import "embed"

// FS holds every *.schema.json file of this directory.
//
//go:embed *.schema.json
var FS embed.FS

// Root is the schema accepting any ontology file: exactly one top-level kind.
const Root = "ontology-file.schema.json"
