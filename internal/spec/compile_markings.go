package spec

import (
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var reMarkingToken = regexp.MustCompile(`^(CLASSIFICATION|COMPARTMENT|EXPORT_CONTROL|ORGANIZATION):[A-Z0-9][A-Z0-9_-]{0,62}$`)

func (c *compiler) compileMarkings(f string, n *yaml.Node, path string, raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		norm := strings.ToUpper(strings.TrimSpace(item))
		if !reMarkingToken.MatchString(norm) {
			c.errf("OT026", fieldPos(f, n, "markings"), path,
				"invalid marking %q: must be CATEGORY:NAME where CATEGORY is CLASSIFICATION, COMPARTMENT, EXPORT_CONTROL, or ORGANIZATION", item)
			continue
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	sort.Strings(out)
	return out
}

func mergeMarkings(sets ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range sets {
		for _, item := range s {
			norm := strings.ToUpper(strings.TrimSpace(item))
			if norm != "" && !seen[norm] {
				seen[norm] = true
				out = append(out, norm)
			}
		}
	}
	sort.Strings(out)
	return out
}

// PropagateDerivedMarkings computes the static union of Markings inherited by every derived property
// from its referenced target object type and source properties (Mandatory CBAC propagation).
func PropagateDerivedMarkings(ont *CompiledOntology) {
	if ont == nil {
		return
	}
	for _, ot := range ont.ObjectTypes {
		for _, prop := range ot.Properties {
			if !prop.IsDerived() || prop.Derived == nil {
				continue
			}
			var inherited [][]string
			if len(prop.Markings) > 0 {
				inherited = append(inherited, prop.Markings)
			}
			if prop.Derived.Select != nil {
				if target := resolveLinkTarget(ont, ot, prop.Derived.Select.Link); target != nil {
					inherited = append(inherited, target.Markings)
					if tp := target.Properties[prop.Derived.Select.Property]; tp != nil {
						inherited = append(inherited, tp.Markings)
					}
				}
			}
			if prop.Derived.Aggregate != nil {
				if target := resolveLinkTarget(ont, ot, prop.Derived.Aggregate.Link); target != nil {
					inherited = append(inherited, target.Markings)
					if prop.Derived.Aggregate.Property != "" {
						if tp := target.Properties[prop.Derived.Aggregate.Property]; tp != nil {
							inherited = append(inherited, tp.Markings)
						}
					}
				}
				if prop.Derived.Aggregate.EdgeProperty != "" {
					if nav, ok := ont.Navigate(ot.APIName, prop.Derived.Aggregate.Link); ok && nav.Link != nil {
						if nav.Link.JoinTable != nil {
							if ep := nav.Link.Properties[prop.Derived.Aggregate.EdgeProperty]; ep != nil {
								inherited = append(inherited, ep.Markings)
							}
						} else if nav.Link.ViaObjectType != nil {
							if midOT := ont.ObjectTypes[nav.Link.ViaObjectType.ObjectType]; midOT != nil {
								inherited = append(inherited, midOT.Markings)
								if ep := midOT.Properties[prop.Derived.Aggregate.EdgeProperty]; ep != nil {
									inherited = append(inherited, ep.Markings)
								}
							}
						}
					}
				}
			}
			if prop.Derived.Expr != nil {
				for _, arg := range prop.Derived.Expr.Args {
					if arg.Property != "" {
						if sp := ot.Properties[arg.Property]; sp != nil {
							inherited = append(inherited, sp.Markings)
						}
					}
				}
			}
			if len(inherited) > 0 {
				prop.Markings = mergeMarkings(inherited...)
			}
		}
	}
}

func resolveLinkTarget(ont *CompiledOntology, from *ObjectType, linkName string) *ObjectType {
	for _, lt := range ont.LinkTypes {
		if lt.From.ObjectType == from.APIName && lt.From.APIName == linkName {
			if lt.IsCrossOntology() {
				return nil
			}
			return ont.ObjectTypes[lt.To.ObjectType]
		}
		if !lt.IsCrossOntology() && lt.To.ObjectType == from.APIName && lt.To.APIName == linkName {
			return ont.ObjectTypes[lt.From.ObjectType]
		}
	}
	return nil
}

// propagateCrossOntologyDerivedMarkings inherits static CBAC Markings from referenced upstream
// ObjectTypes and properties onto cross-ontology derived properties (FD003).
func propagateCrossOntologyDerivedMarkings(ont *CompiledOntology, upstream map[string]*CompiledOntology) {
	if ont == nil || len(upstream) == 0 {
		return
	}
	for _, otName := range keys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[otName]
		for _, propName := range ot.PropertyOrder {
			prop := ot.Properties[propName]
			if prop == nil || !prop.IsDerived() {
				continue
			}
			crefs := ont.CrossOntologyDerivedSources(otName, propName)
			if len(crefs) == 0 {
				continue
			}
			var inherited [][]string
			if len(prop.Markings) > 0 {
				inherited = append(inherited, prop.Markings)
			}
			for _, cr := range crefs {
				up := upstream[cr.TargetOntology]
				if up == nil {
					continue
				}
				tgtOT := up.ObjectTypes[cr.TargetType]
				if tgtOT == nil {
					continue
				}
				if len(tgtOT.Markings) > 0 {
					inherited = append(inherited, tgtOT.Markings)
				}
				if cr.TargetField != "" {
					if tp := tgtOT.Properties[cr.TargetField]; tp != nil && len(tp.Markings) > 0 {
						inherited = append(inherited, tp.Markings)
					}
				}
			}
			if len(inherited) > 0 {
				prop.Markings = mergeMarkings(inherited...)
			}
		}
	}
}
