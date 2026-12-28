package oms

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/usage"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// AssetUsageConsumerBreakdown reports aggregated calls from one X-Onto-Client consumer.
type AssetUsageConsumerBreakdown struct {
	ConsumerID string    `json:"consumerId"`
	ReadCount  int64     `json:"readCount"`
	WriteCount int64     `json:"writeCount"`
	ErrorCount int64     `json:"errorCount"`
	TotalCalls int64     `json:"totalCalls"`
	LastSeenAt time.Time `json:"lastSeenAt"`
}

// AssetUsageItem summarizes runtime usage and active-main lifecycle metadata for one semantic asset or property.
type AssetUsageItem struct {
	AssetKind        string                        `json:"assetKind"`
	AssetName        string                        `json:"assetName"`
	PropertyName     string                        `json:"propertyName,omitempty"`
	Status           string                        `json:"status,omitempty"`
	DeprecatedReason string                        `json:"deprecatedReason,omitempty"`
	ReplacedBy       string                        `json:"replacedBy,omitempty"`
	SunsetAt         string                        `json:"sunsetAt,omitempty"`
	ReadCount        int64                         `json:"readCount"`
	WriteCount       int64                         `json:"writeCount"`
	ErrorCount       int64                         `json:"errorCount"`
	TotalCalls       int64                         `json:"totalCalls"`
	LastSeenAt       time.Time                     `json:"lastSeenAt"`
	Consumers        []AssetUsageConsumerBreakdown `json:"consumers"`
}

// AssetUsageResponse is returned by GET /api/v1/ontologies/{ont}/usage.
type AssetUsageResponse struct {
	Ontology               string           `json:"ontology"`
	Days                   int              `json:"days"`
	SinceDate              string           `json:"sinceDate"`
	TotalReads             int64            `json:"totalReads"`
	TotalWrites            int64            `json:"totalWrites"`
	TotalErrors            int64            `json:"totalErrors"`
	ActiveConsumers        int              `json:"activeConsumers"`
	DeprecatedActiveAssets int              `json:"deprecatedActiveAssets"`
	Items                  []AssetUsageItem `json:"items"`
}

// ActiveUsageSunsetViolation describes one asset or property blocked or warned by the active_usage_sunset proposal gate.
type ActiveUsageSunsetViolation struct {
	AssetKind     string                        `json:"assetKind"`
	AssetName     string                        `json:"assetName"`
	PropertyName  string                        `json:"propertyName,omitempty"`
	ChangeKind    string                        `json:"changeKind"`
	ViolationType string                        `json:"violationType"` // SUNSET_NOT_REACHED | ACTIVE_USAGE
	Status        string                        `json:"status,omitempty"`
	SunsetAt      string                        `json:"sunsetAt,omitempty"`
	TotalCalls    int64                         `json:"totalCalls,omitempty"`
	Consumers     []AssetUsageConsumerBreakdown `json:"consumers,omitempty"`
}

type usageRow struct {
	assetKind    string
	assetName    string
	propertyName string
	consumerID   string
	readCount    int64
	writeCount   int64
	errorCount   int64
	lastSeenAt   time.Time
}

type assetLifecycleMeta struct {
	status           string
	deprecatedReason string
	replacedBy       string
	sunsetAt         string
}

func lookupAssetLifecycle(ont *spec.CompiledOntology, kind, assetName, propName string) assetLifecycleMeta {
	if ont == nil {
		return assetLifecycleMeta{}
	}
	switch kind {
	case usage.KindObjectType:
		if ot := ont.ObjectTypes[assetName]; ot != nil {
			return assetLifecycleMeta{
				status:           string(ot.Status),
				deprecatedReason: ot.DeprecatedReason,
				replacedBy:       ot.ReplacedBy,
				sunsetAt:         ot.SunsetAt,
			}
		}
	case usage.KindProperty:
		if ot := ont.ObjectTypes[assetName]; ot != nil {
			if p := ot.Properties[propName]; p != nil {
				return assetLifecycleMeta{
					status:           string(p.Status),
					deprecatedReason: p.DeprecatedReason,
					replacedBy:       p.ReplacedBy,
					sunsetAt:         p.SunsetAt,
				}
			}
		}
		if it := ont.InterfaceTypes[assetName]; it != nil {
			if p := it.Properties[propName]; p != nil {
				return assetLifecycleMeta{
					status:           string(p.Status),
					deprecatedReason: p.DeprecatedReason,
					replacedBy:       p.ReplacedBy,
					sunsetAt:         p.SunsetAt,
				}
			}
		}
	case usage.KindInterfaceType:
		if it := ont.InterfaceTypes[assetName]; it != nil {
			return assetLifecycleMeta{
				status:           string(it.Status),
				deprecatedReason: it.DeprecatedReason,
				replacedBy:       it.ReplacedBy,
				sunsetAt:         it.SunsetAt,
			}
		}
	case usage.KindLinkType:
		if lt := ont.LinkTypes[assetName]; lt != nil {
			return assetLifecycleMeta{
				status:           string(lt.Status),
				deprecatedReason: lt.DeprecatedReason,
				replacedBy:       lt.ReplacedBy,
				sunsetAt:         lt.SunsetAt,
			}
		}
	case usage.KindActionType:
		if at := ont.ActionTypes[assetName]; at != nil {
			return assetLifecycleMeta{
				status:           string(at.Status),
				deprecatedReason: at.DeprecatedReason,
				replacedBy:       at.ReplacedBy,
				sunsetAt:         at.SunsetAt,
			}
		}
	case usage.KindFunctionType:
		if ft := ont.FunctionTypes[assetName]; ft != nil {
			return assetLifecycleMeta{
				status:           string(ft.Status),
				deprecatedReason: ft.DeprecatedReason,
				replacedBy:       ft.ReplacedBy,
				sunsetAt:         ft.SunsetAt,
			}
		}
	}
	return assetLifecycleMeta{}
}

// QueryAssetUsage aggregates daily usage counters from oms.asset_usage_daily under tenant RLS.
func (s *Store) QueryAssetUsage(ctx context.Context, ontology string, days int, assetKind, consumerID string) (*AssetUsageResponse, error) {
	if days <= 0 {
		days = 14
	}
	if days > 365 {
		days = 365
	}
	since := time.Now().UTC().AddDate(0, 0, -(days - 1)).Format("2006-01-02")
	resp := &AssetUsageResponse{
		Ontology:  ontology,
		Days:      days,
		SinceDate: since,
		Items:     []AssetUsageItem{},
	}
	if s == nil || s.db == nil {
		return resp, nil
	}

	orgID := tenant.OrgFrom(ctx)
	var rowsData []usageRow
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
SELECT asset_kind, asset_name, property_name, consumer_id,
       COALESCE(SUM(read_count), 0)::bigint,
       COALESCE(SUM(write_count), 0)::bigint,
       COALESCE(SUM(error_count), 0)::bigint,
       MAX(last_seen_at)
FROM oms.asset_usage_daily
WHERE org_id = $1
  AND ontology = $2
  AND usage_date >= (CURRENT_DATE - ($3::int - 1))
  AND ($4 = '' OR asset_kind = $4)
  AND ($5 = '' OR consumer_id = $5)
GROUP BY asset_kind, asset_name, property_name, consumer_id`,
		orgID, ontology, days, strings.TrimSpace(assetKind), strings.TrimSpace(consumerID),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r usageRow
		if err := rows.Scan(&r.assetKind, &r.assetName, &r.propertyName, &r.consumerID,
			&r.readCount, &r.writeCount, &r.errorCount, &r.lastSeenAt); err != nil {
			return nil, err
		}
		rowsData = append(rowsData, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	var activeOnt *spec.CompiledOntology
	if compiled, cerr := s.GetActiveCompiled(ctx, ontology); cerr == nil {
		activeOnt = compiled
	}

	type itemKey struct {
		kind, name, prop string
	}
	byKey := map[itemKey]*AssetUsageItem{}
	uniqueConsumers := map[string]bool{}
	for _, r := range rowsData {
		k := itemKey{kind: r.assetKind, name: r.assetName, prop: r.propertyName}
		item := byKey[k]
		if item == nil {
			meta := lookupAssetLifecycle(activeOnt, r.assetKind, r.assetName, r.propertyName)
			item = &AssetUsageItem{
				AssetKind:        r.assetKind,
				AssetName:        r.assetName,
				PropertyName:     r.propertyName,
				Status:           meta.status,
				DeprecatedReason: meta.deprecatedReason,
				ReplacedBy:       meta.replacedBy,
				SunsetAt:         meta.sunsetAt,
				Consumers:        []AssetUsageConsumerBreakdown{},
			}
			byKey[k] = item
		}
		calls := r.readCount + r.writeCount
		item.ReadCount += r.readCount
		item.WriteCount += r.writeCount
		item.ErrorCount += r.errorCount
		item.TotalCalls += calls
		if r.lastSeenAt.After(item.LastSeenAt) {
			item.LastSeenAt = r.lastSeenAt
		}
		item.Consumers = append(item.Consumers, AssetUsageConsumerBreakdown{
			ConsumerID: r.consumerID,
			ReadCount:  r.readCount,
			WriteCount: r.writeCount,
			ErrorCount: r.errorCount,
			TotalCalls: calls,
			LastSeenAt: r.lastSeenAt,
		})
		if r.consumerID != "" && calls > 0 {
			uniqueConsumers[r.consumerID] = true
		}
		resp.TotalReads += r.readCount
		resp.TotalWrites += r.writeCount
		resp.TotalErrors += r.errorCount
	}

	for _, item := range byKey {
		sort.Slice(item.Consumers, func(i, j int) bool {
			if item.Consumers[i].TotalCalls != item.Consumers[j].TotalCalls {
				return item.Consumers[i].TotalCalls > item.Consumers[j].TotalCalls
			}
			return item.Consumers[i].ConsumerID < item.Consumers[j].ConsumerID
		})
		if item.Status == string(spec.StatusDeprecated) && item.TotalCalls > 0 {
			resp.DeprecatedActiveAssets++
		}
		resp.Items = append(resp.Items, *item)
	}
	resp.ActiveConsumers = len(uniqueConsumers)
	sort.Slice(resp.Items, func(i, j int) bool {
		if resp.Items[i].TotalCalls != resp.Items[j].TotalCalls {
			return resp.Items[i].TotalCalls > resp.Items[j].TotalCalls
		}
		if resp.Items[i].AssetKind != resp.Items[j].AssetKind {
			return resp.Items[i].AssetKind < resp.Items[j].AssetKind
		}
		if resp.Items[i].AssetName != resp.Items[j].AssetName {
			return resp.Items[i].AssetName < resp.Items[j].AssetName
		}
		return resp.Items[i].PropertyName < resp.Items[j].PropertyName
	})
	return resp, nil
}

// GetAssetUsage returns aggregated runtime usage telemetry for an ontology.
func (s *Service) GetAssetUsage(ctx context.Context, ontology string, days int, assetKind, consumerID string) (*AssetUsageResponse, error) {
	return s.store.QueryAssetUsage(ctx, ontology, days, assetKind, consumerID)
}

type sunsetTarget struct {
	assetKind    string
	assetName    string
	propertyName string
	changeKind   string
}

func collectSunsetCheckTargets(mainOnt, branchOnt *spec.CompiledOntology, cs spec.ChangeSet) []sunsetTarget {
	if mainOnt == nil || branchOnt == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []sunsetTarget
	add := func(kind, name, prop, changeKind string) {
		if kind == "" || name == "" {
			return
		}
		k := kind + "|" + name + "|" + prop
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, sunsetTarget{
			assetKind:    kind,
			assetName:    name,
			propertyName: prop,
			changeKind:   changeKind,
		})
	}

	// 1. Direct dropped-asset inspection across all 6 governed asset kinds.
	for name, ot := range mainOnt.ObjectTypes {
		branchOT := branchOnt.ObjectTypes[name]
		if branchOT == nil {
			add(usage.KindObjectType, name, "", string(spec.DropObjectTypeC))
			continue
		}
		for pn := range ot.Properties {
			if branchOT.Properties[pn] == nil {
				add(usage.KindProperty, name, pn, string(spec.DropProperty))
			}
		}
	}
	for name, it := range mainOnt.InterfaceTypes {
		branchIT := branchOnt.InterfaceTypes[name]
		if branchIT == nil {
			add(usage.KindInterfaceType, name, "", string(spec.DropInterfaceType))
			continue
		}
		for pn := range it.Properties {
			if branchIT.Properties[pn] == nil {
				add(usage.KindProperty, name, pn, string(spec.DropProperty))
			}
		}
	}
	for name := range mainOnt.LinkTypes {
		if branchOnt.LinkTypes[name] == nil {
			add(usage.KindLinkType, name, "", string(spec.DropLinkType))
		}
	}
	for name := range mainOnt.ActionTypes {
		if branchOnt.ActionTypes[name] == nil {
			add(usage.KindActionType, name, "", string(spec.DropActionType))
		}
	}
	for name := range mainOnt.FunctionTypes {
		if branchOnt.FunctionTypes[name] == nil {
			add(usage.KindFunctionType, name, "", string(spec.DropFunctionType))
		}
	}

	// 2. Breaking in-place modifications reported by spec.Diff.
	for _, ch := range cs.Changes {
		if !ch.Breaking {
			continue
		}
		switch ch.Kind {
		case spec.DropObjectTypeC, spec.RenameObjectType, spec.ChangePrimaryKey:
			name := strings.TrimPrefix(ch.Path, "objectTypes.")
			if dot := strings.IndexByte(name, '.'); dot > 0 {
				name = name[:dot]
			}
			add(usage.KindObjectType, name, "", string(ch.Kind))
		case spec.DropProperty, spec.ChangePropertyType, spec.TightenConstraint:
			rest := strings.TrimPrefix(ch.Path, "objectTypes.")
			parts := strings.Split(rest, ".")
			if len(parts) >= 3 && parts[1] == "properties" {
				add(usage.KindProperty, parts[0], parts[2], string(ch.Kind))
			} else if len(parts) == 2 {
				add(usage.KindProperty, parts[0], parts[1], string(ch.Kind))
			}
		case spec.DropInterfaceType:
			name := strings.TrimPrefix(ch.Path, "interfaceTypes.")
			add(usage.KindInterfaceType, name, "", string(ch.Kind))
		case spec.DropLinkType:
			name := strings.TrimPrefix(ch.Path, "linkTypes.")
			add(usage.KindLinkType, name, "", string(ch.Kind))
		case spec.DropActionType, spec.ChangeActionParams:
			name := strings.TrimPrefix(ch.Path, "actionTypes.")
			if dot := strings.IndexByte(name, '.'); dot > 0 {
				name = name[:dot]
			}
			add(usage.KindActionType, name, "", string(ch.Kind))
		case spec.DropFunctionType, spec.ChangeFunctionSig:
			name := strings.TrimPrefix(ch.Path, "functionTypes.")
			if dot := strings.IndexByte(name, '.'); dot > 0 {
				name = name[:dot]
			}
			add(usage.KindFunctionType, name, "", string(ch.Kind))
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].assetKind != out[j].assetKind {
			return out[i].assetKind < out[j].assetKind
		}
		if out[i].assetName != out[j].assetName {
			return out[i].assetName < out[j].assetName
		}
		return out[i].propertyName < out[j].propertyName
	})
	return out
}

// evaluateActiveUsageSunsetGate implements OMS Proposal Check #8 (active_usage_sunset).
// It inspects deleted or breaking-changed semantic assets against:
//  1. Unreached sunsetAt timestamps declared on active main;
//  2. Real runtime consumer traffic recorded in oms.asset_usage_daily within usageLookbackDays.
func (s *Service) evaluateActiveUsageSunsetGate(
	ctx context.Context,
	ontology string,
	prot *BranchProtection,
	mainOnt, branchOnt *spec.CompiledOntology,
	cs spec.ChangeSet,
) ProposalCheck {
	lookback := 14
	requireClean := false
	if prot != nil {
		if prot.UsageLookbackDays > 0 {
			lookback = prot.UsageLookbackDays
		}
		requireClean = prot.RequireCleanSunset
	}

	targets := collectSunsetCheckTargets(mainOnt, branchOnt, cs)
	if len(targets) == 0 {
		return ProposalCheck{
			Name:    "active_usage_sunset",
			Status:  CheckPass,
			Summary: fmt.Sprintf("No dropped or breaking asset changes violate sunset dates or %d-day active usage", lookback),
			Details: map[string]any{
				"lookbackDays":       lookback,
				"requireCleanSunset": requireClean,
				"violationCount":     0,
				"violations":         []ActiveUsageSunsetViolation{},
			},
		}
	}

	usageResp, err := s.store.QueryAssetUsage(ctx, ontology, lookback, "", "")
	if err != nil {
		usageResp = &AssetUsageResponse{Items: []AssetUsageItem{}}
	}

	// Build lookup maps for exact (kind, name, prop) and whole-asset rollups.
	exactUsage := map[string]*AssetUsageItem{}
	assetRollup := map[string]*AssetUsageItem{}
	mergeConsumers := func(dst *AssetUsageItem, src AssetUsageItem) {
		dst.ReadCount += src.ReadCount
		dst.WriteCount += src.WriteCount
		dst.ErrorCount += src.ErrorCount
		dst.TotalCalls += src.TotalCalls
		if src.LastSeenAt.After(dst.LastSeenAt) {
			dst.LastSeenAt = src.LastSeenAt
		}
		byC := map[string]int{}
		for i, c := range dst.Consumers {
			byC[c.ConsumerID] = i
		}
		for _, c := range src.Consumers {
			if idx, ok := byC[c.ConsumerID]; ok {
				dst.Consumers[idx].ReadCount += c.ReadCount
				dst.Consumers[idx].WriteCount += c.WriteCount
				dst.Consumers[idx].ErrorCount += c.ErrorCount
				dst.Consumers[idx].TotalCalls += c.TotalCalls
				if c.LastSeenAt.After(dst.Consumers[idx].LastSeenAt) {
					dst.Consumers[idx].LastSeenAt = c.LastSeenAt
				}
			} else {
				byC[c.ConsumerID] = len(dst.Consumers)
				dst.Consumers = append(dst.Consumers, c)
			}
		}
	}
	for _, it := range usageResp.Items {
		ek := it.AssetKind + "|" + it.AssetName + "|" + it.PropertyName
		cp := it
		exactUsage[ek] = &cp

		// Also roll up ObjectType/InterfaceType + their Property rows under asset-level key.
		rk := it.AssetKind + "|" + it.AssetName
		if it.AssetKind == usage.KindProperty {
			if mainOnt != nil && mainOnt.ObjectTypes[it.AssetName] != nil {
				rk = usage.KindObjectType + "|" + it.AssetName
			} else if mainOnt != nil && mainOnt.InterfaceTypes[it.AssetName] != nil {
				rk = usage.KindInterfaceType + "|" + it.AssetName
			}
		}
		agg := assetRollup[rk]
		if agg == nil {
			agg = &AssetUsageItem{AssetKind: it.AssetKind, AssetName: it.AssetName}
			assetRollup[rk] = agg
		}
		mergeConsumers(agg, it)
	}

	now := time.Now().UTC()
	violations := []ActiveUsageSunsetViolation{}
	for _, tgt := range targets {
		meta := lookupAssetLifecycle(mainOnt, tgt.assetKind, tgt.assetName, tgt.propertyName)
		if meta.sunsetAt != "" {
			if ts, perr := spec.ParseSunsetAt(meta.sunsetAt); perr == nil && ts.After(now) {
				violations = append(violations, ActiveUsageSunsetViolation{
					AssetKind:     tgt.assetKind,
					AssetName:     tgt.assetName,
					PropertyName:  tgt.propertyName,
					ChangeKind:    tgt.changeKind,
					ViolationType: "SUNSET_NOT_REACHED",
					Status:        meta.status,
					SunsetAt:      meta.sunsetAt,
				})
			}
		}

		var u *AssetUsageItem
		if tgt.assetKind == usage.KindProperty {
			u = exactUsage[tgt.assetKind+"|"+tgt.assetName+"|"+tgt.propertyName]
		} else {
			u = assetRollup[tgt.assetKind+"|"+tgt.assetName]
			if u == nil {
				u = exactUsage[tgt.assetKind+"|"+tgt.assetName+"|"]
			}
		}
		if u != nil && u.TotalCalls > 0 {
			consumers := append([]AssetUsageConsumerBreakdown(nil), u.Consumers...)
			sort.Slice(consumers, func(i, j int) bool {
				if consumers[i].TotalCalls != consumers[j].TotalCalls {
					return consumers[i].TotalCalls > consumers[j].TotalCalls
				}
				return consumers[i].ConsumerID < consumers[j].ConsumerID
			})
			violations = append(violations, ActiveUsageSunsetViolation{
				AssetKind:     tgt.assetKind,
				AssetName:     tgt.assetName,
				PropertyName:  tgt.propertyName,
				ChangeKind:    tgt.changeKind,
				ViolationType: "ACTIVE_USAGE",
				Status:        meta.status,
				SunsetAt:      meta.sunsetAt,
				TotalCalls:    u.TotalCalls,
				Consumers:     consumers,
			})
		}
	}

	if len(violations) == 0 {
		return ProposalCheck{
			Name:    "active_usage_sunset",
			Status:  CheckPass,
			Summary: fmt.Sprintf("All breaking asset changes cleared sunset dates with zero active consumers in last %d day(s)", lookback),
			Details: map[string]any{
				"lookbackDays":       lookback,
				"requireCleanSunset": requireClean,
				"violationCount":     0,
				"violations":         []ActiveUsageSunsetViolation{},
			},
		}
	}

	status := CheckWarn
	if requireClean {
		status = CheckFail
	}
	return ProposalCheck{
		Name:    "active_usage_sunset",
		Status:  status,
		Summary: fmt.Sprintf("%d sunset or %d-day active-usage violation(s) detected on breaking asset changes", len(violations), lookback),
		Details: map[string]any{
			"lookbackDays":       lookback,
			"requireCleanSunset": requireClean,
			"violationCount":     len(violations),
			"violations":         violations,
		},
	}
}

func (h *Handler) getAssetUsage(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	days := 14
	if rawDays := strings.TrimSpace(r.URL.Query().Get("days")); rawDays != "" {
		v, err := strconv.Atoi(rawDays)
		if err != nil || v < 1 || v > 365 {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_DAYS", "days must be an integer between 1 and 365"))
			return
		}
		days = v
	}
	assetKind := strings.TrimSpace(r.URL.Query().Get("assetKind"))
	if assetKind != "" {
		switch strings.ToUpper(strings.ReplaceAll(assetKind, "-", "_")) {
		case usage.KindObjectType, "OBJECTTYPE":
			assetKind = usage.KindObjectType
		case usage.KindProperty:
			assetKind = usage.KindProperty
		case usage.KindInterfaceType, "INTERFACETYPE":
			assetKind = usage.KindInterfaceType
		case usage.KindLinkType, "LINKTYPE":
			assetKind = usage.KindLinkType
		case usage.KindActionType, "ACTIONTYPE":
			assetKind = usage.KindActionType
		case usage.KindFunctionType, "FUNCTIONTYPE":
			assetKind = usage.KindFunctionType
		default:
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_ASSET_KIND", "unsupported assetKind %q", assetKind))
			return
		}
	}
	consumerID := strings.TrimSpace(r.URL.Query().Get("consumerId"))
	resp, err := h.svc.GetAssetUsage(r.Context(), ont, days, assetKind, consumerID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}
