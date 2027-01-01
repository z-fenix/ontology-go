package oms

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// PersistedAssetBreakage describes one persisted tenant asset broken by candidate schema changes.
type PersistedAssetBreakage struct {
	AssetKind  string `json:"assetKind"` // PIPELINE | LIVE_REPORT | QUIVER_BOARD | SAVED_OBJECT_SET | MEDIA_EXTRACTION_PIPELINE
	AssetID    string `json:"assetId"`
	AssetName  string `json:"assetName"`
	Reference  string `json:"reference"`
	Reason     string `json:"reason"`
	ObjectType string `json:"objectType,omitempty"`
	Property   string `json:"property,omitempty"`
	ActionType string `json:"actionType,omitempty"`
}

var reIdentDotProp = regexp.MustCompile(`\b(?:row|record|object|item)\.([a-zA-Z_][a-zA-Z0-9_]*)\b`)

func (s *Service) evaluatePersistedAssetCompatibilityGate(
	ctx context.Context,
	ontology string,
	prot *BranchProtection,
	mainOnt, branchOnt *spec.CompiledOntology,
) (ProposalCheck, string) {
	mode := PersistedAssetGateWarn
	if prot != nil {
		if strings.TrimSpace(prot.PersistedAssetGateMode) != "" {
			mode = strings.ToUpper(strings.TrimSpace(prot.PersistedAssetGateMode))
		} else {
			mode = defaultPersistedAssetGateMode(prot.Mode)
		}
	}
	if mode == PersistedAssetGateOff {
		return ProposalCheck{
			Name:    "persisted_asset_compatibility",
			Status:  CheckPass,
			Summary: "Persisted asset compatibility gate is disabled (OFF)",
			Details: map[string]any{"mode": mode, "brokenCount": 0, "brokenAssets": []PersistedAssetBreakage{}},
		}, ""
	}
	if branchOnt == nil || s.store == nil || s.store.db == nil {
		return ProposalCheck{
			Name:    "persisted_asset_compatibility",
			Status:  CheckPass,
			Summary: "Skipped persisted asset compatibility check (no candidate ontology or database)",
			Details: map[string]any{"mode": mode, "brokenCount": 0, "brokenAssets": []PersistedAssetBreakage{}},
		}, ""
	}

	orgID := tenant.OrgFrom(ctx)
	var broken []PersistedAssetBreakage
	scanned := map[string]int{
		"pipelines":               0,
		"liveReports":             0,
		"quiverBoards":            0,
		"savedObjectSets":         0,
		"mediaExtractionPipeline": 0,
	}

	// Build set of properties whose base type changed incompatibly between mainOnt and branchOnt.
	changedPropTypes := map[string]string{} // "OT.prop" -> "old->new"
	if mainOnt != nil {
		for otName, oldOT := range mainOnt.ObjectTypes {
			newOT := branchOnt.ObjectTypes[otName]
			if newOT == nil {
				continue
			}
			for pName, oldP := range oldOT.Properties {
				newP := newOT.Properties[pName]
				if newP == nil {
					continue
				}
				if oldP.Type.Base != newP.Type.Base {
					changedPropTypes[otName+"."+pName] = string(oldP.Type.Base) + " -> " + string(newP.Type.Base)
				}
			}
		}
	}

	checkOTProp := func(assetKind, assetID, assetName, otName, propName, refLabel string) {
		otName = strings.TrimSpace(otName)
		propName = strings.TrimSpace(propName)
		if otName == "" {
			return
		}
		if ot := branchOnt.ObjectTypes[otName]; ot == nil {
			if iface := branchOnt.InterfaceTypes[otName]; iface == nil {
				broken = append(broken, PersistedAssetBreakage{
					AssetKind:  assetKind,
					AssetID:    assetID,
					AssetName:  assetName,
					Reference:  refLabel,
					ObjectType: otName,
					Reason:     fmt.Sprintf("referenced objectType/interface %q was removed in candidate branch", otName),
				})
				return
			} else if propName != "" {
				if _, ok := iface.Properties[propName]; !ok {
					broken = append(broken, PersistedAssetBreakage{
						AssetKind:  assetKind,
						AssetID:    assetID,
						AssetName:  assetName,
						Reference:  refLabel,
						ObjectType: otName,
						Property:   propName,
						Reason:     fmt.Sprintf("referenced property %s.%s was removed from interface", otName, propName),
					})
				}
				return
			}
			return
		} else if propName != "" {
			// Skip system meta-fields and 1-hop link paths whose first hop is a valid link.
			if strings.HasPrefix(propName, "_") {
				return
			}
			if idx := strings.Index(propName, "."); idx > 0 {
				linkName := propName[:idx]
				targetProp := propName[idx+1:]
				if !hasLinkOnObjectType(branchOnt, otName, linkName) {
					broken = append(broken, PersistedAssetBreakage{
						AssetKind:  assetKind,
						AssetID:    assetID,
						AssetName:  assetName,
						Reference:  refLabel,
						ObjectType: otName,
						Property:   propName,
						Reason:     fmt.Sprintf("referenced link %s.%s was removed", otName, linkName),
					})
				} else if targetOT := linkTargetObjectType(branchOnt, otName, linkName); targetOT != nil && targetOT.Properties[targetProp] == nil {
					broken = append(broken, PersistedAssetBreakage{
						AssetKind:  assetKind,
						AssetID:    assetID,
						AssetName:  assetName,
						Reference:  refLabel,
						ObjectType: targetOT.APIName,
						Property:   targetProp,
						Reason:     fmt.Sprintf("referenced linked property %s.%s was removed", targetOT.APIName, targetProp),
					})
				}
				return
			}
			if ot.Properties[propName] == nil {
				broken = append(broken, PersistedAssetBreakage{
					AssetKind:  assetKind,
					AssetID:    assetID,
					AssetName:  assetName,
					Reference:  refLabel,
					ObjectType: otName,
					Property:   propName,
					Reason:     fmt.Sprintf("referenced property %s.%s was removed in candidate branch", otName, propName),
				})
				return
			}
			if ch, changed := changedPropTypes[otName+"."+propName]; changed {
				broken = append(broken, PersistedAssetBreakage{
					AssetKind:  assetKind,
					AssetID:    assetID,
					AssetName:  assetName,
					Reference:  refLabel,
					ObjectType: otName,
					Property:   propName,
					Reason:     fmt.Sprintf("referenced property %s.%s changed type incompatibly (%s)", otName, propName, ch),
				})
			}
		}
	}

	tx, err := s.store.db.Begin(ctx)
	if err == nil {
		defer tx.Rollback(ctx) //nolint:errcheck
		if err := tenant.ApplyTx(ctx, tx); err == nil {
			// 1. Persisted Pipelines (pipeline.definition)
			_, _ = tx.Exec(ctx, "SAVEPOINT gate10_scan")
			if rows, qerr := tx.Query(ctx, `
SELECT id, api_name, target_object_type, nodes, triggers_json
FROM pipeline.definition
WHERE org_id = $1 AND ontology = $2 AND branch = 'main' AND deleted_in_branch = false`, orgID, ontology); qerr == nil {
				for rows.Next() {
					var id, name, topTargetOT string
					var nodesRaw, triggersRaw []byte
					if rows.Scan(&id, &name, &topTargetOT, &nodesRaw, &triggersRaw) != nil {
						continue
					}
					scanned["pipelines"]++
					if strings.TrimSpace(topTargetOT) != "" {
						checkOTProp("PIPELINE", id, name, topTargetOT, "", "targetObjectType")
					}
					var nodes []pipeline.PipelineNode
					_ = json.Unmarshal(nodesRaw, &nodes)
					for _, n := range nodes {
						if n.Config.ObjectType != "" {
							checkOTProp("PIPELINE", id, name, n.Config.ObjectType, "", "node:"+n.ID+".objectType")
						}
						if n.Config.TargetObjectType != "" {
							checkOTProp("PIPELINE", id, name, n.Config.TargetObjectType, "", "node:"+n.ID+".targetObjectType")
							for _, tgtProp := range n.Config.ColumnMapping {
								checkOTProp("PIPELINE", id, name, n.Config.TargetObjectType, tgtProp, "node:"+n.ID+".columnMapping."+tgtProp)
							}
							if dw := strings.TrimSpace(n.Config.DeleteWhen); dw != "" {
								for _, m := range reIdentDotProp.FindAllStringSubmatch(dw, -1) {
									if len(m) > 1 {
										checkOTProp("PIPELINE", id, name, n.Config.TargetObjectType, m[1], "node:"+n.ID+".deleteWhen")
									}
								}
							}
						}
					}
					var tr pipeline.PipelineTriggers
					_ = json.Unmarshal(triggersRaw, &tr)
					for _, up := range tr.Upstreams {
						if strings.EqualFold(up.Kind, pipeline.TriggerUpstreamObjectType) && strings.TrimSpace(up.Name) != "" {
							checkOTProp("PIPELINE", id, name, up.Name, "", "triggers.upstreams."+up.Name)
						}
					}
				}
				rows.Close()
			} else {
				_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT gate10_scan")
			}

			// 2. Persisted LiveReports (query.live_report)
			_, _ = tx.Exec(ctx, "SAVEPOINT gate10_scan")
			if rows, qerr := tx.Query(ctx, `
SELECT id, title, parameters_json, sections_json
FROM query.live_report
WHERE org_id = $1 AND ontology = $2`, orgID, ontology); qerr == nil {
				for rows.Next() {
					var id, title string
					var paramsRaw, sectionsRaw []byte
					if rows.Scan(&id, &title, &paramsRaw, &sectionsRaw) != nil {
						continue
					}
					scanned["liveReports"]++
					var params []map[string]any
					_ = json.Unmarshal(paramsRaw, &params)
					for _, p := range params {
						ot := strField(p, "objectType")
						if ot == "" {
							ot = strField(p, "interfaceType")
						}
						if ot != "" {
							checkOTProp("LIVE_REPORT", id, title, ot, "", "parameter:"+strField(p, "name"))
						}
					}
					var sections []map[string]any
					_ = json.Unmarshal(sectionsRaw, &sections)
					for _, sec := range sections {
						secID := strField(sec, "id")
						ot := strField(sec, "objectType")
						if ot == "" {
							continue
						}
						checkOTProp("LIVE_REPORT", id, title, ot, "", "section:"+secID+".objectType")
						for _, fk := range []string{"field", "groupBy", "stateProperty", "timeseriesProperty", "geoProperty"} {
							if fv := strField(sec, fk); fv != "" {
								checkOTProp("LIVE_REPORT", id, title, ot, fv, "section:"+secID+"."+fk)
							}
						}
						if cols, ok := sec["columns"].([]any); ok {
							for _, cv := range cols {
								if cs, ok := cv.(string); ok && strings.TrimSpace(cs) != "" {
									checkOTProp("LIVE_REPORT", id, title, ot, cs, "section:"+secID+".columns")
								}
							}
						}
						for _, wf := range extractWhereFieldNames(sec["where"]) {
							checkOTProp("LIVE_REPORT", id, title, ot, wf, "section:"+secID+".where")
						}
					}
				}
				rows.Close()
			} else {
				_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT gate10_scan")
			}

			// 3. Persisted Quiver Boards (query.quiver_board)
			_, _ = tx.Exec(ctx, "SAVEPOINT gate10_scan")
			if rows, qerr := tx.Query(ctx, `
SELECT id, name, cards
FROM query.quiver_board
WHERE org_id = $1 AND ontology = $2`, orgID, ontology); qerr == nil {
				for rows.Next() {
					var id, name string
					var cardsRaw []byte
					if rows.Scan(&id, &name, &cardsRaw) != nil {
						continue
					}
					scanned["quiverBoards"]++
					var cards []map[string]any
					_ = json.Unmarshal(cardsRaw, &cards)
					for _, card := range cards {
						cid := strField(card, "id")
						ot := strField(card, "objectType")
						if ot == "" {
							ot = strField(card, "interfaceType")
						}
						if ot == "" {
							continue
						}
						checkOTProp("QUIVER_BOARD", id, name, ot, "", "card:"+cid+".objectType")
						for _, fk := range []string{"field", "groupBy", "metricField", "timeseriesProperty"} {
							if fv := strField(card, fk); fv != "" {
								checkOTProp("QUIVER_BOARD", id, name, ot, fv, "card:"+cid+"."+fk)
							}
						}
						for _, wf := range extractWhereFieldNames(card["where"]) {
							checkOTProp("QUIVER_BOARD", id, name, ot, wf, "card:"+cid+".where")
						}
					}
				}
				rows.Close()
			} else {
				_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT gate10_scan")
			}

			// 4. Persisted Saved Object Sets (query.saved_object_set)
			_, _ = tx.Exec(ctx, "SAVEPOINT gate10_scan")
			if rows, qerr := tx.Query(ctx, `
SELECT id, name, COALESCE(static_target_type, ''), COALESCE(result_type, ''), definition
FROM query.saved_object_set
WHERE org_id = $1 AND ontology = $2`, orgID, ontology); qerr == nil {
				for rows.Next() {
					var id, name, staticTarget, resultType string
					var specRaw []byte
					if rows.Scan(&id, &name, &staticTarget, &resultType, &specRaw) != nil {
						continue
					}
					scanned["savedObjectSets"]++
					if strings.TrimSpace(staticTarget) != "" {
						checkOTProp("SAVED_OBJECT_SET", id, name, staticTarget, "", "staticTargetType")
					} else if strings.TrimSpace(resultType) != "" {
						checkOTProp("SAVED_OBJECT_SET", id, name, resultType, "", "resultType")
					}
					var osSpec map[string]any
					_ = json.Unmarshal(specRaw, &osSpec)
					scanObjectSetSpecRefs(osSpec, func(ot, prop, ref string) {
						checkOTProp("SAVED_OBJECT_SET", id, name, ot, prop, ref)
					})
				}
				rows.Close()
			} else {
				_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT gate10_scan")
			}

			// 5. Persisted MediaSet Extraction Pipelines (media.extraction_pipeline)
			_, _ = tx.Exec(ctx, "SAVEPOINT gate10_scan")
			if rows, qerr := tx.Query(ctx, `
SELECT id, name, target_object_type, target_action_type, attachment_param, subgraph_blueprint
FROM media.extraction_pipeline
WHERE org_id = $1 AND ontology = $2`, orgID, ontology); qerr == nil {
				for rows.Next() {
					var id, name, targetOT, targetAct, attParam string
					var bpRaw []byte
					if rows.Scan(&id, &name, &targetOT, &targetAct, &attParam, &bpRaw) != nil {
						continue
					}
					scanned["mediaExtractionPipeline"]++
					if strings.TrimSpace(targetOT) != "" {
						checkOTProp("MEDIA_EXTRACTION_PIPELINE", id, name, targetOT, "", "targetObjectType")
					}
					if strings.TrimSpace(targetAct) != "" {
						at := branchOnt.ActionTypes[targetAct]
						if at == nil {
							broken = append(broken, PersistedAssetBreakage{
								AssetKind:  "MEDIA_EXTRACTION_PIPELINE",
								AssetID:    id,
								AssetName:  name,
								Reference:  "targetActionType",
								ActionType: targetAct,
								Reason:     fmt.Sprintf("referenced actionType %q was removed in candidate branch", targetAct),
							})
						} else if strings.TrimSpace(attParam) != "" && at.Parameters[attParam] == nil {
							broken = append(broken, PersistedAssetBreakage{
								AssetKind:  "MEDIA_EXTRACTION_PIPELINE",
								AssetID:    id,
								AssetName:  name,
								Reference:  "attachmentParam",
								ActionType: targetAct,
								Property:   attParam,
								Reason:     fmt.Sprintf("referenced attachmentParam %q removed from actionType %q", attParam, targetAct),
							})
						}
					}
					if len(bpRaw) > 0 {
						var bp struct {
							ChildExtractions []struct {
								TargetActionType string `json:"targetActionType"`
							} `json:"childExtractions"`
						}
						if json.Unmarshal(bpRaw, &bp) == nil {
							for _, ch := range bp.ChildExtractions {
								if cAct := strings.TrimSpace(ch.TargetActionType); cAct != "" && branchOnt.ActionTypes[cAct] == nil {
									broken = append(broken, PersistedAssetBreakage{
										AssetKind:  "MEDIA_EXTRACTION_PIPELINE",
										AssetID:    id,
										AssetName:  name,
										Reference:  "subgraphBlueprint.childExtractions",
										ActionType: cAct,
										Reason:     fmt.Sprintf("referenced child actionType %q was removed in candidate branch", cAct),
									})
								}
							}
						}
					}
				}
				rows.Close()
			} else {
				_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT gate10_scan")
			}
		}
	}

	// Deterministic dedupe + sort.
	seen := map[string]bool{}
	deduped := make([]PersistedAssetBreakage, 0, len(broken))
	for _, b := range broken {
		key := b.AssetKind + "|" + b.AssetID + "|" + b.Reference + "|" + b.ObjectType + "|" + b.Property + "|" + b.ActionType
		if seen[key] {
			continue
		}
		seen[key] = true
		deduped = append(deduped, b)
	}
	sort.Slice(deduped, func(i, j int) bool {
		if deduped[i].AssetKind != deduped[j].AssetKind {
			return deduped[i].AssetKind < deduped[j].AssetKind
		}
		if deduped[i].AssetName != deduped[j].AssetName {
			return deduped[i].AssetName < deduped[j].AssetName
		}
		return deduped[i].Reference < deduped[j].Reference
	})

	if len(deduped) == 0 {
		return ProposalCheck{
			Name:    "persisted_asset_compatibility",
			Status:  CheckPass,
			Summary: fmt.Sprintf("All persisted pipelines, live reports, Quiver boards, saved object sets, and media extraction blueprints remain compatible (%s)", mode),
			Details: map[string]any{
				"mode":          mode,
				"brokenCount":   0,
				"brokenAssets":  deduped,
				"scannedCounts": scanned,
			},
		}, ""
	}

	status := CheckWarn
	blockReason := ""
	if mode == PersistedAssetGateBlock {
		status = CheckFail
		blockReason = "persisted_asset_incompatible"
	}
	return ProposalCheck{
		Name:    "persisted_asset_compatibility",
		Status:  status,
		Summary: fmt.Sprintf("%d persisted tenant asset reference(s) broken by candidate schema changes (mode=%s)", len(deduped), mode),
		Details: map[string]any{
			"mode":          mode,
			"brokenCount":   len(deduped),
			"brokenAssets":  deduped,
			"scannedCounts": scanned,
		},
	}, blockReason
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func hasLinkOnObjectType(ont *spec.CompiledOntology, otName, linkNav string) bool {
	if ont == nil {
		return false
	}
	for _, lt := range ont.LinkTypes {
		if lt.From.ObjectType == otName && (lt.From.APIName == linkNav || lt.APIName == linkNav) {
			return true
		}
		if lt.To.ObjectType == otName && (lt.To.APIName == linkNav || lt.APIName == linkNav) {
			return true
		}
	}
	return false
}

func linkTargetObjectType(ont *spec.CompiledOntology, otName, linkNav string) *spec.ObjectType {
	if ont == nil {
		return nil
	}
	for _, lt := range ont.LinkTypes {
		if lt.From.ObjectType == otName && (lt.From.APIName == linkNav || lt.APIName == linkNav) {
			return ont.ObjectTypes[lt.To.ObjectType]
		}
		if lt.To.ObjectType == otName && (lt.To.APIName == linkNav || lt.APIName == linkNav) {
			return ont.ObjectTypes[lt.From.ObjectType]
		}
	}
	return nil
}

func extractWhereFieldNames(raw any) []string {
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if f, ok := x["field"].(string); ok && strings.TrimSpace(f) != "" {
				out = append(out, strings.TrimSpace(f))
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	walk(raw)
	return out
}

func scanObjectSetSpecRefs(specMap map[string]any, visit func(ot, prop, ref string)) {
	if specMap == nil {
		return
	}
	if base, ok := specMap["base"].(map[string]any); ok {
		ot := strField(base, "objectType")
		if ot == "" {
			ot = strField(base, "interface")
		}
		if ot == "" {
			ot = strField(base, "interfaceType")
		}
		if ot != "" {
			visit(ot, "", "base")
			for _, f := range extractWhereFieldNames(specMap["where"]) {
				visit(ot, f, "where")
			}
		}
	}
	if filt, ok := specMap["filter"].(map[string]any); ok {
		if inner, ok := filt["objectSet"].(map[string]any); ok {
			scanObjectSetSpecRefs(inner, visit)
		}
		ot := inferObjectSetOT(filt)
		if ot != "" {
			for _, f := range extractWhereFieldNames(filt["where"]) {
				visit(ot, f, "filter.where")
			}
		}
	}
	for _, k := range []string{"union", "intersect", "subtract"} {
		if arr, ok := specMap[k].([]any); ok {
			for _, item := range arr {
				if sub, ok := item.(map[string]any); ok {
					scanObjectSetSpecRefs(sub, visit)
				}
			}
		}
	}
}

func inferObjectSetOT(specMap map[string]any) string {
	if specMap == nil {
		return ""
	}
	if base, ok := specMap["base"].(map[string]any); ok {
		if ot := strField(base, "objectType"); ot != "" {
			return ot
		}
		if it := strField(base, "interface"); it != "" {
			return it
		}
		if it := strField(base, "interfaceType"); it != "" {
			return it
		}
	}
	if inner, ok := specMap["objectSet"].(map[string]any); ok {
		return inferObjectSetOT(inner)
	}
	return ""
}
