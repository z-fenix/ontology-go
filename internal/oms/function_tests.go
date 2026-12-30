package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/cel-go/cel"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// FunctionTestInvokeResult is the outcome of executing one FunctionType under a contract test case.
type FunctionTestInvokeResult struct {
	Output     any    `json:"output,omitempty"`
	ErrorCode  string `json:"errorCode,omitempty"`
	ErrorMsg   string `json:"errorMessage,omitempty"`
	DurationMs int64  `json:"durationMs"`
}

// FunctionTestInvoker executes one FunctionType for a declarative contract test case (FT010).
type FunctionTestInvoker func(ctx context.Context, ont *spec.CompiledOntology, branch string, ft *spec.FunctionType, tc *spec.FunctionTest) (FunctionTestInvokeResult, error)

// FunctionTestCaseResult reports the assertion verdict for one declarative functionTest.
type FunctionTestCaseResult struct {
	APIName       string `json:"apiName"`
	DisplayName   string `json:"displayName,omitempty"`
	FunctionType  string `json:"functionType"`
	Passed        bool   `json:"passed"`
	DurationMs    int64  `json:"durationMs"`
	MaxDurationMs int    `json:"maxDurationMs,omitempty"`
	ActualOutput  any    `json:"actualOutput,omitempty"`
	ActualError   string `json:"actualErrorCode,omitempty"`
	FailureReason string `json:"failureReason,omitempty"`
}

// FunctionTestSuiteResult aggregates execution verdicts across all matched functionTests.
type FunctionTestSuiteResult struct {
	Ontology string                   `json:"ontology"`
	Branch   string                   `json:"branch"`
	Total    int                      `json:"total"`
	Passed   int                      `json:"passed"`
	Failed   int                      `json:"failed"`
	Results  []FunctionTestCaseResult `json:"results"`
}

// SetFunctionTestInvoker registers a custom function test invoker (used in tests or alternate hosts).
func (s *Service) SetFunctionTestInvoker(fn FunctionTestInvoker) {
	s.functionTestInvoker = fn
}

// RunFunctionContractTests executes declared functionTests on ont (bound to branch runtimes) and
// verifies output equality, errorCode match, and maxDurationMs latency budgets.
func (s *Service) RunFunctionContractTests(
	ctx context.Context,
	ont *spec.CompiledOntology,
	branch string,
	onlyTests []string,
) (*FunctionTestSuiteResult, error) {
	if ont == nil {
		return nil, apperr.NotFound("compiled ontology not available")
	}
	if strings.TrimSpace(branch) == "" {
		branch = MainBranch
	}
	filter := map[string]bool{}
	for _, n := range onlyTests {
		if t := strings.TrimSpace(n); t != "" {
			filter[t] = true
		}
	}
	names := make([]string, 0, len(ont.FunctionTests))
	for name := range ont.FunctionTests {
		if len(filter) > 0 && !filter[name] {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	out := &FunctionTestSuiteResult{
		Ontology: ont.APIName,
		Branch:   branch,
		Results:  make([]FunctionTestCaseResult, 0, len(names)),
	}
	for _, name := range names {
		tc := ont.FunctionTests[name]
		if tc == nil {
			continue
		}
		ft := ont.FunctionTypes[tc.FunctionType]
		out.Total++
		if ft == nil {
			out.Failed++
			out.Results = append(out.Results, FunctionTestCaseResult{
				APIName:       tc.APIName,
				DisplayName:   tc.DisplayName,
				FunctionType:  tc.FunctionType,
				Passed:        false,
				FailureReason: fmt.Sprintf("target functionType %q not found", tc.FunctionType),
			})
			continue
		}
		invRes, invErr := s.invokeFunctionForTest(ctx, ont, branch, ft, tc)
		caseRes := FunctionTestCaseResult{
			APIName:       tc.APIName,
			DisplayName:   tc.DisplayName,
			FunctionType:  tc.FunctionType,
			DurationMs:    invRes.DurationMs,
			MaxDurationMs: tc.Expect.MaxDurationMs,
			ActualOutput:  invRes.Output,
			ActualError:   invRes.ErrorCode,
		}
		if invErr != nil && invRes.ErrorCode == "" {
			caseRes.Passed = false
			caseRes.FailureReason = invErr.Error()
		} else {
			caseRes.Passed, caseRes.FailureReason = evaluateFunctionTestExpectation(tc.Expect, invRes)
		}
		if caseRes.Passed {
			out.Passed++
		} else {
			out.Failed++
		}
		out.Results = append(out.Results, caseRes)
	}
	return out, nil
}

func evaluateFunctionTestExpectation(exp spec.FunctionTestExpect, got FunctionTestInvokeResult) (bool, string) {
	if exp.MaxDurationMs > 0 && got.DurationMs > int64(exp.MaxDurationMs) {
		return false, fmt.Sprintf("duration %dms exceeded maxDurationMs %dms", got.DurationMs, exp.MaxDurationMs)
	}
	if exp.ErrorCode != "" {
		if !strings.EqualFold(strings.TrimSpace(got.ErrorCode), strings.TrimSpace(exp.ErrorCode)) {
			return false, fmt.Sprintf("expected errorCode %q, got errorCode=%q output=%v", exp.ErrorCode, got.ErrorCode, got.Output)
		}
		return true, ""
	}
	if got.ErrorCode != "" {
		return false, fmt.Sprintf("unexpected error %s: %s", got.ErrorCode, got.ErrorMsg)
	}
	if !canonicalJSONEqual(exp.Output, got.Output) {
		expJSON, _ := json.Marshal(exp.Output)
		gotJSON, _ := json.Marshal(got.Output)
		return false, fmt.Sprintf("output mismatch: want %s, got %s", string(expJSON), string(gotJSON))
	}
	return true, ""
}

func canonicalJSONEqual(a, b any) bool {
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return reflect.DeepEqual(a, b)
	}
	var av, bv any
	if err := json.Unmarshal(ab, &av); err != nil {
		return bytes.Equal(ab, bb)
	}
	if err := json.Unmarshal(bb, &bv); err != nil {
		return bytes.Equal(ab, bb)
	}
	return reflect.DeepEqual(av, bv)
}

func (s *Service) invokeFunctionForTest(
	ctx context.Context,
	ont *spec.CompiledOntology,
	branch string,
	ft *spec.FunctionType,
	tc *spec.FunctionTest,
) (FunctionTestInvokeResult, error) {
	if s != nil && s.functionTestInvoker != nil {
		return s.functionTestInvoker(ctx, ont, branch, ft, tc)
	}
	started := time.Now()

	// 1. Declarative CEL expression FunctionType runs directly in-process with zero external network I/O.
	if strings.TrimSpace(ft.Expression) != "" {
		val, err := evalCELFunctionForTest(ft, tc)
		dur := time.Since(started).Milliseconds()
		if err != nil {
			return FunctionTestInvokeResult{ErrorCode: "EXPRESSION_ERROR", ErrorMsg: err.Error(), DurationMs: dur}, nil
		}
		return FunctionTestInvokeResult{Output: val, DurationMs: dur}, nil
	}

	// 2. External or hosted runtime FunctionType: resolve branch-bound runtime URL and invoke with ephemeral mock callback.
	rtName := strings.TrimSpace(ft.Function.Runtime)
	if rtName == "" {
		return FunctionTestInvokeResult{ErrorCode: "RUNTIME_NOT_CONFIGURED", ErrorMsg: "functionType has no runtime configured", DurationMs: time.Since(started).Milliseconds()}, nil
	}
	var baseURL string
	var timeoutMs = 10000
	if s != nil && s.store != nil {
		bctx := tenant.WithBranch(ctx, branch)
		if runtimes, err := s.store.ListRuntimes(bctx, ont.APIName); err == nil {
			for _, rt := range runtimes {
				if rt.RuntimeName == rtName && strings.EqualFold(rt.Status, "ACTIVE") {
					baseURL = strings.TrimRight(strings.TrimSpace(rt.BaseURL), "/")
					if rt.TimeoutMs > 0 {
						timeoutMs = rt.TimeoutMs
					}
					break
				}
			}
		}
	}
	if baseURL == "" {
		return FunctionTestInvokeResult{
			ErrorCode:  "RUNTIME_UNAVAILABLE",
			ErrorMsg:   fmt.Sprintf("active runtime %q not found on branch %q", rtName, branch),
			DurationMs: time.Since(started).Milliseconds(),
		}, nil
	}

	var callbackURL string
	if len(tc.MockObjects) > 0 {
		mockSrv := newMockObjectsCallbackServer(ont, tc.MockObjects)
		defer mockSrv.Close()
		callbackURL = mockSrv.URL
	}

	reqBody, _ := json.Marshal(map[string]any{
		"ontology":    ont.APIName,
		"branch":      branch,
		"function":    ft.APIName,
		"ref":         ft.Function.Ref,
		"parameters":  tc.Inputs,
		"callbackUrl": callbackURL,
		"mockObjects": tc.MockObjects,
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/invoke", bytes.NewReader(reqBody))
	if err != nil {
		return FunctionTestInvokeResult{ErrorCode: "REQUEST_ERROR", ErrorMsg: err.Error(), DurationMs: time.Since(started).Milliseconds()}, nil
	}
	httpReq.Header.Set("Content-Type", "application/json")
	cli := &http.Client{Timeout: time.Duration(timeoutMs) * time.Millisecond}
	resp, err := cli.Do(httpReq)
	dur := time.Since(started).Milliseconds()
	if err != nil {
		return FunctionTestInvokeResult{ErrorCode: "RUNTIME_UNREACHABLE", ErrorMsg: err.Error(), DurationMs: dur}, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var parsed struct {
		Output    any    `json:"output"`
		Result    any    `json:"result"`
		ErrorCode string `json:"errorCode"`
		Code      string `json:"code"`
		Message   string `json:"message"`
	}
	_ = json.Unmarshal(raw, &parsed)
	if resp.StatusCode >= 400 || parsed.ErrorCode != "" || parsed.Code != "" {
		code := parsed.ErrorCode
		if code == "" {
			code = parsed.Code
		}
		if code == "" {
			code = fmt.Sprintf("HTTP_%d", resp.StatusCode)
		}
		return FunctionTestInvokeResult{ErrorCode: code, ErrorMsg: parsed.Message, DurationMs: dur}, nil
	}
	outVal := parsed.Output
	if outVal == nil && parsed.Result != nil {
		outVal = parsed.Result
	}
	return FunctionTestInvokeResult{Output: outVal, DurationMs: dur}, nil
}

func evalCELFunctionForTest(ft *spec.FunctionType, tc *spec.FunctionTest) (any, error) {
	opts := make([]cel.EnvOption, 0, len(ft.Parameters)+2)
	vars := make(map[string]any, len(ft.Parameters)+2)
	for pName, param := range ft.Parameters {
		opts = append(opts, cel.Variable(pName, cel.DynType))
		val := tc.Inputs[pName]
		if val == nil && param.Default != nil {
			val = param.Default
		}
		// Resolve objectRef<T> PK against mockObjects if present so CEL can read object properties directly.
		if param.Type.ObjectType != "" {
			if pkStr, ok := val.(string); ok {
				for _, m := range tc.MockObjects[param.Type.ObjectType] {
					if fmt.Sprint(m["pk"]) == pkStr || hasMatchingValue(m, pkStr) {
						val = m
						break
					}
				}
			}
		}
		vars[pName] = coerceCELParamValue(param.Type, val)
	}
	opts = append(opts, cel.Variable("mockObjects", cel.MapType(cel.StringType, cel.DynType)))
	vars["mockObjects"] = tc.MockObjects
	env, err := cel.NewEnv(opts...)
	if err != nil {
		return nil, err
	}
	ast, iss := env.Compile(ft.Expression)
	if iss.Err() != nil {
		return nil, iss.Err()
	}
	prg, err := env.Program(ast)
	if err != nil {
		return nil, err
	}
	out, _, err := prg.Eval(vars)
	if err != nil {
		return nil, err
	}
	return out.Value(), nil
}

func coerceCELParamValue(tr spec.FunctionDataType, val any) any {
	if val == nil {
		return nil
	}
	switch tr.Value.Base {
	case spec.TInteger, spec.TLong:
		switch v := val.(type) {
		case int:
			return int64(v)
		case int32:
			return int64(v)
		case int64:
			return v
		case float64:
			return int64(v)
		case float32:
			return int64(v)
		case json.Number:
			if n, err := v.Int64(); err == nil {
				return n
			}
		}
	case spec.TDouble, spec.TDecimal:
		switch v := val.(type) {
		case int:
			return float64(v)
		case int32:
			return float64(v)
		case int64:
			return float64(v)
		case float32:
			return float64(v)
		case float64:
			return v
		case json.Number:
			if f, err := v.Float64(); err == nil {
				return f
			}
		}
	}
	return val
}

func hasMatchingValue(m map[string]any, pk string) bool {
	for _, v := range m {
		if fmt.Sprint(v) == pk {
			return true
		}
	}
	return false
}

func newMockObjectsCallbackServer(ont *spec.CompiledOntology, mocks map[string][]map[string]any) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/ontologies/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		// /api/v1/ontologies/{ont}/objects/{type}/{pk} or /search
		if len(parts) >= 7 && parts[4] == "objects" {
			otName := parts[5]
			tail := parts[6]
			rows := mocks[otName]
			pkProp := "id"
			if ont != nil && ont.ObjectTypes[otName] != nil {
				pkProp = ont.ObjectTypes[otName].PrimaryKey
			}
			if tail == "search" {
				data := make([]map[string]any, 0, len(rows))
				for _, row := range rows {
					data = append(data, map[string]any{
						"__apiName":    otName,
						"__primaryKey": fmt.Sprint(row[pkProp]),
						"properties":   row,
					})
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "totalCount": len(data)})
				return
			}
			for _, row := range rows {
				if fmt.Sprint(row[pkProp]) == tail {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"__apiName":    otName,
						"__primaryKey": tail,
						"properties":   row,
					})
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	return httptest.NewServer(mux)
}

func (h *Handler) runFunctionContractTests(w http.ResponseWriter, r *http.Request) {
	ontName := chi.URLParam(r, "ont")
	var req struct {
		Branch string   `json:"branch,omitempty"`
		Tests  []string `json:"tests,omitempty"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		branch = requestBranch(r)
	}
	var ont *spec.CompiledOntology
	var err error
	if branch != "" && branch != MainBranch {
		ont, err = h.svc.GetBranchCompiled(r.Context(), ontName, branch)
	} else {
		branch = MainBranch
		ont, err = h.svc.store.GetActiveCompiled(r.Context(), ontName)
	}
	if err != nil || ont == nil {
		httpx.WriteError(w, r, errOrNotFound(err, ontName))
		return
	}
	res, err := h.svc.RunFunctionContractTests(r.Context(), ont, branch, req.Tests)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (s *Service) evaluateFunctionContractTestsGate(
	ctx context.Context,
	ontology, branch string,
	prot *BranchProtection,
	branchOnt *spec.CompiledOntology,
) (ProposalCheck, string) {
	mode := FunctionTestGateOff
	if prot != nil && strings.TrimSpace(prot.FunctionTestGateMode) != "" {
		mode = strings.ToUpper(strings.TrimSpace(prot.FunctionTestGateMode))
	}
	if mode == FunctionTestGateOff {
		return ProposalCheck{
			Name:    "function_contract_tests",
			Status:  CheckPass,
			Summary: "Managed function contract test gate is OFF",
			Details: map[string]any{"mode": mode},
		}, ""
	}
	if branchOnt == nil || len(branchOnt.FunctionTests) == 0 {
		return ProposalCheck{
			Name:    "function_contract_tests",
			Status:  CheckPass,
			Summary: "No functionTests declared on branch",
			Details: map[string]any{"mode": mode, "total": 0},
		}, ""
	}
	res, err := s.RunFunctionContractTests(ctx, branchOnt, branch, nil)
	if err != nil {
		status := CheckWarn
		block := ""
		if mode == FunctionTestGateBlock {
			status = CheckFail
			block = "function_contract_tests_failed"
		}
		return ProposalCheck{
			Name:    "function_contract_tests",
			Status:  status,
			Summary: fmt.Sprintf("Failed to run function contract tests: %v", err),
			Details: map[string]any{"mode": mode, "error": err.Error()},
		}, block
	}
	if res.Failed > 0 {
		status := CheckWarn
		block := ""
		if mode == FunctionTestGateBlock {
			status = CheckFail
			block = "function_contract_tests_failed"
		}
		return ProposalCheck{
			Name:    "function_contract_tests",
			Status:  status,
			Summary: fmt.Sprintf("%d / %d function contract test(s) failed (mode=%s)", res.Failed, res.Total, mode),
			Details: map[string]any{
				"mode":    mode,
				"total":   res.Total,
				"passed":  res.Passed,
				"failed":  res.Failed,
				"results": res.Results,
			},
		}, block
	}
	return ProposalCheck{
		Name:    "function_contract_tests",
		Status:  CheckPass,
		Summary: fmt.Sprintf("All %d function contract test(s) passed (mode=%s)", res.Total, mode),
		Details: map[string]any{
			"mode":    mode,
			"total":   res.Total,
			"passed":  res.Passed,
			"failed":  0,
			"results": res.Results,
		},
	}, ""
}
