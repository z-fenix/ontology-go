package spec

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

func (c *compiler) checkEntityResolution(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot == nil || ot.EntityResolution == nil {
		return
	}
	er := ot.EntityResolution
	erPath := p + ".entityResolution"
	erNode := fieldNode(n, "entityResolution")
	erPos := fieldPos(f, n, "entityResolution")
	if erNode != nil {
		c.checkKeys(f, erNode, erPath, "enabled", "threshold", "autoProposeThreshold", "blockingKeys", "matchFields", "survivorship")
		if bkNode := fieldNode(erNode, "blockingKeys"); bkNode != nil && bkNode.Kind == yaml.SequenceNode {
			for i, item := range bkNode.Content {
				c.checkKeys(f, item, fmt.Sprintf("%s.blockingKeys[%d]", erPath, i), "kind", "property", "prefixLength", "minSimilarity")
			}
		}
		if mfNode := fieldNode(erNode, "matchFields"); mfNode != nil && mfNode.Kind == yaml.SequenceNode {
			for i, item := range mfNode.Content {
				c.checkKeys(f, item, fmt.Sprintf("%s.matchFields[%d]", erPath, i), "property", "weight", "matcher")
			}
		}
		if survNode := fieldNode(erNode, "survivorship"); survNode != nil && survNode.Kind == yaml.MappingNode {
			c.checkKeys(f, survNode, erPath+".survivorship", "defaultStrategy", "sourcePriority", "properties")
			if propsNode := fieldNode(survNode, "properties"); propsNode != nil && propsNode.Kind == yaml.MappingNode {
				for _, e := range mapEntries(propsNode) {
					c.checkKeys(f, e.val, erPath+".survivorship.properties."+e.key.Value, "strategy")
				}
			}
		}
	}
	if er.Enabled && !ot.HasMaterializedTable() {
		c.errf("OT039", erPos, erPath, "entityResolution cannot be enabled on virtual object type %q", ot.APIName)
	}
	if er.Threshold < 0 || er.Threshold > 1 {
		c.errf("OT039", erPos, erPath+".threshold", "entityResolution.threshold must be in (0, 1]; got %v", er.Threshold)
	} else if er.Threshold == 0 {
		er.Threshold = 0.7
	}
	if er.AutoProposeThreshold != 0 {
		if er.AutoProposeThreshold < 0 || er.AutoProposeThreshold > 1 {
			c.errf("OT045", erPos, erPath+".autoProposeThreshold", "entityResolution.autoProposeThreshold must be in (0, 1]; got %v", er.AutoProposeThreshold)
		} else if er.AutoProposeThreshold < er.EffectiveThreshold() {
			c.errf("OT045", erPos, erPath+".autoProposeThreshold", "entityResolution.autoProposeThreshold (%v) must be >= threshold (%v)", er.AutoProposeThreshold, er.EffectiveThreshold())
		}
	}
	if er.Enabled && len(er.MatchFields) == 0 {
		c.errf("OT039", erPos, erPath+".matchFields", "entityResolution.matchFields must be non-empty when enabled")
	}
	seen := make(map[string]bool, len(er.MatchFields))
	for i := range er.MatchFields {
		mf := &er.MatchFields[i]
		mfp := fmt.Sprintf("%s.matchFields[%d]", erPath, i)
		propName := strings.TrimSpace(mf.Property)
		mf.Property = propName
		if propName == "" {
			c.errf("OT039", erPos, mfp+".property", "entityResolution matchField property must not be empty")
			continue
		}
		if seen[propName] {
			c.errf("OT039", erPos, mfp+".property", "duplicate entityResolution matchField property %q", propName)
			continue
		}
		seen[propName] = true

		prop := ot.Properties[propName]
		if prop == nil {
			c.errf("OT039", erPos, mfp+".property", "entityResolution matchField references unknown property %q on %s%s", propName, ot.APIName, didYouMean(propName, ot.PropertyOrder))
			continue
		}
		if prop.Cipher != nil {
			c.errf("OT045", erPos, mfp+".property", "entityResolution matchField property %q is Cipher-encrypted and cannot be used for duplicate matching", propName)
			continue
		}
		if prop.Derived != nil || !isEntityResolutionScalar(prop.Type.Base) {
			c.errf("OT039", erPos, mfp+".property", "entityResolution matchField property %q must be a stored scalar property, got %s", propName, prop.Type)
			continue
		}
		if mf.Weight <= 0 {
			c.errf("OT039", erPos, mfp+".weight", "entityResolution matchField weight for %q must be > 0; got %v", propName, mf.Weight)
		}
		matcher := strings.ToLower(strings.TrimSpace(mf.Matcher))
		if matcher == "" {
			if prop.Type.Base == TString {
				matcher = "trigram"
			} else {
				matcher = "exact"
			}
		}
		switch matcher {
		case "exact":
		case "trigram", "levenshtein", "jaro_winkler":
			if prop.Type.Base != TString {
				c.errf("OT039", erPos, mfp+".matcher", "matcher %q on %q is only valid for string properties (got %s)", matcher, propName, prop.Type)
			}
		default:
			c.errf("OT039", erPos, mfp+".matcher", "invalid entityResolution matcher %q; must be exact, trigram, levenshtein, or jaro_winkler", mf.Matcher)
		}
		mf.Matcher = matcher
	}

	c.checkEntityBlockingKeys(erPos, erPath, ot, er)
	c.checkEntitySurvivorship(erPos, erPath, ot, er)
}

func (c *compiler) checkEntityBlockingKeys(erPos SourcePos, erPath string, ot *ObjectType, er *EntityResolutionPolicy) {
	if len(er.BlockingKeys) == 0 {
		return
	}
	if !ot.HasMaterializedTable() {
		c.errf("OT045", erPos, erPath+".blockingKeys", "entityResolution.blockingKeys is only valid on materialized object types")
	}
	for i := range er.BlockingKeys {
		bk := &er.BlockingKeys[i]
		bkp := fmt.Sprintf("%s.blockingKeys[%d]", erPath, i)
		bk.Kind = strings.ToUpper(strings.TrimSpace(bk.Kind))
		bk.Property = strings.TrimSpace(bk.Property)

		if bk.Property == "" {
			c.errf("OT045", erPos, bkp+".property", "entityResolution blockingKey property must not be empty")
			continue
		}
		prop := ot.Properties[bk.Property]
		if prop == nil {
			c.errf("OT045", erPos, bkp+".property", "entityResolution blockingKey references unknown property %q on %s%s", bk.Property, ot.APIName, didYouMean(bk.Property, ot.PropertyOrder))
			continue
		}
		if prop.Cipher != nil {
			c.errf("OT045", erPos, bkp+".property", "entityResolution blockingKey property %q is Cipher-encrypted and cannot be used for blocking", bk.Property)
			continue
		}
		if prop.IsDerived() || prop.Type.Base == TVector || !isEntityResolutionScalar(prop.Type.Base) {
			c.errf("OT045", erPos, bkp+".property", "entityResolution blockingKey property %q must be a stored non-vector scalar property, got %s", bk.Property, prop.Type)
			continue
		}

		switch bk.Kind {
		case BlockingKeyExact:
			if bk.PrefixLength != 0 {
				c.errf("OT045", erPos, bkp+".prefixLength", "EXACT blockingKey on %q does not accept prefixLength", bk.Property)
			}
			if bk.MinSimilarity != 0 {
				c.errf("OT045", erPos, bkp+".minSimilarity", "EXACT blockingKey on %q does not accept minSimilarity", bk.Property)
			}
		case BlockingKeyNormalizedPrefix:
			if bk.PrefixLength < 1 || bk.PrefixLength > 32 {
				c.errf("OT045", erPos, bkp+".prefixLength", "NORMALIZED_PREFIX blockingKey on %q requires prefixLength in 1..32; got %d", bk.Property, bk.PrefixLength)
			}
			if bk.MinSimilarity != 0 {
				c.errf("OT045", erPos, bkp+".minSimilarity", "NORMALIZED_PREFIX blockingKey on %q does not accept minSimilarity", bk.Property)
			}
		case BlockingKeyTrigram:
			if prop.Type.Base != TString {
				c.errf("OT045", erPos, bkp+".kind", "TRIGRAM blockingKey on %q is only valid for string properties (got %s)", bk.Property, prop.Type)
			}
			if bk.MinSimilarity <= 0 || bk.MinSimilarity > 1 {
				c.errf("OT045", erPos, bkp+".minSimilarity", "TRIGRAM blockingKey on %q requires minSimilarity in (0, 1]; got %v", bk.Property, bk.MinSimilarity)
			}
			if bk.PrefixLength != 0 {
				c.errf("OT045", erPos, bkp+".prefixLength", "TRIGRAM blockingKey on %q does not accept prefixLength", bk.Property)
			}
		default:
			c.errf("OT045", erPos, bkp+".kind", "invalid entityResolution blockingKey kind %q; must be EXACT, NORMALIZED_PREFIX, or TRIGRAM", bk.Kind)
		}
	}
}

func (c *compiler) checkEntitySurvivorship(erPos SourcePos, erPath string, ot *ObjectType, er *EntityResolutionPolicy) {
	if er.Survivorship == nil {
		return
	}
	sp := er.Survivorship
	spPath := erPath + ".survivorship"
	if !ot.HasMaterializedTable() {
		c.errf("OT045", erPos, spPath, "entityResolution.survivorship is only valid on materialized object types")
	}

	usesSourcePriority := false
	if strings.TrimSpace(sp.DefaultStrategy) != "" {
		sp.DefaultStrategy = strings.ToUpper(strings.TrimSpace(sp.DefaultStrategy))
		if !isValidSurvivorshipStrategy(sp.DefaultStrategy) {
			c.errf("OT045", erPos, spPath+".defaultStrategy", "invalid survivorship defaultStrategy %q; must be TARGET_PREFERRED, MOST_RECENT_EDIT, SOURCE_PRIORITY, or NON_NULL", sp.DefaultStrategy)
		}
		if sp.DefaultStrategy == SurvivorshipSourcePriority {
			usesSourcePriority = true
		}
	} else {
		sp.DefaultStrategy = SurvivorshipTargetPreferred
	}

	propNames := make([]string, 0, len(sp.Properties))
	for k := range sp.Properties {
		propNames = append(propNames, k)
	}
	sort.Strings(propNames)

	for _, propName := range propNames {
		cfg := sp.Properties[propName]
		pp := spPath + ".properties." + propName
		prop := ot.Properties[propName]
		if prop == nil {
			c.errf("OT045", erPos, pp, "survivorship references unknown property %q on %s%s", propName, ot.APIName, didYouMean(propName, ot.PropertyOrder))
			continue
		}
		if propName == ot.PrimaryKey {
			c.errf("OT045", erPos, pp, "survivorship cannot configure primary key property %q", propName)
			continue
		}
		if prop.IsDerived() || prop.Type.Base == TVector {
			c.errf("OT045", erPos, pp, "survivorship property %q must be a stored non-vector property (got %s)", propName, prop.Type)
			continue
		}
		strat := strings.ToUpper(strings.TrimSpace(cfg.Strategy))
		if !isValidSurvivorshipStrategy(strat) {
			c.errf("OT045", erPos, pp+".strategy", "invalid survivorship strategy %q on %q; must be TARGET_PREFERRED, MOST_RECENT_EDIT, SOURCE_PRIORITY, or NON_NULL", cfg.Strategy, propName)
			continue
		}
		cfg.Strategy = strat
		sp.Properties[propName] = cfg
		if strat == SurvivorshipSourcePriority {
			usesSourcePriority = true
		}
	}

	// Collect all valid datasource/pipeline identifiers bound to this ObjectType.
	boundSources := make(map[string]bool)
	for idx, ds := range ot.EffectiveDatasources() {
		if id := strings.TrimSpace(ds.EffectiveID(idx)); id != "" {
			boundSources[id] = true
		}
		if conn := strings.TrimSpace(ds.Connector); conn != "" {
			boundSources[conn] = true
		}
		if dataset := strings.TrimSpace(ds.Dataset); dataset != "" {
			boundSources[dataset] = true
		}
	}
	if usesSourcePriority && len(sp.SourcePriority) == 0 {
		c.errf("OT045", erPos, spPath+".sourcePriority", "survivorship.sourcePriority must be non-empty when SOURCE_PRIORITY strategy is used")
	}
	seenSources := make(map[string]bool, len(sp.SourcePriority))
	for i, rawID := range sp.SourcePriority {
		id := strings.TrimSpace(rawID)
		sp.SourcePriority[i] = id
		if id == "" {
			c.errf("OT045", erPos, fmt.Sprintf("%s.sourcePriority[%d]", spPath, i), "survivorship.sourcePriority entry must not be empty")
			continue
		}
		if seenSources[id] {
			c.errf("OT045", erPos, fmt.Sprintf("%s.sourcePriority[%d]", spPath, i), "duplicate survivorship.sourcePriority entry %q", id)
			continue
		}
		seenSources[id] = true
		if !boundSources[id] {
			c.errf("OT045", erPos, fmt.Sprintf("%s.sourcePriority[%d]", spPath, i), "survivorship.sourcePriority %q does not match any datasource or pipeline bound to %s", id, ot.APIName)
		}
	}

	// Cipher properties only allow opaque whole-ciphertext survivorship (never SOURCE_PRIORITY or plaintext merge).
	for _, propName := range ot.PropertyOrder {
		prop := ot.Properties[propName]
		if prop == nil || prop.Cipher == nil {
			continue
		}
		eff := sp.EffectiveStrategyFor(propName)
		if eff != SurvivorshipTargetPreferred && eff != SurvivorshipMostRecentEdit && eff != SurvivorshipNonNull {
			c.errf("OT045", erPos, spPath+".properties."+propName,
				"Cipher property %q only allows TARGET_PREFERRED, MOST_RECENT_EDIT, or NON_NULL survivorship (got %s); override survivorship.properties.%s explicitly",
				propName, eff, propName)
		}
	}
}

func isValidSurvivorshipStrategy(s string) bool {
	switch s {
	case SurvivorshipTargetPreferred, SurvivorshipMostRecentEdit, SurvivorshipSourcePriority, SurvivorshipNonNull:
		return true
	default:
		return false
	}
}

func isEntityResolutionScalar(b BaseType) bool {
	switch b {
	case TString, TUUID, TInteger, TLong, TDouble, TDecimal, TBoolean, TDate, TTimestamp:
		return true
	default:
		return false
	}
}
