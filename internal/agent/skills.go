package agent

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Skill is a domain SOP / playbook loaded progressively from SKILL.md files.
type Skill struct {
	Name        string   `yaml:"name" json:"name"`
	Description string   `yaml:"description" json:"description"`
	Ontologies  []string `yaml:"ontologies" json:"ontologies,omitempty"`
	Triggers    []string `yaml:"triggers" json:"triggers,omitempty"`
	Path        string   `yaml:"-" json:"path"`
	Body        string   `yaml:"-" json:"body,omitempty"`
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
