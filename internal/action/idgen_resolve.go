package action

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func isAutoSentinel(s string) bool {
	return s == "" || s == idgen.AutoSentinel || strings.HasPrefix(s, idgen.AutoSentinel+":")
}

func isAutoValue(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	if !ok {
		return false
	}
	return isAutoSentinel(strings.TrimSpace(s))
}

func specCodeRuleToIDGen(ontology string, cr *spec.CodeRule) idgen.Rule {
	enabled := true
	if cr.Enabled != nil {
		enabled = *cr.Enabled
	}
	segs := make([]idgen.Segment, 0, len(cr.Segments))
	for _, s := range cr.Segments {
		segs = append(segs, idgen.Segment{
			Kind:    idgen.SegmentKind(s.Kind),
			Value:   s.Value,
			Field:   s.Field,
			Default: s.Default,
			Upper:   s.Upper,
			MaxLen:  s.MaxLen,
			Format:  s.Format,
			Width:   s.Width,
			Step:    s.Step,
			Start:   s.Start,
		})
	}
	i18nMap := map[string]idgen.LocalizedText{}
	for loc, txt := range cr.I18n {
		i18nMap[loc] = idgen.LocalizedText{DisplayName: txt.DisplayName, Description: txt.Description}
	}
	tz := cr.Timezone
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	return idgen.Rule{
		Ontology:    ontology,
		APIName:     cr.APIName,
		DisplayName: cr.DisplayName,
		Description: cr.Description,
		I18n:        i18nMap,
		ResetPolicy: idgen.ResetPolicy(cr.ResetPolicy),
		Timezone:    tz,
		ScopeFields: append([]string(nil), cr.ScopeFields...),
		Segments:    segs,
		Enabled:     enabled,
		Source:      "spec",
		UpdatedBy:   "system",
	}
}

func ensureCodeRule(ctx context.Context, ont *spec.CompiledOntology, eng *idgen.Engine, ruleName string) (*idgen.Rule, error) {
	if eng != nil && eng.Store() != nil {
		r, err := eng.Store().GetRule(ctx, ont.APIName, ruleName)
		if err == nil && r != nil {
			return r, nil
		}
		if err != nil && !errors.Is(err, idgen.ErrRuleNotFound) {
			return nil, err
		}
		if cr, ok := ont.CodeRules[ruleName]; ok && cr != nil {
			converted := specCodeRuleToIDGen(ont.APIName, cr)
			if uerr := eng.Store().UpsertRule(ctx, converted); uerr != nil {
				return nil, uerr
			}
			return &converted, nil
		}
		return nil, fmt.Errorf("%w: %s/%s", idgen.ErrRuleNotFound, ont.APIName, ruleName)
	}
	if cr, ok := ont.CodeRules[ruleName]; ok && cr != nil {
		converted := specCodeRuleToIDGen(ont.APIName, cr)
		return &converted, nil
	}
	return nil, fmt.Errorf("%w: %s/%s", idgen.ErrRuleNotFound, ont.APIName, ruleName)
}

func allocateOrDraftCode(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, eng *idgen.Engine,
	ruleName string, vars map[string]any, inScenario bool, fallbackPrefix string) (string, error) {
	rule, err := ensureCodeRule(ctx, ont, eng, ruleName)
	if err != nil {
		return "", apperr.New(http.StatusNotFound, "CODE_RULE_NOT_FOUND", "%v", err)
	}
	if !rule.Enabled {
		return "", apperr.New(http.StatusConflict, "CODE_RULE_DISABLED", "code rule %q is disabled", ruleName)
	}
	if inScenario {
		return idgen.DraftCodeForRule(rule, fallbackPrefix), nil
	}
	if eng == nil {
		return "", apperr.New(http.StatusInternalServerError, "CODE_RULE_UNAVAILABLE", "business code engine is not configured")
	}
	var res *idgen.AllocateResult
	if tx != nil {
		res, err = eng.AllocateTx(ctx, tx, ont.APIName, ruleName, vars)
	} else {
		res, err = eng.Allocate(ctx, ont.APIName, ruleName, vars)
	}
	if err != nil {
		switch {
		case errors.Is(err, idgen.ErrRuleNotFound):
			return "", apperr.New(http.StatusNotFound, "CODE_RULE_NOT_FOUND", "%v", err)
		case errors.Is(err, idgen.ErrRuleDisabled):
			return "", apperr.New(http.StatusConflict, "CODE_RULE_DISABLED", "%v", err)
		default:
			return "", err
		}
	}
	return res.Code, nil
}

// resolveAutoIDs fills auto-generated primary keys (uuidv7, ulid, snowflake, codeRule) and
// codeRule business properties for CREATE edits when omitted or set to "@auto" / "@auto:<alias>".
// Inside Copy-on-Write scenarios, codeRule fields receive non-consuming "SIM-..." placeholders
// that are atomically promoted to formal sequential codes upon scenario commit.
func (e *Engine) resolveAutoIDs(ctx context.Context, ont *spec.CompiledOntology, edits []objstore.Edit, inScenario bool) error {
	codes := e.CodeGen
	if pg, ok := e.Committer.(*PGCommitter); ok && codes == nil {
		codes = pg.CodeGen
	}
	aliases := map[string]string{}

	for i := range edits {
		ed := &edits[i]
		if ed.Op != objstore.OpCreate {
			continue
		}
		ot := ont.ObjectTypes[ed.Ref.Type]
		if ot == nil {
			continue
		}
		if ed.Changes == nil {
			ed.Changes = map[string]any{}
		}

		// 1. Auto-generate primary key if omitted or "@auto" / "@auto:<alias>".
		rawPKToken := strings.TrimSpace(ed.Ref.PK)
		if rawPKToken == "" {
			if pv, ok := ed.Changes[ot.PrimaryKey].(string); ok {
				rawPKToken = strings.TrimSpace(pv)
			}
		}
		if isAutoSentinel(rawPKToken) && ot.PrimaryKeyStrategy.IsAuto() {
			pkProp := ot.Properties[ot.PrimaryKey]
			var generatedPK string
			var generatedVal any
			switch ot.PrimaryKeyStrategy.Strategy {
			case spec.PKUUIDv7:
				generatedPK = idgen.NewUUIDv7()
				generatedVal = generatedPK
			case spec.PKULID:
				generatedPK = idgen.NewULID()
				generatedVal = generatedPK
			case spec.PKSnowflake:
				n := idgen.NewSnowflake()
				generatedPK = strconv.FormatInt(n, 10)
				if pkProp != nil && pkProp.Type.Base == spec.TLong {
					generatedVal = n
				} else {
					generatedVal = generatedPK
				}
			case spec.PKCodeRule:
				code, err := allocateOrDraftCode(ctx, nil, ont, codes, ot.PrimaryKeyStrategy.CodeRule, ed.Changes, inScenario, ot.APIName)
				if err != nil {
					return err
				}
				generatedPK = code
				generatedVal = code
			}
			if generatedPK != "" {
				if strings.HasPrefix(rawPKToken, idgen.AutoSentinel+":") {
					aliases[rawPKToken] = generatedPK
				}
				ed.Ref.PK = generatedPK
				ed.Changes[ot.PrimaryKey] = generatedVal
			}
		}

		// 2. Auto-generate any non-PK business codeRule properties when omitted or "@auto".
		for _, propName := range ot.PropertyOrder {
			if propName == ot.PrimaryKey {
				continue
			}
			prop := ot.Properties[propName]
			if prop == nil || prop.CodeRule == "" {
				continue
			}
			if !isAutoValue(ed.Changes[propName]) {
				continue
			}
			code, err := allocateOrDraftCode(ctx, nil, ont, codes, prop.CodeRule, ed.Changes, inScenario, propName)
			if err != nil {
				return err
			}
			ed.Changes[propName] = code
		}
	}

	// 3. Rewrite any "@auto:<alias>" cross-references within the same edit batch.
	if len(aliases) > 0 {
		for i := range edits {
			ed := &edits[i]
			if repl, ok := aliases[ed.Ref.PK]; ok {
				ed.Ref.PK = repl
			}
			if repl, ok := aliases[ed.Target.PK]; ok {
				ed.Target.PK = repl
			}
			for k, v := range ed.Changes {
				if s, ok := v.(string); ok {
					if repl, hit := aliases[s]; hit {
						ed.Changes[k] = repl
					}
				}
			}
		}
	}
	return nil
}

// promoteDraftEdits atomically allocates formal sequential business codes for any "SIM-..." draft
// primary keys or codeRule properties inside a CoW Scenario commit, and cascade-rewrites all link
// endpoints and foreign-key properties referencing promoted primary keys.
func promoteDraftEdits(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, eng *idgen.Engine, edits []objstore.Edit) (map[string]string, error) {
	if ont == nil || len(edits) == 0 {
		return nil, nil
	}
	pkByType := map[string]map[string]string{} // objectType -> oldDraftPK -> formalPK
	promoted := map[string]string{}            // oldDraftCode -> formalCode

	for i := range edits {
		ed := &edits[i]
		if ed.Op != objstore.OpCreate {
			continue
		}
		ot := ont.ObjectTypes[ed.Ref.Type]
		if ot == nil {
			continue
		}
		if ed.Changes == nil {
			ed.Changes = map[string]any{}
		}

		// Promote codeRule primary key placeholder.
		if ot.PrimaryKeyStrategy != nil && ot.PrimaryKeyStrategy.Strategy == spec.PKCodeRule && idgen.IsDraftPlaceholder(ed.Ref.PK) {
			oldPK := ed.Ref.PK
			code, err := allocateOrDraftCode(ctx, tx, ont, eng, ot.PrimaryKeyStrategy.CodeRule, ed.Changes, false, ot.APIName)
			if err != nil {
				return nil, err
			}
			if pkByType[ot.APIName] == nil {
				pkByType[ot.APIName] = map[string]string{}
			}
			pkByType[ot.APIName][oldPK] = code
			promoted[oldPK] = code
			ed.Ref.PK = code
			ed.Changes[ot.PrimaryKey] = code
		}

		// Promote non-PK codeRule property placeholders.
		for _, propName := range ot.PropertyOrder {
			if propName == ot.PrimaryKey {
				continue
			}
			prop := ot.Properties[propName]
			if prop == nil || prop.CodeRule == "" {
				continue
			}
			oldCode, ok := ed.Changes[propName].(string)
			if !ok || !idgen.IsDraftPlaceholder(oldCode) {
				continue
			}
			code, err := allocateOrDraftCode(ctx, tx, ont, eng, prop.CodeRule, ed.Changes, false, propName)
			if err != nil {
				return nil, err
			}
			promoted[oldCode] = code
			ed.Changes[propName] = code
		}
	}

	if len(pkByType) == 0 {
		return promoted, nil
	}

	// Build FK lookup: objectType -> fkProperty -> targetObjectType.
	fkTargets := map[string]map[string]string{}
	for _, lt := range ont.LinkTypes {
		if lt == nil || lt.ForeignKey == nil {
			continue
		}
		fkOn := lt.ForeignKey.On
		targetType := lt.To.ObjectType
		if fkOn == lt.To.ObjectType {
			targetType = lt.From.ObjectType
		}
		if fkTargets[fkOn] == nil {
			fkTargets[fkOn] = map[string]string{}
		}
		fkTargets[fkOn][lt.ForeignKey.Property] = targetType
	}

	// Cascade-rewrite links, foreign keys, and any follow-up edits targeting promoted PKs.
	for i := range edits {
		ed := &edits[i]
		switch ed.Op {
		case objstore.OpLink, objstore.OpUpdateLink, objstore.OpUnlink:
			if newFrom, ok := pkByType[ed.Ref.Type][ed.Ref.PK]; ok {
				ed.Ref.PK = newFrom
			}
			if newTo, ok := pkByType[ed.Target.Type][ed.Target.PK]; ok {
				ed.Target.PK = newTo
			}
		case objstore.OpCreate, objstore.OpModify, objstore.OpDelete:
			if ed.Op != objstore.OpCreate {
				if newPK, ok := pkByType[ed.Ref.Type][ed.Ref.PK]; ok {
					ed.Ref.PK = newPK
				}
			}
			if fks := fkTargets[ed.Ref.Type]; len(fks) > 0 && ed.Changes != nil {
				for fkProp, tgtType := range fks {
					if raw, ok := ed.Changes[fkProp].(string); ok {
						if newTargetPK, hit := pkByType[tgtType][raw]; hit {
							ed.Changes[fkProp] = newTargetPK
						}
					}
				}
			}
		}
	}
	return promoted, nil
}
