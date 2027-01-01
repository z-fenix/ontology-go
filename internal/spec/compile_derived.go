package spec

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type rawSharedProperty struct {
	APIName     string                `yaml:"apiName"`
	DisplayName string                `yaml:"displayName"`
	Description string                `yaml:"description"`
	I18n        I18nMap               `yaml:"i18n"`
	Type        string                `yaml:"type"`
	ValueType   string                `yaml:"valueType"`
	Constraints Constraints           `yaml:"constraints"`
	Sensitivity string                `yaml:"sensitivity"`
	Markings    []string              `yaml:"markings"`
	RenderHints *PropertyRenderHints  `yaml:"renderHints"`
	Cipher      *PropertyCipherConfig `yaml:"cipher"`
}

func (c *compiler) compileSharedProperty(l located[rawSharedProperty]) {
	r, f, n := l.v, l.file, l.node
	p := "sharedProperties." + r.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "type", "valueType", "constraints", "sensitivity", "markings", "renderHints", "cipher", "fields")
	if !reMemberName.MatchString(r.APIName) {
		c.errf("SP001", fieldPos(f, n, "apiName"), p+".apiName", "shared property apiName %q must match %s", r.APIName, reMemberName)
	}
	if c.out.SharedProperties == nil {
		c.out.SharedProperties = map[string]*SharedProperty{}
	}
	if prev, dup := c.out.SharedProperties[r.APIName]; dup {
		c.errf("SP001", posOf(f, n), p, "duplicate shared property %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}
	sp := &SharedProperty{
		APIName:     r.APIName,
		DisplayName: r.DisplayName,
		Description: r.Description,
		I18n:        r.I18n,
		ValueType:   r.ValueType,
		Constraints: r.Constraints,
		Sensitivity: Sensitivity(r.Sensitivity),
		Markings:    c.compileMarkings(f, n, p+".markings", r.Markings),
		RenderHints: r.RenderHints,
		Cipher:      r.Cipher,
		Pos:         posOf(f, n),
	}
	if sp.Sensitivity == "" {
		sp.Sensitivity = SensInternal
	} else if !sp.Sensitivity.Valid() {
		c.errf("OT012", fieldPos(f, n, "sensitivity"), p+".sensitivity", "sensitivity must be one of PUBLIC, INTERNAL, CONFIDENTIAL, RESTRICTED; got %q", sp.Sensitivity)
	}
	tr, err := ParseTypeRef(r.Type)
	switch {
	case err != nil:
		c.errf("SP001", fieldPos(f, n, "type"), p+".type", "invalid shared property type: %v", err)
	case tr.Base == TVector:
		c.errf("SP001", fieldPos(f, n, "type"), p+".type", "shared properties cannot have vector type %q", r.Type)
	default:
		sp.Type = tr
		if sp.ValueType != "" {
			vt, ok := c.out.ValueTypes[sp.ValueType]
			switch {
			case !ok:
				if !c.checkImportedAssetRef(fieldPos(f, n, "valueType"), p+".valueType", "valueType", sp.ValueType) {
					c.errf("OT003", fieldPos(f, n, "valueType"), p+".valueType", "valueType %q not found%s", sp.ValueType, didYouMean(sp.ValueType, keys(c.out.ValueTypes)))
				}
			case vt.BaseType != tr.Base:
				c.errf("OT003", fieldPos(f, n, "valueType"), p+".valueType", "valueType %q has baseType %s but shared property type is %s", sp.ValueType, vt.BaseType, tr)
			}
		}
		for _, is := range checkConstraints(tr.Base, r.Constraints) {
			c.errf(is.code, fieldPos(f, n, "constraints"), p+".constraints", "%s", is.msg)
		}
		c.validateRenderHints(f, n, p+".renderHints", tr, sp.RenderHints)
		if fieldNode(n, "fields") != nil {
			sp.Fields, sp.FieldOrder = c.compileStructFields(f, n, p, tr, 1)
		}
	}
	c.out.SharedProperties[r.APIName] = sp
}

// resolveSharedProperty merges inherited defaults from rp.SharedProperty into prop and reports
// whether a valid TypeRef is already populated on prop.
func (c *compiler) resolveSharedProperty(f string, valNode *yaml.Node, pp string, rp *rawProperty, prop *Property) (hasType bool) {
	if rp.SharedProperty == "" {
		return false
	}
	sp, ok := c.out.SharedProperties[rp.SharedProperty]
	if !ok {
		if !c.checkImportedAssetRef(fieldPos(f, valNode, "sharedProperty"), pp+".sharedProperty", "sharedProperty", rp.SharedProperty) {
			c.errf("SP002", fieldPos(f, valNode, "sharedProperty"), pp+".sharedProperty",
				"sharedProperty %q not found%s", rp.SharedProperty, didYouMean(rp.SharedProperty, keys(c.out.SharedProperties)))
		}
		return false
	}
	prop.SharedProperty = sp.APIName
	if rp.Type == "" {
		prop.Type = sp.Type
		hasType = true
	} else {
		tr, err := ParseTypeRef(rp.Type)
		if err != nil {
			c.errf("SP002", fieldPos(f, valNode, "type"), pp+".type", "invalid property type: %v", err)
		} else if tr.String() != sp.Type.String() {
			c.errf("SP002", fieldPos(f, valNode, "type"), pp+".type",
				"property specifies type %s, which conflicts with sharedProperty %q (%s)", tr, sp.APIName, sp.Type)
		} else {
			prop.Type = tr
		}
		hasType = true
	}
	if prop.ValueType == "" {
		prop.ValueType = sp.ValueType
	} else if sp.ValueType != "" && prop.ValueType != sp.ValueType {
		c.errf("SP002", fieldPos(f, valNode, "valueType"), pp+".valueType",
			"property specifies valueType %q, which conflicts with sharedProperty %q (%q)", prop.ValueType, sp.APIName, sp.ValueType)
	}
	if prop.Constraints.IsZero() {
		prop.Constraints = sp.Constraints
	}
	if prop.RenderHints == nil && sp.RenderHints != nil {
		prop.RenderHints = sp.RenderHints
	}
	if prop.Cipher == nil && sp.Cipher != nil {
		cp := *sp.Cipher
		prop.Cipher = &cp
	}
	if rp.Sensitivity == "" {
		prop.Sensitivity = sp.Sensitivity
	}
	if len(sp.Markings) > 0 {
		prop.Markings = mergeMarkings(prop.Markings, sp.Markings)
	}
	if prop.DisplayName == "" {
		prop.DisplayName = sp.DisplayName
	}
	if prop.Description == "" {
		prop.Description = sp.Description
	}
	if len(prop.I18n) == 0 && len(sp.I18n) > 0 {
		prop.I18n = sp.I18n
	}
	if len(sp.Fields) > 0 && len(prop.Fields) == 0 {
		prop.Fields, prop.FieldOrder = cloneStructFields(sp.Fields, sp.FieldOrder)
	}
	return hasType
}

// checkDerivedProperties validates every query-time SQL derived property after link types are compiled.
func (c *compiler) checkDerivedProperties() {
	for _, otName := range keys(c.out.ObjectTypes) {
		ot := c.out.ObjectTypes[otName]
		for _, propName := range ot.PropertyOrder {
			prop := ot.Properties[propName]
			if !prop.IsDerived() {
				continue
			}
			c.checkOneDerived(ot, prop)
		}
	}
	c.checkDerivedCycles()
	PropagateDerivedMarkings(c.out)
	propagateCrossOntologyDerivedMarkings(c.out, c.upstream)
}

func (c *compiler) checkOneDerived(ot *ObjectType, prop *Property) {
	pp := "objectTypes." + ot.APIName + ".properties." + prop.APIName + ".derived"
	d := prop.Derived
	if prop.Required {
		c.errf("OT019", prop.Pos, pp, "derived property %s.%s is read-only and cannot set required: true", ot.APIName, prop.APIName)
	}
	if prop.DerivedFrom != "" {
		c.errf("OT019", prop.Pos, pp, "property %s.%s cannot set both derived and derivedFrom", ot.APIName, prop.APIName)
	}
	if prop.Type.Base == TVector {
		c.errf("OT019", prop.Pos, pp, "derived SQL properties cannot have vector type (use derivedFrom for embeddings)")
		return
	}
	kinds := 0
	if d.Select != nil {
		kinds++
	}
	if d.Aggregate != nil {
		kinds++
	}
	if d.Expr != nil {
		kinds++
	}
	if d.Function != nil {
		kinds++
	}
	if kinds != 1 {
		if d.Function != nil {
			c.errf("OT044", prop.Pos, pp, "derived.function cannot be combined with select, aggregate, or expr")
		} else {
			c.errf("OT019", prop.Pos, pp, "derived must set exactly one of select, aggregate, expr, or function")
		}
		return
	}

	if d.Function != nil {
		c.checkOneFunctionDerived(ot, prop, pp, d.Function)
		return
	}

	if d.Select != nil {
		targetOT, crossOnt, ok := c.walkDerivedLink(ot, prop.Pos, pp+".select.link", d.Select.Link, true)
		if !ok {
			return
		}
		tp := targetOT.Properties[d.Select.Property]
		switch {
		case tp == nil:
			code := "OT019"
			if crossOnt != "" {
				code = "FD003"
			}
			c.errf(code, prop.Pos, pp+".select.property", "target object type %s has no property %q%s",
				targetOT.APIName, d.Select.Property, didYouMean(d.Select.Property, targetOT.PropertyOrder))
		case crossOnt != "" && (tp.IsDerived() || tp.DerivedFrom != "" || tp.Cipher != nil || tp.Type.Base == TVector):
			c.errf("FD003", prop.Pos, pp+".select.property",
				"cross-ontology derived.select %s.%s must reference a persisted non-Cipher, non-vector property on %s.%s (got %s)",
				ot.APIName, prop.APIName, crossOnt, targetOT.APIName, tp.APIName)
		case tp.Type.Base == TVector:
			c.errf("OT019", prop.Pos, pp+".select.property", "cannot derive from vector property %s.%s", targetOT.APIName, tp.APIName)
		case tp.Type.String() != prop.Type.String():
			c.errf("OT019", prop.Pos, pp+".select.property", "derived property %s.%s is %s, but %s.%s is %s",
				ot.APIName, prop.APIName, prop.Type, targetOT.APIName, tp.APIName, tp.Type)
		}
		return
	}

	if d.Aggregate != nil {
		targetOT, crossOnt, ok := c.walkDerivedLink(ot, prop.Pos, pp+".aggregate.link", d.Aggregate.Link, false)
		if !ok {
			return
		}
		if d.Aggregate.Property != "" && d.Aggregate.EdgeProperty != "" {
			c.errf("OT019", prop.Pos, pp+".aggregate",
				"derived.aggregate on %s.%s cannot set both property and edgeProperty", ot.APIName, prop.APIName)
			return
		}
		var edgeProp *Property
		edgeSourceLabel := ""
		if d.Aggregate.EdgeProperty != "" {
			if crossOnt != "" {
				c.errf("FD003", prop.Pos, pp+".aggregate.edgeProperty",
					"cross-ontology derived.aggregate %s.%s cannot use edgeProperty (cross-ontology links have no edge properties)",
					ot.APIName, prop.APIName)
				return
			}
			if strings.Contains(d.Aggregate.Link, ".") {
				c.errf("OT019", prop.Pos, pp+".aggregate.edgeProperty",
					"derived.aggregate.edgeProperty on %s.%s requires a single-hop link; got %q", ot.APIName, prop.APIName, d.Aggregate.Link)
				return
			}
			nav, navOK := c.out.Navigate(ot.APIName, d.Aggregate.Link)
			if !navOK || nav.Link == nil {
				c.errf("OT019", prop.Pos, pp+".aggregate.link", "link %q not found on %s", d.Aggregate.Link, ot.APIName)
				return
			}
			switch {
			case nav.Link.JoinTable != nil:
				edgeProp = nav.Link.Properties[d.Aggregate.EdgeProperty]
				edgeSourceLabel = "link " + nav.Link.APIName
			case nav.Link.ViaObjectType != nil:
				midOT := c.out.ObjectTypes[nav.Link.ViaObjectType.ObjectType]
				if midOT != nil {
					edgeProp = midOT.Properties[d.Aggregate.EdgeProperty]
					edgeSourceLabel = midOT.APIName
				}
			default:
				c.errf("OT019", prop.Pos, pp+".aggregate.edgeProperty",
					"derived.aggregate.edgeProperty requires a joinTable or viaObjectType link; %q uses foreignKey", nav.Link.APIName)
				return
			}
			if edgeProp == nil {
				c.errf("OT019", prop.Pos, pp+".aggregate.edgeProperty",
					"%s has no edge property %q", edgeSourceLabel, d.Aggregate.EdgeProperty)
				return
			}
			if edgeProp.Cipher != nil || edgeProp.IsDerived() || edgeProp.Type.Base == TVector {
				c.errf("OT019", prop.Pos, pp+".aggregate.edgeProperty",
					"edgeProperty %s.%s must be a persisted non-Cipher, non-vector property", edgeSourceLabel, edgeProp.APIName)
				return
			}
		}
		if crossOnt != "" && d.Aggregate.Property != "" {
			if tp := targetOT.Properties[d.Aggregate.Property]; tp != nil && (tp.IsDerived() || tp.DerivedFrom != "" || tp.Cipher != nil || tp.Type.Base == TVector) {
				c.errf("FD003", prop.Pos, pp+".aggregate.property",
					"cross-ontology derived.aggregate %s.%s must reference a persisted non-Cipher, non-vector property on %s.%s (got %s)",
					ot.APIName, prop.APIName, crossOnt, targetOT.APIName, tp.APIName)
				return
			}
		}
		op := strings.ToLower(strings.TrimSpace(d.Aggregate.Op))
		d.Aggregate.Op = op
		aggTargetProp := targetOT.Properties[d.Aggregate.Property]
		aggTargetLabel := targetOT.APIName
		aggFieldPath := pp + ".aggregate.property"
		aggFieldName := d.Aggregate.Property
		if edgeProp != nil {
			aggTargetProp = edgeProp
			aggTargetLabel = edgeSourceLabel
			aggFieldPath = pp + ".aggregate.edgeProperty"
			aggFieldName = d.Aggregate.EdgeProperty
		}
		switch op {
		case "count":
			if prop.Type.Base != TLong && prop.Type.Base != TInteger {
				c.errf("OT019", prop.Pos, pp+".aggregate.op", "count derived property %s.%s must have type integer or long; got %s", ot.APIName, prop.APIName, prop.Type)
			}
			if aggFieldName != "" {
				if aggTargetProp == nil || aggTargetProp.Type.Base == TVector {
					code := "OT019"
					if crossOnt != "" {
						code = "FD003"
					}
					c.errf(code, prop.Pos, aggFieldPath, "target %s has no queryable property %q", aggTargetLabel, aggFieldName)
				}
			}
		case "sum", "avg":
			switch {
			case aggFieldName == "" || aggTargetProp == nil:
				code := "OT019"
				if crossOnt != "" {
					code = "FD003"
				}
				c.errf(code, prop.Pos, aggFieldPath, "%s requires a valid numeric property on %s", op, aggTargetLabel)
			case !aggTargetProp.Type.Base.IsNumeric():
				c.errf("OT019", prop.Pos, aggFieldPath, "%s requires a numeric property; %s.%s is %s", op, aggTargetLabel, aggTargetProp.APIName, aggTargetProp.Type)
			case !prop.Type.Base.IsNumeric():
				c.errf("OT019", prop.Pos, pp+".aggregate.op", "%s derived property %s.%s must have a numeric type; got %s", op, ot.APIName, prop.APIName, prop.Type)
			}
		case "min", "max":
			switch {
			case aggFieldName == "" || aggTargetProp == nil:
				code := "OT019"
				if crossOnt != "" {
					code = "FD003"
				}
				c.errf(code, prop.Pos, aggFieldPath, "%s requires a valid property on %s", op, aggTargetLabel)
			case !aggTargetProp.Type.Base.IsScalar() || aggTargetProp.Type.Base == TBoolean:
				c.errf("OT019", prop.Pos, aggFieldPath, "%s requires an orderable scalar property; %s.%s is %s", op, aggTargetLabel, aggTargetProp.APIName, aggTargetProp.Type)
			case prop.Type.Base != aggTargetProp.Type.Base:
				c.errf("OT019", prop.Pos, aggFieldPath, "%s derived property %s.%s has base type %s, want %s", op, ot.APIName, prop.APIName, prop.Type.Base, aggTargetProp.Type.Base)
			}
		default:
			c.errf("OT019", prop.Pos, pp+".aggregate.op", "aggregate.op must be count, sum, avg, min or max; got %q", d.Aggregate.Op)
		}
		if w := d.Aggregate.Where; w != nil {
			wp := targetOT.Properties[w.Field]
			if w.Field == "" || wp == nil || wp.Type.Base == TVector {
				code := "OT019"
				if crossOnt != "" {
					code = "FD003"
				}
				c.errf(code, prop.Pos, pp+".aggregate.where", "aggregate.where references unknown property %q on %s", w.Field, targetOT.APIName)
			} else if crossOnt != "" && (wp.IsDerived() || wp.DerivedFrom != "" || wp.Cipher != nil) {
				c.errf("FD003", prop.Pos, pp+".aggregate.where",
					"cross-ontology aggregate.where must reference a persisted non-Cipher, non-vector property on %s.%s (got %q)",
					crossOnt, targetOT.APIName, w.Field)
			}
			if (w.Eq == nil) == (len(w.In) == 0) {
				c.errf("OT019", prop.Pos, pp+".aggregate.where", "aggregate.where must set either eq or non-empty in")
			}
		}
		return
	}

	if d.Expr != nil {
		c.checkOneDerivedExpr(ot, prop, pp, d.Expr)
	}
}

func (c *compiler) checkOneDerivedExpr(ot *ObjectType, prop *Property, pp string, expr *DerivedExpr) {
	op := strings.ToLower(strings.TrimSpace(expr.Op))
	switch op {
	case "datediff":
		expr.Op = "dateDiff"
	case "dateadd":
		expr.Op = "dateAdd"
	default:
		expr.Op = op
	}

	isDateLike := func(b BaseType) bool { return b == TDate || b == TTimestamp }
	isOrderable := func(b BaseType) bool { return b.IsScalar() && b != TBoolean }
	isNumLit := func(v any) bool {
		switch v.(type) {
		case int, int64, float64:
			return true
		}
		return false
	}
	isIntLit := func(v any) (int64, bool) {
		switch x := v.(type) {
		case int:
			return int64(x), true
		case int64:
			return x, true
		}
		return 0, false
	}

	checkOperand := func(ap string, arg DerivedOperand, expect string) {
		if (arg.Property != "") == (arg.Literal != nil) {
			c.errf("OT019", prop.Pos, ap, "each expr operand must set either property or literal (not both)")
			return
		}
		if arg.Property != "" {
			sp := ot.Properties[arg.Property]
			if sp == nil || sp.Type.Base == TVector {
				c.errf("OT019", prop.Pos, ap, "%s has no queryable property %q", ot.APIName, arg.Property)
				return
			}
			switch expect {
			case "numeric":
				if !sp.Type.Base.IsNumeric() {
					c.errf("OT019", prop.Pos, ap, "numeric operand %s.%s must be numeric; got %s", ot.APIName, arg.Property, sp.Type)
				}
			case "int":
				if sp.Type.Base != TInteger && sp.Type.Base != TLong {
					c.errf("OT019", prop.Pos, ap, "integer operand %s.%s must be integer or long; got %s", ot.APIName, arg.Property, sp.Type)
				}
			case "date":
				if !isDateLike(sp.Type.Base) {
					c.errf("OT019", prop.Pos, ap, "date operand %s.%s must be date or timestamp; got %s", ot.APIName, arg.Property, sp.Type)
				}
			case "matchProp":
				if prop.Type.Base.IsNumeric() {
					if !sp.Type.Base.IsNumeric() {
						c.errf("OT019", prop.Pos, ap, "operand %s.%s is %s, want numeric matching %s", ot.APIName, arg.Property, sp.Type.Base, prop.Type.Base)
					}
				} else if sp.Type.Base != prop.Type.Base {
					c.errf("OT019", prop.Pos, ap, "operand %s.%s is %s, want %s", ot.APIName, arg.Property, sp.Type.Base, prop.Type.Base)
				}
			case "orderableMatchProp":
				if !isOrderable(sp.Type.Base) {
					c.errf("OT019", prop.Pos, ap, "operand %s.%s must be an orderable scalar; got %s", ot.APIName, arg.Property, sp.Type)
				} else if prop.Type.Base.IsNumeric() {
					if !sp.Type.Base.IsNumeric() {
						c.errf("OT019", prop.Pos, ap, "operand %s.%s is %s, want numeric", ot.APIName, arg.Property, sp.Type.Base)
					}
				} else if sp.Type.Base != prop.Type.Base {
					c.errf("OT019", prop.Pos, ap, "operand %s.%s is %s, want %s", ot.APIName, arg.Property, sp.Type.Base, prop.Type.Base)
				}
			}
			return
		}
		switch expect {
		case "numeric":
			if !isNumLit(arg.Literal) {
				c.errf("OT019", prop.Pos, ap, "numeric literal must be a number; got %T", arg.Literal)
			}
		case "int":
			n, ok := isIntLit(arg.Literal)
			if !ok || n < 0 || n > 18 {
				c.errf("OT019", prop.Pos, ap, "round scale literal must be an integer in 0..18; got %v", arg.Literal)
			}
		case "date":
			if _, ok := arg.Literal.(string); !ok {
				c.errf("OT019", prop.Pos, ap, "date literal must be an ISO date or RFC3339 string; got %T", arg.Literal)
			}
		case "matchProp", "orderableMatchProp":
			if prop.Type.Base.IsNumeric() && !isNumLit(arg.Literal) {
				c.errf("OT019", prop.Pos, ap, "literal must be a number for %s derived property; got %T", prop.Type.Base, arg.Literal)
			}
		}
	}

	switch op {
	case "case":
		if len(expr.Args) > 0 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "case expression uses cases/else instead of args")
		}
		if len(expr.Cases) == 0 {
			c.errf("OT019", prop.Pos, pp+".expr.cases", "case expression requires at least one branch in cases")
			return
		}
		for i := range expr.Cases {
			br := &expr.Cases[i]
			bp := fmt.Sprintf("%s.expr.cases[%d]", pp, i)
			wp := ot.Properties[br.When.Property]
			if br.When.Property == "" || wp == nil || wp.Type.Base == TVector {
				c.errf("OT019", prop.Pos, bp+".when.property", "%s has no queryable property %q", ot.APIName, br.When.Property)
			} else {
				cop := strings.TrimSpace(br.When.Op)
				if cop == "" {
					cop = "eq"
				}
				switch strings.ToLower(cop) {
				case "eq":
					br.When.Op = "eq"
					if br.When.Value == nil || len(br.When.Values) > 0 {
						c.errf("OT019", prop.Pos, bp+".when", "case when op eq requires value (not values)")
					}
				case "neq":
					br.When.Op = "neq"
					if br.When.Value == nil || len(br.When.Values) > 0 {
						c.errf("OT019", prop.Pos, bp+".when", "case when op neq requires value (not values)")
					}
				case "gt", "gte", "lt", "lte":
					br.When.Op = strings.ToLower(cop)
					if !isOrderable(wp.Type.Base) {
						c.errf("OT019", prop.Pos, bp+".when.op", "case when op %s requires an orderable property; %s.%s is %s", br.When.Op, ot.APIName, wp.APIName, wp.Type)
					}
					if br.When.Value == nil || len(br.When.Values) > 0 {
						c.errf("OT019", prop.Pos, bp+".when", "case when op %s requires value", br.When.Op)
					}
				case "in":
					br.When.Op = "in"
					if len(br.When.Values) == 0 || br.When.Value != nil {
						c.errf("OT019", prop.Pos, bp+".when", "case when op in requires non-empty values (not value)")
					}
				case "isnull":
					br.When.Op = "isNull"
					if br.When.Value != nil || len(br.When.Values) > 0 {
						c.errf("OT019", prop.Pos, bp+".when", "case when op isNull must not set value or values")
					}
				case "isnotnull":
					br.When.Op = "isNotNull"
					if br.When.Value != nil || len(br.When.Values) > 0 {
						c.errf("OT019", prop.Pos, bp+".when", "case when op isNotNull must not set value or values")
					}
				default:
					c.errf("OT019", prop.Pos, bp+".when.op", "case when op must be eq, neq, gt, gte, lt, lte, in, isNull, or isNotNull; got %q", br.When.Op)
				}
			}
			checkOperand(bp+".then", br.Then, "matchProp")
		}
		if expr.Else != nil {
			checkOperand(pp+".expr.else", *expr.Else, "matchProp")
		}
		return

	case "abs":
		if !prop.Type.Base.IsNumeric() {
			c.errf("OT019", prop.Pos, pp+".expr.op", "abs derived property %s.%s must have numeric type; got %s", ot.APIName, prop.APIName, prop.Type)
		}
		if len(expr.Args) != 1 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "abs requires exactly 1 operand")
			return
		}
		checkOperand(pp+".expr.args[0]", expr.Args[0], "numeric")
		return

	case "round":
		if !prop.Type.Base.IsNumeric() {
			c.errf("OT019", prop.Pos, pp+".expr.op", "round derived property %s.%s must have numeric type; got %s", ot.APIName, prop.APIName, prop.Type)
		}
		if len(expr.Args) != 1 && len(expr.Args) != 2 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "round requires 1 or 2 operands")
			return
		}
		checkOperand(pp+".expr.args[0]", expr.Args[0], "numeric")
		if len(expr.Args) == 2 {
			checkOperand(pp+".expr.args[1]", expr.Args[1], "int")
		}
		return

	case "datediff":
		if !prop.Type.Base.IsNumeric() {
			c.errf("OT019", prop.Pos, pp+".expr.op", "dateDiff derived property %s.%s must have numeric type; got %s", ot.APIName, prop.APIName, prop.Type)
		}
		unit := strings.ToLower(strings.TrimSpace(expr.Unit))
		if unit == "" {
			unit = "day"
		}
		switch unit {
		case "second", "minute", "hour", "day":
			expr.Unit = unit
		default:
			c.errf("OT019", prop.Pos, pp+".expr.unit", "dateDiff unit must be second, minute, hour, or day; got %q", expr.Unit)
		}
		if len(expr.Args) != 2 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "dateDiff requires exactly 2 date/timestamp operands")
			return
		}
		checkOperand(pp+".expr.args[0]", expr.Args[0], "date")
		checkOperand(pp+".expr.args[1]", expr.Args[1], "date")
		return

	case "dateadd":
		if !isDateLike(prop.Type.Base) {
			c.errf("OT019", prop.Pos, pp+".expr.op", "dateAdd derived property %s.%s must have type date or timestamp; got %s", ot.APIName, prop.APIName, prop.Type)
		}
		unit := strings.ToLower(strings.TrimSpace(expr.Unit))
		if unit == "" {
			unit = "day"
		}
		switch unit {
		case "second", "minute", "hour", "day":
			expr.Unit = unit
		default:
			c.errf("OT019", prop.Pos, pp+".expr.unit", "dateAdd unit must be second, minute, hour, or day; got %q", expr.Unit)
		}
		if len(expr.Args) != 2 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "dateAdd requires exactly 2 operands (date/timestamp, numeric delta)")
			return
		}
		checkOperand(pp+".expr.args[0]", expr.Args[0], "date")
		checkOperand(pp+".expr.args[1]", expr.Args[1], "numeric")
		return

	case "least", "greatest":
		if !isOrderable(prop.Type.Base) {
			c.errf("OT019", prop.Pos, pp+".expr.op", "%s derived property %s.%s must have an orderable scalar type; got %s", op, ot.APIName, prop.APIName, prop.Type)
		}
		if len(expr.Args) < 2 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "%s requires at least 2 operands", op)
			return
		}
		for i, arg := range expr.Args {
			checkOperand(fmt.Sprintf("%s.expr.args[%d]", pp, i), arg, "orderableMatchProp")
		}
		return

	case "nullif":
		if !prop.Type.Base.IsScalar() {
			c.errf("OT019", prop.Pos, pp+".expr.op", "nullif derived property %s.%s must have scalar type; got %s", ot.APIName, prop.APIName, prop.Type)
		}
		if len(expr.Args) != 2 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "nullif requires exactly 2 operands")
			return
		}
		checkOperand(pp+".expr.args[0]", expr.Args[0], "matchProp")
		checkOperand(pp+".expr.args[1]", expr.Args[1], "matchProp")
		return

	case "add", "sub", "mul", "div":
		if !prop.Type.Base.IsNumeric() {
			c.errf("OT019", prop.Pos, pp+".expr.op", "arithmetic derived property %s.%s must have numeric type; got %s", ot.APIName, prop.APIName, prop.Type)
		}
		if len(expr.Args) < 2 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "expr.args must have at least 2 operands")
			return
		}
		if (op == "sub" || op == "div") && len(expr.Args) != 2 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "%s requires exactly 2 operands", op)
		}
		for i, arg := range expr.Args {
			checkOperand(fmt.Sprintf("%s.expr.args[%d]", pp, i), arg, "numeric")
		}
		return

	case "concat":
		if prop.Type.Base != TString {
			c.errf("OT019", prop.Pos, pp+".expr.op", "concat derived property %s.%s must have type string; got %s", ot.APIName, prop.APIName, prop.Type)
		}
		if len(expr.Args) < 2 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "expr.args must have at least 2 operands")
			return
		}
		for i, arg := range expr.Args {
			checkOperand(fmt.Sprintf("%s.expr.args[%d]", pp, i), arg, "any")
		}
		return

	case "coalesce":
		if len(expr.Args) < 2 {
			c.errf("OT019", prop.Pos, pp+".expr.args", "expr.args must have at least 2 operands")
			return
		}
		for i, arg := range expr.Args {
			checkOperand(fmt.Sprintf("%s.expr.args[%d]", pp, i), arg, "matchProp")
		}
		return

	default:
		c.errf("OT019", prop.Pos, pp+".expr.op", "expr.op must be add, sub, mul, div, concat, coalesce, case, dateDiff, dateAdd, round, abs, least, greatest, or nullif; got %q", expr.Op)
	}
}

func (c *compiler) walkDerivedLink(ot *ObjectType, pos SourcePos, path, linkPath string, requireSingle bool) (*ObjectType, string, bool) {
	if strings.TrimSpace(linkPath) == "" {
		c.errf("OT019", pos, path, "link path is required")
		return nil, "", false
	}
	hops := strings.Split(linkPath, ".")
	if len(hops) > MaxLinkHops {
		c.errf("OT019", pos, path, "link path %q exceeds %d hops", linkPath, MaxLinkHops)
		return nil, "", false
	}
	cur := ot
	crossHops := 0
	for i, hop := range hops {
		nav, ok := c.out.Navigate(cur.APIName, hop)
		if !ok {
			c.errf("OT019", pos, path, "%s has no link %q%s", cur.APIName, hop, didYouMean(hop, c.out.NavigationNames(cur.APIName)))
			return nil, "", false
		}
		if nav.TargetOntology != "" {
			if ot.IsVirtual() || ot.IsVirtualTable() {
				c.errf("FD003", pos, path, "virtual objectType %q cannot declare cross-ontology derived property via %s.%s", ot.APIName, cur.APIName, hop)
				return nil, "", false
			}
			crossHops++
			if crossHops > 1 || i != len(hops)-1 {
				c.errf("FD003", pos, path, "cross-ontology derived link path %q exceeds maximum 1 cross-ontology hop (cannot traverse beyond external ontology %q)", linkPath, nav.TargetOntology)
				return nil, "", false
			}
			if requireSingle && nav.Many {
				c.errf("OT019", pos, path, "derived.select requires single-valued (ONE) links, but %s.%s has cardinality MANY", cur.APIName, hop)
				return nil, "", false
			}
			up := c.upstream[nav.TargetOntology]
			var targetOT *ObjectType
			if up != nil {
				targetOT = up.ObjectTypes[nav.Target]
			}
			if targetOT == nil {
				c.errf("FD003", pos, path, "cross-ontology derived target %s.%s not found in imported ontology %q", nav.TargetOntology, nav.Target, nav.TargetOntology)
				return nil, "", false
			}
			if targetOT.IsVirtual() || targetOT.IsVirtualTable() {
				c.errf("FD003", pos, path, "cross-ontology derived property cannot reference virtual upstream objectType %s.%s", nav.TargetOntology, targetOT.APIName)
				return nil, "", false
			}
			return targetOT, nav.TargetOntology, true
		}
		if requireSingle && nav.Many {
			c.errf("OT019", pos, path, "derived.select requires single-valued (ONE) links, but %s.%s has cardinality MANY", cur.APIName, hop)
			return nil, "", false
		}
		next := c.out.ObjectTypes[nav.Target]
		if next == nil {
			return nil, "", false
		}
		cur = next
	}
	return cur, "", true
}

type propNode struct{ typ, prop string }

func (c *compiler) derivedDeps(n propNode) []propNode {
	ot := c.out.ObjectTypes[n.typ]
	if ot == nil {
		return nil
	}
	p := ot.Properties[n.prop]
	if !p.IsDerived() {
		return nil
	}
	resolveTarget := func(linkPath string) string {
		cur := n.typ
		for _, hop := range strings.Split(linkPath, ".") {
			nav, ok := c.out.Navigate(cur, hop)
			if !ok || nav.TargetOntology != "" {
				return ""
			}
			cur = nav.Target
		}
		return cur
	}
	var out []propNode
	d := p.Derived
	if d.Select != nil {
		if tgt := resolveTarget(d.Select.Link); tgt != "" && d.Select.Property != "" {
			out = append(out, propNode{tgt, d.Select.Property})
		}
	}
	if d.Aggregate != nil {
		if tgt := resolveTarget(d.Aggregate.Link); tgt != "" {
			if d.Aggregate.Property != "" {
				out = append(out, propNode{tgt, d.Aggregate.Property})
			}
			if d.Aggregate.Where != nil && d.Aggregate.Where.Field != "" {
				out = append(out, propNode{tgt, d.Aggregate.Where.Field})
			}
		}
	}
	if d.Expr != nil {
		for _, propRef := range d.Expr.ReferencedProperties() {
			out = append(out, propNode{n.typ, propRef})
		}
	}
	if d.Function != nil {
		for _, inp := range d.Function.InputProperties {
			if inp != "" {
				out = append(out, propNode{n.typ, inp})
			}
		}
	}
	return out
}

func (c *compiler) checkOneFunctionDerived(ot *ObjectType, prop *Property, pp string, fn *DerivedFunction) {
	fp := pp + ".function"
	ref := strings.TrimSpace(fn.Ref)
	if ref == "" {
		c.errf("OT044", prop.Pos, fp+".ref", "derived.function.ref is required")
	} else {
		ft := c.out.FunctionTypes[ref]
		switch {
		case ft == nil:
			if c.hasActionTypeNamed(ref) {
				c.errf("OT044", prop.Pos, fp+".ref",
					"derived.function cannot bind write actionType %q; only hosted read-only functionTypes are allowed", ref)
			} else {
				c.errf("OT044", prop.Pos, fp+".ref",
					"derived.function references unknown functionType %q%s", ref, didYouMean(ref, keys(c.out.FunctionTypes)))
			}
		case ft.IsLLM():
			c.errf("OT044", prop.Pos, fp+".ref",
				"derived.function %q cannot be a kind=llm function; use a hosted read-only functionType", ref)
		case ft.Function.Runtime == "" || ft.Function.Ref == "":
			c.errf("OT044", prop.Pos, fp+".ref",
				"derived.function %q must be a hosted runtime functionType (with function.runtime and function.ref)", ref)
		}
	}
	if fn.TimeoutMs != 0 && (fn.TimeoutMs < MinDerivedFunctionTimeoutMs || fn.TimeoutMs > MaxDerivedFunctionTimeoutMs) {
		c.errf("OT044", prop.Pos, fp+".timeoutMs",
			"derived.function.timeoutMs must be between %d and %d (got %d)",
			MinDerivedFunctionTimeoutMs, MaxDerivedFunctionTimeoutMs, fn.TimeoutMs)
	}
	if len(fn.InputProperties) == 0 {
		c.errf("OT044", prop.Pos, fp+".inputProperties", "derived.function.inputProperties must list at least one persisted property on %s", ot.APIName)
		return
	}
	seen := map[string]bool{}
	for _, inp := range fn.InputProperties {
		if seen[inp] {
			c.errf("OT044", prop.Pos, fp+".inputProperties", "duplicate inputProperty %q in derived.function on %s.%s", inp, ot.APIName, prop.APIName)
			continue
		}
		seen[inp] = true
		src := ot.Properties[inp]
		switch {
		case src == nil:
			c.errf("OT044", prop.Pos, fp+".inputProperties", "inputProperty %q does not exist on %s%s", inp, ot.APIName, didYouMean(inp, ot.PropertyOrder))
		case src.IsDerived():
			c.errf("OT044", prop.Pos, fp+".inputProperties", "inputProperty %s.%s cannot be a derived property", ot.APIName, inp)
		case src.Cipher != nil:
			c.errf("OT044", prop.Pos, fp+".inputProperties", "inputProperty %s.%s cannot be a Cipher-encrypted property", ot.APIName, inp)
		case src.Type.Base == TVector:
			c.errf("OT044", prop.Pos, fp+".inputProperties", "inputProperty %s.%s cannot be a vector property", ot.APIName, inp)
		}
	}
}

func (c *compiler) checkDerivedCycles() {
	state := map[propNode]int{} // 0=unvisited, 1=visiting, 2=done
	var visit func(propNode) bool
	visit = func(u propNode) bool {
		state[u] = 1
		for _, v := range c.derivedDeps(u) {
			if state[v] == 1 {
				ot := c.out.ObjectTypes[u.typ]
				prop := ot.Properties[u.prop]
				c.errf("OT019", prop.Pos, "objectTypes."+u.typ+".properties."+u.prop+".derived",
					"circular derived property dependency involving %s.%s and %s.%s", u.typ, u.prop, v.typ, v.prop)
				state[u] = 2
				return true
			}
			if state[v] == 0 {
				visit(v)
			}
		}
		state[u] = 2
		return false
	}
	for _, otName := range keys(c.out.ObjectTypes) {
		for _, pName := range c.out.ObjectTypes[otName].PropertyOrder {
			u := propNode{otName, pName}
			if state[u] == 0 && c.out.ObjectTypes[otName].Properties[pName].IsDerived() {
				visit(u)
			}
		}
	}
}

// DerivedRef names a concrete (ObjectType, Property) read by a derived property.
type DerivedRef struct {
	Type  string
	Field string
}

// DerivedSources returns every underlying stored property transitively read by (typ, propName),
// plus every intermediate ObjectType traversed along link hops. Used for security-trimmed
// redaction and field-clearance enforcement.
func (o *CompiledOntology) DerivedSources(typ, propName string) (fields []DerivedRef, traversedTypes []string) {
	seen := map[propNode]bool{}
	seenTypes := map[string]bool{}
	var walk func(propNode)
	walk = func(u propNode) {
		if seen[u] {
			return
		}
		seen[u] = true
		ot := o.ObjectTypes[u.typ]
		if ot == nil {
			return
		}
		p := ot.Properties[u.prop]
		if p == nil {
			return
		}
		if !p.IsDerived() {
			fields = append(fields, DerivedRef{Type: u.typ, Field: u.prop})
			return
		}
		walkLink := func(linkPath string) string {
			cur := u.typ
			for _, hop := range strings.Split(linkPath, ".") {
				nav, ok := o.Navigate(cur, hop)
				if !ok {
					return ""
				}
				if nav.TargetOntology != "" {
					if nav.Link != nil && nav.Link.ForeignKey != nil && nav.Link.ForeignKey.Property != "" {
						fields = append(fields, DerivedRef{Type: cur, Field: nav.Link.ForeignKey.Property})
					}
					return ""
				}
				if nav.Link != nil && nav.Link.ViaObjectType != nil {
					mid := nav.Link.ViaObjectType.ObjectType
					if !seenTypes[mid] {
						seenTypes[mid] = true
						traversedTypes = append(traversedTypes, mid)
					}
				}
				cur = nav.Target
				if !seenTypes[cur] {
					seenTypes[cur] = true
					traversedTypes = append(traversedTypes, cur)
				}
			}
			return cur
		}
		d := p.Derived
		if d.Select != nil {
			if tgt := walkLink(d.Select.Link); tgt != "" {
				walk(propNode{tgt, d.Select.Property})
			}
		}
		if d.Aggregate != nil {
			if tgt := walkLink(d.Aggregate.Link); tgt != "" {
				if d.Aggregate.Property != "" {
					walk(propNode{tgt, d.Aggregate.Property})
				}
				if d.Aggregate.EdgeProperty != "" {
					if nav, ok := o.Navigate(u.typ, d.Aggregate.Link); ok && nav.Link != nil {
						if nav.Link.ViaObjectType != nil {
							walk(propNode{nav.Link.ViaObjectType.ObjectType, d.Aggregate.EdgeProperty})
						} else if nav.Link.JoinTable != nil {
							fields = append(fields, DerivedRef{Type: "link:" + nav.Link.APIName, Field: d.Aggregate.EdgeProperty})
						}
					}
				}
				if d.Aggregate.Where != nil && d.Aggregate.Where.Field != "" {
					walk(propNode{tgt, d.Aggregate.Where.Field})
				}
			}
		}
		if d.Expr != nil {
			for _, propRef := range d.Expr.ReferencedProperties() {
				walk(propNode{u.typ, propRef})
			}
		}
		if d.Function != nil {
			for _, inp := range d.Function.InputProperties {
				if inp != "" {
					walk(propNode{u.typ, inp})
				}
			}
		}
	}
	walk(propNode{typ, propName})
	sort.Strings(traversedTypes)
	return fields, traversedTypes
}

// CrossOntologyDerivedSources returns every upstream (TargetOntology, TargetType, TargetField)
// transitively read by a derived property (FD003), including aggregate.where fields and local
// derived expressions referencing a cross-ontology derived property.
func (o *CompiledOntology) CrossOntologyDerivedSources(typ, propName string) []CrossOntologyDerivedRef {
	if o == nil {
		return nil
	}
	seen := map[propNode]bool{}
	seenRef := map[string]bool{}
	var out []CrossOntologyDerivedRef

	addRef := func(ref CrossOntologyDerivedRef) {
		key := ref.LocalType + "|" + ref.LocalProperty + "|" + ref.LocalFKField + "|" + ref.LinkName + "|" + ref.TargetOntology + "|" + ref.TargetType + "|" + ref.TargetField
		if !seenRef[key] {
			seenRef[key] = true
			out = append(out, ref)
		}
	}

	resolveCrossHop := func(startType, linkPath string) (localType, fkField, linkName, targetOnt, targetType string, ok bool) {
		cur := startType
		for _, hop := range strings.Split(linkPath, ".") {
			nav, found := o.Navigate(cur, hop)
			if !found {
				return "", "", "", "", "", false
			}
			if nav.TargetOntology != "" {
				fk := ""
				if nav.Link != nil && nav.Link.ForeignKey != nil {
					fk = nav.Link.ForeignKey.Property
				}
				return cur, fk, hop, nav.TargetOntology, nav.Target, true
			}
			cur = nav.Target
		}
		return "", "", "", "", "", false
	}

	var walk func(propNode)
	walk = func(u propNode) {
		if seen[u] {
			return
		}
		seen[u] = true
		ot := o.ObjectTypes[u.typ]
		if ot == nil {
			return
		}
		p := ot.Properties[u.prop]
		if p == nil || !p.IsDerived() || p.Derived == nil {
			return
		}
		d := p.Derived
		if d.Select != nil {
			if lt, fk, ln, tont, tt, ok := resolveCrossHop(u.typ, d.Select.Link); ok {
				addRef(CrossOntologyDerivedRef{
					LocalType: lt, LocalProperty: u.prop, LocalFKField: fk, LinkName: ln,
					TargetOntology: tont, TargetType: tt, TargetField: d.Select.Property,
				})
			} else {
				cur := u.typ
				for _, hop := range strings.Split(d.Select.Link, ".") {
					nav, ok := o.Navigate(cur, hop)
					if !ok {
						cur = ""
						break
					}
					cur = nav.Target
				}
				if cur != "" {
					walk(propNode{cur, d.Select.Property})
				}
			}
		}
		if d.Aggregate != nil {
			if lt, fk, ln, tont, tt, ok := resolveCrossHop(u.typ, d.Aggregate.Link); ok {
				if d.Aggregate.Property != "" {
					addRef(CrossOntologyDerivedRef{
						LocalType: lt, LocalProperty: u.prop, LocalFKField: fk, LinkName: ln,
						TargetOntology: tont, TargetType: tt, TargetField: d.Aggregate.Property,
					})
				} else {
					addRef(CrossOntologyDerivedRef{
						LocalType: lt, LocalProperty: u.prop, LocalFKField: fk, LinkName: ln,
						TargetOntology: tont, TargetType: tt, TargetField: "",
					})
				}
				if d.Aggregate.Where != nil && d.Aggregate.Where.Field != "" {
					addRef(CrossOntologyDerivedRef{
						LocalType: lt, LocalProperty: u.prop, LocalFKField: fk, LinkName: ln,
						TargetOntology: tont, TargetType: tt, TargetField: d.Aggregate.Where.Field,
					})
				}
			} else {
				cur := u.typ
				for _, hop := range strings.Split(d.Aggregate.Link, ".") {
					nav, ok := o.Navigate(cur, hop)
					if !ok {
						cur = ""
						break
					}
					cur = nav.Target
				}
				if cur != "" {
					if d.Aggregate.Property != "" {
						walk(propNode{cur, d.Aggregate.Property})
					}
					if d.Aggregate.Where != nil && d.Aggregate.Where.Field != "" {
						walk(propNode{cur, d.Aggregate.Where.Field})
					}
				}
			}
		}
		if d.Expr != nil {
			for _, propRef := range d.Expr.ReferencedProperties() {
				walk(propNode{u.typ, propRef})
			}
		}
	}
	walk(propNode{typ, propName})
	sort.Slice(out, func(i, j int) bool {
		if out[i].TargetOntology != out[j].TargetOntology {
			return out[i].TargetOntology < out[j].TargetOntology
		}
		if out[i].TargetType != out[j].TargetType {
			return out[i].TargetType < out[j].TargetType
		}
		if out[i].TargetField != out[j].TargetField {
			return out[i].TargetField < out[j].TargetField
		}
		return out[i].LocalProperty < out[j].LocalProperty
	})
	return out
}

// ActionLogInterfaceName is the shared interface implemented by every synthesized [Log] ObjectType.
const ActionLogInterfaceName = "ActionLog"

func actionLogProperties() ([]string, map[string]*Property) {
	defs := []struct {
		name string
		zh   string
		en   string
		base BaseType
		req  bool
	}{
		{"actionRid", "动作执行 ID", "Action RID", TString, true},
		{"actionType", "动作类型", "Action Type", TString, true},
		{"actorId", "操作人 ID", "Actor ID", TString, true},
		{"actorKind", "操作人类型", "Actor Kind", TString, true},
		{"onBehalfOf", "代理主体", "On Behalf Of", TString, false},
		{"status", "执行状态", "Status", TString, true},
		{"ontologyVersion", "本体版本", "Ontology Version", TLong, false},
		{"createdAt", "创建时间", "Created At", TTimestamp, false},
		{"committedAt", "提交时间", "Committed At", TTimestamp, false},
	}
	order := make([]string, 0, len(defs))
	props := make(map[string]*Property, len(defs))
	for _, d := range defs {
		order = append(order, d.name)
		props[d.name] = &Property{
			APIName:     d.name,
			DisplayName: d.en,
			I18n: I18nMap{
				"zh-CN": {DisplayName: d.zh},
				"en-US": {DisplayName: d.en},
			},
			Type:        TypeRef{Base: d.base},
			Required:    d.req,
			Sensitivity: SensInternal,
			Column:      ToSnake(d.name),
		}
	}
	return order, props
}

// synthesizeActionLogs registers zero-copy virtual [<Action>Log] ObjectTypes, the ActionLog
// interface, and virtual M:N links to touched concrete ObjectTypes for actions with actionLog enabled.
func (c *compiler) synthesizeActionLogs() {
	var enabled []*ActionType
	for _, name := range keys(c.out.ActionTypes) {
		at := c.out.ActionTypes[name]
		if at.IsFederated() {
			continue
		}
		if at.ActionLog || c.out.ActionLogs {
			enabled = append(enabled, at)
		}
	}
	if len(enabled) == 0 {
		return
	}

	if _, exists := c.out.InterfaceTypes[ActionLogInterfaceName]; !exists {
		order, props := actionLogProperties()
		c.out.InterfaceTypes[ActionLogInterfaceName] = &InterfaceType{
			APIName:     ActionLogInterfaceName,
			DisplayName: "Action Execution Log",
			I18n: I18nMap{
				"zh-CN": {DisplayName: "动作执行日志", Description: "系统自动生成的动作执行审计日志虚拟接口"},
				"en-US": {DisplayName: "Action Execution Log", Description: "System-synthesized action execution audit log interface"},
			},
			Properties:    props,
			PropertyOrder: order,
		}
	}

	concreteTypes := make([]string, 0, len(c.out.ObjectTypes))
	for _, name := range keys(c.out.ObjectTypes) {
		if !c.out.ObjectTypes[name].IsVirtual() {
			concreteTypes = append(concreteTypes, name)
		}
	}

	for _, at := range enabled {
		logType := strings.ToUpper(at.APIName[:1]) + at.APIName[1:] + "Log"
		if _, clash := c.out.ObjectTypes[logType]; clash {
			c.errf("G002", at.Pos, "actionTypes."+at.APIName+".actionLog",
				"synthesized action log object type %q conflicts with an existing objectType", logType)
			continue
		}
		order, props := actionLogProperties()
		order = append(order, "parameters")
		props["parameters"] = &Property{
			APIName:     "parameters",
			Type:        TypeRef{Base: TStruct},
			Sensitivity: SensInternal,
			Column:      "parameters",
		}
		zhLabel := at.DisplayName
		enLabel := at.DisplayName
		if at.I18n != nil {
			if t, ok := at.I18n["zh-CN"]; ok && t.DisplayName != "" {
				zhLabel = t.DisplayName
			}
			if t, ok := at.I18n["en-US"]; ok && t.DisplayName != "" {
				enLabel = t.DisplayName
			}
		}
		c.out.ObjectTypes[logType] = &ObjectType{
			APIName:     logType,
			DisplayName: "[Log] " + at.DisplayName,
			I18n: I18nMap{
				"zh-CN": {DisplayName: "[日志] " + zhLabel, Description: "动作执行审计记录"},
				"en-US": {DisplayName: "[Log] " + enLabel, Description: "Action execution audit records"},
			},
			PrimaryKey:    "actionRid",
			TitleProperty: "actionRid",
			Implements:    []string{ActionLogInterfaceName},
			Properties:    props,
			PropertyOrder: order,
			Virtual:       &VirtualObject{Kind: VirtualActionLog, ActionType: at.APIName},
			TableName:     "edits.action_run",
			Pos:           at.Pos,
		}

		touched := c.actionTouchedTypes(at, concreteTypes)
		for _, tgt := range touched {
			tgtOT := c.out.ObjectTypes[tgt]
			if tgtOT == nil {
				continue
			}
			ltName := at.APIName + "Log" + tgt
			fromNav := "edited" + tgt + "s"
			toNav := at.APIName + "Logs"
			if _, exists := c.out.LinkTypes[ltName]; exists {
				continue
			}
			if _, clash := tgtOT.Properties[toNav]; clash {
				continue
			}
			if c.linkNames[tgt] != nil && c.linkNames[tgt][toNav] != "" {
				continue
			}
			if c.linkNames[tgt] == nil {
				c.linkNames[tgt] = map[string]string{}
			}
			c.linkNames[tgt][toNav] = ltName
			if c.linkNames[logType] == nil {
				c.linkNames[logType] = map[string]string{}
			}
			c.linkNames[logType][fromNav] = ltName
			c.out.LinkTypes[ltName] = &LinkType{
				APIName: ltName,
				From:    LinkSide{ObjectType: logType, APIName: fromNav, Cardinality: CardMany},
				To:      LinkSide{ObjectType: tgt, APIName: toNav, Cardinality: CardMany},
				Virtual: &VirtualLink{Kind: VirtualActionLog, ActionType: at.APIName, ObjectType: tgt},
				Pos:     at.Pos,
			}
		}
	}
}

func (c *compiler) actionTouchedTypes(at *ActionType, allConcrete []string) []string {
	set := map[string]bool{}
	for _, p := range at.Parameters {
		if p.Type.Kind != KindObjectRef && p.Type.Kind != KindObjectRefList {
			continue
		}
		if p.Type.ObjectType != "" {
			set[p.Type.ObjectType] = true
		} else if p.Type.Interface != "" {
			for _, name := range allConcrete {
				if c.out.ObjectTypes[name].ImplementsInterface(p.Type.Interface) {
					set[name] = true
				}
			}
		}
	}
	for _, r := range at.Rules {
		switch r.Kind {
		case RuleCreate:
			if r.ObjectType != "" {
				set[r.ObjectType] = true
			}
		case RuleLink, RuleUnlink:
			if lt := c.out.LinkTypes[r.LinkType]; lt != nil {
				set[lt.From.ObjectType] = true
				set[lt.To.ObjectType] = true
			}
		}
	}
	if len(set) == 0 && at.Function != nil {
		for _, name := range allConcrete {
			set[name] = true
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		if ot := c.out.ObjectTypes[name]; ot != nil && !ot.IsVirtual() {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
