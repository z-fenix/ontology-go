package spec

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

var (
	reTSColumnIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
	reTSAlias       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
)

var validTSFormulaOps = map[string]bool{
	"rollingMean":   true,
	"rollingStd":    true,
	"rollingMin":    true,
	"rollingMax":    true,
	"derivative":    true,
	"cumsum":        true,
	"shift":         true,
	"binaryOp":      true,
	"zscoreAnomaly": true,
	"detectWindows": true,
	"convertUnit":   true,
	"forecast":      true,
}

var validTSBinaryOps = map[string]bool{
	"add": true,
	"sub": true,
	"mul": true,
	"div": true,
}

func sensitivityOrder(s Sensitivity) int {
	switch s {
	case SensPublic:
		return 0
	case SensInternal:
		return 1
	case SensConfidential:
		return 2
	case SensRestricted:
		return 3
	default:
		return 1
	}
}

// checkTimeSeriesProperties validates hosted Iceberg dataset bindings, connector/functionRef mutual
// exclusivity, and declarative derived timeseries formulas (OT048) across both InterfaceTypes and
// ObjectTypes, inheriting interface timeseries specs and propagating monotonic security metadata.
func (c *compiler) checkTimeSeriesProperties() {
	// 1. Validate InterfaceType timeseries properties first.
	for _, ifName := range keys(c.out.InterfaceTypes) {
		it := c.out.InterfaceTypes[ifName]
		if it == nil {
			continue
		}
		c.validateOwnerTimeSeries("interfaceTypes."+ifName, it.Properties, it.PropertyOrder)
	}

	// 2. Inherit interface timeseries config onto implementing ObjectType properties when unset.
	for _, otName := range keys(c.out.ObjectTypes) {
		ot := c.out.ObjectTypes[otName]
		if ot == nil {
			continue
		}
		for _, ifName := range ot.Implements {
			it := c.out.InterfaceTypes[ifName]
			if it == nil {
				continue
			}
			for _, pn := range it.PropertyOrder {
				ip := it.Properties[pn]
				op := ot.Properties[pn]
				if ip == nil || op == nil || ip.Type.Base != TTimeSeries || op.Type.Base != TTimeSeries {
					continue
				}
				if op.TimeSeries == nil && ip.TimeSeries != nil {
					cp := *ip.TimeSeries
					op.TimeSeries = &cp
				}
			}
		}
	}

	// 3. Validate ObjectType timeseries properties and propagate monotonic security metadata.
	for _, otName := range keys(c.out.ObjectTypes) {
		ot := c.out.ObjectTypes[otName]
		if ot == nil {
			continue
		}
		c.validateOwnerTimeSeries("objectTypes."+otName, ot.Properties, ot.PropertyOrder)
	}
}

func (c *compiler) validateOwnerTimeSeries(ownerPath string, props map[string]*Property, order []string) {
	deps := map[string][]string{}
	derivedNames := []string{}

	for _, propName := range order {
		p := props[propName]
		if p == nil || p.TimeSeries == nil {
			continue
		}
		ts := p.TimeSeries
		pp := ownerPath + ".properties." + propName + ".timeseries"
		if p.Type.Base != TTimeSeries {
			c.errf("OT029", p.Pos, pp, "timeseries config can only be declared on type timeseries; got %s", p.Type)
			continue
		}

		modes := 0
		if strings.TrimSpace(ts.Connector) != "" {
			modes++
		}
		if strings.TrimSpace(ts.FunctionRef) != "" {
			modes++
		}
		if strings.TrimSpace(ts.Dataset) != "" {
			modes++
		}
		if ts.Formula != nil {
			modes++
		}
		if modes > 1 {
			c.errf("OT048", p.Pos, pp,
				"timeseries property %q may configure at most one of connector, functionRef, dataset, or formula", propName)
			continue
		}

		if ts.FunctionRef != "" && c.out.FunctionTypes[ts.FunctionRef] == nil {
			c.errf("OT029", p.Pos, pp+".functionRef",
				"timeseries functionRef %q is not a declared functionType%s", ts.FunctionRef, didYouMean(ts.FunctionRef, keys(c.out.FunctionTypes)))
		}
		if ts.Connector != "" {
			if _, ok := c.out.Connectors[ts.Connector]; !ok {
				c.errf("OT029", p.Pos, pp+".connector",
					"timeseries connector %q is not declared in ontology.connectors%s", ts.Connector, didYouMean(ts.Connector, keys(c.out.Connectors)))
			}
		}

		if strings.TrimSpace(ts.DatasetBranch) != "" && strings.TrimSpace(ts.Dataset) == "" {
			c.errf("OT048", p.Pos, pp+".datasetBranch", "timeseries datasetBranch requires dataset to be set")
		}
		if strings.TrimSpace(ts.Dataset) != "" {
			if strings.TrimSpace(ts.Endpoint) != "" || strings.TrimSpace(ts.Table) != "" {
				c.errf("OT048", p.Pos, pp+".dataset", "hosted Iceberg timeseries dataset cannot be combined with endpoint or table")
			}
		}
		for colField, colVal := range map[string]string{
			"seriesIdColumn":  ts.SeriesIDColumn,
			"timestampColumn": ts.TimestampColumn,
			"valueColumn":     ts.ValueColumn,
		} {
			if v := strings.TrimSpace(colVal); v != "" && !reTSColumnIdent.MatchString(v) {
				c.errf("OT048", p.Pos, pp+"."+colField, "invalid SQL/Iceberg column identifier %q", v)
			}
		}

		if ts.Formula != nil {
			derivedNames = append(derivedNames, propName)
			d := c.validateTimeSeriesFormula(pp+".formula", propName, p, ts.Formula, props)
			deps[propName] = d
		}
	}

	if len(derivedNames) == 0 {
		return
	}

	// Detect cycles in derived timeseries formula DAG and compute topological order for monotonic security inheritance.
	state := map[string]int{} // 0=unvisited, 1=visiting, 2=done
	inCycle := map[string]bool{}
	var topo []string
	var visit func(name string, stack []string)
	visit = func(name string, stack []string) {
		state[name] = 1
		for _, dep := range deps[name] {
			if _, isDerived := deps[dep]; !isDerived {
				continue
			}
			if state[dep] == 1 {
				cyclePath := append(append([]string{}, stack...), name, dep)
				p := props[name]
				c.errf("OT048", p.Pos, ownerPath+".properties."+name+".timeseries.formula",
					"circular derived timeseries dependency detected: %s", strings.Join(cyclePath, " -> "))
				inCycle[name] = true
				inCycle[dep] = true
				continue
			}
			if state[dep] == 0 {
				visit(dep, append(stack, name))
			}
		}
		state[name] = 2
		topo = append(topo, name)
	}
	for _, name := range derivedNames {
		if state[name] == 0 {
			visit(name, nil)
		}
	}

	// Propagate monotonic security metadata (Markings union, max Sensitivity, RequirePurpose / AllowedPurposes).
	for _, name := range topo {
		if inCycle[name] {
			continue
		}
		dst := props[name]
		if dst == nil {
			continue
		}
		markSet := map[string]bool{}
		for _, m := range dst.Markings {
			markSet[m] = true
		}
		purposeSet := map[string]bool{}
		for _, code := range dst.AllowedPurposes {
			purposeSet[code] = true
		}
		for _, depName := range deps[name] {
			src := props[depName]
			if src == nil {
				continue
			}
			if sensitivityOrder(src.Sensitivity) > sensitivityOrder(dst.Sensitivity) {
				dst.Sensitivity = src.Sensitivity
			}
			for _, m := range src.Markings {
				markSet[m] = true
			}
			if src.RequirePurpose {
				dst.RequirePurpose = true
			}
			for _, code := range src.AllowedPurposes {
				purposeSet[code] = true
			}
		}
		if len(markSet) > 0 {
			dst.Markings = make([]string, 0, len(markSet))
			for m := range markSet {
				dst.Markings = append(dst.Markings, m)
			}
			sort.Strings(dst.Markings)
		}
		if len(purposeSet) > 0 {
			dst.AllowedPurposes = make([]string, 0, len(purposeSet))
			for code := range purposeSet {
				dst.AllowedPurposes = append(dst.AllowedPurposes, code)
			}
			sort.Strings(dst.AllowedPurposes)
		}
	}
}

func (c *compiler) validateTimeSeriesFormula(path, propName string, prop *Property, f *TimeSeriesFormulaSpec, props map[string]*Property) []string {
	if len(f.Inputs) == 0 || len(f.Inputs) > 10 {
		c.errf("OT048", prop.Pos, path+".inputs",
			"derived timeseries formula on %q must declare between 1 and 10 inputs; got %d", propName, len(f.Inputs))
	}
	if len(f.Steps) == 0 || len(f.Steps) > 20 {
		c.errf("OT048", prop.Pos, path+".steps",
			"derived timeseries formula on %q must declare between 1 and 20 steps; got %d", propName, len(f.Steps))
	}

	knownAliases := map[string]bool{}
	var depProps []string
	for i, inp := range f.Inputs {
		ip := fmt.Sprintf("%s.inputs[%d]", path, i)
		alias := strings.TrimSpace(inp.Alias)
		refProp := strings.TrimSpace(inp.Property)
		if !reTSAlias.MatchString(alias) {
			c.errf("OT048", prop.Pos, ip+".alias", "invalid formula input alias %q", inp.Alias)
		} else if knownAliases[alias] {
			c.errf("OT048", prop.Pos, ip+".alias", "duplicate formula input alias %q", alias)
		} else {
			knownAliases[alias] = true
		}
		target := props[refProp]
		if target == nil {
			c.errf("OT048", prop.Pos, ip+".property", "formula input property %q is not declared on the same type", refProp)
		} else if target.Type.Base != TTimeSeries {
			c.errf("OT048", prop.Pos, ip+".property", "formula input property %q has type %s, expected timeseries", refProp, target.Type)
		} else if refProp == propName {
			c.errf("OT048", prop.Pos, ip+".property", "derived timeseries property %q cannot reference itself", propName)
		} else if !slices.Contains(depProps, refProp) {
			depProps = append(depProps, refProp)
		}
	}

	stepOutputs := map[string]bool{}
	for i, st := range f.Steps {
		sp := fmt.Sprintf("%s.steps[%d]", path, i)
		out := strings.TrimSpace(st.Output)
		if !reTSAlias.MatchString(out) {
			c.errf("OT048", prop.Pos, sp+".output", "invalid formula step output alias %q", st.Output)
		} else if knownAliases[out] {
			c.errf("OT048", prop.Pos, sp+".output", "formula step output %q shadows an existing alias", out)
		}
		op := strings.TrimSpace(st.Op)
		if !validTSFormulaOps[op] {
			c.errf("OT048", prop.Pos, sp+".op", "unsupported timeseries formula op %q", st.Op)
			if out != "" {
				knownAliases[out] = true
				stepOutputs[out] = true
			}
			continue
		}
		if op == "binaryOp" {
			if !knownAliases[strings.TrimSpace(st.Left)] {
				c.errf("OT048", prop.Pos, sp+".left", "binaryOp references unknown series alias %q", st.Left)
			}
			if !knownAliases[strings.TrimSpace(st.Right)] {
				c.errf("OT048", prop.Pos, sp+".right", "binaryOp references unknown series alias %q", st.Right)
			}
			if !validTSBinaryOps[strings.ToLower(strings.TrimSpace(st.BinaryOp))] {
				c.errf("OT048", prop.Pos, sp+".binaryOp", "invalid binaryOp %q (expected add, sub, mul, or div)", st.BinaryOp)
			}
		} else {
			if !knownAliases[strings.TrimSpace(st.Input)] {
				c.errf("OT048", prop.Pos, sp+".input", "%s references unknown series alias %q", op, st.Input)
			}
		}
		if out != "" {
			knownAliases[out] = true
			stepOutputs[out] = true
		}
	}

	if outName := strings.TrimSpace(f.Output); outName != "" && !stepOutputs[outName] {
		c.errf("OT048", prop.Pos, path+".output", "formula output %q does not match any declared step output", outName)
	}
	return depProps
}
