package spec

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

type rawSkillStep struct {
	ID           string `yaml:"id"`
	Title        string `yaml:"title"`
	Instruction  string `yaml:"instruction"`
	ActionType   string `yaml:"actionType"`
	FunctionType string `yaml:"functionType"`
}

type rawSkillType struct {
	APIName       string         `yaml:"apiName"`
	DisplayName   string         `yaml:"displayName"`
	Description   string         `yaml:"description"`
	I18n          I18nMap        `yaml:"i18n"`
	Triggers      []string       `yaml:"triggers"`
	When          string         `yaml:"when"`
	Steps         []rawSkillStep `yaml:"steps"`
	Body          string         `yaml:"body"`
	ActionTypes   []string       `yaml:"actionTypes"`
	FunctionTypes []string       `yaml:"functionTypes"`
	Tags          []string       `yaml:"tags"`
}

func (c *compiler) addSkillType(f *File, n *yaml.Node) {
	var r rawSkillType
	if c.decode(f.Path, n, &r, "skillType") {
		c.skillTypes = append(c.skillTypes, located[rawSkillType]{r, n, f.Path})
	}
}

// compileSkillType validates a first-class declarative SOP SkillType (SK001).
func (c *compiler) compileSkillType(l located[rawSkillType]) {
	r, f, n := l.v, l.file, l.node
	p := "skillTypes." + r.APIName
	c.checkKeys(f, n, p,
		"apiName", "displayName", "description", "i18n",
		"triggers", "when", "steps", "body",
		"actionTypes", "functionTypes", "tags",
	)
	if !reMemberName.MatchString(r.APIName) {
		c.errf("G003", fieldPos(f, n, "apiName"), p+".apiName", "skillType apiName %q must match %s", r.APIName, reMemberName)
	}
	if c.out.SkillTypes == nil {
		c.out.SkillTypes = map[string]*SkillType{}
	}
	if prev, ok := c.out.SkillTypes[r.APIName]; ok {
		c.errf("G002", posOf(f, n), p, "duplicate skillType %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}
	if strings.TrimSpace(r.Description) == "" {
		c.errf("SK001", fieldPos(f, n, "description"), p+".description", "skillType %q must declare a non-empty description", r.APIName)
	}
	if len(r.Steps) == 0 && strings.TrimSpace(r.Body) == "" {
		c.errf("SK001", posOf(f, n), p, "skillType %q must declare at least one SOP step in steps or non-empty body", r.APIName)
	}

	actionSet := map[string]bool{}
	var actionList []string
	addAction := func(actName, path string) {
		actName = strings.TrimSpace(actName)
		if actName == "" {
			return
		}
		if strings.Contains(actName, ".") {
			c.errf("SK001", posOf(f, n), path, "skillType %q cannot bind cross-ontology actionType %q (cross-ontology capabilities are strictly read-only)", r.APIName, actName)
			return
		}
		act, ok := c.out.ActionTypes[actName]
		if !ok {
			c.errf("SK001", posOf(f, n), path, "skillType %q references unknown actionType %q%s", r.APIName, actName, didYouMean(actName, keys(c.out.ActionTypes)))
			return
		}
		if !act.AI.ExposeToAgents {
			c.errf("SK001", posOf(f, n), path, "actionType %q must set ai.exposeToAgents=true before being bound by skillType %q", actName, r.APIName)
			return
		}
		if !actionSet[actName] {
			actionSet[actName] = true
			actionList = append(actionList, actName)
		}
	}

	fnSet := map[string]bool{}
	var fnList []string
	addFunction := func(fnName, path string) {
		fnName = strings.TrimSpace(fnName)
		if fnName == "" {
			return
		}
		fn, ok := c.out.FunctionTypes[fnName]
		if !ok {
			c.errf("SK001", posOf(f, n), path, "skillType %q references unknown functionType %q%s", r.APIName, fnName, didYouMean(fnName, keys(c.out.FunctionTypes)))
			return
		}
		if !fn.AI.ExposeToAgents {
			c.errf("SK001", posOf(f, n), path, "functionType %q must set ai.exposeToAgents=true before being bound by skillType %q", fnName, r.APIName)
			return
		}
		if !fnSet[fnName] {
			fnSet[fnName] = true
			fnList = append(fnList, fnName)
		}
	}

	for i, a := range r.ActionTypes {
		if strings.TrimSpace(a) == "" {
			c.errf("SK001", fieldPos(f, n, "actionTypes"), fmt.Sprintf("%s.actionTypes[%d]", p, i), "actionTypes entry must not be empty")
			continue
		}
		addAction(a, fmt.Sprintf("%s.actionTypes[%d]", p, i))
	}
	for i, fn := range r.FunctionTypes {
		if strings.TrimSpace(fn) == "" {
			c.errf("SK001", fieldPos(f, n, "functionTypes"), fmt.Sprintf("%s.functionTypes[%d]", p, i), "functionTypes entry must not be empty")
			continue
		}
		addFunction(fn, fmt.Sprintf("%s.functionTypes[%d]", p, i))
	}

	stepsNode := fieldNode(n, "steps")
	seenStep := map[string]bool{}
	steps := make([]SkillStep, 0, len(r.Steps))
	for i, st := range r.Steps {
		sp := fmt.Sprintf("%s.steps[%d]", p, i)
		if stepsNode != nil && i < len(stepsNode.Content) {
			c.checkKeys(f, stepsNode.Content[i], sp, "id", "title", "instruction", "actionType", "functionType")
		}
		sid := strings.TrimSpace(st.ID)
		if sid == "" {
			sid = fmt.Sprintf("step%d", i+1)
		} else if !reMemberName.MatchString(sid) {
			c.errf("SK001", posOf(f, n), sp+".id", "skill step id %q must match %s", sid, reMemberName)
		}
		if seenStep[sid] {
			c.errf("SK001", posOf(f, n), sp+".id", "duplicate step id %q in skillType %q", sid, r.APIName)
		} else {
			seenStep[sid] = true
		}
		instr := strings.TrimSpace(st.Instruction)
		if instr == "" {
			c.errf("SK001", posOf(f, n), sp+".instruction", "skill step %q must declare a non-empty instruction", sid)
		}
		if st.ActionType != "" {
			addAction(st.ActionType, sp+".actionType")
		}
		if st.FunctionType != "" {
			addFunction(st.FunctionType, sp+".functionType")
		}
		title := strings.TrimSpace(st.Title)
		if title == "" {
			title = sid
		}
		steps = append(steps, SkillStep{
			ID:           sid,
			Title:        title,
			Instruction:  instr,
			ActionType:   strings.TrimSpace(st.ActionType),
			FunctionType: strings.TrimSpace(st.FunctionType),
		})
	}

	var triggers []string
	seenTrig := map[string]bool{}
	for _, tr := range r.Triggers {
		tr = strings.TrimSpace(tr)
		if tr != "" && !seenTrig[tr] {
			seenTrig[tr] = true
			triggers = append(triggers, tr)
		}
	}

	displayName := strings.TrimSpace(r.DisplayName)
	if displayName == "" {
		displayName = r.APIName
	}
	c.out.SkillTypes[r.APIName] = &SkillType{
		APIName:       r.APIName,
		DisplayName:   displayName,
		Description:   strings.TrimSpace(r.Description),
		I18n:          r.I18n,
		Triggers:      triggers,
		When:          strings.TrimSpace(r.When),
		Steps:         steps,
		Body:          strings.TrimSpace(r.Body),
		ActionTypes:   actionList,
		FunctionTypes: fnList,
		Tags:          append([]string(nil), r.Tags...),
		Pos:           posOf(f, n),
	}
}

// snapshotImportedObjectType ensures an exported upstream ObjectType is recorded in
// c.out.ImportedObjectTypes (idempotently), used by both cross-ontology links and federated AgentTypes.
func (c *compiler) snapshotImportedObjectType(alias string, up *CompiledOntology, targetOT *ObjectType) {
	if up == nil || targetOT == nil {
		return
	}
	if c.out.ImportedObjectTypes == nil {
		c.out.ImportedObjectTypes = map[string]*ImportedObjectType{}
	}
	key := up.APIName + "." + targetOT.APIName
	if _, exists := c.out.ImportedObjectTypes[key]; exists {
		return
	}
	tbl := targetOT.TableName
	if tbl == "" && !targetOT.IsVirtualTable() && !targetOT.IsVirtual() {
		tbl = ObjectTableName(up.APIName, targetOT.APIName)
	}
	snap := &ImportedObjectType{
		Ontology:       up.APIName,
		Alias:          alias,
		APIName:        targetOT.APIName,
		DisplayName:    targetOT.DisplayName,
		Description:    targetOT.Description,
		I18n:           targetOT.I18n,
		PrimaryKey:     targetOT.PrimaryKey,
		TitleProperty:  targetOT.TitleProperty,
		TableName:      tbl,
		IsVirtualTable: targetOT.IsVirtualTable(),
		Markings:       append([]string(nil), targetOT.Markings...),
		TenantScope:    targetOT.TenantScope,
		Properties:     make(map[string]*Property, len(targetOT.Properties)),
		PropertyOrder:  append([]string(nil), targetOT.PropertyOrder...),
	}
	for pn, pr := range targetOT.Properties {
		if pr != nil {
			cp := *pr
			snap.Properties[pn] = &cp
		}
	}
	c.out.ImportedObjectTypes[key] = snap
}

func sliceContainsStr(list []string, target string) bool {
	return slices.Contains(list, target)
}
