package spec

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// FunctionTestExpect declares the expected contract assertion for a managed FunctionType test case.
type FunctionTestExpect struct {
	HasOutput     bool   `yaml:"-" json:"hasOutput,omitempty"`
	Output        any    `yaml:"output,omitempty" json:"output,omitempty"`
	ErrorCode     string `yaml:"errorCode,omitempty" json:"errorCode,omitempty"`
	MaxDurationMs int    `yaml:"maxDurationMs,omitempty" json:"maxDurationMs,omitempty"`
}

// FunctionTest declares one declarative contract regression test case for a FunctionType (Rule FT010).
type FunctionTest struct {
	APIName      string                      `yaml:"apiName" json:"apiName"`
	DisplayName  string                      `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description  string                      `yaml:"description,omitempty" json:"description,omitempty"`
	FunctionType string                      `yaml:"functionType" json:"functionType"`
	Inputs       map[string]any              `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	MockObjects  map[string][]map[string]any `yaml:"mockObjects,omitempty" json:"mockObjects,omitempty"`
	Expect       FunctionTestExpect          `yaml:"expect" json:"expect"`
	Pos          SourcePos                   `yaml:"-" json:"-"`
}

type rawFunctionTest struct {
	APIName      string                      `yaml:"apiName"`
	DisplayName  string                      `yaml:"displayName"`
	Description  string                      `yaml:"description"`
	FunctionType string                      `yaml:"functionType"`
	Inputs       map[string]any              `yaml:"inputs"`
	MockObjects  map[string][]map[string]any `yaml:"mockObjects"`
	Expect       *rawFunctionTestExpect      `yaml:"expect"`
}

type rawFunctionTestExpect struct {
	Output        any    `yaml:"output"`
	ErrorCode     string `yaml:"errorCode"`
	MaxDurationMs int    `yaml:"maxDurationMs"`
}

func (c *compiler) addFunctionTest(f *File, n *yaml.Node) {
	var r rawFunctionTest
	if c.decode(f.Path, n, &r, "functionTests") {
		c.functionTests = append(c.functionTests, located[rawFunctionTest]{r, n, f.Path})
	}
}

func (c *compiler) compileFunctionTest(l located[rawFunctionTest]) {
	r := l.v
	pos := posOf(l.file, l.node)
	p := "functionTests." + r.APIName
	if r.APIName == "" {
		p = "functionTests"
	}
	c.checkKeys(l.file, l.node, p, "apiName", "displayName", "description", "functionType", "inputs", "mockObjects", "expect")

	if !reMemberName.MatchString(r.APIName) {
		c.errf("FT010", fieldPos(l.file, l.node, "apiName"), p+".apiName",
			"functionTest apiName %q must match %s", r.APIName, reMemberName.String())
		return
	}
	if _, dup := c.out.FunctionTests[r.APIName]; dup {
		c.errf("FT010", fieldPos(l.file, l.node, "apiName"), p+".apiName",
			"duplicate functionTest apiName %q", r.APIName)
		return
	}
	ftName := strings.TrimSpace(r.FunctionType)
	ft := c.out.FunctionTypes[ftName]
	if ft == nil {
		c.errf("FT010", fieldPos(l.file, l.node, "functionType"), p+".functionType",
			"functionTest %q references unknown functionType %q", r.APIName, r.FunctionType)
		return
	}

	// Validate inputs against declared function parameters.
	for paramName, param := range ft.Parameters {
		if param.Required && param.Default == nil {
			if _, ok := r.Inputs[paramName]; !ok {
				c.errf("FT010", fieldPos(l.file, l.node, "inputs"), p+".inputs."+paramName,
					"functionTest %q is missing required input parameter %q of functionType %q", r.APIName, paramName, ftName)
			}
		}
	}
	for inName := range r.Inputs {
		if _, ok := ft.Parameters[inName]; !ok {
			c.errf("FT010", fieldPos(l.file, l.node, "inputs"), p+".inputs."+inName,
				"functionTest %q supplies unknown input parameter %q (not declared on functionType %q)", r.APIName, inName, ftName)
		}
	}

	// Validate mockObjects reference known ObjectTypes.
	for otName, rows := range r.MockObjects {
		ot := c.out.ObjectTypes[otName]
		if ot == nil {
			c.errf("FT010", fieldPos(l.file, l.node, "mockObjects"), p+".mockObjects."+otName,
				"functionTest %q mockObjects references unknown objectType %q", r.APIName, otName)
			continue
		}
		for idx, row := range rows {
			if _, hasPK := row[ot.PrimaryKey]; !hasPK {
				c.errf("FT010", fieldPos(l.file, l.node, "mockObjects"), p+".mockObjects."+otName,
					"functionTest %q mockObjects.%s[%d] is missing primary key property %q", r.APIName, otName, idx, ot.PrimaryKey)
			}
		}
	}

	// Validate expect block: must declare exactly one of output or errorCode, and non-negative maxDurationMs.
	expectNode := mapValueNode(l.node, "expect")
	if r.Expect == nil || expectNode == nil {
		c.errf("FT010", pos, p+".expect", "functionTest %q must declare an expect block with output or errorCode", r.APIName)
		return
	}
	c.checkKeys(l.file, expectNode, p+".expect", "output", "errorCode", "maxDurationMs")
	hasOutput := mapValueNode(expectNode, "output") != nil
	errCode := strings.TrimSpace(r.Expect.ErrorCode)
	if hasOutput && errCode != "" {
		c.errf("FT010", fieldPos(l.file, expectNode, "errorCode"), p+".expect",
			"functionTest %q expect cannot declare both output and errorCode", r.APIName)
	}
	if !hasOutput && errCode == "" {
		c.errf("FT010", posOf(l.file, expectNode), p+".expect",
			"functionTest %q expect must declare either output or errorCode", r.APIName)
	}
	if r.Expect.MaxDurationMs < 0 {
		c.errf("FT010", fieldPos(l.file, expectNode, "maxDurationMs"), p+".expect.maxDurationMs",
			"functionTest %q expect.maxDurationMs must be >= 0", r.APIName)
	}

	displayName := strings.TrimSpace(r.DisplayName)
	if displayName == "" {
		displayName = r.APIName
	}
	inputs := r.Inputs
	if inputs == nil {
		inputs = map[string]any{}
	}
	c.out.FunctionTests[r.APIName] = &FunctionTest{
		APIName:      r.APIName,
		DisplayName:  displayName,
		Description:  strings.TrimSpace(r.Description),
		FunctionType: ftName,
		Inputs:       inputs,
		MockObjects:  r.MockObjects,
		Expect: FunctionTestExpect{
			HasOutput:     hasOutput,
			Output:        r.Expect.Output,
			ErrorCode:     errCode,
			MaxDurationMs: r.Expect.MaxDurationMs,
		},
		Pos: pos,
	}
}

func mapValueNode(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}
