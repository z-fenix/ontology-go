package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// IcebergModeAppend appends rows as a new Iceberg snapshot.
	IcebergModeAppend = "APPEND"
	// IcebergModeOverwrite replaces target branch contents with a new Iceberg snapshot.
	IcebergModeOverwrite = "OVERWRITE"
	// IcebergModeMerge performs Copy-on-Write upsert + optional deleteWhen against the target branch head.
	IcebergModeMerge = "MERGE"
	// IcebergModeSCDType2 maintains Type-2 slowly changing history (_valid_from, _valid_to, _is_current).
	IcebergModeSCDType2 = "SCD_TYPE_2"

	SCD2ValidFromColumn = "_valid_from"
	SCD2ValidToColumn   = "_valid_to"
	SCD2IsCurrentColumn = "_is_current"
)

// IcebergWriteOptions carries Copy-on-Write MERGE, SCD_TYPE_2, and optimistic concurrency options.
type IcebergWriteOptions struct {
	MergeKeys                []string
	DeleteWhen               string
	BusinessKeys             []string
	OrderByColumn            string
	ExpectedParentSnapshotID SnapshotID
	NowFunc                  func() time.Time
}

var (
	reDeleteWhenClause = regexp.MustCompile(`(?i)^\s*([a-zA-Z_][a-zA-Z0-9_]{0,62})\s+(IS\s+NOT\s+NULL|IS\s+NULL|IS\s+TRUE|IS\s+FALSE|!=|<>|=|IN)\s*(.*?)\s*$`)
	reDeleteWhenSplit  = regexp.MustCompile(`(?i)\s+(AND|OR)\s+`)
)

// ValidateSafeDeleteWhen validates a declarative row-deletion predicate for Iceberg MERGE mode.
// Supports simple column comparisons combined with AND / OR, rejecting subqueries, semicolons, and SQL mutation keywords.
func ValidateSafeDeleteWhen(raw string) error {
	expr := strings.TrimSpace(raw)
	if expr == "" {
		return nil
	}
	if len(expr) > 512 {
		return NewAPIError(http.StatusBadRequest, "INVALID_DELETE_WHEN", "deleteWhen expression exceeds 512 characters")
	}
	if strings.ContainsAny(expr, ";`$") || strings.Contains(expr, "--") || strings.Contains(expr, "/*") {
		return NewAPIError(http.StatusBadRequest, "INVALID_DELETE_WHEN", "deleteWhen contains forbidden SQL tokens")
	}
	stripped := reSQLStr.ReplaceAllString(expr, "''")
	if reSQLMutate.MatchString(stripped) {
		return NewAPIError(http.StatusBadRequest, "INVALID_DELETE_WHEN", "deleteWhen must be a pure row predicate without SQL statements")
	}
	_, err := parseDeleteWhenPredicates(expr)
	return err
}

type deleteWhenClause struct {
	col   string
	op    string
	value string
	inSet []string
}

type deleteWhenParsed struct {
	clauses []deleteWhenClause
	ops     []string // AND | OR between clauses[i] and clauses[i+1]
}

func parseDeleteWhenPredicates(expr string) (deleteWhenParsed, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return deleteWhenParsed{}, nil
	}
	locs := reDeleteWhenSplit.FindAllStringSubmatchIndex(expr, -1)
	var parts []string
	var ops []string
	last := 0
	for _, loc := range locs {
		parts = append(parts, strings.TrimSpace(expr[last:loc[0]]))
		ops = append(ops, strings.ToUpper(strings.TrimSpace(expr[loc[2]:loc[3]])))
		last = loc[1]
	}
	parts = append(parts, strings.TrimSpace(expr[last:]))

	out := deleteWhenParsed{
		clauses: make([]deleteWhenClause, 0, len(parts)),
		ops:     ops,
	}
	for _, part := range parts {
		part = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(part, "("), ")"))
		m := reDeleteWhenClause.FindStringSubmatch(part)
		if m == nil {
			return deleteWhenParsed{}, NewAPIError(http.StatusBadRequest, "INVALID_DELETE_WHEN",
				"unsupported deleteWhen clause %q (use e.g. \"_op = 'DELETE'\" or \"is_deleted = true\")", part)
		}
		col := m[1]
		op := strings.ToUpper(strings.Join(strings.Fields(m[2]), " "))
		rhs := strings.TrimSpace(m[3])
		cl := deleteWhenClause{col: col, op: op}
		switch op {
		case "IS NULL", "IS NOT NULL", "IS TRUE", "IS FALSE":
			if rhs != "" {
				return deleteWhenParsed{}, NewAPIError(http.StatusBadRequest, "INVALID_DELETE_WHEN",
					"deleteWhen operator %s does not accept a right-hand value", op)
			}
		case "=", "!=", "<>":
			if rhs == "" {
				return deleteWhenParsed{}, NewAPIError(http.StatusBadRequest, "INVALID_DELETE_WHEN",
					"deleteWhen operator %s requires a literal value", op)
			}
			cl.value = unquotePredicateLiteral(rhs)
		case "IN":
			if !strings.HasPrefix(rhs, "(") || !strings.HasSuffix(rhs, ")") {
				return deleteWhenParsed{}, NewAPIError(http.StatusBadRequest, "INVALID_DELETE_WHEN",
					"deleteWhen IN operator requires parenthesized literal list")
			}
			inner := strings.TrimSpace(rhs[1 : len(rhs)-1])
			if inner == "" {
				return deleteWhenParsed{}, NewAPIError(http.StatusBadRequest, "INVALID_DELETE_WHEN",
					"deleteWhen IN list must not be empty")
			}
			for _, item := range strings.Split(inner, ",") {
				cl.inSet = append(cl.inSet, unquotePredicateLiteral(strings.TrimSpace(item)))
			}
		default:
			return deleteWhenParsed{}, NewAPIError(http.StatusBadRequest, "INVALID_DELETE_WHEN",
				"unsupported deleteWhen operator %q", op)
		}
		out.clauses = append(out.clauses, cl)
	}
	return out, nil
}

func unquotePredicateLiteral(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
	}
	return s
}

// EvalDeleteWhen evaluates a validated deleteWhen predicate against one row.
func EvalDeleteWhen(expr string, row map[string]any) (bool, error) {
	parsed, err := parseDeleteWhenPredicates(expr)
	if err != nil {
		return false, err
	}
	if len(parsed.clauses) == 0 {
		return false, nil
	}
	res := evalDeleteWhenClause(parsed.clauses[0], row)
	for i, op := range parsed.ops {
		next := evalDeleteWhenClause(parsed.clauses[i+1], row)
		if op == "AND" {
			res = res && next
		} else {
			res = res || next
		}
	}
	return res, nil
}

func evalDeleteWhenClause(cl deleteWhenClause, row map[string]any) bool {
	val, exists := row[cl.col]
	switch cl.op {
	case "IS NULL":
		return !exists || val == nil
	case "IS NOT NULL":
		return exists && val != nil
	case "IS TRUE":
		return isTruthyBool(val)
	case "IS FALSE":
		return exists && val != nil && !isTruthyBool(val)
	case "=":
		if !exists || val == nil {
			return false
		}
		return canonicalScalarString(val) == cl.value
	case "!=", "<>":
		if !exists || val == nil {
			return false
		}
		return canonicalScalarString(val) != cl.value
	case "IN":
		if !exists || val == nil {
			return false
		}
		got := canonicalScalarString(val)
		for _, want := range cl.inSet {
			if got == want {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func isTruthyBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true") || strings.TrimSpace(x) == "1"
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	default:
		return false
	}
}

func canonicalScalarString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}

func compositeKey(row map[string]any, keys []string) (string, error) {
	parts := make([]string, len(keys))
	for i, k := range keys {
		v, ok := row[k]
		if !ok || v == nil {
			return "", NewAPIError(http.StatusBadRequest, "MISSING_KEY_VALUE",
				"row is missing required key column %q", k)
		}
		parts[i] = canonicalScalarString(v)
	}
	b, _ := json.Marshal(parts)
	return string(b), nil
}

func cloneRow(r map[string]any) map[string]any {
	cp := make(map[string]any, len(r))
	for k, v := range r {
		cp[k] = v
	}
	return cp
}

func collectOrderedColumns(baseCols []string, rows ...[]map[string]any) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range baseCols {
		if c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	extra := map[string]bool{}
	for _, batch := range rows {
		for _, r := range batch {
			for k := range r {
				if k != "" && !seen[k] {
					extra[k] = true
				}
			}
		}
	}
	extraList := make([]string, 0, len(extra))
	for k := range extra {
		extraList = append(extraList, k)
	}
	sort.Strings(extraList)
	return append(out, extraList...)
}

// ComputeIcebergCoWMerge computes the Copy-on-Write merged dataset rows from existing target snapshot
// rows and incoming batch rows using mergeKeys[] and optional deleteWhen predicate.
func ComputeIcebergCoWMerge(
	existingCols []string,
	existingRows []map[string]any,
	incomingCols []string,
	incomingRows []map[string]any,
	mergeKeys []string,
	deleteWhen string,
) ([]map[string]any, []string, error) {
	if len(mergeKeys) == 0 {
		return nil, nil, NewAPIError(http.StatusBadRequest, "INVALID_MERGE_KEYS", "MERGE mode requires at least one mergeKey column")
	}
	if err := ValidateSafeDeleteWhen(deleteWhen); err != nil {
		return nil, nil, err
	}

	var order []string
	byKey := make(map[string]map[string]any, len(existingRows)+len(incomingRows))
	for _, r := range existingRows {
		k, err := compositeKey(r, mergeKeys)
		if err != nil {
			return nil, nil, err
		}
		if _, exists := byKey[k]; !exists {
			order = append(order, k)
		}
		byKey[k] = cloneRow(r)
	}

	for _, r := range incomingRows {
		k, err := compositeKey(r, mergeKeys)
		if err != nil {
			return nil, nil, err
		}
		shouldDelete, derr := EvalDeleteWhen(deleteWhen, r)
		if derr != nil {
			return nil, nil, derr
		}
		if shouldDelete {
			delete(byKey, k)
			continue
		}
		if _, exists := byKey[k]; !exists {
			order = append(order, k)
		}
		byKey[k] = cloneRow(r)
	}

	merged := make([]map[string]any, 0, len(byKey))
	for _, k := range order {
		if r, ok := byKey[k]; ok {
			merged = append(merged, r)
		}
	}
	baseCols := append(append([]string{}, existingCols...), incomingCols...)
	cols := collectOrderedColumns(baseCols, existingRows, incomingRows)
	return merged, cols, nil
}

func payloadHashExcluding(row map[string]any, exclude map[string]bool) string {
	keys := make([]string, 0, len(row))
	for k := range row {
		if exclude[k] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		v := row[k]
		if v == nil {
			continue
		}
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(canonicalScalarString(v)))
		h.Write([]byte{1})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func compareOrderValues(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}
	if fa, okA := toFloatOrder(a); okA {
		if fb, okB := toFloatOrder(b); okB {
			switch {
			case fa < fb:
				return -1
			case fa > fb:
				return 1
			default:
				return 0
			}
		}
	}
	sa := canonicalScalarString(a)
	sb := canonicalScalarString(b)
	if ta, errA := time.Parse(time.RFC3339Nano, sa); errA == nil {
		if tb, errB := time.Parse(time.RFC3339Nano, sb); errB == nil {
			switch {
			case ta.Before(tb):
				return -1
			case ta.After(tb):
				return 1
			default:
				return 0
			}
		}
	}
	return strings.Compare(sa, sb)
}

func toFloatOrder(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	default:
		return 0, false
	}
}

// ComputeIcebergCoWSCD2 computes Type-2 Slowly Changing Dimension history rows by comparing incoming
// rows (ordered by orderByColumn per businessKeys[]) against active rows in existingRows, closing
// changed active versions (_valid_to = batchTS, _is_current = false) and appending new active versions.
func ComputeIcebergCoWSCD2(
	existingCols []string,
	existingRows []map[string]any,
	incomingCols []string,
	incomingRows []map[string]any,
	businessKeys []string,
	orderByColumn string,
	batchTS time.Time,
) ([]map[string]any, []string, error) {
	if len(businessKeys) == 0 {
		return nil, nil, NewAPIError(http.StatusBadRequest, "INVALID_SCD2_KEYS", "SCD_TYPE_2 mode requires at least one businessKey column")
	}
	if batchTS.IsZero() {
		batchTS = time.Now().UTC()
	}
	batchTS = batchTS.UTC()
	batchTSStr := batchTS.Format(time.RFC3339Nano)

	exclude := map[string]bool{
		SCD2ValidFromColumn: true,
		SCD2ValidToColumn:   true,
		SCD2IsCurrentColumn: true,
	}
	for _, k := range businessKeys {
		exclude[k] = true
	}

	var closedHistory []map[string]any
	var activeOrder []string
	activeByKey := make(map[string]map[string]any)

	for _, r := range existingRows {
		cp := cloneRow(r)
		isCur := true
		if rawCur, exists := cp[SCD2IsCurrentColumn]; exists && rawCur != nil {
			isCur = isTruthyBool(rawCur)
		}
		if !isCur {
			closedHistory = append(closedHistory, cp)
			continue
		}
		k, err := compositeKey(cp, businessKeys)
		if err != nil {
			return nil, nil, err
		}
		if _, exists := activeByKey[k]; !exists {
			activeOrder = append(activeOrder, k)
		}
		activeByKey[k] = cp
	}

	// Group incoming rows by business key and optionally order by orderByColumn.
	type indexedRow struct {
		idx int
		row map[string]any
	}
	var incomingKeyOrder []string
	incomingGroups := map[string][]indexedRow{}
	for idx, r := range incomingRows {
		k, err := compositeKey(r, businessKeys)
		if err != nil {
			return nil, nil, err
		}
		if _, exists := incomingGroups[k]; !exists {
			incomingKeyOrder = append(incomingKeyOrder, k)
		}
		incomingGroups[k] = append(incomingGroups[k], indexedRow{idx: idx, row: cloneRow(r)})
	}

	orderCol := strings.TrimSpace(orderByColumn)
	for _, k := range incomingKeyOrder {
		grp := incomingGroups[k]
		if orderCol != "" && len(grp) > 1 {
			sort.SliceStable(grp, func(i, j int) bool {
				c := compareOrderValues(grp[i].row[orderCol], grp[j].row[orderCol])
				if c != 0 {
					return c < 0
				}
				return grp[i].idx < grp[j].idx
			})
		}
		for stepIdx, item := range grp {
			cand := item.row
			delete(cand, SCD2ValidFromColumn)
			delete(cand, SCD2ValidToColumn)
			delete(cand, SCD2IsCurrentColumn)
			candHash := payloadHashExcluding(cand, exclude)

			effTS := batchTSStr
			if len(grp) > 1 {
				effTS = batchTS.Add(time.Duration(stepIdx) * time.Millisecond).Format(time.RFC3339Nano)
			}

			cur, exists := activeByKey[k]
			if !exists {
				cand[SCD2ValidFromColumn] = effTS
				cand[SCD2ValidToColumn] = nil
				cand[SCD2IsCurrentColumn] = true
				activeOrder = append(activeOrder, k)
				activeByKey[k] = cand
				continue
			}
			curHash := payloadHashExcluding(cur, exclude)
			if curHash == candHash {
				// No attribute change -> preserve current active row as-is.
				continue
			}
			// Attribute changed -> close prior active version and insert new current version.
			closed := cloneRow(cur)
			closed[SCD2ValidToColumn] = effTS
			closed[SCD2IsCurrentColumn] = false
			closedHistory = append(closedHistory, closed)

			cand[SCD2ValidFromColumn] = effTS
			cand[SCD2ValidToColumn] = nil
			cand[SCD2IsCurrentColumn] = true
			activeByKey[k] = cand
		}
	}

	outRows := make([]map[string]any, 0, len(closedHistory)+len(activeByKey))
	outRows = append(outRows, closedHistory...)
	for _, k := range activeOrder {
		if r, ok := activeByKey[k]; ok {
			outRows = append(outRows, r)
		}
	}

	baseCols := append(append([]string{}, existingCols...), incomingCols...)
	baseCols = append(baseCols, SCD2ValidFromColumn, SCD2ValidToColumn, SCD2IsCurrentColumn)
	cols := collectOrderedColumns(baseCols, outRows)
	return outRows, cols, nil
}
