package spec

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// MaxIndexFields is the number of fields one declared index may have.
	MaxIndexFields = 8
	// MaxIndexedChars bounds the characters of the string fields of one index. PostgreSQL rejects a row whose index
	// entry exceeds about 2700 bytes; a character takes up to 4, and the organization and the key need room too.
	MaxIndexedChars = 600
)

// ObjectIndex declares a database index of an object type, for searches that filter by its leading fields and sort by
// the following ones.
type ObjectIndex struct {
	Fields []IndexField `yaml:"fields" json:"fields"`
}

// IndexField is one field of an ObjectIndex, with the direction in which searches sort by it.
type IndexField struct {
	Field     string `yaml:"field" json:"field"`
	Direction string `yaml:"direction,omitempty" json:"direction,omitempty"`
}

// Descending reports whether searches sort by the field in descending order.
func (f IndexField) Descending() bool { return f.Direction == "desc" }

// String is the form shown to people, such as "status, priority desc".
func (ix ObjectIndex) String() string {
	parts := make([]string, len(ix.Fields))
	for i, f := range ix.Fields {
		parts[i] = f.Field
		if f.Descending() {
			parts[i] += " desc"
		}
	}
	return strings.Join(parts, ", ")
}

// Sortable reports whether a search can sort by values of b, which is also what an index can hold.
func (b BaseType) Sortable() bool { return b.IsScalar() }

// checkIndexes validates the declared indexes (OT031, OT032) and normalizes their directions.
func (c *compiler) checkIndexes(f string, n *yaml.Node, p string, ot *ObjectType) {
	if len(ot.Indexes) == 0 {
		return
	}
	list := fieldNode(n, "indexes")
	if !ot.HasMaterializedTable() {
		c.errf("OT031", posOf(f, list), p+".indexes", "%s is read from its source and has no table here; create the index in the source database", ot.APIName)
		return
	}
	first := map[string]int{}
	for i := range ot.Indexes {
		ix, ip := &ot.Indexes[i], fmt.Sprintf("%s.indexes[%d]", p, i)
		node := list
		if list != nil && i < len(list.Content) {
			node = list.Content[i]
		}
		pos := posOf(f, node)
		c.checkKeys(f, node, ip, "fields")
		if len(ix.Fields) == 0 || len(ix.Fields) > MaxIndexFields {
			c.errf("OT031", pos, ip+".fields", "an index needs 1 to %d fields; got %d", MaxIndexFields, len(ix.Fields))
			continue
		}
		if !c.checkIndexFields(f, node, ip, ot, ix) {
			continue
		}
		if j, dup := first[ix.String()]; dup {
			c.errf("OT031", pos, ip, "indexes[%d] already has the fields %s", j, ix)
			continue
		}
		first[ix.String()] = i
	}
}

func (c *compiler) checkIndexFields(f string, n *yaml.Node, p string, ot *ObjectType, ix *ObjectIndex) bool {
	ok, seen, chars := true, map[string]bool{}, 0
	var unbounded []string
	fields := fieldNode(n, "fields")
	for i := range ix.Fields {
		fd, fp := &ix.Fields[i], fmt.Sprintf("%s.fields[%d]", p, i)
		node := fields
		if fields != nil && i < len(fields.Content) {
			node = fields.Content[i]
		}
		pos := posOf(f, node)
		c.checkKeys(f, node, fp, "field", "direction")
		fail := func(format string, args ...any) {
			ok = false
			c.errf("OT031", pos, fp, format, args...)
		}
		switch fd.Direction {
		case "", "desc":
		case "asc":
			fd.Direction = ""
		default:
			fail("direction must be asc or desc; got %q", fd.Direction)
		}
		prop := ot.Properties[fd.Field]
		switch {
		case prop == nil:
			fail("%s has no property %q%s", ot.APIName, fd.Field, didYouMean(fd.Field, ot.PropertyOrder))
			continue
		case seen[fd.Field]:
			fail("the index lists %q more than once", fd.Field)
		case prop.IsDerived():
			fail("%s.%s is computed when it is read, so it cannot be indexed", ot.APIName, fd.Field)
		case !prop.Type.Base.Sortable():
			fail("%s.%s is %s, which searches cannot sort by", ot.APIName, fd.Field, prop.Type)
		}
		seen[fd.Field] = true
		if prop.Type.Base == TString && !c.indexedAnyway(ot, prop) {
			if n, bounded := c.maxChars(prop); bounded {
				chars += n
			} else {
				unbounded = append(unbounded, fd.Field)
			}
		}
	}
	const limit = "PostgreSQL rejects objects whose index entry exceeds about 2700 bytes"
	switch {
	case !ok:
	case len(unbounded) > 0:
		c.warnf("OT032", posOf(f, n), p, "%s has no maxLength or enum; %s", strings.Join(unbounded, ", "), limit)
	case chars > MaxIndexedChars:
		c.warnf("OT032", posOf(f, n), p, "the string fields may hold %d characters together, more than %d; %s", chars, MaxIndexedChars, limit)
	}
	return ok
}

// indexedAnyway reports whether p has an index without declaring one, which limits its length already.
func (c *compiler) indexedAnyway(ot *ObjectType, p *Property) bool {
	if p.APIName == ot.PrimaryKey || p.Unique || p.CodeRule != "" {
		return true
	}
	for _, lt := range c.out.LinkTypes {
		if lt.ForeignKey != nil && lt.ForeignKey.On == ot.APIName && lt.ForeignKey.Property == p.APIName {
			return true
		}
	}
	return false
}

// maxChars is the length of the longest value that the constraints of a string property allow.
func (c *compiler) maxChars(p *Property) (int, bool) {
	all := []Constraints{p.Constraints}
	if vt := c.out.ValueTypes[p.ValueType]; vt != nil {
		all = append(all, vt.Constraints)
	}
	limit, bounded := 0, false
	for _, cs := range all {
		n, ok := 0, false
		if len(cs.Enum) > 0 {
			for _, e := range cs.Enum {
				n, ok = max(n, len([]rune(e))), true
			}
		} else if cs.MaxLen != nil {
			n, ok = *cs.MaxLen, true
		}
		if ok && (!bounded || n < limit) {
			limit, bounded = n, true
		}
	}
	return limit, bounded
}
