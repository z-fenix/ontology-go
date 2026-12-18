package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// HealthCheckStatus represents the outcome of one Data Health check evaluation.
type HealthCheckStatus string

const (
	HealthHealthy   HealthCheckStatus = "HEALTHY"
	HealthWarning   HealthCheckStatus = "WARNING"
	HealthUnhealthy HealthCheckStatus = "UNHEALTHY"
	HealthError     HealthCheckStatus = "ERROR"
)

// HealthCheckResult is one persisted check run row in ops.health_check_result.
type HealthCheckResult struct {
	ID             int64             `json:"id,omitempty"`
	OrgID          string            `json:"orgId"`
	Ontology       string            `json:"ontology"`
	ObjectType     string            `json:"objectType"`
	CheckName      string            `json:"checkName"`
	CheckKind      string            `json:"checkKind"` // FRESHNESS | COMPLETENESS | REFERENTIAL_INTEGRITY | UNIQUENESS
	Status         HealthCheckStatus `json:"status"`
	Severity       string            `json:"severity"`
	Message        string            `json:"message"`
	ObservedValue  *float64          `json:"observedValue,omitempty"`
	ThresholdValue *float64          `json:"thresholdValue,omitempty"`
	SampleCount    int64             `json:"sampleCount"`
	Details        map[string]any    `json:"details,omitempty"`
	CheckedAt      time.Time         `json:"checkedAt"`
}

// healthCheckFailed is the message of a check that could not be carried out. Why is in its details.
const healthCheckFailed = "the check could not be carried out"

func (r HealthCheckResult) failed(err error) HealthCheckResult {
	r.Status, r.Message, r.Details = HealthError, healthCheckFailed, map[string]any{"error": err.Error()}
	return r
}

// WithoutData removes what quotes rows of the data: sample keys, and error texts of the database. Status, counts and
// ratios stay.
func (rep *OntologyHealthReport) WithoutData() {
	hide := func(message *string, details *map[string]any) {
		if strings.Contains(*message, "(SQLSTATE ") { // stored before error texts had a place of their own
			*message = healthCheckFailed
		}
		kept := map[string]any{}
		for _, k := range []string{"lastUpdatedAt", "total", "nullCount", "orphanCount", "targetObjectType", "duplicateGroups"} {
			if v, ok := (*details)[k]; ok {
				kept[k] = v
			}
		}
		*details = kept
	}
	for i := range rep.Objects {
		for j := range rep.Objects[i].Checks {
			hide(&rep.Objects[i].Checks[j].Message, &rep.Objects[i].Checks[j].Details)
		}
	}
	for i := range rep.Alerts {
		hide(&rep.Alerts[i].Message, &rep.Alerts[i].Details)
	}
}

// HealthAlert is an active or historical alert stored in ops.health_alert.
type HealthAlert struct {
	ID         string         `json:"id"`
	OrgID      string         `json:"orgId"`
	Ontology   string         `json:"ontology"`
	ObjectType string         `json:"objectType"`
	CheckName  string         `json:"checkName"`
	CheckKind  string         `json:"checkKind"`
	Severity   string         `json:"severity"`
	Status     string         `json:"status"` // OPEN | ACKNOWLEDGED | RESOLVED
	Message    string         `json:"message"`
	Details    map[string]any `json:"details,omitempty"`
	CreatedAt  time.Time      `json:"createdAt"`
	UpdatedAt  time.Time      `json:"updatedAt"`
	ResolvedAt *time.Time     `json:"resolvedAt,omitempty"`
}

// ObjectHealthSummary summarizes the latest health state for a single ObjectType.
type ObjectHealthSummary struct {
	ObjectType     string              `json:"objectType"`
	DisplayName    string              `json:"displayName"`
	Status         HealthCheckStatus   `json:"status"`
	HealthyCount   int                 `json:"healthyCount"`
	WarningCount   int                 `json:"warningCount"`
	UnhealthyCount int                 `json:"unhealthyCount"`
	Checks         []HealthCheckResult `json:"checks"`
}

// OntologyHealthReport is returned by GET /health and POST /health/run.
type OntologyHealthReport struct {
	Ontology       string                `json:"ontology"`
	OrgID          string                `json:"orgId"`
	OverallStatus  HealthCheckStatus     `json:"overallStatus"`
	EvaluatedAt    time.Time             `json:"evaluatedAt"`
	TotalChecks    int                   `json:"totalChecks"`
	HealthyCount   int                   `json:"healthyCount"`
	WarningCount   int                   `json:"warningCount"`
	UnhealthyCount int                   `json:"unhealthyCount"`
	Objects        []ObjectHealthSummary `json:"objects"`
	Alerts         []HealthAlert         `json:"alerts"`
}

// HealthEvaluator evaluates declarative ObjectType.HealthChecks against PostgreSQL and persists
// results & alerts in ops.health_check_result / ops.health_alert.
type HealthEvaluator struct {
	DB  *pgxpool.Pool
	Now func() time.Time
}

// NewHealthEvaluator creates a HealthEvaluator backed by pool.
func NewHealthEvaluator(pool *pgxpool.Pool) *HealthEvaluator {
	return &HealthEvaluator{DB: pool, Now: time.Now}
}

func (e *HealthEvaluator) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

// RunOntology evaluates health checks across all (or one filtered) object types in ont,
// persists results and alerts, and returns the updated OntologyHealthReport.
func (e *HealthEvaluator) RunOntology(ctx context.Context, ont *spec.CompiledOntology, filterObjectType string) (*OntologyHealthReport, error) {
	if e == nil || e.DB == nil {
		return nil, errors.New("health evaluator requires database pool")
	}
	now := e.now()

	var results []HealthCheckResult
	for _, otName := range sortedKeys(ont.ObjectTypes) {
		if filterObjectType != "" && otName != filterObjectType {
			continue
		}
		ot := ont.ObjectTypes[otName]
		if ot == nil || ot.IsVirtual() || ot.HealthChecks == nil {
			continue
		}
		res, err := e.evaluateObjectType(ctx, ont, ot, now)
		if err != nil {
			return nil, err
		}
		results = append(results, res...)
	}

	if err := e.persistResultsAndAlerts(ctx, results); err != nil {
		return nil, err
	}
	return e.LoadReport(ctx, ont)
}

// LoadReport reads the latest health check results and alerts for ont from PostgreSQL.
func (e *HealthEvaluator) LoadReport(ctx context.Context, ont *spec.CompiledOntology) (*OntologyHealthReport, error) {
	if e == nil || e.DB == nil {
		return nil, errors.New("health evaluator requires database pool")
	}
	orgID := tenant.OrgFrom(ctx)
	latest := map[string][]HealthCheckResult{}
	var alerts []HealthAlert

	err := tenant.WithReadTx(ctx, e.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT DISTINCT ON (object_type, check_name)
       id, org_id, ontology, object_type, check_name, check_kind, status, severity,
       message, observed_value, threshold_value, sample_count, details, checked_at
FROM ops.health_check_result
WHERE org_id = $1 AND ontology = $2
ORDER BY object_type, check_name, checked_at DESC, id DESC`, orgID, ont.APIName)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r HealthCheckResult
			var rawDetails []byte
			if err := rows.Scan(&r.ID, &r.OrgID, &r.Ontology, &r.ObjectType, &r.CheckName,
				&r.CheckKind, &r.Status, &r.Severity, &r.Message, &r.ObservedValue,
				&r.ThresholdValue, &r.SampleCount, &rawDetails, &r.CheckedAt); err != nil {
				return err
			}
			if len(rawDetails) > 0 {
				_ = json.Unmarshal(rawDetails, &r.Details)
			}
			latest[r.ObjectType] = append(latest[r.ObjectType], r)
		}
		if err := rows.Err(); err != nil {
			return err
		}

		arows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, object_type, check_name, check_kind, severity, status,
       message, details, created_at, updated_at, resolved_at
FROM ops.health_alert
WHERE org_id = $1 AND ontology = $2
ORDER BY CASE status WHEN 'OPEN' THEN 0 WHEN 'ACKNOWLEDGED' THEN 1 ELSE 2 END, created_at DESC
LIMIT 100`, orgID, ont.APIName)
		if err != nil {
			return err
		}
		defer arows.Close()
		for arows.Next() {
			var a HealthAlert
			var rawDetails []byte
			if err := arows.Scan(&a.ID, &a.OrgID, &a.Ontology, &a.ObjectType, &a.CheckName,
				&a.CheckKind, &a.Severity, &a.Status, &a.Message, &rawDetails,
				&a.CreatedAt, &a.UpdatedAt, &a.ResolvedAt); err != nil {
				return err
			}
			if len(rawDetails) > 0 {
				_ = json.Unmarshal(rawDetails, &a.Details)
			}
			alerts = append(alerts, a)
		}
		return arows.Err()
	})
	if err != nil {
		return nil, err
	}

	return BuildHealthReport(ont, orgID, e.now(), latest, alerts), nil
}

// UpdateAlertStatus transitions an ops.health_alert row to ACKNOWLEDGED or RESOLVED.
func (e *HealthEvaluator) UpdateAlertStatus(ctx context.Context, ontology, alertID, status string) (*HealthAlert, error) {
	if status != "ACKNOWLEDGED" && status != "RESOLVED" {
		return nil, fmt.Errorf("invalid alert status %q", status)
	}
	orgID := tenant.OrgFrom(ctx)
	var out HealthAlert
	err := pgx.BeginFunc(ctx, e.DB, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		var rawDetails []byte
		row := tx.QueryRow(ctx, `
UPDATE ops.health_alert
SET status = $1,
    updated_at = now(),
    resolved_at = CASE WHEN $1 = 'RESOLVED' THEN now() ELSE resolved_at END
WHERE org_id = $2 AND ontology = $3 AND id = $4
RETURNING id, org_id, ontology, object_type, check_name, check_kind, severity, status,
          message, details, created_at, updated_at, resolved_at`,
			status, orgID, ontology, alertID)
		if err := row.Scan(&out.ID, &out.OrgID, &out.Ontology, &out.ObjectType, &out.CheckName,
			&out.CheckKind, &out.Severity, &out.Status, &out.Message, &rawDetails,
			&out.CreatedAt, &out.UpdatedAt, &out.ResolvedAt); err != nil {
			return err
		}
		if len(rawDetails) > 0 {
			_ = json.Unmarshal(rawDetails, &out.Details)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// BuildHealthReport aggregates per-object check results and alerts into a deterministic OntologyHealthReport.
func BuildHealthReport(ont *spec.CompiledOntology, orgID string, now time.Time, byObject map[string][]HealthCheckResult, alerts []HealthAlert) *OntologyHealthReport {
	if alerts == nil {
		alerts = []HealthAlert{}
	}
	rep := &OntologyHealthReport{
		Ontology:      ont.APIName,
		OrgID:         orgID,
		OverallStatus: HealthHealthy,
		EvaluatedAt:   now,
		Objects:       []ObjectHealthSummary{},
		Alerts:        alerts,
	}
	for _, otName := range sortedKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[otName]
		if ot == nil || ot.IsVirtual() {
			continue
		}
		checks := byObject[otName]
		if len(checks) == 0 && ot.HealthChecks == nil {
			continue
		}
		sort.Slice(checks, func(i, j int) bool { return checks[i].CheckName < checks[j].CheckName })
		if checks == nil {
			checks = []HealthCheckResult{}
		}
		sum := ObjectHealthSummary{
			ObjectType:  otName,
			DisplayName: ot.DisplayName,
			Status:      HealthHealthy,
			Checks:      checks,
		}
		for _, c := range checks {
			rep.TotalChecks++
			switch c.Status {
			case HealthHealthy:
				sum.HealthyCount++
				rep.HealthyCount++
			case HealthWarning:
				sum.WarningCount++
				rep.WarningCount++
				if sum.Status == HealthHealthy {
					sum.Status = HealthWarning
				}
			default:
				sum.UnhealthyCount++
				rep.UnhealthyCount++
				sum.Status = HealthUnhealthy
			}
		}
		if sum.Status == HealthUnhealthy {
			rep.OverallStatus = HealthUnhealthy
		} else if sum.Status == HealthWarning && rep.OverallStatus == HealthHealthy {
			rep.OverallStatus = HealthWarning
		}
		rep.Objects = append(rep.Objects, sum)
	}
	return rep
}

func (e *HealthEvaluator) evaluateObjectType(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, now time.Time) ([]HealthCheckResult, error) {
	orgID := tenant.OrgFrom(ctx)
	hc := ot.HealthChecks
	var out []HealthCheckResult

	err := tenant.WithReadTx(ctx, e.DB, func(tx pgx.Tx) error {
		tableSQL := quoteQualifiedTable(ot.TableName)

		// 1. Freshness
		if hc.Freshness != nil {
			res := e.evalFreshness(ctx, tx, ont.APIName, orgID, ot, tableSQL, hc.Freshness, now)
			out = append(out, res)
		}

		// 2. Completeness
		for _, chk := range hc.Completeness {
			res := e.evalCompleteness(ctx, tx, ont.APIName, orgID, ot, tableSQL, chk, now)
			out = append(out, res)
		}

		// 3. Referential Integrity
		for _, chk := range hc.ReferentialIntegrity {
			res := e.evalRefIntegrity(ctx, tx, ont, orgID, ot, tableSQL, chk, now)
			out = append(out, res)
		}

		// 4. Uniqueness
		for _, chk := range hc.Uniqueness {
			res := e.evalUniqueness(ctx, tx, ont.APIName, orgID, ot, tableSQL, chk, now)
			out = append(out, res)
		}
		return nil
	})
	return out, err
}

func (e *HealthEvaluator) evalFreshness(ctx context.Context, tx pgx.Tx, ontName, orgID string, ot *spec.ObjectType, tableSQL string, chk *spec.FreshnessCheck, now time.Time) HealthCheckResult {
	sev := string(chk.Severity.Effective())
	threshold := float64(chk.MaxSyncLagMinutes)
	res := HealthCheckResult{
		OrgID:          orgID,
		Ontology:       ontName,
		ObjectType:     ot.APIName,
		CheckName:      "freshness",
		CheckKind:      "FRESHNESS",
		Severity:       sev,
		ThresholdValue: &threshold,
		CheckedAt:      now,
	}

	var lastTS *time.Time
	source := "object:" + ot.APIName
	_ = tx.QueryRow(ctx, `SELECT last_run_at FROM indexer.sync_state WHERE org_id = $1 AND ontology = $2 AND source = $3`,
		orgID, ontName, source).Scan(&lastTS)
	if lastTS == nil {
		_ = tx.QueryRow(ctx, fmt.Sprintf(`SELECT MAX("_updated_at") FROM %s WHERE NOT "_deleted"`, tableSQL)).Scan(&lastTS)
	}
	if lastTS == nil {
		res.Status = statusForSeverity(chk.Severity.Effective())
		res.Message = fmt.Sprintf("no sync or record updates found for %s (SLA <= %d min)", ot.APIName, chk.MaxSyncLagMinutes)
		return res
	}
	lagMin := math.Round(now.Sub(*lastTS).Minutes()*100) / 100
	if lagMin < 0 {
		lagMin = 0
	}
	res.ObservedValue = &lagMin
	res.Details = map[string]any{"lastUpdatedAt": lastTS.UTC().Format(time.RFC3339)}
	if lagMin > threshold {
		res.Status = statusForSeverity(chk.Severity.Effective())
		res.Message = fmt.Sprintf("sync lag %.1f min exceeds SLA %d min", lagMin, chk.MaxSyncLagMinutes)
	} else {
		res.Status = HealthHealthy
		res.Message = fmt.Sprintf("fresh (lag %.1f min <= %d min)", lagMin, chk.MaxSyncLagMinutes)
	}
	return res
}

func (e *HealthEvaluator) evalCompleteness(ctx context.Context, tx pgx.Tx, ontName, orgID string, ot *spec.ObjectType, tableSQL string, chk spec.CompletenessCheck, now time.Time) HealthCheckResult {
	sev := string(chk.Severity.Effective())
	threshold := chk.MaxNullRatio
	res := HealthCheckResult{
		OrgID:          orgID,
		Ontology:       ontName,
		ObjectType:     ot.APIName,
		CheckName:      "completeness:" + chk.Property,
		CheckKind:      "COMPLETENESS",
		Severity:       sev,
		ThresholdValue: &threshold,
		CheckedAt:      now,
	}
	prop := ot.Properties[chk.Property]
	if prop == nil {
		res.Status = HealthError
		res.Message = fmt.Sprintf("unknown property %q", chk.Property)
		return res
	}
	col := pgx.Identifier{objstore.ColumnName(prop)}.Sanitize()
	nullCond := col + " IS NULL"
	if prop.Type.Base == spec.TString {
		nullCond = fmt.Sprintf("(%s IS NULL OR %s = '')", col, col)
	}
	var total, nulls int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(*), COUNT(*) FILTER (WHERE %s) FROM %s WHERE NOT "_deleted"`, nullCond, tableSQL)).Scan(&total, &nulls); err != nil {
		return res.failed(err)
	}
	res.SampleCount = total
	ratio := 0.0
	if total > 0 {
		ratio = math.Round((float64(nulls)/float64(total))*10000) / 10000
	}
	res.ObservedValue = &ratio
	res.Details = map[string]any{"total": total, "nullCount": nulls}
	if ratio > threshold {
		res.Status = statusForSeverity(chk.Severity.Effective())
		res.Message = fmt.Sprintf("%s.%s null ratio %.2f%% (%d/%d) exceeds %.2f%%", ot.APIName, chk.Property, ratio*100, nulls, total, threshold*100)
	} else {
		res.Status = HealthHealthy
		res.Message = fmt.Sprintf("%s.%s null ratio %.2f%% (%d/%d) within %.2f%%", ot.APIName, chk.Property, ratio*100, nulls, total, threshold*100)
	}
	return res
}

func (e *HealthEvaluator) evalRefIntegrity(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, orgID string, ot *spec.ObjectType, tableSQL string, chk spec.RefIntegrityCheck, now time.Time) HealthCheckResult {
	sev := string(chk.Severity.Effective())
	zero := 0.0
	checkName := "referentialIntegrity:" + chk.Property
	if chk.LinkType != "" {
		checkName = "referentialIntegrity:" + chk.LinkType
	}
	res := HealthCheckResult{
		OrgID:          orgID,
		Ontology:       ont.APIName,
		ObjectType:     ot.APIName,
		CheckName:      checkName,
		CheckKind:      "REFERENTIAL_INTEGRITY",
		Severity:       sev,
		ThresholdValue: &zero,
		CheckedAt:      now,
	}
	lt := ont.LinkTypes[chk.LinkType]
	if lt == nil || lt.ForeignKey == nil {
		res.Status = HealthError
		res.Message = fmt.Sprintf("linkType %q has no foreignKey", chk.LinkType)
		return res
	}
	targetName := lt.To.ObjectType
	if lt.ForeignKey.On == lt.To.ObjectType {
		targetName = lt.From.ObjectType
	}
	tgtOT := ont.ObjectTypes[targetName]
	fkProp := ot.Properties[lt.ForeignKey.Property]
	if tgtOT == nil || fkProp == nil {
		res.Status = HealthError
		res.Message = "invalid target object type or foreign key property"
		return res
	}
	fkCol := pgx.Identifier{objstore.ColumnName(fkProp)}.Sanitize()
	tgtSQL := quoteQualifiedTable(tgtOT.TableName)

	var total, orphans int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT COUNT(*),
       COUNT(*) FILTER (WHERE s.%s IS NOT NULL AND NOT EXISTS (
         SELECT 1 FROM %s t WHERE NOT t."_deleted" AND t."_pk" = s.%s::text
       ))
FROM %s s WHERE NOT s."_deleted"`, fkCol, tgtSQL, fkCol, tableSQL)).Scan(&total, &orphans); err != nil {
		return res.failed(err)
	}
	res.SampleCount = total
	obs := float64(orphans)
	res.ObservedValue = &obs
	if orphans > 0 {
		var samplePKs []string
		rows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT s."_pk" FROM %s s
WHERE NOT s."_deleted" AND s.%s IS NOT NULL AND NOT EXISTS (
  SELECT 1 FROM %s t WHERE NOT t."_deleted" AND t."_pk" = s.%s::text
) LIMIT 10`, tableSQL, fkCol, tgtSQL, fkCol))
		if err == nil {
			for rows.Next() {
				var pk string
				if rows.Scan(&pk) == nil {
					samplePKs = append(samplePKs, pk)
				}
			}
			rows.Close()
		}
		res.Status = statusForSeverity(chk.Severity.Effective())
		res.Message = fmt.Sprintf("%d orphan record(s) in %s.%s missing target %s", orphans, ot.APIName, fkProp.APIName, targetName)
		res.Details = map[string]any{"orphanCount": orphans, "targetObjectType": targetName, "samplePKs": samplePKs}
	} else {
		res.Status = HealthHealthy
		res.Message = fmt.Sprintf("all %d references in %s.%s resolve to live %s", total, ot.APIName, fkProp.APIName, targetName)
	}
	return res
}

func (e *HealthEvaluator) evalUniqueness(ctx context.Context, tx pgx.Tx, ontName, orgID string, ot *spec.ObjectType, tableSQL string, chk spec.UniquenessCheck, now time.Time) HealthCheckResult {
	sev := string(chk.Severity.Effective())
	zero := 0.0
	res := HealthCheckResult{
		OrgID:          orgID,
		Ontology:       ontName,
		ObjectType:     ot.APIName,
		CheckName:      "uniqueness:" + chk.Property,
		CheckKind:      "UNIQUENESS",
		Severity:       sev,
		ThresholdValue: &zero,
		CheckedAt:      now,
	}
	prop := ot.Properties[chk.Property]
	if prop == nil {
		res.Status = HealthError
		res.Message = fmt.Sprintf("unknown property %q", chk.Property)
		return res
	}
	col := pgx.Identifier{objstore.ColumnName(prop)}.Sanitize()
	var total, dupGroups int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE NOT "_deleted"`, tableSQL)).Scan(&total); err != nil {
		return res.failed(err)
	}
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT COUNT(*) FROM (
  SELECT %s FROM %s WHERE NOT "_deleted" AND %s IS NOT NULL GROUP BY %s HAVING COUNT(*) > 1
) d`, col, tableSQL, col, col)).Scan(&dupGroups); err != nil {
		return res.failed(err)
	}
	res.SampleCount = total
	obs := float64(dupGroups)
	res.ObservedValue = &obs
	if dupGroups > 0 {
		res.Status = statusForSeverity(chk.Severity.Effective())
		res.Message = fmt.Sprintf("%d duplicate value group(s) detected on %s.%s", dupGroups, ot.APIName, chk.Property)
		res.Details = map[string]any{"duplicateGroups": dupGroups}
	} else {
		res.Status = HealthHealthy
		res.Message = fmt.Sprintf("%s.%s is unique across %d live objects", ot.APIName, chk.Property, total)
	}
	return res
}

func (e *HealthEvaluator) persistResultsAndAlerts(ctx context.Context, results []HealthCheckResult) error {
	if len(results) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, e.DB, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		for _, r := range results {
			detailsJSON, _ := json.Marshal(r.Details)
			if len(detailsJSON) == 0 || string(detailsJSON) == "null" {
				detailsJSON = []byte("{}")
			}
			if _, err := tx.Exec(ctx, `
INSERT INTO ops.health_check_result
  (org_id, ontology, object_type, check_name, check_kind, status, severity, message,
   observed_value, threshold_value, sample_count, details, checked_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
				r.OrgID, r.Ontology, r.ObjectType, r.CheckName, r.CheckKind, string(r.Status),
				r.Severity, r.Message, r.ObservedValue, r.ThresholdValue, r.SampleCount,
				detailsJSON, r.CheckedAt); err != nil {
				return err
			}

			if r.Status == HealthHealthy {
				if _, err := tx.Exec(ctx, `
UPDATE ops.health_alert
SET status = 'RESOLVED', resolved_at = now(), updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND check_name = $4
  AND status IN ('OPEN','ACKNOWLEDGED')`,
					r.OrgID, r.Ontology, r.ObjectType, r.CheckName); err != nil {
					return err
				}
				continue
			}

			// Update existing open/ack alert or open a new alert row.
			tag, err := tx.Exec(ctx, `
UPDATE ops.health_alert
SET severity = $1, message = $2, details = $3, updated_at = now()
WHERE org_id = $4 AND ontology = $5 AND object_type = $6 AND check_name = $7
  AND status IN ('OPEN','ACKNOWLEDGED')`,
				r.Severity, r.Message, detailsJSON, r.OrgID, r.Ontology, r.ObjectType, r.CheckName)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				alertID := "halert_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
				if _, err := tx.Exec(ctx, `
INSERT INTO ops.health_alert
  (id, org_id, ontology, object_type, check_name, check_kind, severity, status, message, details)
VALUES ($1,$2,$3,$4,$5,$6,$7,'OPEN',$8,$9)`,
					alertID, r.OrgID, r.Ontology, r.ObjectType, r.CheckName, r.CheckKind,
					r.Severity, r.Message, detailsJSON); err != nil {
					return err
				}
				payload, _ := json.Marshal(map[string]any{
					"alertId":    alertID,
					"orgId":      r.OrgID,
					"ontology":   r.Ontology,
					"objectType": r.ObjectType,
					"checkName":  r.CheckName,
					"severity":   r.Severity,
					"message":    r.Message,
				})
				_, _ = tx.Exec(ctx, `SELECT pg_notify('onto_health_alert', $1)`, string(payload))
			}
		}
		return nil
	})
}

func statusForSeverity(sev spec.HealthSeverity) HealthCheckStatus {
	if sev == spec.HealthSeverityCritical {
		return HealthUnhealthy
	}
	return HealthWarning
}

func quoteQualifiedTable(name string) string {
	schema, table := objstore.Schema, name
	if s, t, ok := strings.Cut(name, "."); ok {
		schema, table = s, t
	}
	return pgx.Identifier{schema, table}.Sanitize()
}
