package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/spec"
)

// Skill is a domain SOP / playbook loaded from first-class ontology skillTypes or progressively from disk SKILL.md files.
type Skill struct {
	Name          string           `yaml:"name" json:"name"`
	DisplayName   string           `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description   string           `yaml:"description" json:"description"`
	Source        string           `yaml:"-" json:"source,omitempty"` // ontology | disk
	Ontologies    []string         `yaml:"ontologies" json:"ontologies,omitempty"`
	Triggers      []string         `yaml:"triggers" json:"triggers,omitempty"`
	When          string           `yaml:"when,omitempty" json:"when,omitempty"`
	Steps         []spec.SkillStep `yaml:"-" json:"steps,omitempty"`
	ActionTypes   []string         `yaml:"-" json:"actionTypes,omitempty"`
	FunctionTypes []string         `yaml:"-" json:"functionTypes,omitempty"`
	Path          string           `yaml:"-" json:"path,omitempty"`
	Body          string           `yaml:"-" json:"body,omitempty"`
}

// RenderSkillTypeBody renders a compiled SkillType into a structured Markdown SOP body.
func RenderSkillTypeBody(st *spec.SkillType) string {
	if st == nil {
		return ""
	}
	var sb strings.Builder
	if st.When != "" {
		fmt.Fprintf(&sb, "**When to apply**: %s\n\n", st.When)
	}
	if len(st.ActionTypes) > 0 {
		fmt.Fprintf(&sb, "**Allowed Actions**: `%s`\n", strings.Join(st.ActionTypes, "`, `"))
	}
	if len(st.FunctionTypes) > 0 {
		fmt.Fprintf(&sb, "**Allowed Functions**: `%s`\n", strings.Join(st.FunctionTypes, "`, `"))
	}
	if len(st.ActionTypes) > 0 || len(st.FunctionTypes) > 0 {
		sb.WriteString("\n")
	}
	if len(st.Steps) > 0 {
		sb.WriteString("## SOP Steps\n")
		for i, step := range st.Steps {
			fmt.Fprintf(&sb, "%d. **%s** (`%s`): %s", i+1, step.Title, step.ID, step.Instruction)
			if step.ActionType != "" {
				fmt.Fprintf(&sb, " [action: `%s`]", step.ActionType)
			}
			if step.FunctionType != "" {
				fmt.Fprintf(&sb, " [function: `%s`]", step.FunctionType)
			}
			sb.WriteString("\n")
		}
		sb.WriteString("\n")
	}
	if st.Body != "" {
		sb.WriteString(st.Body)
	}
	return strings.TrimSpace(sb.String())
}

func skillFromOntologyType(ontName string, st *spec.SkillType, includeBody bool) Skill {
	sk := Skill{
		Name:          st.APIName,
		DisplayName:   st.DisplayName,
		Description:   st.Description,
		Source:        "ontology",
		Ontologies:    []string{ontName},
		Triggers:      append([]string(nil), st.Triggers...),
		When:          st.When,
		Steps:         append([]spec.SkillStep(nil), st.Steps...),
		ActionTypes:   append([]string(nil), st.ActionTypes...),
		FunctionTypes: append([]string(nil), st.FunctionTypes...),
	}
	if includeBody {
		sk.Body = RenderSkillTypeBody(st)
	}
	return sk
}

// MergeOntologySkills merges compiled ontology SkillTypes with disk SKILL.md skills.
// Compiled ontology skillTypes take precedence over disk skills of the same name.
// When sess binds an AgentType that explicitly declares capabilities.skills, only those bound
// ontology skills (plus matching disk skills if none declared) are exposed.
func MergeOntologySkills(ont *spec.CompiledOntology, sess *Session, disk *SkillRegistry) []Skill {
	seen := map[string]Skill{}
	var allowedOntologySkills []string
	restrictSkills := false
	if ont != nil && sess != nil {
		if eff := EffectiveSessionCapabilities(ont, sess); eff != nil && eff.Skills != nil {
			restrictSkills = true
			allowedOntologySkills = eff.Skills
		}
	}
	ontName := ""
	if ont != nil {
		ontName = ont.APIName
	} else if sess != nil {
		ontName = sess.Ontology
	}
	if disk != nil && !restrictSkills {
		for _, dsk := range disk.List(ontName) {
			dsk.Source = "disk"
			seen[dsk.Name] = dsk
		}
	}
	if ont != nil {
		for name, st := range ont.SkillTypes {
			if st == nil {
				continue
			}
			if restrictSkills && !slices.Contains(allowedOntologySkills, name) {
				continue
			}
			seen[name] = skillFromOntologyType(ont.APIName, st, false)
		}
	}
	out := make([]Skill, 0, len(seen))
	for _, sk := range seen {
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// LoadSkillForSession resolves a full skill playbook from compiled ontology skillTypes first,
// falling back to disk SKILL.md when permitted.
func LoadSkillForSession(ont *spec.CompiledOntology, sess *Session, disk *SkillRegistry, name string) (*Skill, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, false
	}
	restrictSkills := false
	var allowed []string
	if ont != nil && sess != nil {
		if eff := EffectiveSessionCapabilities(ont, sess); eff != nil && eff.Skills != nil {
			restrictSkills = true
			allowed = eff.Skills
		}
	}
	if ont != nil {
		if st := ont.SkillTypes[name]; st != nil {
			if restrictSkills && !slices.Contains(allowed, name) {
				return nil, false
			}
			sk := skillFromOntologyType(ont.APIName, st, true)
			return &sk, true
		}
	}
	if restrictSkills || disk == nil {
		return nil, false
	}
	sk, ok := disk.Load(name)
	if ok && sk != nil {
		sk.Source = "disk"
	}
	return sk, ok
}

// SkillRegistry discovers and caches SKILL.md files from configured search roots.
type SkillRegistry struct {
	roots []string
}

// NewSkillRegistry creates a registry scanning roots (e.g. ".ontology/skills", "examples/*/skills").
func NewSkillRegistry(roots ...string) *SkillRegistry {
	clean := make([]string, 0, len(roots))
	for _, r := range roots {
		if r = strings.TrimSpace(r); r != "" {
			clean = append(clean, r)
		}
	}
	return &SkillRegistry{roots: clean}
}

// List returns metadata for every discovered skill applicable to ontology (or all when ontology == "").
func (r *SkillRegistry) List(ontology string) []Skill {
	seen := map[string]Skill{}
	for _, root := range r.roots {
		matches, _ := filepath.Glob(root)
		if len(matches) == 0 {
			matches = []string{root}
		}
		for _, base := range matches {
			_ = filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() || !strings.EqualFold(d.Name(), "SKILL.md") {
					return nil
				}
				sk, ok := parseSkillFile(path)
				if !ok {
					return nil
				}
				if ontology != "" && len(sk.Ontologies) > 0 && !containsStr(sk.Ontologies, ontology) {
					return nil
				}
				// Omit full Body in index listings for progressive disclosure.
				sk.Body = ""
				seen[sk.Name] = sk
				return nil
			})
		}
	}
	out := make([]Skill, 0, len(seen))
	for _, sk := range seen {
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Load returns the full SKILL.md (including Body) by skill name.
func (r *SkillRegistry) Load(name string) (*Skill, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, false
	}
	for _, root := range r.roots {
		matches, _ := filepath.Glob(root)
		if len(matches) == 0 {
			matches = []string{root}
		}
		for _, base := range matches {
			var found *Skill
			_ = filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() || !strings.EqualFold(d.Name(), "SKILL.md") {
					return nil
				}
				sk, ok := parseSkillFile(path)
				if ok && strings.EqualFold(sk.Name, name) {
					cp := sk
					found = &cp
					return filepath.SkipAll
				}
				return nil
			})
			if found != nil {
				return found, true
			}
		}
	}
	return nil, false
}

// MatchPrompt returns names of skills whose trigger keywords appear in prompt.
func (r *SkillRegistry) MatchPrompt(ontology, prompt string) []string {
	low := strings.ToLower(prompt)
	skills := r.List(ontology)
	var matched []string
	for _, sk := range skills {
		for _, tr := range sk.Triggers {
			if tr != "" && strings.Contains(low, strings.ToLower(tr)) {
				matched = append(matched, sk.Name)
				break
			}
		}
	}
	return matched
}

func parseSkillFile(path string) (Skill, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Skill{}, false
	}
	text := string(raw)
	sk := Skill{
		Name: filepath.Base(filepath.Dir(path)),
		Path: path,
		Body: text,
	}
	if strings.HasPrefix(text, "---\n") || strings.HasPrefix(text, "---\r\n") {
		rest := text[4:]
		if idx := strings.Index(rest, "\n---"); idx >= 0 {
			fm := rest[:idx]
			body := strings.TrimSpace(rest[idx+4:])
			_ = yaml.Unmarshal([]byte(fm), &sk)
			if sk.Name == "" {
				sk.Name = filepath.Base(filepath.Dir(path))
			}
			sk.Path = path
			sk.Body = body
		}
	}
	return sk, sk.Name != ""
}

func containsStr(ss []string, want string) bool {
	for _, s := range ss {
		if strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}
