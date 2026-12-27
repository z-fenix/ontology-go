package spec

import (
	"regexp"
	"slices"
	"strings"
)

// reLoopVar finds the variable that a CEL macro such as orders.exists(o, ...) binds to the elements of a list.
var reLoopVar = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*\.\s*(?:all|exists|exists_one|existsOne|filter|map)\s*\(\s*([A-Za-z_][A-Za-z0-9_]*)\s*,`)

// ReferableTypes returns the object types that a parameter of type p may refer to: the declared one, or every type that
// implements the declared interface.
func (o *CompiledOntology) ReferableTypes(p ParamType) []string {
	if p.Kind != KindObjectRef && p.Kind != KindObjectRefList {
		return nil
	}
	if p.Interface == "" {
		return []string{p.ObjectType}
	}
	return slices.DeleteFunc(keys(o.ObjectTypes), func(name string) bool { return !o.ObjectTypes[name].ImplementsInterface(p.Interface) })
}

// encryptedReads returns the encrypted properties ("Case.unit") that a condition of at reads from its parameters.
func (o *CompiledOntology) encryptedReads(at *ActionType, condition string) []string {
	types := map[string][]string{} // of the objects that a variable stands for
	for name, p := range at.Parameters {
		types[name] = o.ReferableTypes(p.Type)
	}
	for _, m := range reLoopVar.FindAllStringSubmatch(reStringLit.ReplaceAllString(condition, `""`), -1) {
		if of := types[m[1]]; of != nil {
			types[m[2]] = of
		}
	}
	var out []string
	for _, chain := range SelectorChains(condition) {
		for _, typ := range types[chain[0]] {
			for _, name := range chain[1:] {
				ot := o.ObjectTypes[typ]
				if ot == nil {
					break
				}
				if prop := ot.Properties[name]; prop != nil {
					if read := typ + "." + name; prop.Cipher != nil && !slices.Contains(out, read) {
						out = append(out, read)
					}
					break
				}
				nav, ok := o.Navigate(typ, name)
				if !ok {
					break
				}
				typ = nav.Target
			}
		}
	}
	return out
}

// checkEncryptedReads reports a condition (or approver) of at that depends on encrypted properties: it would compare the stored ciphertext, so that
// it never holds, or, with != or a negation, always.
func (c *compiler) checkEncryptedReads(pos SourcePos, path string, at *ActionType, condition string) {
	if reads := c.out.encryptedReads(at, condition); len(reads) > 0 {
		c.errf("OT043", pos, path, "cannot refer to %s, which is a Cipher encrypted property", strings.Join(reads, ", "))
	}
}
