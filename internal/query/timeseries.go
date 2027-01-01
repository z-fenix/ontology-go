package query

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// TimeSeriesPoint is one external telemetry data point returned via the federated timeseries protocol.
type TimeSeriesPoint struct {
	Timestamp time.Time `json:"ts"`
	Value     float64   `json:"value"`
	Quality   string    `json:"quality,omitempty"`
}

// TimeSeriesPointsRequest parameterizes an external federated timeseries read.
type TimeSeriesPointsRequest struct {
	From            *time.Time
	To              *time.Time
	Interval        string // e.g. 1m, 5m, 15m, 1h, 1d
	Agg             string // raw | avg | min | max | sum | last | count
	Limit           int
	OntologyVersion *int64
}

// TimeSeriesPointsResult returns external timeseries points without persisting raw telemetry in PostgreSQL.
type TimeSeriesPointsResult struct {
	ObjectType      string            `json:"objectType"`
	PK              string            `json:"pk"`
	Property        string            `json:"property"`
	SeriesID        string            `json:"seriesId"`
	Source          string            `json:"source"`
	Unit            string            `json:"unit,omitempty"`
	Dimension       string            `json:"dimension,omitempty"`
	Interval        string            `json:"interval,omitempty"`
	Agg             string            `json:"agg,omitempty"`
	OntologyVersion int64             `json:"ontologyVersion"`
	Points          []TimeSeriesPoint `json:"points"`
	// Truncated says that the range holds more points than limit: Points are the most recent ones.
	Truncated bool `json:"truncated,omitempty"`
}

// GetTimeSeriesPoints resolves a `timeseries` pointer or declarative derived formula property on an
// authorized object and federates point retrieval + optional downsampling to the declared external
// connector, hosted Iceberg dataset, or read-only FunctionType.
func (s *Service) GetTimeSeriesPoints(ctx context.Context, c Caller, typ, pk, propName string, req TimeSeriesPointsRequest) (*TimeSeriesPointsResult, error) {
	return s.getTimeSeriesPointsInternal(ctx, c, typ, pk, propName, req, map[string]bool{})
}

func (s *Service) getTimeSeriesPointsInternal(ctx context.Context, c Caller, typ, pk, propName string, req TimeSeriesPointsRequest, visited map[string]bool) (*TimeSeriesPointsResult, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	prop := ot.Properties[propName]
	if prop == nil {
		return nil, apperr.New(http.StatusNotFound, "PROPERTY_NOT_FOUND", "property %q not found on %s", propName, typ)
	}
	if prop.Type.Base != spec.TTimeSeries {
		return nil, apperr.BadRequest("NOT_A_TIMESERIES_PROPERTY", "property %s.%s has type %s, expected timeseries", typ, propName, prop.Type)
	}

	// Enforce tenant isolation, OpenFGA object visibility, CBAC Markings, PBAC purpose, and property redaction.
	objView, ver, err := s.Get(ctx, c, req.OntologyVersion, typ, pk)
	if err != nil {
		return nil, err
	}
	if !authz.PropertyPermittedByMarkings(prop, c.Markings) {
		return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
			"caller lacks required markings %v for timeseries property %s.%s", prop.Markings, typ, propName)
	}
	if !authz.PropertyPermittedByPurpose(prop, c.AuthorizedPurposesForOntology(ont.APIName)) {
		return nil, apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
			"caller lacks required compliance purpose for timeseries property %s.%s", typ, propName)
	}
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	if authz.NeedsRedaction(prop, level) {
		unlocked := false
		if prop.VisibleToRelation != "" && ot.Authz != nil {
			if person, acts := c.person(); acts {
				ok, cerr := s.Authz.Check(ctx, authz.UserName(ctx, person), prop.VisibleToRelation, authz.ObjectName(ctx, ot.Authz.FGAType, pk))
				unlocked = cerr == nil && ok
			}
		}
		if !unlocked {
			return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
				"caller lacks clearance for timeseries property %s.%s (%s)", typ, propName, prop.Sensitivity)
		}
	}
	for _, red := range objView.Redacted {
		if red == propName {
			return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
				"caller is not permitted to read timeseries property %s.%s", typ, propName)
		}
	}

	// Evaluate declarative derived timeseries formula properties recursively using the stateless Quiver pipeline.
	if prop.IsDerivedTimeSeries() {
		return s.evalDerivedTimeSeriesProperty(ctx, c, ont, ot, objView, ver, propName, prop, req, visited)
	}

	seriesID, ptrSource, unit := parseTimeSeriesPointer(objView.Properties[propName], pk, propName, prop.TimeSeries)
	var dimension string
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
	interval := strings.TrimSpace(req.Interval)
	if interval == "" && prop.TimeSeries != nil {
		interval = prop.TimeSeries.DefaultInterval
	}
	agg := strings.ToLower(strings.TrimSpace(req.Agg))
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
		return nil, apperr.BadRequest("INVALID_QUERY", "unsupported timeseries agg %q (use raw, avg, min, max, sum, last, or count)", req.Agg)
	}

	now := time.Now().UTC()
	from := now.Add(-6 * time.Hour)
	to := now
	if req.From != nil {
		from = req.From.UTC()
	}
	if req.To != nil {
		to = req.To.UTC()
	}
	if to.Before(from) {
		return nil, apperr.BadRequest("INVALID_QUERY", "timeseries 'to' must be >= 'from'")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 500
	}
	limit = min(limit, 5000)

	// Only whole, positive intervals define buckets; with any other the points stay as they are.
	var bucket time.Duration
	if agg != "raw" && interval != "" {
		if d, derr := parseTimeSeriesInterval(interval); derr == nil && d > 0 {
			bucket = d
		}
	}

	var pts []TimeSeriesPoint
	truncated, fetched := false, false // fetched: the source has already done the steps below
	sourceName := ptrSource
	tsCfg := prop.TimeSeries
	seriesCol, tsCol, valCol := tsCfg.EffectiveColumns()

	switch {
	case tsCfg != nil && strings.TrimSpace(tsCfg.Dataset) != "":
		sourceName = "dataset:" + strings.TrimSpace(tsCfg.Dataset)
		var bySID map[string][]TimeSeriesPoint
		var truncMap map[string]bool
		bySID, truncMap, err = s.fetchTimeSeriesBatchViaIceberg(ctx, ont, tsCfg, []string{seriesID}, from, to, false, bucket, agg, limit)
		if err != nil {
			return nil, err
		}
		pts = bySID[seriesID]
		truncated = truncMap[seriesID]
		fetched = true
	case tsCfg != nil && tsCfg.FunctionRef != "":
		sourceName = "function:" + tsCfg.FunctionRef
		pts, err = s.fetchTimeSeriesViaFunction(ctx, c, req.OntologyVersion, tsCfg.FunctionRef, typ, pk, propName, seriesID, from, to, interval, agg)
		if err != nil {
			return nil, err
		}
	case tsCfg != nil && tsCfg.Connector != "":
		conn, ok := ont.Connectors[tsCfg.Connector]
		if !ok {
			return nil, apperr.New(http.StatusInternalServerError, "CONNECTOR_NOT_FOUND", "timeseries connector %q not found", tsCfg.Connector)
		}
		sourceName = tsCfg.Connector
		switch strings.ToLower(strings.TrimSpace(conn.Kind)) {
		case "timeseries_http", "rest":
			pts, err = s.fetchTimeSeriesViaHTTP(ctx, tsCfg.Connector, conn, tsCfg.Endpoint, seriesID, from, to, interval, agg)
		case "postgres":
			pts, truncated, err = s.fetchTimeSeriesViaPG(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, seriesID, from, to, bucket, agg, limit)
			fetched = true
		case "clickhouse":
			if bucket > 0 && agg != "raw" && agg != "count" {
				var bySID map[string][]TimeSeriesPoint
				bySID, err = s.fetchTimeSeriesBatchViaClickHouse(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, []string{seriesID}, from, to.Add(time.Nanosecond), bucket, agg)
				if err == nil {
					pts = bySID[seriesID]
					if truncated = len(pts) > limit; truncated {
						pts = pts[len(pts)-limit:]
					}
					fetched = true
				}
			} else {
				return nil, apperr.New(http.StatusBadRequest, "INVALID_QUERY",
					"clickhouse timeseries requires a positive interval and agg in avg|min|max|sum|last")
			}
		case "mysql":
			var bySID map[string][]TimeSeriesPoint
			bySID, err = s.fetchTimeSeriesBatchViaMySQL(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, []string{seriesID}, from, to, false, bucket, agg)
			if err == nil {
				pts = bySID[seriesID]
				if truncated = len(pts) > limit; truncated {
					pts = pts[len(pts)-limit:]
				}
				fetched = true
			}
		case "mssql":
			var bySID map[string][]TimeSeriesPoint
			bySID, err = s.fetchTimeSeriesBatchViaMSSQL(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, []string{seriesID}, from, to, false, bucket, agg)
			if err == nil {
				pts = bySID[seriesID]
				if truncated = len(pts) > limit; truncated {
					pts = pts[len(pts)-limit:]
				}
				fetched = true
			}
		default:
			return nil, apperr.New(http.StatusNotImplemented, "TIMESERIES_CONNECTOR_UNSUPPORTED",
				"timeseries connector kind %q is not supported", conn.Kind)
		}
		if err != nil {
			return nil, err
		}
	default:
		return nil, apperr.New(http.StatusNotImplemented, "TIMESERIES_SOURCE_UNCONFIGURED",
			"timeseries property %s.%s has neither connector, dataset, formula, nor functionRef configured", typ, propName)
	}

	if !fetched {
		// Filter to [from, to], sort chronologically, downsample if requested, and enforce limit.
		pts = downsamplePoints(filterAndSortPoints(pts, from, to), bucket, agg)
		if truncated = len(pts) > limit; truncated {
			pts = pts[len(pts)-limit:]
		}
	}
	if pts == nil {
		pts = []TimeSeriesPoint{}
	}

	return &TimeSeriesPointsResult{
		ObjectType:      typ,
		PK:              pk,
		Property:        propName,
		SeriesID:        seriesID,
		Source:          sourceName,
		Unit:            unit,
		Dimension:       dimension,
		Interval:        interval,
		Agg:             agg,
		OntologyVersion: ver,
		Points:          pts,
		Truncated:       truncated,
	}, nil
}

func (s *Service) evalDerivedTimeSeriesProperty(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	objView *ObjectView,
	ver int64,
	propName string,
	prop *spec.Property,
	req TimeSeriesPointsRequest,
	visited map[string]bool,
) (*TimeSeriesPointsResult, error) {
	if visited[propName] {
		return nil, apperr.New(http.StatusInternalServerError, "DERIVED_TIMESERIES_CYCLE",
			"circular derived timeseries evaluation detected on %s.%s", ot.APIName, propName)
	}
	nextVisited := make(map[string]bool, len(visited)+1)
	for k, v := range visited {
		nextVisited[k] = v
	}
	nextVisited[propName] = true

	formula := prop.TimeSeries.Formula
	inputs := make(map[string][]TimeSeriesPoint, len(formula.Inputs))
	units := make(map[string]string, len(formula.Inputs))
	dims := make(map[string]string, len(formula.Inputs))
	origins := make(map[string][2]string, len(formula.Inputs))

	interval := strings.TrimSpace(req.Interval)
	if interval == "" && prop.TimeSeries != nil {
		interval = prop.TimeSeries.DefaultInterval
	}
	agg := strings.ToLower(strings.TrimSpace(req.Agg))
	if agg == "" {
		if interval != "" {
			agg = "avg"
		} else {
			agg = "raw"
		}
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 500
	}
	limit = min(limit, 5000)

	for _, in := range formula.Inputs {
		inReq := TimeSeriesPointsRequest{
			From:            req.From,
			To:              req.To,
			Interval:        interval,
			Agg:             agg,
			Limit:           5000,
			OntologyVersion: req.OntologyVersion,
		}
		if strings.TrimSpace(in.Interval) != "" {
			inReq.Interval = strings.TrimSpace(in.Interval)
		}
		if strings.TrimSpace(in.Agg) != "" {
			inReq.Agg = strings.TrimSpace(in.Agg)
		}
		inRes, err := s.getTimeSeriesPointsInternal(ctx, c, ot.APIName, objView.PK, in.Property, inReq, nextVisited)
		if err != nil {
			return nil, err
		}
		inputs[in.Alias] = inRes.Points
		if inRes.Unit != "" {
			units[in.Alias] = inRes.Unit
		}
		if inRes.Dimension != "" {
			dims[in.Alias] = inRes.Dimension
		}
		origins[in.Alias] = [2]string{ot.APIName, objView.PK}
	}

	steps := make([]TimeSeriesFormulaStep, len(formula.Steps))
	for i, st := range formula.Steps {
		steps[i] = TimeSeriesFormulaStep{
			Output:         st.Output,
			Op:             st.Op,
			Input:          st.Input,
			Left:           st.Left,
			Right:          st.Right,
			BinaryOp:       st.BinaryOp,
			Window:         st.Window,
			Shift:          st.Shift,
			Sigma:          st.Sigma,
			ThresholdOp:    st.ThresholdOp,
			ThresholdValue: st.ThresholdValue,
			MinDuration:    st.MinDuration,
			MaxGap:         st.MaxGap,
			FromUnit:       st.FromUnit,
			ToUnit:         st.ToUnit,
			Method:         st.Method,
			ForecastMethod: st.ForecastMethod,
			HorizonSteps:   st.HorizonSteps,
			PeriodSteps:    st.PeriodSteps,
			Damping:        st.Damping,
			Alpha:          st.Alpha,
			Beta:           st.Beta,
			Gamma:          st.Gamma,
		}
	}

	seriesList, err := RunTimeSeriesFormulaPipelineWithUnits(inputs, units, dims, origins, steps)
	if err != nil {
		return nil, err
	}

	targetAlias := strings.TrimSpace(formula.Output)
	if targetAlias == "" && len(formula.Steps) > 0 {
		targetAlias = strings.TrimSpace(formula.Steps[len(formula.Steps)-1].Output)
	}
	var chosen *TimeSeriesFormulaSeries
	for i := range seriesList {
		if seriesList[i].Alias == targetAlias {
			chosen = &seriesList[i]
		}
	}
	if chosen == nil && len(seriesList) > 0 {
		chosen = &seriesList[len(seriesList)-1]
	}

	pts := []TimeSeriesPoint{}
	unit := prop.TimeSeries.DefaultUnit
	dimension := ""
	if prop.ValueType != "" {
		if vt := ont.ValueTypes[prop.ValueType]; vt != nil {
			dimension = vt.Dimension
			if unit == "" && vt.Unit != "" {
				unit = vt.Unit
			}
		}
	}
	if chosen != nil {
		pts = make([]TimeSeriesPoint, len(chosen.Points))
		for i, fp := range chosen.Points {
			pts[i] = TimeSeriesPoint{Timestamp: fp.Timestamp.UTC(), Value: roundPoint(fp.Value)}
		}
		if chosen.Unit != "" {
			unit = chosen.Unit
		}
		if chosen.Dimension != "" {
			dimension = chosen.Dimension
		}
	}
	if dimension == "" && unit != "" {
		if d, ok := spec.DimensionOfUnit(unit); ok {
			dimension = d
		}
	}
	truncated := false
	if len(pts) > limit {
		truncated = true
		pts = pts[len(pts)-limit:]
	}

	return &TimeSeriesPointsResult{
		ObjectType:      ot.APIName,
		PK:              objView.PK,
		Property:        propName,
		SeriesID:        objView.PK + ":" + propName,
		Source:          "formula:" + propName,
		Unit:            unit,
		Dimension:       dimension,
		Interval:        interval,
		Agg:             agg,
		OntologyVersion: ver,
		Points:          pts,
		Truncated:       truncated,
	}, nil
}

func (s *Service) fetchTimeSeriesBatchViaIceberg(
	ctx context.Context,
	ont *spec.CompiledOntology,
	tsCfg *spec.TimeSeriesConfig,
	seriesIDs []string,
	from, to time.Time,
	toExclusive bool,
	bucket time.Duration,
	agg string,
	limitPerSeries int,
) (map[string][]TimeSeriesPoint, map[string]bool, error) {
	vexec := s.virtualExec()
	meta, branch, fallback, err := vexec.resolveHostedIcebergDatasetByName(ctx, ont, tsCfg.Dataset, tsCfg.DatasetBranch)
	if err != nil {
		return nil, nil, err
	}
	runner, err := vexec.icebergTimeSeriesRunner()
	if err != nil {
		return nil, nil, err
	}
	seriesCol, tsCol, valCol := tsCfg.EffectiveColumns()
	res, err := runner.TimeSeriesRollupDataset(ctx, pipeline.RunnerTimeSeriesRollupRequest{
		OrgID:           tenant.OrgFrom(ctx),
		Ontology:        ont.APIName,
		Namespace:       meta.CatalogNamespace,
		Dataset:         strings.TrimSpace(tsCfg.Dataset),
		Branch:          branch,
		FallbackToMain:  fallback,
		SeriesIDColumn:  seriesCol,
		TimestampColumn: tsCol,
		ValueColumn:     valCol,
		SeriesIDs:       seriesIDs,
		From:            from.UTC().Format(time.RFC3339Nano),
		To:              to.UTC().Format(time.RFC3339Nano),
		ToExclusive:     toExclusive,
		BucketSeconds:   int64(bucket.Seconds()),
		Agg:             agg,
		LimitPerSeries:  limitPerSeries,
	})
	if err != nil {
		return nil, nil, apperr.New(http.StatusBadGateway, "TIMESERIES_QUERY_FAILED", "hosted iceberg timeseries query on %q: %v", tsCfg.Dataset, err).Wrap(err)
	}
	out := make(map[string][]TimeSeriesPoint, len(res.Series))
	for sid, rpts := range res.Series {
		pts := make([]TimeSeriesPoint, len(rpts))
		for i, rp := range rpts {
			pts[i] = TimeSeriesPoint{Timestamp: rp.Timestamp.UTC(), Value: rp.Value}
		}
		out[sid] = pts
	}
	return out, res.Truncated, nil
}

func parseTimeSeriesPointer(raw any, pk, propName string, cfg *spec.TimeSeriesConfig) (seriesID, source, unit string) {
	if cfg != nil {
		unit = cfg.DefaultUnit
		source = cfg.Connector
		if source == "" && cfg.Dataset != "" {
			source = "dataset:" + cfg.Dataset
		} else if source == "" && cfg.Formula != nil {
			source = "formula:" + propName
		} else if source == "" && cfg.FunctionRef != "" {
			source = "function:" + cfg.FunctionRef
		}
	}
	switch x := raw.(type) {
	case string:
		seriesID = strings.TrimSpace(x)
	case map[string]any:
		if s, ok := x["seriesId"].(string); ok && strings.TrimSpace(s) != "" {
			seriesID = strings.TrimSpace(s)
		}
		if s, ok := x["source"].(string); ok && strings.TrimSpace(s) != "" {
			source = strings.TrimSpace(s)
		}
		if s, ok := x["unit"].(string); ok && strings.TrimSpace(s) != "" {
			unit = strings.TrimSpace(s)
		}
	}
	if seriesID == "" {
		seriesID = pk + ":" + propName
	}
	return seriesID, source, unit
}

func (s *Service) fetchTimeSeriesViaHTTP(ctx context.Context, cname string, conn spec.Connector, endpoint, seriesID string, from, to time.Time, interval, agg string) ([]TimeSeriesPoint, error) {
	vexec := s.virtualExec()
	base, err := vexec.addresses().BaseURL(ctx, cname, conn)
	if err != nil {
		return nil, connectorError("TIMESERIES_SOURCE_UNAVAILABLE", "timeseries connector", cname, err)
	}
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		ep = "/points"
	}
	u, err := base.Join(ep)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "TIMESERIES_QUERY_FAILED", "invalid timeseries URL: %v", err)
	}
	q := u.Query()
	q.Set("seriesId", seriesID)
	q.Set("from", from.Format(time.RFC3339))
	q.Set("to", to.Format(time.RFC3339))
	if interval != "" {
		q.Set("interval", interval)
	}
	if agg != "" {
		q.Set("agg", agg)
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if err := vexec.prepare(req, cname, conn); err != nil {
		return nil, connectorError("TIMESERIES_SOURCE_UNAVAILABLE", "timeseries connector", cname, err)
	}
	resp, err := vexec.httpClient(req).Do(req)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "TIMESERIES_QUERY_FAILED", "fetch external timeseries %s: %s",
			requestTarget(base, cname, u), requestFailure(base, err)).Wrap(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return nil, apperr.New(http.StatusBadGateway, "TIMESERIES_QUERY_FAILED", "external timeseries %s returned %d", requestTarget(base, cname, u), resp.StatusCode)
	}
	return decodeTimeSeriesPointsPayload(body)
}

func (s *Service) fetchTimeSeriesViaFunction(ctx context.Context, c Caller, version *int64, fnName, typ, pk, propName, seriesID string, from, to time.Time, interval, agg string) ([]TimeSeriesPoint, error) {
	res, err := s.ExecuteFunction(ctx, c, fnName, ExecuteFunctionRequest{
		OntologyVersion: version,
		Parameters: map[string]any{
			"seriesId":   seriesID,
			"objectType": typ,
			"pk":         pk,
			"property":   propName,
			"from":       from.Format(time.RFC3339),
			"to":         to.Format(time.RFC3339),
			"interval":   interval,
			"agg":        agg,
		},
	})
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(res.Output)
	if err != nil {
		return nil, err
	}
	return decodeTimeSeriesPointsPayload(raw)
}

// fetchTimeSeriesViaPG reads the most recent limit points of the range, or of its buckets when bucket is set. The
// database aggregates the whole range, in the buckets downsamplePoints makes.
func (s *Service) fetchTimeSeriesViaPG(ctx context.Context, cname string, conn spec.Connector, table, seriesCol, tsCol, valCol, seriesID string,
	from, to time.Time, bucket time.Duration, agg string, limit int) (pts []TimeSeriesPoint, truncated bool, err error) {
	if strings.TrimSpace(table) == "" {
		return nil, false, apperr.BadRequest("INVALID_TIMESERIES_CONFIG", "postgres timeseries source requires table name")
	}
	if bucket%time.Microsecond != 0 {
		return nil, false, apperr.BadRequest("INVALID_QUERY", "timeseries interval %s is finer than the microseconds PostgreSQL stores", bucket)
	}
	pool, err := s.virtualExec().pgPool(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	b := &virtualSQLBuilder{dialect: dialectPG}
	sidQ, tsQ, valQ := b.ident(seriesCol), b.ident(tsCol), b.ident(valCol)
	source := fmt.Sprintf(`FROM %s WHERE %s = %s AND %s >= %s AND %s <= %s AND %s IS NOT NULL`,
		b.tableIdent(table), sidQ, b.arg(seriesID), tsQ, b.arg(from), tsQ, b.arg(to), valQ)
	query := fmt.Sprintf(`SELECT %s, (%s)::float8, 1::bigint %s`, tsQ, valQ, source)
	if bucket > 0 {
		// time.Time.Truncate counts from the year 1 in UTC. The offset in the literal is for timestamptz columns;
		// timestamp columns are read as UTC and ignore it.
		start := fmt.Sprintf(`date_bin(%s::bigint * interval '1 microsecond', %s, '0001-01-01 00:00:00+00')`, b.arg(bucket.Microseconds()), tsQ)
		switch agg {
		case "last":
			query = fmt.Sprintf(`SELECT DISTINCT ON (bucket) bucket, value, 1::bigint FROM (SELECT %s AS bucket, %s AS ts, (%s)::float8 AS value %s) p ORDER BY bucket DESC, ts DESC`, start, tsQ, valQ, source)
		default:
			value := map[string]string{
				"avg":   fmt.Sprintf("sum((%s)::float8)", valQ),
				"sum":   fmt.Sprintf("sum((%s)::float8)", valQ),
				"min":   fmt.Sprintf("min((%s)::float8)", valQ),
				"max":   fmt.Sprintf("max((%s)::float8)", valQ),
				"count": "count(*)::float8",
			}[agg]
			query = fmt.Sprintf(`SELECT %s AS ts, %s, count(*) %s GROUP BY 1`, start, value, source)
		}
	}
	if bucket == 0 || agg != "last" {
		query += ` ORDER BY 1 DESC`
	}
	query += ` LIMIT ` + b.arg(limit+1)

	// UTC for date columns, which become a timestamptz at midnight of the session's time zone.
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, query, b.args...)
		if err != nil {
			return err
		}
		pts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimeSeriesPoint, error) {
			var p TimeSeriesPoint
			var n int64
			if err := row.Scan(&p.Timestamp, &p.Value, &n); err != nil {
				return p, err
			}
			p.Timestamp = p.Timestamp.UTC()
			if bucket > 0 {
				switch agg {
				case "avg":
					p.Value = roundPoint(p.Value / float64(n))
				case "sum":
					p.Value = roundPoint(p.Value)
				}
			}
			return p, nil
		})
		return err
	})
	if err != nil {
		return nil, false, apperr.New(http.StatusBadGateway, "TIMESERIES_QUERY_FAILED", "postgres timeseries query: %v", err)
	}
	if truncated = len(pts) > limit; truncated {
		pts = pts[:limit]
	}
	slices.Reverse(pts)
	return pts, truncated, nil
}

func roundPoint(v float64) float64 { return math.Round(v*10000) / 10000 }

func decodeTimeSeriesPointsPayload(body []byte) ([]TimeSeriesPoint, error) {
	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, apperr.New(http.StatusBadGateway, "TIMESERIES_BAD_RESPONSE", "decode timeseries JSON: %v", err)
	}
	var arr []any
	switch x := raw.(type) {
	case []any:
		arr = x
	case map[string]any:
		if p, ok := x["points"].([]any); ok {
			arr = p
		} else if p, ok := x["data"].([]any); ok {
			arr = p
		}
	}
	out := make([]TimeSeriesPoint, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		tsRaw := m["ts"]
		if tsRaw == nil {
			tsRaw = m["timestamp"]
		}
		ts, ok := parseTimestampAny(tsRaw)
		if !ok {
			continue
		}
		val, ok := parseNumberAny(m["value"])
		if !ok {
			continue
		}
		q, _ := m["quality"].(string)
		out = append(out, TimeSeriesPoint{Timestamp: ts.UTC(), Value: val, Quality: q})
	}
	return out, nil
}

func parseTimestampAny(v any) (time.Time, bool) {
	switch x := v.(type) {
	case string:
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, strings.TrimSpace(x)); err == nil {
				return t.UTC(), true
			}
		}
	case float64:
		if x > 1e12 {
			return time.UnixMilli(int64(x)).UTC(), true
		}
		return time.Unix(int64(x), 0).UTC(), true
	case int64:
		if x > 1e12 {
			return time.UnixMilli(x).UTC(), true
		}
		return time.Unix(x, 0).UTC(), true
	}
	return time.Time{}, false
}

func parseTimeSeriesInterval(s string) (time.Duration, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("invalid day interval %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

func filterAndSortPoints(pts []TimeSeriesPoint, from, to time.Time) []TimeSeriesPoint {
	out := make([]TimeSeriesPoint, 0, len(pts))
	for _, p := range pts {
		if p.Timestamp.Before(from) || p.Timestamp.After(to) {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Timestamp.Before(out[j].Timestamp) })
	return out
}

func downsamplePoints(pts []TimeSeriesPoint, interval time.Duration, agg string) []TimeSeriesPoint {
	if len(pts) == 0 || interval <= 0 {
		return pts
	}
	type bucket struct {
		ts   time.Time
		vals []float64
	}
	order := []int64{}
	buckets := map[int64]*bucket{}
	for _, p := range pts {
		bStart := p.Timestamp.Truncate(interval)
		k := bStart.UnixNano()
		bk := buckets[k]
		if bk == nil {
			bk = &bucket{ts: bStart}
			buckets[k] = bk
			order = append(order, k)
		}
		bk.vals = append(bk.vals, p.Value)
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	out := make([]TimeSeriesPoint, 0, len(order))
	for _, k := range order {
		bk := buckets[k]
		var val float64
		switch agg {
		case "avg":
			var sum float64
			for _, x := range bk.vals {
				sum += x
			}
			val = roundPoint(sum / float64(len(bk.vals)))
		case "sum":
			for _, x := range bk.vals {
				val += x
			}
			val = roundPoint(val)
		case "min":
			val = bk.vals[0]
			for _, x := range bk.vals[1:] {
				if x < val {
					val = x
				}
			}
		case "max":
			val = bk.vals[0]
			for _, x := range bk.vals[1:] {
				if x > val {
					val = x
				}
			}
		case "last":
			val = bk.vals[len(bk.vals)-1]
		case "count":
			val = float64(len(bk.vals))
		default:
			val = bk.vals[len(bk.vals)-1]
		}
		out = append(out, TimeSeriesPoint{Timestamp: bk.ts.UTC(), Value: val})
	}
	return out
}

func (h *Handler) timeseriesPoints(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req := TimeSeriesPointsRequest{
		Interval:        r.URL.Query().Get("interval"),
		Agg:             r.URL.Query().Get("agg"),
		OntologyVersion: v,
	}
	if fs := strings.TrimSpace(r.URL.Query().Get("from")); fs != "" {
		t, ok := parseTimestampAny(fs)
		if !ok {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_QUERY", "invalid 'from' timestamp %q (use RFC3339)", fs))
			return
		}
		req.From = &t
	}
	if ts := strings.TrimSpace(r.URL.Query().Get("to")); ts != "" {
		t, ok := parseTimestampAny(ts)
		if !ok {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_QUERY", "invalid 'to' timestamp %q (use RFC3339)", ts))
			return
		}
		req.To = &t
	}
	if ls := strings.TrimSpace(r.URL.Query().Get("limit")); ls != "" {
		n, perr := strconv.Atoi(ls)
		if perr != nil || n <= 0 {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_QUERY", "limit must be a positive integer"))
			return
		}
		req.Limit = n
	}
	typ, pk, prop := chi.URLParam(r, "type"), chi.URLParam(r, "pk"), chi.URLParam(r, "prop")
	res, err := h.Service.GetTimeSeriesPoints(r.Context(), c, typ, pk, prop, req)
	if err != nil {
		h.recordDeniedRead(r, c, "TIMESERIES", typ, pk, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "TIMESERIES",
		ObjectType:    typ,
		ObjectPK:      pk,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Points),
		SamplePKs:     []string{pk},
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"property": prop},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
