package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// ExtractionEvalSuite defines a golden-truth evaluation suite for SINGLE or SUBGRAPH MediaSet document extraction.
type ExtractionEvalSuite struct {
	ID                string              `json:"id"`
	OrgID             string              `json:"orgId"`
	Ontology          string              `json:"ontology"`
	MediaSetID        string              `json:"mediaSetId"`
	PipelineID        string              `json:"pipelineId,omitempty"`
	Name              string              `json:"name"`
	Description       string              `json:"description,omitempty"`
	ExtractionMode    string              `json:"extractionMode"` // SINGLE | SUBGRAPH
	TargetActionType  string              `json:"targetActionType"`
	SubgraphBlueprint *SubgraphBlueprint  `json:"subgraphBlueprint,omitempty"`
	NumericTolerance  float64             `json:"numericTolerance"`
	ChildMatchKeys    map[string][]string `json:"childMatchKeys,omitempty"`
	CreatedBy         string              `json:"createdBy,omitempty"`
	UpdatedBy         string              `json:"updatedBy,omitempty"`
	CreatedAt         time.Time           `json:"createdAt"`
	UpdatedAt         time.Time           `json:"updatedAt"`
}

// UpsertExtractionEvalSuiteRequest creates or updates an ExtractionEvalSuite.
type UpsertExtractionEvalSuiteRequest struct {
	Name              string              `json:"name"`
	Description       string              `json:"description,omitempty"`
	PipelineID        string              `json:"pipelineId,omitempty"`
	ExtractionMode    string              `json:"extractionMode,omitempty"`
	TargetActionType  string              `json:"targetActionType"`
	SubgraphBlueprint *SubgraphBlueprint  `json:"subgraphBlueprint,omitempty"`
	NumericTolerance  *float64            `json:"numericTolerance,omitempty"`
	ChildMatchKeys    map[string][]string `json:"childMatchKeys,omitempty"`
}

// ExpectedChildRecord defines one expected golden child row for SUBGRAPH extraction evaluation.
type ExpectedChildRecord struct {
	RelationName     string         `json:"relationName,omitempty"`
	TargetActionType string         `json:"targetActionType,omitempty"`
	Fields           map[string]any `json:"fields"`
}

// EvalReplayOutput represents one deterministic replay extraction payload for a golden case.
type EvalReplayOutput struct {
	Fields          map[string]any              `json:"fields,omitempty"`
	SubgraphPayload *SubgraphExtractionPayload  `json:"subgraphPayload,omitempty"`
	Variants        map[string]EvalReplayOutput `json:"variants,omitempty"`
}

// ExtractionEvalCase stores one labeled golden document case inside a suite.
type ExtractionEvalCase struct {
	ID               string                `json:"id"`
	OrgID            string                `json:"orgId"`
	SuiteID          string                `json:"suiteId"`
	MediaSetID       string                `json:"mediaSetId"`
	DocumentID       string                `json:"documentId"`
	Name             string                `json:"name"`
	ExpectedFields   map[string]any        `json:"expectedFields"`
	ExpectedChildren []ExpectedChildRecord `json:"expectedChildren,omitempty"`
	ReplayFixture    *EvalReplayOutput     `json:"replayFixture,omitempty"`
	CreatedAt        time.Time             `json:"createdAt"`
	UpdatedAt        time.Time             `json:"updatedAt"`
}

// CreateExtractionEvalCaseRequest adds one golden labeled document case to a suite.
type CreateExtractionEvalCaseRequest struct {
	DocumentID       string                `json:"documentId"`
	Name             string                `json:"name,omitempty"`
	ExpectedFields   map[string]any        `json:"expectedFields"`
	ExpectedChildren []ExpectedChildRecord `json:"expectedChildren,omitempty"`
	ReplayFixture    *EvalReplayOutput     `json:"replayFixture,omitempty"`
}

// EvalPromptVariant configures one prompt candidate inside a multi-model x prompt eval matrix.
type EvalPromptVariant struct {
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
}

// RunExtractionEvalRequest executes a golden evaluation suite across 1..N models x prompt variants.
type RunExtractionEvalRequest struct {
	PipelineID     string              `json:"pipelineId,omitempty"`
	ProviderMode   string              `json:"providerMode,omitempty"` // replay | live
	Models         []string            `json:"models,omitempty"`
	PromptVariants []EvalPromptVariant `json:"promptVariants,omitempty"`
}

// ExtractionEvalCaseScore records detailed field and child-row alignment metrics for one golden case.
type ExtractionEvalCaseScore struct {
	CaseID          string   `json:"caseId"`
	CaseName        string   `json:"caseName,omitempty"`
	DocumentID      string   `json:"documentId"`
	Model           string   `json:"model"`
	PromptVariant   string   `json:"promptVariant"`
	RootPrecision   float64  `json:"rootPrecision"`
	RootRecall      float64  `json:"rootRecall"`
	RootF1          float64  `json:"rootF1"`
	ChildPrecision  float64  `json:"childPrecision,omitempty"`
	ChildRecall     float64  `json:"childRecall,omitempty"`
	ChildF1         float64  `json:"childF1,omitempty"`
	OverallF1       float64  `json:"overallF1"`
	MatchedFields   int      `json:"matchedFields"`
	ExpectedFields  int      `json:"expectedFields"`
	PredictedFields int      `json:"predictedFields"`
	MatchedRows     int      `json:"matchedRows,omitempty"`
	ExpectedRows    int      `json:"expectedRows,omitempty"`
	PredictedRows   int      `json:"predictedRows,omitempty"`
	Mismatches      []string `json:"mismatches,omitempty"`
}

// ExtractionEvalMatrixCell aggregates scores for one (model, promptVariant) candidate across all suite cases.
type ExtractionEvalMatrixCell struct {
	Model         string  `json:"model"`
	PromptVariant string  `json:"promptVariant"`
	CasesTotal    int     `json:"casesTotal"`
	Precision     float64 `json:"precision"`
	Recall        float64 `json:"recall"`
	F1            float64 `json:"f1"`
	RootF1        float64 `json:"rootF1"`
	ChildRowF1    float64 `json:"childRowF1,omitempty"`
}

// ExtractionEvalRun persists one completed multi-model x prompt golden extraction evaluation run.
type ExtractionEvalRun struct {
	ID                string                     `json:"id"`
	OrgID             string                     `json:"orgId"`
	Ontology          string                     `json:"ontology"`
	MediaSetID        string                     `json:"mediaSetId"`
	SuiteID           string                     `json:"suiteId"`
	PipelineID        string                     `json:"pipelineId,omitempty"`
	ProviderMode      string                     `json:"providerMode"` // live | replay
	Models            []string                   `json:"models"`
	PromptVariants    []EvalPromptVariant        `json:"promptVariants"`
	MatrixCells       []ExtractionEvalMatrixCell `json:"matrixCells"`
	CaseResults       []ExtractionEvalCaseScore  `json:"caseResults"`
	OverallPrecision  float64                    `json:"overallPrecision"`
	OverallRecall     float64                    `json:"overallRecall"`
	OverallF1         float64                    `json:"overallF1"`
	BestModel         string                     `json:"bestModel"`
	BestPromptVariant string                     `json:"bestPromptVariant"`
	Status            string                     `json:"status"`
	ErrorMessage      string                     `json:"errorMessage,omitempty"`
	TriggeredBy       string                     `json:"triggeredBy,omitempty"`
	CreatedAt         time.Time                  `json:"createdAt"`
}

// ---------- Deterministic Field & Subgraph Row Alignment Scoring ----------

// ScoreFieldMap compares predicted fields vs golden expectedFields with numericTolerance.
func ScoreFieldMap(expected, predicted map[string]any, tol float64) (tp, expCount, predCount int, precision, recall, f1 float64, mismatches []string) {
	if tol < 0 {
		tol = 0
	}
	expKeys := make([]string, 0, len(expected))
	for k := range expected {
		expKeys = append(expKeys, k)
	}
	sort.Strings(expKeys)
	expCount = len(expKeys)

	predNorm := map[string]any{}
	for k, v := range predicted {
		if strings.HasPrefix(k, "_") || v == nil {
			continue
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
			continue
		}
		predNorm[k] = v
	}
	predCount = len(predNorm)

	for _, k := range expKeys {
		ev := expected[k]
		pv, ok := predNorm[k]
		if !ok {
			mismatches = append(mismatches, fmt.Sprintf("missing field %s (want %v)", k, ev))
			continue
		}
		if evalValuesEqual(ev, pv, tol) {
			tp++
		} else {
			mismatches = append(mismatches, fmt.Sprintf("field %s: want %v, got %v", k, ev, pv))
		}
	}
	for k := range predNorm {
		if _, ok := expected[k]; !ok {
			mismatches = append(mismatches, fmt.Sprintf("unexpected extra field %s=%v", k, predNorm[k]))
		}
	}
	precision, recall, f1 = prf1(float64(tp), float64(expCount), float64(predCount))
	return
}

func evalValuesEqual(want, got any, tol float64) bool {
	if wn, wok := toFloat64(want); wok {
		if gn, gok := toFloat64(got); gok {
			return math.Abs(wn-gn) <= tol
		}
	}
	if wb, wok := want.(bool); wok {
		if gb, gok := got.(bool); gok {
			return wb == gb
		}
	}
	ws := strings.TrimSpace(fmt.Sprint(want))
	gs := strings.TrimSpace(fmt.Sprint(got))
	return ws == gs
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func prf1(tp, expected, predicted float64) (p, r, f1 float64) {
	if expected == 0 && predicted == 0 {
		return 1.0, 1.0, 1.0
	}
	if predicted > 0 {
		p = tp / predicted
	}
	if expected > 0 {
		r = tp / expected
	}
	if p+r > 0 {
		f1 = 2 * p * r / (p + r)
	}
	return round4(p), round4(r), round4(f1)
}

// ScoreExtractionCase evaluates one golden ExtractionEvalCase (SINGLE or SUBGRAPH) against extracted output.
func ScoreExtractionCase(
	suite ExtractionEvalSuite,
	ec ExtractionEvalCase,
	model, variant string,
	predFields map[string]any,
	predSubgraph *SubgraphExtractionPayload,
) ExtractionEvalCaseScore {
	tp, expN, predN, rp, rr, rf1, mismatches := ScoreFieldMap(ec.ExpectedFields, predFields, suite.NumericTolerance)
	score := ExtractionEvalCaseScore{
		CaseID:          ec.ID,
		CaseName:        ec.Name,
		DocumentID:      ec.DocumentID,
		Model:           model,
		PromptVariant:   variant,
		RootPrecision:   rp,
		RootRecall:      rr,
		RootF1:          rf1,
		OverallF1:       rf1,
		MatchedFields:   tp,
		ExpectedFields:  expN,
		PredictedFields: predN,
		Mismatches:      mismatches,
	}
	if suite.ExtractionMode != ExtractionModeSubgraph && len(ec.ExpectedChildren) == 0 {
		return score
	}

	var predChildren []ExtractedChildRecord
	if predSubgraph != nil {
		predChildren = predSubgraph.Children
	}
	cMatched, cExp, cPred, cp, cr, cf1, childMis := scoreSubgraphChildRows(ec.ExpectedChildren, predChildren, suite.ChildMatchKeys, suite.NumericTolerance)
	score.ChildPrecision = cp
	score.ChildRecall = cr
	score.ChildF1 = cf1
	score.MatchedRows = cMatched
	score.ExpectedRows = cExp
	score.PredictedRows = cPred
	score.Mismatches = append(score.Mismatches, childMis...)
	if len(ec.ExpectedFields) > 0 && (cExp > 0 || cPred > 0) {
		score.OverallF1 = round4(0.5*rf1 + 0.5*cf1)
	} else if cExp > 0 || cPred > 0 {
		score.OverallF1 = cf1
	}
	return score
}

func childGroupKey(rel, act string) string {
	if s := strings.TrimSpace(rel); s != "" {
		return s
	}
	if s := strings.TrimSpace(act); s != "" {
		return s
	}
	return "default"
}

func scoreSubgraphChildRows(
	expected []ExpectedChildRecord,
	predicted []ExtractedChildRecord,
	matchKeys map[string][]string,
	tol float64,
) (matchedRows, totalExp, totalPred int, precision, recall, f1 float64, mismatches []string) {
	expGroups := map[string][]map[string]any{}
	predGroups := map[string][]map[string]any{}
	groupSet := map[string]bool{}
	for _, e := range expected {
		g := childGroupKey(e.RelationName, e.TargetActionType)
		groupSet[g] = true
		expGroups[g] = append(expGroups[g], e.Fields)
	}
	for _, p := range predicted {
		g := childGroupKey(p.RelationName, p.TargetActionType)
		groupSet[g] = true
		predGroups[g] = append(predGroups[g], p.Fields)
	}
	groups := make([]string, 0, len(groupSet))
	for g := range groupSet {
		groups = append(groups, g)
	}
	sort.Strings(groups)

	var weightedTP float64
	for _, g := range groups {
		erows := expGroups[g]
		prows := predGroups[g]
		totalExp += len(erows)
		totalPred += len(prows)

		keys := matchKeys[g]
		if len(keys) > 0 {
			// Business-key alignment
			pByKey := map[string][]int{}
			for pi, pr := range prows {
				bk := buildCompositeKey(pr, keys)
				pByKey[bk] = append(pByKey[bk], pi)
			}
			usedP := map[int]bool{}
			for ei, er := range erows {
				bk := buildCompositeKey(er, keys)
				cands := pByKey[bk]
				matchedIdx := -1
				for _, ci := range cands {
					if !usedP[ci] {
						matchedIdx = ci
						break
					}
				}
				if matchedIdx < 0 {
					mismatches = append(mismatches, fmt.Sprintf("child %s[%d] key=%s missing in prediction", g, ei, bk))
					continue
				}
				usedP[matchedIdx] = true
				_, _, _, _, _, rowF1, rmis := ScoreFieldMap(er, prows[matchedIdx], tol)
				weightedTP += rowF1
				if rowF1 >= 0.9999 {
					matchedRows++
				} else {
					mismatches = append(mismatches, fmt.Sprintf("child %s[%d] key=%s partial f1=%.2f (%s)", g, ei, bk, rowF1, strings.Join(rmis, "; ")))
				}
			}
			continue
		}

		// Maximum-weight bipartite row alignment by field-F1 similarity.
		pairs := alignRowsMaxWeight(erows, prows, tol)
		for _, pair := range pairs {
			weightedTP += pair.weight
			if pair.weight >= 0.9999 {
				matchedRows++
			} else {
				mismatches = append(mismatches, fmt.Sprintf("child %s row %d->%d partial f1=%.2f", g, pair.expIdx, pair.predIdx, pair.weight))
			}
		}
		if len(pairs) < len(erows) {
			mismatches = append(mismatches, fmt.Sprintf("child %s missing %d expected row(s)", g, len(erows)-len(pairs)))
		}
		if len(pairs) < len(prows) {
			mismatches = append(mismatches, fmt.Sprintf("child %s produced %d extra row(s)", g, len(prows)-len(pairs)))
		}
	}

	precision, recall, f1 = prf1(weightedTP, float64(totalExp), float64(totalPred))
	return
}

func buildCompositeKey(row map[string]any, keys []string) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = strings.TrimSpace(fmt.Sprint(row[k]))
	}
	return strings.Join(parts, "|")
}

type alignedRowPair struct {
	expIdx  int
	predIdx int
	weight  float64
}

// alignRowsMaxWeight computes optimal maximum-weight bipartite alignment between expected and predicted rows.
// Uses exact DP bitmask for <= 14 rows and sorted greedy maximum-weight matching for larger tables.
func alignRowsMaxWeight(erows, prows []map[string]any, tol float64) []alignedRowPair {
	n, m := len(erows), len(prows)
	if n == 0 || m == 0 {
		return nil
	}
	weights := make([][]float64, n)
	for i := 0; i < n; i++ {
		weights[i] = make([]float64, m)
		for j := 0; j < m; j++ {
			_, _, _, _, _, f1, _ := ScoreFieldMap(erows[i], prows[j], tol)
			weights[i][j] = f1
		}
	}

	// Exact bitmask DP when min(n, m) <= 12 and max(n, m) <= 14.
	if n <= 12 && m <= 12 {
		size := 1 << m
		dp := make([]float64, size)
		parentMask := make([][]int, n)
		parentCol := make([][]int, n)
		for i := 0; i < n; i++ {
			parentMask[i] = make([]int, size)
			parentCol[i] = make([]int, size)
			for s := range parentCol[i] {
				parentCol[i][s] = -1
			}
			next := make([]float64, size)
			copy(next, dp)
			for mask := 0; mask < size; mask++ {
				parentMask[i][mask] = mask
			}
			for mask := 0; mask < size; mask++ {
				for j := 0; j < m; j++ {
					if mask&(1<<j) != 0 || weights[i][j] <= 0 {
						continue
					}
					nm := mask | (1 << j)
					cand := dp[mask] + weights[i][j]
					if cand > next[nm] {
						next[nm] = cand
						parentMask[i][nm] = mask
						parentCol[i][nm] = j
					}
				}
			}
			dp = next
		}
		bestMask := 0
		for mask := 1; mask < size; mask++ {
			if dp[mask] > dp[bestMask] {
				bestMask = mask
			}
		}
		var out []alignedRowPair
		cur := bestMask
		for i := n - 1; i >= 0; i-- {
			col := parentCol[i][cur]
			if col >= 0 {
				out = append(out, alignedRowPair{expIdx: i, predIdx: col, weight: weights[i][col]})
			}
			cur = parentMask[i][cur]
		}
		sort.Slice(out, func(a, b int) bool { return out[a].expIdx < out[b].expIdx })
		return out
	}

	// Greedy max-weight matching for large tables.
	var cands []alignedRowPair
	for i := 0; i < n; i++ {
		for j := 0; j < m; j++ {
			if weights[i][j] > 0 {
				cands = append(cands, alignedRowPair{expIdx: i, predIdx: j, weight: weights[i][j]})
			}
		}
	}
	sort.Slice(cands, func(a, b int) bool { return cands[a].weight > cands[b].weight })
	usedE := map[int]bool{}
	usedP := map[int]bool{}
	var out []alignedRowPair
	for _, c := range cands {
		if usedE[c.expIdx] || usedP[c.predIdx] {
			continue
		}
		usedE[c.expIdx] = true
		usedP[c.predIdx] = true
		out = append(out, c)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].expIdx < out[b].expIdx })
	return out
}

// ---------- PostgreSQL Persistence (PG 19 Strict FORCE RLS) ----------

const evalSuiteSelectCols = `
id, org_id, ontology, media_set_id, pipeline_id, name, description,
extraction_mode, target_action_type, subgraph_blueprint, numeric_tolerance, child_match_keys,
created_by, updated_by, created_at, updated_at`

func scanEvalSuite(row pgx.Row) (ExtractionEvalSuite, error) {
	var s ExtractionEvalSuite
	var bpRaw, keysRaw []byte
	err := row.Scan(
		&s.ID, &s.OrgID, &s.Ontology, &s.MediaSetID, &s.PipelineID, &s.Name, &s.Description,
		&s.ExtractionMode, &s.TargetActionType, &bpRaw, &s.NumericTolerance, &keysRaw,
		&s.CreatedBy, &s.UpdatedBy, &s.CreatedAt, &s.UpdatedAt,
	)
	if len(bpRaw) > 0 && string(bpRaw) != "{}" && string(bpRaw) != "null" {
		var bp SubgraphBlueprint
		if json.Unmarshal(bpRaw, &bp) == nil && len(bp.ChildExtractions) > 0 {
			s.SubgraphBlueprint = &bp
		}
	}
	if len(keysRaw) > 0 {
		_ = json.Unmarshal(keysRaw, &s.ChildMatchKeys)
	}
	if s.ChildMatchKeys == nil {
		s.ChildMatchKeys = map[string][]string{}
	}
	return s, err
}

func (s *Store) ListExtractionEvalSuites(ctx context.Context, ontology, mediaSetID string) ([]ExtractionEvalSuite, error) {
	orgID := tenant.OrgFrom(ctx)
	out := []ExtractionEvalSuite{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+evalSuiteSelectCols+`
FROM media.extraction_eval_suite
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3
ORDER BY updated_at DESC`, orgID, ontology, mediaSetID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, serr := scanEvalSuite(rows)
			if serr != nil {
				return serr
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) GetExtractionEvalSuite(ctx context.Context, ontology, mediaSetID, suiteID string) (*ExtractionEvalSuite, error) {
	orgID := tenant.OrgFrom(ctx)
	var out ExtractionEvalSuite
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanEvalSuite(tx.QueryRow(ctx, `
SELECT `+evalSuiteSelectCols+`
FROM media.extraction_eval_suite
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3 AND id = $4`,
			orgID, ontology, mediaSetID, suiteID))
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "EVAL_SUITE_NOT_FOUND", "extraction eval suite %q not found", suiteID)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) CreateExtractionEvalSuite(ctx context.Context, ontology, mediaSetID, actorID string, req UpsertExtractionEvalSuiteRequest) (*ExtractionEvalSuite, error) {
	orgID := tenant.OrgFrom(ctx)
	name := strings.TrimSpace(req.Name)
	act := strings.TrimSpace(req.TargetActionType)
	if name == "" || act == "" {
		return nil, apperr.BadRequest("INVALID_EVAL_SUITE", "name and targetActionType are required")
	}
	mode, err := NormalizeExtractionMode(req.ExtractionMode)
	if err != nil {
		return nil, err
	}
	tol := 0.001
	if req.NumericTolerance != nil {
		if *req.NumericTolerance < 0 {
			return nil, apperr.BadRequest("INVALID_EVAL_SUITE", "numericTolerance must be >= 0")
		}
		tol = *req.NumericTolerance
	}
	id := "mevs_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	bpJSON := "{}"
	if req.SubgraphBlueprint != nil {
		if b, merr := json.Marshal(req.SubgraphBlueprint); merr == nil {
			bpJSON = string(b)
		}
	}
	keysJSON := "{}"
	if len(req.ChildMatchKeys) > 0 {
		if b, merr := json.Marshal(req.ChildMatchKeys); merr == nil {
			keysJSON = string(b)
		}
	}

	var out ExtractionEvalSuite
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanEvalSuite(tx.QueryRow(ctx, `
INSERT INTO media.extraction_eval_suite
  (id, org_id, ontology, media_set_id, pipeline_id, name, description,
   extraction_mode, target_action_type, subgraph_blueprint, numeric_tolerance, child_match_keys,
   created_by, updated_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11,$12::jsonb,$13,$14)
RETURNING `+evalSuiteSelectCols,
			id, orgID, ontology, mediaSetID, strings.TrimSpace(req.PipelineID), name, strings.TrimSpace(req.Description),
			mode, act, bpJSON, tol, keysJSON, actorID, actorID,
		))
		return serr
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, apperr.New(http.StatusConflict, "EVAL_SUITE_EXISTS", "eval suite %q already exists in media set %q", name, mediaSetID)
		}
		return nil, err
	}
	return &out, nil
}

func (s *Store) UpdateExtractionEvalSuite(ctx context.Context, ontology, mediaSetID, suiteID, actorID string, req UpsertExtractionEvalSuiteRequest) (*ExtractionEvalSuite, error) {
	orgID := tenant.OrgFrom(ctx)
	var out ExtractionEvalSuite
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, serr := scanEvalSuite(tx.QueryRow(ctx, `
SELECT `+evalSuiteSelectCols+`
FROM media.extraction_eval_suite
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3 AND id = $4 FOR UPDATE`,
			orgID, ontology, mediaSetID, suiteID))
		if errors.Is(serr, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "EVAL_SUITE_NOT_FOUND", "extraction eval suite %q not found", suiteID)
		}
		if serr != nil {
			return serr
		}
		if n := strings.TrimSpace(req.Name); n != "" {
			cur.Name = n
		}
		if req.Description != "" {
			cur.Description = strings.TrimSpace(req.Description)
		}
		if req.PipelineID != "" {
			cur.PipelineID = strings.TrimSpace(req.PipelineID)
		}
		if req.TargetActionType != "" {
			cur.TargetActionType = strings.TrimSpace(req.TargetActionType)
		}
		if req.ExtractionMode != "" {
			m, merr := NormalizeExtractionMode(req.ExtractionMode)
			if merr != nil {
				return merr
			}
			cur.ExtractionMode = m
		}
		if req.SubgraphBlueprint != nil {
			cur.SubgraphBlueprint = req.SubgraphBlueprint
		}
		if req.NumericTolerance != nil {
			if *req.NumericTolerance < 0 {
				return apperr.BadRequest("INVALID_EVAL_SUITE", "numericTolerance must be >= 0")
			}
			cur.NumericTolerance = *req.NumericTolerance
		}
		if req.ChildMatchKeys != nil {
			cur.ChildMatchKeys = req.ChildMatchKeys
		}
		bpJSON := "{}"
		if cur.SubgraphBlueprint != nil {
			if b, merr := json.Marshal(cur.SubgraphBlueprint); merr == nil {
				bpJSON = string(b)
			}
		}
		keysJSON, _ := json.Marshal(cur.ChildMatchKeys)
		out, serr = scanEvalSuite(tx.QueryRow(ctx, `
UPDATE media.extraction_eval_suite
SET pipeline_id = $5, name = $6, description = $7, extraction_mode = $8,
    target_action_type = $9, subgraph_blueprint = $10::jsonb, numeric_tolerance = $11,
    child_match_keys = $12::jsonb, updated_by = $13, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3 AND id = $4
RETURNING `+evalSuiteSelectCols,
			orgID, ontology, mediaSetID, suiteID,
			cur.PipelineID, cur.Name, cur.Description, cur.ExtractionMode,
			cur.TargetActionType, bpJSON, cur.NumericTolerance, string(keysJSON), actorID,
		))
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) DeleteExtractionEvalSuite(ctx context.Context, ontology, mediaSetID, suiteID string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
DELETE FROM media.extraction_eval_suite
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3 AND id = $4`,
			orgID, ontology, mediaSetID, suiteID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "EVAL_SUITE_NOT_FOUND", "extraction eval suite %q not found", suiteID)
		}
		return nil
	})
}

func scanEvalCase(row pgx.Row) (ExtractionEvalCase, error) {
	var c ExtractionEvalCase
	var fieldsRaw, childrenRaw, replayRaw []byte
	err := row.Scan(
		&c.ID, &c.OrgID, &c.SuiteID, &c.MediaSetID, &c.DocumentID, &c.Name,
		&fieldsRaw, &childrenRaw, &replayRaw, &c.CreatedAt, &c.UpdatedAt,
	)
	_ = json.Unmarshal(fieldsRaw, &c.ExpectedFields)
	if c.ExpectedFields == nil {
		c.ExpectedFields = map[string]any{}
	}
	_ = json.Unmarshal(childrenRaw, &c.ExpectedChildren)
	if len(replayRaw) > 0 && string(replayRaw) != "{}" && string(replayRaw) != "null" {
		var rf EvalReplayOutput
		if json.Unmarshal(replayRaw, &rf) == nil {
			c.ReplayFixture = &rf
		}
	}
	return c, err
}

func (s *Store) ListExtractionEvalCases(ctx context.Context, mediaSetID, suiteID string) ([]ExtractionEvalCase, error) {
	orgID := tenant.OrgFrom(ctx)
	out := []ExtractionEvalCase{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, suite_id, media_set_id, document_id, name, expected_fields, expected_children, replay_fixture, created_at, updated_at
FROM media.extraction_eval_case
WHERE org_id = $1 AND media_set_id = $2 AND suite_id = $3
ORDER BY created_at ASC`, orgID, mediaSetID, suiteID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, serr := scanEvalCase(rows)
			if serr != nil {
				return serr
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) CreateExtractionEvalCase(ctx context.Context, mediaSetID, suiteID string, req CreateExtractionEvalCaseRequest) (*ExtractionEvalCase, error) {
	orgID := tenant.OrgFrom(ctx)
	docID := strings.TrimSpace(req.DocumentID)
	if docID == "" {
		return nil, apperr.BadRequest("INVALID_EVAL_CASE", "documentId is required")
	}
	id := "mevc_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "case-" + docID
	}
	if req.ExpectedFields == nil {
		req.ExpectedFields = map[string]any{}
	}
	if req.ExpectedChildren == nil {
		req.ExpectedChildren = []ExpectedChildRecord{}
	}
	fJSON, _ := json.Marshal(req.ExpectedFields)
	cJSON, _ := json.Marshal(req.ExpectedChildren)
	rJSON := "{}"
	if req.ReplayFixture != nil {
		if b, merr := json.Marshal(req.ReplayFixture); merr == nil {
			rJSON = string(b)
		}
	}
	var out ExtractionEvalCase
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanEvalCase(tx.QueryRow(ctx, `
INSERT INTO media.extraction_eval_case
  (id, org_id, suite_id, media_set_id, document_id, name, expected_fields, expected_children, replay_fixture)
VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8::jsonb,$9::jsonb)
RETURNING id, org_id, suite_id, media_set_id, document_id, name, expected_fields, expected_children, replay_fixture, created_at, updated_at`,
			id, orgID, suiteID, mediaSetID, docID, name, string(fJSON), string(cJSON), rJSON,
		))
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) DeleteExtractionEvalCase(ctx context.Context, mediaSetID, suiteID, caseID string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
DELETE FROM media.extraction_eval_case
WHERE org_id = $1 AND media_set_id = $2 AND suite_id = $3 AND id = $4`,
			orgID, mediaSetID, suiteID, caseID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "EVAL_CASE_NOT_FOUND", "extraction eval case %q not found", caseID)
		}
		return nil
	})
}

const evalRunSelectCols = `
id, org_id, ontology, media_set_id, suite_id, pipeline_id, provider_mode,
models, prompt_variants, matrix_cells, case_results,
overall_precision, overall_recall, overall_f1, best_model, best_prompt_variant,
status, error_message, triggered_by, created_at`

func scanEvalRun(row pgx.Row) (ExtractionEvalRun, error) {
	var r ExtractionEvalRun
	var mRaw, pRaw, mcRaw, crRaw []byte
	err := row.Scan(
		&r.ID, &r.OrgID, &r.Ontology, &r.MediaSetID, &r.SuiteID, &r.PipelineID, &r.ProviderMode,
		&mRaw, &pRaw, &mcRaw, &crRaw,
		&r.OverallPrecision, &r.OverallRecall, &r.OverallF1, &r.BestModel, &r.BestPromptVariant,
		&r.Status, &r.ErrorMessage, &r.TriggeredBy, &r.CreatedAt,
	)
	_ = json.Unmarshal(mRaw, &r.Models)
	_ = json.Unmarshal(pRaw, &r.PromptVariants)
	_ = json.Unmarshal(mcRaw, &r.MatrixCells)
	_ = json.Unmarshal(crRaw, &r.CaseResults)
	return r, err
}

func (s *Store) SaveExtractionEvalRun(ctx context.Context, run ExtractionEvalRun) (*ExtractionEvalRun, error) {
	orgID := tenant.OrgFrom(ctx)
	if run.ID == "" {
		run.ID = "mevr_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	run.OrgID = orgID
	if run.Status == "" {
		run.Status = "SUCCEEDED"
	}
	mJSON, _ := json.Marshal(run.Models)
	pJSON, _ := json.Marshal(run.PromptVariants)
	mcJSON, _ := json.Marshal(run.MatrixCells)
	crJSON, _ := json.Marshal(run.CaseResults)

	var out ExtractionEvalRun
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanEvalRun(tx.QueryRow(ctx, `
INSERT INTO media.extraction_eval_run
  (id, org_id, ontology, media_set_id, suite_id, pipeline_id, provider_mode,
   models, prompt_variants, matrix_cells, case_results,
   overall_precision, overall_recall, overall_f1, best_model, best_prompt_variant,
   status, error_message, triggered_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9::jsonb,$10::jsonb,$11::jsonb,$12,$13,$14,$15,$16,$17,$18,$19)
RETURNING `+evalRunSelectCols,
			run.ID, run.OrgID, run.Ontology, run.MediaSetID, run.SuiteID, run.PipelineID, run.ProviderMode,
			string(mJSON), string(pJSON), string(mcJSON), string(crJSON),
			run.OverallPrecision, run.OverallRecall, run.OverallF1, run.BestModel, run.BestPromptVariant,
			run.Status, run.ErrorMessage, run.TriggeredBy,
		))
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) ListExtractionEvalRuns(ctx context.Context, ontology, mediaSetID, suiteID string, limit int) ([]ExtractionEvalRun, error) {
	orgID := tenant.OrgFrom(ctx)
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	out := []ExtractionEvalRun{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+evalRunSelectCols+`
FROM media.extraction_eval_run
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3
  AND ($4 = '' OR suite_id = $4)
ORDER BY created_at DESC
LIMIT $5`, orgID, ontology, mediaSetID, suiteID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, serr := scanEvalRun(rows)
			if serr != nil {
				return serr
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// LatestPassingEvalRun returns the most recent SUCCEEDED extraction eval run applicable to a pipeline's minEvalF1 gate.
func (s *Store) LatestPassingEvalRun(ctx context.Context, ontology, mediaSetID, pipelineID, evalSuiteID string) (*ExtractionEvalRun, error) {
	orgID := tenant.OrgFrom(ctx)
	var out ExtractionEvalRun
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		if strings.TrimSpace(evalSuiteID) != "" {
			out, serr = scanEvalRun(tx.QueryRow(ctx, `
SELECT `+evalRunSelectCols+`
FROM media.extraction_eval_run
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3 AND suite_id = $4 AND status = 'SUCCEEDED'
ORDER BY created_at DESC LIMIT 1`, orgID, ontology, mediaSetID, strings.TrimSpace(evalSuiteID)))
			return serr
		}
		out, serr = scanEvalRun(tx.QueryRow(ctx, `
SELECT `+evalRunSelectCols+`
FROM media.extraction_eval_run
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3
  AND ($4 = '' OR pipeline_id = $4 OR pipeline_id = '')
  AND status = 'SUCCEEDED'
ORDER BY created_at DESC LIMIT 1`, orgID, ontology, mediaSetID, strings.TrimSpace(pipelineID)))
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}
