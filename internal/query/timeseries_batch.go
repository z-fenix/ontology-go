package query

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// MaxTimeSeriesBatchItems caps the number of (objectType, pk, property) requests in one batch-points call.
const MaxTimeSeriesBatchItems = 100

// TimeSeriesBatchItemRequest identifies one object timeseries property to fetch in a batch request.
type TimeSeriesBatchItemRequest struct {
	ObjectType string `json:"objectType"`
	PK         string `json:"pk"`
	Property   string `json:"property"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	Interval   string `json:"interval,omitempty"`
	Agg        string `json:"agg,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// TimeSeriesBatchPointsRequest fetches timeseries points for up to 100 authorized object properties in one call.
type TimeSeriesBatchPointsRequest struct {
	Items           []TimeSeriesBatchItemRequest `json:"items"`
	From            string                       `json:"from,omitempty"`
	To              string                       `json:"to,omitempty"`
	Interval        string                       `json:"interval,omitempty"`
	Agg             string                       `json:"agg,omitempty"`
	Limit           int                          `json:"limit,omitempty"`
	OntologyVersion *int64                       `json:"ontologyVersion,omitempty"`
}

// TimeSeriesBatchPointsItem holds the resolved points (or item-level authorization/validation error) for one batch item.
type TimeSeriesBatchPointsItem struct {
	ObjectType string            `json:"objectType"`
	PK         string            `json:"pk"`
	Property   string            `json:"property"`
	SeriesID   string            `json:"seriesId,omitempty"`
	Source     string            `json:"source,omitempty"`
	Unit       string            `json:"unit,omitempty"`
	Dimension  string            `json:"dimension,omitempty"`
	Interval   string            `json:"interval,omitempty"`
	Agg        string            `json:"agg,omitempty"`
	Points     []TimeSeriesPoint `json:"points"`
	Truncated  bool              `json:"truncated,omitempty"`
	ErrorCode  string            `json:"errorCode,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// TimeSeriesBatchPointsResult is returned by POST /api/v1/ontologies/{ont}/timeseries/batch-points.
type TimeSeriesBatchPointsResult struct {
	OntologyVersion int64                       `json:"ontologyVersion"`
	Results         []TimeSeriesBatchPointsItem `json:"results"`
}

// BatchTimeSeriesPoints resolves 1..100 (objectType, pk, property) timeseries reads in one call,
// enforcing full object/property security on every item and coalescing SQL & hosted Iceberg items
// into vectorized per-group batch queries.
func (s *Service) BatchTimeSeriesPoints(ctx context.Context, c Caller, req TimeSeriesBatchPointsRequest) (*TimeSeriesBatchPointsResult, error) {
	ctx = callerCtx(ctx, c)
	if len(req.Items) == 0 {
		return nil, apperr.BadRequest("INVALID_QUERY", "items must contain at least one timeseries request")
	}
	if len(req.Items) > MaxTimeSeriesBatchItems {
		return nil, apperr.BadRequest("INVALID_QUERY", "items exceeds maximum %d", MaxTimeSeriesBatchItems)
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkOntologyCompass(ctx, c, ont); err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	defaultFrom := now.Add(-6 * time.Hour)
	defaultTo := now
	if fs := strings.TrimSpace(req.From); fs != "" {
		t, ok := parseTimestampAny(fs)
		if !ok {
			return nil, apperr.BadRequest("INVALID_QUERY", "invalid 'from' timestamp %q (use RFC3339)", fs)
		}
		defaultFrom = t.UTC()
	}
	if ts := strings.TrimSpace(req.To); ts != "" {
		t, ok := parseTimestampAny(ts)
		if !ok {
			return nil, apperr.BadRequest("INVALID_QUERY", "invalid 'to' timestamp %q (use RFC3339)", ts)
		}
		defaultTo = t.UTC()
	}

	results := make([]TimeSeriesBatchPointsItem, len(req.Items))
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)

	type batchGroupKey struct {
		objectType string
		property   string
		fromUnix   int64
		toUnix     int64
		interval   string
		agg        string
		limit      int
	}
	type resolvedItem struct {
		idx       int
		ot        *spec.ObjectType
		prop      *spec.Property
		pk        string
		seriesID  string
		source    string
		unit      string
		dimension string
		from      time.Time
		to        time.Time
		interval  string
		agg       string
		bucket    time.Duration
		limit     int
	}
	groups := map[batchGroupKey][]*resolvedItem{}
	groupOrder := []batchGroupKey{}
	individual := []*resolvedItem{}

	setItemErr := func(idx int, item TimeSeriesBatchItemRequest, err error) {
		code := "TIMESERIES_QUERY_FAILED"
		msg := err.Error()
		var ae *apperr.Error
		if errors.As(err, &ae) {
			code = ae.Code
			msg = ae.Message
		}
		results[idx] = TimeSeriesBatchPointsItem{
			ObjectType: item.ObjectType,
			PK:         item.PK,
			Property:   item.Property,
			Points:     []TimeSeriesPoint{},
			ErrorCode:  code,
			Error:      msg,
		}
	}

	for i, item := range req.Items {
		typ := strings.TrimSpace(item.ObjectType)
		pk := strings.TrimSpace(item.PK)
		propName := strings.TrimSpace(item.Property)
		if typ == "" || pk == "" || propName == "" {
			setItemErr(i, item, apperr.BadRequest("INVALID_QUERY", "objectType, pk, and property are required"))
			continue
		}
		ot, err := objectType(ont, typ)
		if err != nil {
			setItemErr(i, item, err)
			continue
		}
		prop := ot.Properties[propName]
		if prop == nil {
			setItemErr(i, item, apperr.New(http.StatusNotFound, "PROPERTY_NOT_FOUND", "property %q not found on %s", propName, typ))
			continue
		}
		if prop.Type.Base != spec.TTimeSeries {
			setItemErr(i, item, apperr.BadRequest("NOT_A_TIMESERIES_PROPERTY", "property %s.%s has type %s, expected timeseries", typ, propName, prop.Type))
			continue
		}
		if !authz.PropertyPermittedByMarkings(prop, c.Markings) {
			setItemErr(i, item, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED", "caller lacks required markings for timeseries property %s.%s", typ, propName))
			continue
		}
		if !authz.PropertyPermittedByPurpose(prop, c.AuthorizedPurposesForOntology(ont.APIName)) {
			setItemErr(i, item, apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED", "caller lacks required compliance purpose for timeseries property %s.%s", typ, propName))
			continue
		}

		from, to := defaultFrom, defaultTo
		if fs := strings.TrimSpace(item.From); fs != "" {
			t, ok := parseTimestampAny(fs)
			if !ok {
				setItemErr(i, item, apperr.BadRequest("INVALID_QUERY", "invalid 'from' timestamp %q", fs))
				continue
			}
			from = t.UTC()
		}
		if ts := strings.TrimSpace(item.To); ts != "" {
			t, ok := parseTimestampAny(ts)
			if !ok {
				setItemErr(i, item, apperr.BadRequest("INVALID_QUERY", "invalid 'to' timestamp %q", ts))
				continue
			}
			to = t.UTC()
		}
		if to.Before(from) {
			setItemErr(i, item, apperr.BadRequest("INVALID_QUERY", "timeseries 'to' must be >= 'from'"))
			continue
		}

		interval := strings.TrimSpace(item.Interval)
		if interval == "" {
			interval = strings.TrimSpace(req.Interval)
		}
		if interval == "" && prop.TimeSeries != nil {
			interval = prop.TimeSeries.DefaultInterval
		}
		agg := strings.ToLower(strings.TrimSpace(item.Agg))
		if agg == "" {
			agg = strings.ToLower(strings.TrimSpace(req.Agg))
		}
		if agg == "" {
			if interval != "" {
				agg = "avg"
			} else {
				agg = "raw"
			}
		}
		switch agg {
		case "raw", "avg", "min", "max", "sum", "last", "count":
		default:
			setItemErr(i, item, apperr.BadRequest("INVALID_QUERY", "unsupported timeseries agg %q", agg))
			continue
		}
		var bucket time.Duration
		if agg != "raw" && interval != "" {
			if d, derr := parseTimeSeriesInterval(interval); derr == nil && d > 0 {
				bucket = d
			}
		}
		limit := item.Limit
		if limit <= 0 {
			limit = req.Limit
		}
		if limit <= 0 {
			limit = 500
		}
		limit = min(limit, 5000)

		// Enforce full object visibility + per-object redaction via s.Get.
		objView, _, gerr := s.Get(ctx, c, req.OntologyVersion, typ, pk)
		if gerr != nil {
			setItemErr(i, item, gerr)
			continue
		}
		if authz.NeedsRedaction(prop, level) {
			unlocked := false
			if prop.VisibleToRelation != "" && ot.Authz != nil {
				if person, acts := c.person(); acts {
					ok, cerr := s.Authz.Check(ctx, authz.UserName(ctx, person), prop.VisibleToRelation, authz.ObjectName(ctx, ot.Authz.FGAType, pk))
					unlocked = cerr == nil && ok
				}
			}
			if !unlocked {
				setItemErr(i, item, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED", "caller lacks clearance for timeseries property %s.%s", typ, propName))
				continue
			}
		}
		redacted := false
		for _, red := range objView.Redacted {
			if red == propName {
				redacted = true
				break
			}
		}
		if redacted {
			setItemErr(i, item, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED", "caller is not permitted to read timeseries property %s.%s", typ, propName))
			continue
		}

		seriesID, ptrSource, unit := parseTimeSeriesPointer(objView.Properties[propName], pk, propName, prop.TimeSeries)
		dimension := ""
		if prop.ValueType != "" {
			if vt := ont.ValueTypes[prop.ValueType]; vt != nil {
				dimension = vt.Dimension
				if unit == "" && vt.Unit != "" {
					unit = vt.Unit
				}
			}
		}
		if dimension == "" && unit != "" {
			if d, ok := spec.DimensionOfUnit(unit); ok {
				dimension = d
			}
		}

		ri := &resolvedItem{
			idx:       i,
			ot:        ot,
			prop:      prop,
			pk:        pk,
			seriesID:  seriesID,
			source:    ptrSource,
			unit:      unit,
			dimension: dimension,
			from:      from,
			to:        to,
			interval:  interval,
			agg:       agg,
			bucket:    bucket,
			limit:     limit,
		}

		if canVectorizeTimeSeriesProp(ont, prop, bucket, agg) {
			gk := batchGroupKey{
				objectType: typ,
				property:   propName,
				fromUnix:   from.UnixNano(),
				toUnix:     to.UnixNano(),
				interval:   interval,
				agg:        agg,
				limit:      limit,
			}
			if _, exists := groups[gk]; !exists {
				groupOrder = append(groupOrder, gk)
			}
			groups[gk] = append(groups[gk], ri)
		} else {
			individual = append(individual, ri)
		}
	}

	// Execute vectorized batch groups (hosted Iceberg, PG, ClickHouse, MySQL, MSSQL).
	for _, gk := range groupOrder {
		items := groups[gk]
		first := items[0]
		tsCfg := first.prop.TimeSeries
		uniqueSIDs := make([]string, 0, len(items))
		seen := map[string]bool{}
		for _, it := range items {
			if !seen[it.seriesID] {
				seen[it.seriesID] = true
				uniqueSIDs = append(uniqueSIDs, it.seriesID)
			}
		}
		sort.Strings(uniqueSIDs)

		seriesCol, tsCol, valCol := tsCfg.EffectiveColumns()
		var bySID map[string][]TimeSeriesPoint
		var truncMap map[string]bool
		var berr error
		sourceName := first.source

		if strings.TrimSpace(tsCfg.Dataset) != "" {
			sourceName = "dataset:" + strings.TrimSpace(tsCfg.Dataset)
			bySID, truncMap, berr = s.fetchTimeSeriesBatchViaIceberg(ctx, ont, tsCfg, uniqueSIDs, first.from, first.to, false, first.bucket, first.agg, first.limit)
		} else {
			conn := ont.Connectors[tsCfg.Connector]
			sourceName = tsCfg.Connector
			switch strings.ToLower(strings.TrimSpace(conn.Kind)) {
			case "postgres":
				bySID, berr = s.fetchTimeSeriesBatchViaPG(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, uniqueSIDs, first.from, first.to, false, first.bucket, first.agg)
			case "clickhouse":
				bySID, berr = s.fetchTimeSeriesBatchViaClickHouse(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, uniqueSIDs, first.from, first.to.Add(time.Nanosecond), first.bucket, first.agg)
			case "mysql":
				bySID, berr = s.fetchTimeSeriesBatchViaMySQL(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, uniqueSIDs, first.from, first.to, false, first.bucket, first.agg)
			case "mssql":
				bySID, berr = s.fetchTimeSeriesBatchViaMSSQL(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, uniqueSIDs, first.from, first.to, false, first.bucket, first.agg)
			default:
				berr = apperr.New(http.StatusNotImplemented, "TIMESERIES_CONNECTOR_UNSUPPORTED", "unsupported batch connector kind %q", conn.Kind)
			}
		}

		for _, it := range items {
			if berr != nil {
				setItemErr(it.idx, req.Items[it.idx], berr)
				continue
			}
			pts := bySID[it.seriesID]
			trunc := truncMap[it.seriesID]
			if len(pts) > it.limit {
				trunc = true
				pts = pts[len(pts)-it.limit:]
			}
			if pts == nil {
				pts = []TimeSeriesPoint{}
			}
			results[it.idx] = TimeSeriesBatchPointsItem{
				ObjectType: it.ot.APIName,
				PK:         it.pk,
				Property:   it.prop.APIName,
				SeriesID:   it.seriesID,
				Source:     sourceName,
				Unit:       it.unit,
				Dimension:  it.dimension,
				Interval:   it.interval,
				Agg:        it.agg,
				Points:     pts,
				Truncated:  trunc,
			}
		}
	}

	// Execute derived formulas, functionRef, and HTTP/REST items with bounded concurrency.
	if len(individual) > 0 {
		sem := make(chan struct{}, MaxTimeSeriesHTTPConcurrency)
		var wg sync.WaitGroup
		var mu sync.Mutex
		for _, it := range individual {
			wg.Add(1)
			sem <- struct{}{}
			go func(item *resolvedItem) {
				defer wg.Done()
				defer func() { <-sem }()
				f, t := item.from, item.to
				res, gerr := s.GetTimeSeriesPoints(ctx, c, item.ot.APIName, item.pk, item.prop.APIName, TimeSeriesPointsRequest{
					From:            &f,
					To:              &t,
					Interval:        item.interval,
					Agg:             item.agg,
					Limit:           item.limit,
					OntologyVersion: req.OntologyVersion,
				})
				mu.Lock()
				defer mu.Unlock()
				if gerr != nil {
					setItemErr(item.idx, req.Items[item.idx], gerr)
					return
				}
				results[item.idx] = TimeSeriesBatchPointsItem{
					ObjectType: res.ObjectType,
					PK:         res.PK,
					Property:   res.Property,
					SeriesID:   res.SeriesID,
					Source:     res.Source,
					Unit:       res.Unit,
					Dimension:  res.Dimension,
					Interval:   res.Interval,
					Agg:        res.Agg,
					Points:     res.Points,
					Truncated:  res.Truncated,
				}
			}(it)
		}
		wg.Wait()
	}

	return &TimeSeriesBatchPointsResult{
		OntologyVersion: ont.Version,
		Results:         results,
	}, nil
}

func canVectorizeTimeSeriesProp(ont *spec.CompiledOntology, prop *spec.Property, bucket time.Duration, agg string) bool {
	if prop == nil || prop.TimeSeries == nil {
		return false
	}
	cfg := prop.TimeSeries
	if cfg.Formula != nil || strings.TrimSpace(cfg.FunctionRef) != "" {
		return false
	}
	if strings.TrimSpace(cfg.Dataset) != "" {
		return true
	}
	if strings.TrimSpace(cfg.Connector) == "" {
		return false
	}
	conn, ok := ont.Connectors[cfg.Connector]
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(conn.Kind)) {
	case "postgres", "mysql", "mssql":
		return true
	case "clickhouse":
		return bucket > 0 && agg != "raw" && agg != "count"
	default:
		return false
	}
}

func (h *Handler) timeseriesBatchPoints(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req TimeSeriesBatchPointsRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.OntologyVersion == nil {
		v, err := versionParam(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		req.OntologyVersion = v
	}
	res, err := h.Service.BatchTimeSeriesPoints(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "TIMESERIES_BATCH", "", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	totalPoints := 0
	samplePKs := make([]string, 0, min(len(res.Results), 10))
	for _, it := range res.Results {
		totalPoints += len(it.Points)
		if len(samplePKs) < 10 && it.PK != "" {
			samplePKs = append(samplePKs, fmt.Sprintf("%s:%s", it.ObjectType, it.PK))
		}
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "TIMESERIES_BATCH",
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: totalPoints,
		SamplePKs:     samplePKs,
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"items": len(res.Results)},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
