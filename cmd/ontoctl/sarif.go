package main

import (
	"encoding/json"
	"io"
	"net/url"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// SARIF 2.1.0 output for GitHub code scanning (`ontoctl validate --format sarif`). Rule metadata
// comes from spec.DiagRules; locations from the diagnostics' source positions, which are paths as
// given on the command line, so run ontoctl from the repository root with a relative directory.

const sarifSchema = "https://json.schemastore.org/sarif-2.1.0.json"

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool       sarifTool     `json:"tool"`
	ColumnKind string        `json:"columnKind"`
	Results    []sarifResult `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	Version        string      `json:"version,omitempty"`
	InformationURI string      `json:"informationUri,omitempty"`
	Rules          []sarifRule `json:"rules"`
}

type sarifText struct {
	Text string `json:"text"`
}

type sarifLevel struct {
	Level string `json:"level"`
}

type sarifRule struct {
	ID                   string     `json:"id"`
	ShortDescription     sarifText  `json:"shortDescription"`
	FullDescription      sarifText  `json:"fullDescription"`
	DefaultConfiguration sarifLevel `json:"defaultConfiguration"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	RuleIndex int             `json:"ruleIndex"`
	Level     string          `json:"level"`
	Message   sarifText       `json:"message"`
	Locations []sarifLocation `json:"locations"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysical `json:"physicalLocation"`
}

type sarifPhysical struct {
	ArtifactLocation sarifArtifact `json:"artifactLocation"`
	Region           sarifRegion   `json:"region"`
}

type sarifArtifact struct {
	URI string `json:"uri"`
}

type sarifRegion struct {
	StartLine   int `json:"startLine"`
	StartColumn int `json:"startColumn,omitempty"`
}

func sarifLevelOf(s spec.Severity) string {
	if s == spec.SevWarning {
		return "warning"
	}
	return "error"
}

// sarifFallback is the location for diagnostics without a file (e.g. G001 "no ontology"): the
// first source file, or the directory itself.
func sarifFallback(dir string, files []*spec.File) string {
	if len(files) > 0 {
		return files[0].Path
	}
	return strings.TrimSuffix(strings.ReplaceAll(dir, "\\", "/"), "/")
}

func sarifURI(path string) string {
	return (&url.URL{Path: strings.TrimPrefix(path, "./")}).String()
}

// buildSARIF converts diagnostics into a SARIF log.
func buildSARIF(diags spec.Diagnostics, fallback string) sarifLog {
	var rules []sarifRule
	index := map[string]int{}
	addRule := func(r spec.DiagRule) int {
		if i, ok := index[r.Code]; ok {
			return i
		}
		index[r.Code] = len(rules)
		rules = append(rules, sarifRule{ID: r.Code, ShortDescription: sarifText{r.Title},
			FullDescription: sarifText{r.Description}, DefaultConfiguration: sarifLevel{sarifLevelOf(r.Severity)}})
		return index[r.Code]
	}
	for _, r := range spec.DiagRules {
		addRule(r)
	}
	results := make([]sarifResult, 0, len(diags))
	for _, d := range diags {
		msg := d.Message
		if d.Path != "" {
			msg = d.Path + ": " + msg
		}
		file, region := d.Pos.File, sarifRegion{StartLine: d.Pos.Line, StartColumn: d.Pos.Col}
		if file == "" {
			file = fallback
		}
		if region.StartLine < 1 {
			region = sarifRegion{StartLine: 1}
		}
		results = append(results, sarifResult{
			RuleID:    d.Code,
			RuleIndex: addRule(spec.DiagRuleFor(d.Code)),
			Level:     sarifLevelOf(d.Severity),
			Message:   sarifText{msg},
			Locations: []sarifLocation{{PhysicalLocation: sarifPhysical{
				ArtifactLocation: sarifArtifact{URI: sarifURI(file)}, Region: region}}},
		})
	}
	return sarifLog{Schema: sarifSchema, Version: "2.1.0", Runs: []sarifRun{{
		Tool: sarifTool{Driver: sarifDriver{Name: "ontoctl", Version: version,
			InformationURI: "https://github.com/z-fenix/ontology-go", Rules: rules}},
		ColumnKind: "unicodeCodePoints",
		Results:    results,
	}}}
}

func writeSARIF(w io.Writer, diags spec.Diagnostics, fallback string) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(buildSARIF(diags, fallback))
}
