package spec

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// FunctionTestPrincipal declares the simulated caller principal under which a contract test executes
// so security trimming (Markings, clearance, RestrictedView, PBAC purpose, and maskingPolicy) can be tested deterministically.
type FunctionTestPrincipal struct {
	ID         string         `yaml:"id,omitempty" json:"id,omitempty"`
	Kind       string         `yaml:"kind,omitempty" json:"kind,omitempty"`
	Groups     []string       `yaml:"groups,omitempty" json:"groups,omitempty"`
	Roles      []string       `yaml:"roles,omitempty" json:"roles,omitempty"`
	Markings   []string       `yaml:"markings,omitempty" json:"markings,omitempty"`
	Clearance  string         `yaml:"clearance,omitempty" json:"clearance,omitempty"`
	Purpose    string         `yaml:"purpose,omitempty" json:"purpose,omitempty"`
	Purposes   []string       `yaml:"purposes,omitempty" json:"purposes,omitempty"`
	Email      string         `yaml:"email,omitempty" json:"email,omitempty"`
	Department string         `yaml:"department,omitempty" json:"department,omitempty"`
	Attributes map[string]any `yaml:"attributes,omitempty" json:"attributes,omitempty"`
}

// FunctionTestMockLink declares one synthetic relationship edge (optionally with edge properties and markings)
// available to /search-around and ObjectSet graph queries during a contract test.
type FunctionTestMockLink struct {
	From       string         `yaml:"from" json:"from"`
	To         string         `yaml:"to" json:"to"`
	Properties map[string]any `yaml:"properties,omitempty" json:"properties,omitempty"`
	Markings   []string       `yaml:"markings,omitempty" json:"markings,omitempty"`
}

// FunctionTestExpect declares the expected contract assertion for a managed FunctionType test case.
type FunctionTestExpect struct {
	HasOutput     bool           `yaml:"-" json:"hasOutput,omitempty"`
	Output        any            `yaml:"output,omitempty" json:"output,omitempty"`
	BlockOutputs  map[string]any `yaml:"blockOutputs,omitempty" json:"blockOutputs,omitempty"`
	ErrorCode     string         `yaml:"errorCode,omitempty" json:"errorCode,omitempty"`
	MaxDurationMs int            `yaml:"maxDurationMs,omitempty" json:"maxDurationMs,omitempty"`
}

// FunctionTest declares one declarative contract regression test case for a FunctionType (Rule FT010).
type FunctionTest struct {
	APIName          string                            `yaml:"apiName" json:"apiName"`
	DisplayName      string                            `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description      string                            `yaml:"description,omitempty" json:"description,omitempty"`
	FunctionType     string                            `yaml:"functionType" json:"functionType"`
	AsPrincipal      *FunctionTestPrincipal            `yaml:"asPrincipal,omitempty" json:"asPrincipal,omitempty"`
	Inputs           map[string]any                    `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	MockObjects      map[string][]map[string]any       `yaml:"mockObjects,omitempty" json:"mockObjects,omitempty"`
	MockLinks        map[string][]FunctionTestMockLink `yaml:"mockLinks,omitempty" json:"mockLinks,omitempty"`
	HasMockLLMOutput bool                              `yaml:"-" json:"hasMockLlmOutput,omitempty"`
	MockLLMOutput    any                               `yaml:"mockLlmOutput,omitempty" json:"mockLlmOutput,omitempty"`
	MockBlockOutputs map[string]any                    `yaml:"mockBlockOutputs,omitempty" json:"mockBlockOutputs,omitempty"`
	Expect           FunctionTestExpect                `yaml:"expect" json:"expect"`
	Pos              SourcePos                         `yaml:"-" json:"-"`
}

type rawFunctionTest struct {
	APIName          string                            `yaml:"apiName"`
	DisplayName      string                            `yaml:"displayName"`
	Description      string                            `yaml:"description"`
	FunctionType     string                            `yaml:"functionType"`
	AsPrincipal      *FunctionTestPrincipal            `yaml:"asPrincipal"`
	Inputs           map[string]any                    `yaml:"inputs"`
	MockObjects      map[string][]map[string]any       `yaml:"mockObjects"`
	MockLinks        map[string][]FunctionTestMockLink `yaml:"mockLinks"`
	MockLLMOutput    any                               `yaml:"mockLlmOutput"`
	MockBlockOutputs map[string]any                    `yaml:"mockBlockOutputs"`
	Expect           *rawFunctionTestExpect            `yaml:"expect"`
}

type rawFunctionTestExpect struct {
	Output        any            `yaml:"output"`
	BlockOutputs  map[string]any `yaml:"blockOutputs"`
	ErrorCode     string         `yaml:"errorCode"`
	MaxDurationMs int            `yaml:"maxDurationMs"`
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
	c.checkKeys(l.file, l.node, p,
		"apiName", "displayName", "description", "functionType",
		"asPrincipal", "inputs", "mockObjects", "mockLinks", "mockLlmOutput", "mockBlockOutputs", "expect")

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

	// Validate optional asPrincipal block.
	var asPrincipal *FunctionTestPrincipal
	if apNode := mapValueNode(l.node, "asPrincipal"); apNode != nil && r.AsPrincipal != nil {
		c.checkKeys(l.file, apNode, p+".asPrincipal",
			"id", "kind", "groups", "roles", "markings", "clearance", "purpose", "purposes", "email", "department", "attributes")
		ap := *r.AsPrincipal
		ap.ID = strings.TrimSpace(ap.ID)
		ap.Kind = strings.ToUpper(strings.TrimSpace(ap.Kind))
		if ap.Kind != "" && ap.Kind != "USER" && ap.Kind != "AGENT" && ap.Kind != "SERVICE" {
			c.errf("FT010", fieldPos(l.file, apNode, "kind"), p+".asPrincipal.kind",
				"functionTest %q asPrincipal.kind %q must be USER, AGENT, or SERVICE", r.APIName, r.AsPrincipal.Kind)
		}
		ap.Clearance = strings.ToUpper(strings.TrimSpace(ap.Clearance))
		if ap.Clearance != "" {
			switch Sensitivity(ap.Clearance) {
			case SensPublic, SensInternal, SensConfidential, SensRestricted:
			default:
				c.errf("FT010", fieldPos(l.file, apNode, "clearance"), p+".asPrincipal.clearance",
					"functionTest %q asPrincipal.clearance %q must be PUBLIC, INTERNAL, CONFIDENTIAL, or RESTRICTED", r.APIName, r.AsPrincipal.Clearance)
			}
		}
		normMarkings := make([]string, 0, len(ap.Markings))
		for _, m := range ap.Markings {
			nm := strings.ToUpper(strings.TrimSpace(m))
			if !reMarkingToken.MatchString(nm) {
				c.errf("FT010", fieldPos(l.file, apNode, "markings"), p+".asPrincipal.markings",
					"functionTest %q asPrincipal.markings contains invalid marking %q (expected CATEGORY:VALUE)", r.APIName, m)
				continue
			}
			normMarkings = append(normMarkings, nm)
		}
		ap.Markings = normMarkings
		ap.Purpose = strings.TrimSpace(ap.Purpose)
		ap.Email = strings.TrimSpace(ap.Email)
		ap.Department = strings.TrimSpace(ap.Department)
		asPrincipal = &ap
	}

	// Validate mockLlmOutput and mockBlockOutputs: only valid on kind: llm functions.
	hasMockLLMOutput := mapValueNode(l.node, "mockLlmOutput") != nil
	if hasMockLLMOutput && !ft.IsLLM() {
		c.errf("FT010", fieldPos(l.file, l.node, "mockLlmOutput"), p+".mockLlmOutput",
			"functionTest %q declares mockLlmOutput but functionType %q is not kind: llm", r.APIName, ftName)
	}
	if len(r.MockBlockOutputs) > 0 {
		if !ft.IsLLM() || ft.LLM == nil || len(ft.LLM.Blocks) == 0 {
			c.errf("FT010", fieldPos(l.file, l.node, "mockBlockOutputs"), p+".mockBlockOutputs",
				"functionTest %q declares mockBlockOutputs but functionType %q does not define llm.blocks", r.APIName, ftName)
		} else {
			for bid := range r.MockBlockOutputs {
				if ft.LLM.BlockByID(bid) == nil {
					c.errf("FT010", fieldPos(l.file, l.node, "mockBlockOutputs"), p+".mockBlockOutputs."+bid,
						"functionTest %q mockBlockOutputs references unknown block %q in functionType %q", r.APIName, bid, ftName)
				}
			}
		}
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
			if rawMarks, ok := row["__markings"]; ok && rawMarks != nil {
				switch mv := rawMarks.(type) {
				case []any:
					for _, item := range mv {
						nm := strings.ToUpper(strings.TrimSpace(fmt.Sprint(item)))
						if !reMarkingToken.MatchString(nm) {
							c.errf("FT010", fieldPos(l.file, l.node, "mockObjects"), p+".mockObjects."+otName,
								"functionTest %q mockObjects.%s[%d].__markings contains invalid marking %q", r.APIName, otName, idx, item)
						}
					}
				case []string:
					for _, item := range mv {
						nm := strings.ToUpper(strings.TrimSpace(item))
						if !reMarkingToken.MatchString(nm) {
							c.errf("FT010", fieldPos(l.file, l.node, "mockObjects"), p+".mockObjects."+otName,
								"functionTest %q mockObjects.%s[%d].__markings contains invalid marking %q", r.APIName, otName, idx, item)
						}
					}
				default:
					c.errf("FT010", fieldPos(l.file, l.node, "mockObjects"), p+".mockObjects."+otName,
						"functionTest %q mockObjects.%s[%d].__markings must be a list of marking tokens", r.APIName, otName, idx)
				}
			}
		}
	}

	// Validate mockLinks reference known LinkTypes, non-empty endpoints, valid markings, and declared link properties.
	var normLinks map[string][]FunctionTestMockLink
	if len(r.MockLinks) > 0 {
		normLinks = make(map[string][]FunctionTestMockLink, len(r.MockLinks))
		linksNode := mapValueNode(l.node, "mockLinks")
		for ltName, edges := range r.MockLinks {
			lt := c.out.LinkTypes[ltName]
			if lt == nil {
				c.errf("FT010", fieldPos(l.file, linksNode, ltName), p+".mockLinks."+ltName,
					"functionTest %q mockLinks references unknown linkType %q", r.APIName, ltName)
				continue
			}
			var edgeProps map[string]*Property
			if lt.ViaObjectType != nil {
				if midOT := c.out.ObjectTypes[lt.ViaObjectType.ObjectType]; midOT != nil {
					edgeProps = midOT.Properties
				}
			} else {
				edgeProps = lt.Properties
			}
			cleanEdges := make([]FunctionTestMockLink, 0, len(edges))
			for idx, edge := range edges {
				edge.From = strings.TrimSpace(edge.From)
				edge.To = strings.TrimSpace(edge.To)
				if edge.From == "" || edge.To == "" {
					c.errf("FT010", fieldPos(l.file, linksNode, ltName), p+".mockLinks."+ltName,
						"functionTest %q mockLinks.%s[%d] requires non-empty from and to primary keys", r.APIName, ltName, idx)
					continue
				}
				for propName := range edge.Properties {
					if edgeProps == nil || edgeProps[propName] == nil {
						c.errf("FT010", fieldPos(l.file, linksNode, ltName), p+".mockLinks."+ltName,
							"functionTest %q mockLinks.%s[%d] references unknown link property %q", r.APIName, ltName, idx, propName)
					}
				}
				normEdgeMarkings := make([]string, 0, len(edge.Markings))
				for _, m := range edge.Markings {
					nm := strings.ToUpper(strings.TrimSpace(m))
					if !reMarkingToken.MatchString(nm) {
						c.errf("FT010", fieldPos(l.file, linksNode, ltName), p+".mockLinks."+ltName,
							"functionTest %q mockLinks.%s[%d].markings contains invalid marking %q", r.APIName, ltName, idx, m)
						continue
					}
					normEdgeMarkings = append(normEdgeMarkings, nm)
				}
				edge.Markings = normEdgeMarkings
				cleanEdges = append(cleanEdges, edge)
			}
			normLinks[ltName] = cleanEdges
		}
	}

	// Validate expect block: must declare exactly one of output or errorCode, and non-negative maxDurationMs.
	expectNode := mapValueNode(l.node, "expect")
	if r.Expect == nil || expectNode == nil {
		c.errf("FT010", pos, p+".expect", "functionTest %q must declare an expect block with output or errorCode", r.APIName)
		return
	}
	c.checkKeys(l.file, expectNode, p+".expect", "output", "blockOutputs", "errorCode", "maxDurationMs")
	hasOutput := mapValueNode(expectNode, "output") != nil
	errCode := strings.TrimSpace(r.Expect.ErrorCode)
	if len(r.Expect.BlockOutputs) > 0 {
		if !ft.IsLLM() || ft.LLM == nil || len(ft.LLM.Blocks) == 0 {
			c.errf("FT010", fieldPos(l.file, expectNode, "blockOutputs"), p+".expect.blockOutputs",
				"functionTest %q expect.blockOutputs requires functionType %q to define llm.blocks", r.APIName, ftName)
		} else {
			for bid := range r.Expect.BlockOutputs {
				if ft.LLM.BlockByID(bid) == nil {
					c.errf("FT010", fieldPos(l.file, expectNode, "blockOutputs"), p+".expect.blockOutputs."+bid,
						"functionTest %q expect.blockOutputs references unknown block %q in functionType %q", r.APIName, bid, ftName)
				}
			}
		}
	}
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
		APIName:          r.APIName,
		DisplayName:      displayName,
		Description:      strings.TrimSpace(r.Description),
		FunctionType:     ftName,
		AsPrincipal:      asPrincipal,
		Inputs:           inputs,
		MockObjects:      r.MockObjects,
		MockLinks:        normLinks,
		HasMockLLMOutput: hasMockLLMOutput,
		MockLLMOutput:    r.MockLLMOutput,
		MockBlockOutputs: r.MockBlockOutputs,
		Expect: FunctionTestExpect{
			HasOutput:     hasOutput,
			Output:        r.Expect.Output,
			BlockOutputs:  r.Expect.BlockOutputs,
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
