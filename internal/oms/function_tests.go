package oms

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// FunctionTestInvokeResult is the outcome of executing one FunctionType under a contract test case.
type FunctionTestInvokeResult struct {
	Output       any            `json:"output,omitempty"`
	BlockOutputs map[string]any `json:"blockOutputs,omitempty"`
	ErrorCode    string         `json:"errorCode,omitempty"`
	ErrorMsg     string         `json:"errorMessage,omitempty"`
	DurationMs   int64          `json:"durationMs"`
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
		caseRes := s.runFunctionTest(ctx, ont, branch, ft, tc)
		if caseRes.Passed {
			out.Passed++
		} else {
			out.Failed++
		}
		out.Results = append(out.Results, caseRes)
	}
	return out, nil
}

func principalForFunctionTest(ctx context.Context, tc *spec.FunctionTest) action.QueryActor {
	caller := action.QueryActor{
		ID:    functionTestCaller,
		OrgID: tenant.OrgFrom(ctx),
		Kind:  "USER",
	}
	if tc == nil || tc.AsPrincipal == nil {
		return caller
	}
	ap := tc.AsPrincipal
	caller.ID = cmp.Or(strings.TrimSpace(ap.ID), functionTestCaller)
	caller.Kind = cmp.Or(strings.ToUpper(strings.TrimSpace(ap.Kind)), "USER")
	caller.Groups = append([]string(nil), ap.Groups...)
	caller.Roles = append([]string(nil), ap.Roles...)
	caller.Markings = append([]string(nil), ap.Markings...)
	caller.Clearance = strings.ToUpper(strings.TrimSpace(ap.Clearance))
	caller.Email = strings.TrimSpace(ap.Email)
	caller.Department = strings.TrimSpace(ap.Department)
	if len(ap.Attributes) > 0 {
		caller.Attributes = make(map[string]any, len(ap.Attributes))
		for k, v := range ap.Attributes {
			caller.Attributes[k] = v
		}
	}
	var purposes []string
	if strings.TrimSpace(ap.Purpose) != "" {
		purposes = append(purposes, strings.TrimSpace(ap.Purpose))
	}
	purposes = append(purposes, ap.Purposes...)
	purposes = authz.NormalizePurposes(purposes)
	if len(purposes) > 0 {
		caller.Purpose = purposes[0]
		caller.AuthorizedPurposes = purposes
		caller.RequestedPurpose = strings.Join(purposes, ",")
	}
	return caller
}

func (s *Service) runFunctionTest(ctx context.Context, ont *spec.CompiledOntology, branch string, ft *spec.FunctionType, tc *spec.FunctionTest) FunctionTestCaseResult {
	res := FunctionTestCaseResult{
		APIName:       tc.APIName,
		DisplayName:   tc.DisplayName,
		FunctionType:  tc.FunctionType,
		MaxDurationMs: tc.Expect.MaxDurationMs,
	}
	caller := principalForFunctionTest(ctx, tc)
	mocks, err := newMockObjectsWithPrincipal(ont, tc.MockObjects, tc.MockLinks, caller)
	if err != nil {
		res.FailureReason = err.Error()
		return res
	}
	expect := tc.Expect
	if expect.ErrorCode == "" && expect.Output != nil {
		// Written the way that callers get it: a decimal as text, for example.
		if expect.Output, err = action.CheckFunctionOutput(ctx, ont, ft, yamlDate(ft.Output.Type.Value.Base, expect.Output), mocks); err != nil {
			res.FailureReason = "expect.output does not match the output that the function declares: " + apperr.As(err).Message
			return res
		}
	}
	got, err := s.invokeFunctionForTest(ctx, ont, branch, ft, tc, caller, mocks)
	res.DurationMs, res.ActualOutput, res.ActualError = got.DurationMs, got.Output, got.ErrorCode
	if err != nil && got.ErrorCode == "" {
		res.FailureReason = err.Error()
		return res
	}
	res.Passed, res.FailureReason = evaluateFunctionTestExpectation(expect, got)
	return res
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
	if len(exp.BlockOutputs) > 0 {
		for bid, wantVal := range exp.BlockOutputs {
			gotVal, ok := got.BlockOutputs[bid]
			if !ok {
				return false, fmt.Sprintf("missing expected blockOutputs[%q]", bid)
			}
			if !canonicalJSONEqual(wantVal, gotVal) {
				expJSON, _ := json.Marshal(wantVal)
				gotJSON, _ := json.Marshal(gotVal)
				return false, fmt.Sprintf("blockOutputs[%q] mismatch: want %s, got %s", bid, string(expJSON), string(gotJSON))
			}
		}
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

// functionTestCaller is the default principal for contract tests when asPrincipal is omitted.
const functionTestCaller = "function-contract-test"

// invokeFunctionForTest calls ft as query-service does for a caller, using the test's mockObjects,
// mockLinks, and asPrincipal (or mockLlmOutput / replayFixtures for kind: llm functions) with zero
// side effects and zero external API cost.
func (s *Service) invokeFunctionForTest(
	ctx context.Context,
	ont *spec.CompiledOntology,
	branch string,
	ft *spec.FunctionType,
	tc *spec.FunctionTest,
	caller action.QueryActor,
	mocks *mockObjects,
) (FunctionTestInvokeResult, error) {
	if s.functionTestInvoker != nil {
		return s.functionTestInvoker(ctx, ont, branch, ft, tc)
	}
	given := make(map[string]any, len(tc.Inputs))
	for name, v := range tc.Inputs {
		if p := ft.Parameters[name]; p != nil && p.Type.Kind == spec.FKindValue {
			v = yamlDate(p.Type.Value.Base, v)
		}
		given[name] = v
	}

	if ft.IsLLM() {
		started := time.Now()
		output, blockOuts, err := callLLMFunctionForTest(ctx, ont, ft, tc, given, mocks)
		res := FunctionTestInvokeResult{Output: output, BlockOutputs: blockOuts, DurationMs: time.Since(started).Milliseconds()}
		var failure *apperr.Error
		if errors.As(err, &failure) {
			res.ErrorCode, res.ErrorMsg = failure.Code, failure.Message
		}
		return res, err
	}

	var rt *action.RemoteRuntime
	if ft.Expression == "" {
		if s.functionTestRuntimes == nil {
			return FunctionTestInvokeResult{}, errors.New("this service has no access to function runtimes")
		}
		var err error
		if rt, err = s.functionTestRuntimes.runtime(ctx, ont.APIName, branch, ft.Function.Runtime); err != nil {
			return FunctionTestInvokeResult{}, err
		}
	}

	started := time.Now()
	output, err := callFunctionForTest(ctx, ont, ft, rt, caller, given, mocks)
	res := FunctionTestInvokeResult{Output: output, DurationMs: time.Since(started).Milliseconds()}
	var failure *apperr.Error
	if errors.As(err, &failure) {
		res.ErrorCode, res.ErrorMsg = failure.Code, failure.Message
	}
	return res, err
}

var rePromptPlaceholder = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}`)

func callLLMFunctionForTest(ctx context.Context, ont *spec.CompiledOntology, ft *spec.FunctionType, tc *spec.FunctionTest, given map[string]any, mocks *mockObjects) (any, map[string]any, error) {
	in, err := action.ResolveFunctionInputs(ctx, ont, ft, given, mocks)
	if err != nil {
		return nil, nil, err
	}
	if ft.LLM != nil && len(ft.LLM.Blocks) > 0 {
		return callBlockLLMFunctionForTest(ctx, ont, ft, tc, in, mocks)
	}
	var mockOut any
	hasMock := tc.HasMockLLMOutput || tc.MockLLMOutput != nil
	if hasMock {
		mockOut = tc.MockLLMOutput
	} else if ft.LLM != nil {
		if fx, ok := matchContractReplayFixture(ft.LLM.ReplayFixtures, in.Params); ok {
			mockOut = fx.Output
			hasMock = true
		}
	}
	if !hasMock {
		return nil, nil, fmt.Errorf("functionType %s calls a language model and requires mockLlmOutput (or a matching llm.replayFixtures entry) for contract tests", ft.APIName)
	}
	// Verify prompt template placeholders bind to declared parameters or known built-in vars.
	if ft.LLM != nil && strings.TrimSpace(ft.LLM.Prompt.Template) != "" {
		for _, m := range rePromptPlaceholder.FindAllStringSubmatch(ft.LLM.Prompt.Template, -1) {
			root := strings.SplitN(m[1], ".", 2)[0]
			if root == "context" || root == "ontology" || root == "caller" {
				continue
			}
			if _, ok := ft.Parameters[root]; !ok {
				return nil, nil, apperr.New(http.StatusUnprocessableEntity, "PROMPT_TEMPLATE_INVALID",
					"prompt template references undeclared variable %q", m[1])
			}
		}
	}
	// Validate explicit JSON Schema output constraint when declared on llm.outputSchema.
	if ft.LLM != nil && len(ft.LLM.OutputSchema) > 0 {
		if err := validateContractJSONSchema(ft.LLM.OutputSchema, mockOut); err != nil {
			return nil, nil, apperr.New(http.StatusBadGateway, "FUNCTION_INVALID_OUTPUT",
				"mockLlmOutput violates llm.outputSchema of %s: %v", ft.APIName, err)
		}
	}
	checked, err := action.CheckFunctionOutput(ctx, ont, ft, yamlDate(ft.Output.Type.Value.Base, mockOut), mocks)
	return checked, nil, err
}

func callBlockLLMFunctionForTest(
	ctx context.Context,
	ont *spec.CompiledOntology,
	ft *spec.FunctionType,
	tc *spec.FunctionTest,
	in *action.FunctionInputs,
	mocks *mockObjects,
) (any, map[string]any, error) {
	ordered, err := spec.TopologicalOrderLogicBlocks(ft.LLM.Blocks)
	if err != nil {
		return nil, nil, apperr.New(http.StatusUnprocessableEntity, "LOGIC_BLOCK_CYCLE", "%v", err)
	}
	resultBlockID := ft.LLM.EffectiveResultBlockID()
	fx, hasFx := matchContractReplayFixture(ft.LLM.ReplayFixtures, in.Params)

	paramsCtx := map[string]any{}
	for k, v := range in.Params {
		paramsCtx[k] = v
	}
	for k, obj := range in.Objects {
		if obj != nil {
			paramsCtx[k] = obj
		}
	}
	blockOuts := make(map[string]any, len(ordered))

	for _, blk := range ordered {
		if tc.MockBlockOutputs != nil {
			if mv, ok := tc.MockBlockOutputs[blk.ID]; ok {
				blockOuts[blk.ID] = mv
				continue
			}
		}
		if hasFx && fx.BlockOutputs != nil {
			if fv, ok := fx.BlockOutputs[blk.ID]; ok {
				blockOuts[blk.ID] = fv
				continue
			}
		}
		switch blk.Kind {
		case spec.LogicBlockQueryObjects:
			targetOT := blk.ObjectType
			if targetOT == "" {
				targetOT = blk.InterfaceType
			}
			limit := blk.Limit
			if limit <= 0 {
				limit = 50
			}
			var where *objstore.Where
			if len(blk.Where) > 0 {
				if rawW, merr := json.Marshal(blk.Where); merr == nil {
					var w objstore.Where
					if uerr := json.Unmarshal(rawW, &w); uerr == nil {
						where = &w
					}
				}
			}
			objs, qerr := mocks.search(targetOT, where, nil)
			if qerr != nil {
				return nil, blockOuts, qerr
			}
			if len(objs) > limit {
				objs = objs[:limit]
			}
			rows := make([]any, 0, len(objs))
			for _, o := range objs {
				row := make(map[string]any, len(o.Props)+1)
				for k, v := range o.Props {
					row[k] = v
				}
				row["_pk"] = o.Ref.PK
				rows = append(rows, row)
			}
			blockOuts[blk.ID] = rows
		case spec.LogicBlockCELCompute:
			val, cerr := expr.EvalLogicBlockExpr(blk.Expression, paramsCtx, blockOuts)
			if cerr != nil {
				return nil, blockOuts, apperr.New(http.StatusUnprocessableEntity, "LOGIC_BLOCK_CEL_ERROR", "block %s: %v", blk.ID, cerr)
			}
			blockOuts[blk.ID] = val
		case spec.LogicBlockConditional:
			cond, cerr := expr.EvalLogicBlockBool(blk.Condition, paramsCtx, blockOuts)
			if cerr != nil {
				return nil, blockOuts, apperr.New(http.StatusUnprocessableEntity, "LOGIC_BLOCK_CONDITION_ERROR", "block %s: %v", blk.ID, cerr)
			}
			if cond {
				blockOuts[blk.ID] = blk.Then
			} else {
				blockOuts[blk.ID] = blk.Else
			}
		case spec.LogicBlockCallFunction:
			return nil, blockOuts, fmt.Errorf("call_function block %q requires mockBlockOutputs[%q] in contract test %q", blk.ID, blk.ID, tc.APIName)
		case spec.LogicBlockLLMStructured:
			if blk.ID == resultBlockID && (tc.HasMockLLMOutput || tc.MockLLMOutput != nil) {
				blockOuts[blk.ID] = tc.MockLLMOutput
			} else if blk.ID == resultBlockID && hasFx && fx.Output != nil {
				blockOuts[blk.ID] = fx.Output
			} else {
				return nil, blockOuts, fmt.Errorf("llm_structured block %q requires mockBlockOutputs[%q] or mockLlmOutput in contract test %q", blk.ID, blk.ID, tc.APIName)
			}
		}
	}

	rawOut := blockOuts[resultBlockID]
	if len(ft.LLM.OutputSchema) > 0 {
		if err := validateContractJSONSchema(ft.LLM.OutputSchema, rawOut); err != nil {
			return nil, blockOuts, apperr.New(http.StatusBadGateway, "FUNCTION_INVALID_OUTPUT",
				"block output violates llm.outputSchema of %s: %v", ft.APIName, err)
		}
	}
	checked, err := action.CheckFunctionOutput(ctx, ont, ft, yamlDate(ft.Output.Type.Value.Base, rawOut), mocks)
	return checked, blockOuts, err
}

func matchContractReplayFixture(fixtures []spec.LLMReplayFixture, params map[string]any) (spec.LLMReplayFixture, bool) {
	for _, fx := range fixtures {
		if len(fx.Match) == 0 {
			return fx, true
		}
		matched := true
		for k, want := range fx.Match {
			if !canonicalJSONEqual(params[k], want) {
				matched = false
				break
			}
		}
		if matched {
			return fx, true
		}
	}
	return spec.LLMReplayFixture{}, false
}

func validateContractJSONSchema(schemaDoc map[string]any, value any) error {
	rawSchema, err := json.Marshal(schemaDoc)
	if err != nil {
		return err
	}
	var schemaInst any
	if err := json.Unmarshal(rawSchema, &schemaInst); err != nil {
		return err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("contract://output.schema.json", schemaInst); err != nil {
		return err
	}
	s, err := c.Compile("contract://output.schema.json")
	if err != nil {
		return err
	}
	rawVal, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var valInst any
	if err := json.Unmarshal(rawVal, &valInst); err != nil {
		return err
	}
	return s.Validate(valInst)
}

func callFunctionForTest(ctx context.Context, ont *spec.CompiledOntology, ft *spec.FunctionType, rt *action.RemoteRuntime, caller action.QueryActor, given map[string]any, mocks *mockObjects) (any, error) {
	in, err := action.ResolveFunctionInputs(ctx, ont, ft, given, mocks)
	if err != nil {
		return nil, err
	}
	var raw any
	if rt == nil {
		raw, err = action.EvalFunctionExpression(ft, in, caller)
	} else {
		raw, err = rt.CallQuery(context.WithValue(ctx, mockObjectsCtxKey{}, mocks), ont, ft.Function.Ref, action.QueryInvokeInput{
			Ontology: ont.APIName, Actor: caller, Params: in.Params, Objects: in.Objects, Lists: in.Lists, ObjectSets: in.ObjectSets,
			Reader: mocks, AllowedWebhooks: ft.AllowedWebhooks()})
	}
	if err != nil {
		return nil, err
	}
	return action.CheckFunctionOutput(ctx, ont, ft, raw, mocks)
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
