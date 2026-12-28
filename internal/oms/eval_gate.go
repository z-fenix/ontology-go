package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/codegen"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// EvalSuiteSummary describes one registered AIP evaluation suite returned by agent-service.
type EvalSuiteSummary struct {
	ID            string `json:"id"`
	Ontology      string `json:"ontology"`
	Name          string `json:"name"`
	TargetKind    string `json:"targetKind"` // AIP_LOGIC | AGENT_TYPE
	TargetName    string `json:"targetName"`
	PromptVersion string `json:"promptVersion,omitempty"`
}

// EvalSuiteGateRun summarizes one AIP evaluation suite execution during a proposal pre-merge gate.
type EvalSuiteGateRun struct {
	SuiteID      string  `json:"suiteId"`
	SuiteName    string  `json:"suiteName"`
	TargetKind   string  `json:"targetKind"`
	TargetName   string  `json:"targetName"`
	ProviderMode string  `json:"providerMode"`
	Status       string  `json:"status"` // PASSED | FAILED
	TotalCases   int     `json:"totalCases"`
	PassedCases  int     `json:"passedCases"`
	PassRate     float64 `json:"passRate"`
	AvgScore     float64 `json:"avgScore"`
	ErrorCode    string  `json:"errorCode,omitempty"`
	ErrorMessage string  `json:"errorMessage,omitempty"`
}

// EvalGateRunner abstracts invoking agent-service eval suites for proposal pre-merge regression gates.
type EvalGateRunner interface {
	ListSuites(ctx context.Context, ontology string) ([]EvalSuiteSummary, error)
	RunSuite(ctx context.Context, ontology, branch string, suite EvalSuiteSummary, mode string) (*EvalSuiteGateRun, error)
}

// SetEvalGateRunner injects a custom EvalGateRunner (primarily used in tests).
func (s *Service) SetEvalGateRunner(r EvalGateRunner) {
	s.evalGate = r
}

type evalGateAuthCtxKey struct{}

type evalGateAuth struct {
	AuthHeader string
	Principal  auth.Principal
}

func withEvalGateAuth(ctx context.Context, r *http.Request) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, evalGateAuthCtxKey{}, evalGateAuth{
		AuthHeader: strings.TrimSpace(r.Header.Get("Authorization")),
		Principal:  principalFrom(r),
	})
}

func evalGateAuthFrom(ctx context.Context) evalGateAuth {
	if ctx == nil {
		return evalGateAuth{}
	}
	v, _ := ctx.Value(evalGateAuthCtxKey{}).(evalGateAuth)
	return v
}

type httpEvalGateRunner struct {
	baseURL string
	client  *http.Client
}

func (g *httpEvalGateRunner) applyHeaders(ctx context.Context, req *http.Request, branch string) {
	req.Header.Set(tenant.OrgHeader, tenant.OrgFrom(ctx))
	if branch != "" && branch != MainBranch {
		req.Header.Set(tenant.BranchHeader, branch)
	}
	authInfo := evalGateAuthFrom(ctx)
	if authInfo.AuthHeader != "" {
		req.Header.Set("Authorization", authInfo.AuthHeader)
		return
	}
	actorID := authInfo.Principal.ID
	if actorID == "" {
		actorID = "oms-eval-gate"
	}
	req.Header.Set("X-Actor", actorID)
	if len(authInfo.Principal.Groups) > 0 {
		req.Header.Set("X-Actor-Groups", strings.Join(authInfo.Principal.Groups, ","))
	} else {
		req.Header.Set("X-Actor-Groups", "sys_admin")
	}
	if len(authInfo.Principal.Roles) > 0 {
		req.Header.Set("X-Actor-Roles", strings.Join(authInfo.Principal.Roles, ","))
	}
	if authInfo.Principal.Clearance != "" {
		req.Header.Set("X-Actor-Clearance", authInfo.Principal.Clearance)
	}
	if len(authInfo.Principal.Markings) > 0 {
		req.Header.Set("X-Actor-Markings", strings.Join(authInfo.Principal.Markings, ","))
	}
}

func (g *httpEvalGateRunner) ListSuites(ctx context.Context, ontology string) ([]EvalSuiteSummary, error) {
	endpoint := fmt.Sprintf("%s/api/v1/agent/evals/suites?ontology=%s", g.baseURL, url.QueryEscape(ontology))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	g.applyHeaders(ctx, req, "")
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "AGENT_EVAL_UNAVAILABLE", "list eval suites from agent-service failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return nil, decodeAgentEvalError(resp.StatusCode, body)
	}
	var out struct {
		Suites []EvalSuiteSummary `json:"suites"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out.Suites, nil
}

func (g *httpEvalGateRunner) RunSuite(ctx context.Context, ontology, branch string, suite EvalSuiteSummary, mode string) (*EvalSuiteGateRun, error) {
	payload, err := json.Marshal(map[string]any{
		"suiteId":      suite.ID,
		"suiteName":    suite.Name,
		"ontology":     ontology,
		"branch":       branch,
		"providerMode": mode,
		"judgeMode":    mode,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.baseURL+"/api/v1/agent/evals/run", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AI-Provider-Mode", mode)
	g.applyHeaders(ctx, req, branch)
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "AGENT_EVAL_UNAVAILABLE", "run eval suite on agent-service failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return nil, decodeAgentEvalError(resp.StatusCode, body)
	}
	var raw struct {
		SuiteID      string  `json:"suiteId"`
		SuiteName    string  `json:"suiteName"`
		TargetName   string  `json:"targetName"`
		ProviderMode string  `json:"providerMode"`
		Status       string  `json:"status"`
		TotalCases   int     `json:"totalCases"`
		PassedCases  int     `json:"passedCases"`
		PassRate     float64 `json:"passRate"`
		AvgScore     float64 `json:"avgScore"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	return &EvalSuiteGateRun{
		SuiteID:      firstNonEmpty(raw.SuiteID, suite.ID),
		SuiteName:    firstNonEmpty(raw.SuiteName, suite.Name),
		TargetKind:   firstNonEmpty(suite.TargetKind, "AIP_LOGIC"),
		TargetName:   firstNonEmpty(raw.TargetName, suite.TargetName),
		ProviderMode: firstNonEmpty(raw.ProviderMode, mode),
		Status:       raw.Status,
		TotalCases:   raw.TotalCases,
		PassedCases:  raw.PassedCases,
		PassRate:     raw.PassRate,
		AvgScore:     raw.AvgScore,
	}, nil
}

func decodeAgentEvalError(status int, body []byte) error {
	var doc struct {
		ErrorCode string `json:"errorCode"`
		Message   string `json:"message"`
	}
	_ = json.Unmarshal(body, &doc)
	code := strings.TrimSpace(doc.ErrorCode)
	msg := strings.TrimSpace(doc.Message)
	if msg == "" {
		msg = strings.TrimSpace(string(body))
	}
	if code == "LLM_PROVIDER_NOT_CONFIGURED" || status == http.StatusServiceUnavailable && strings.Contains(msg, "LLM_PROVIDER_NOT_CONFIGURED") {
		return apperr.New(http.StatusServiceUnavailable, "LLM_PROVIDER_NOT_CONFIGURED", "%s", firstNonEmpty(msg, "no live LLM provider is configured"))
	}
	if code == "" {
		code = "AGENT_EVAL_UNAVAILABLE"
	}
	return apperr.New(status, code, "%s", firstNonEmpty(msg, "agent-service evaluation failed"))
}

// detectModifiedAIPTargets returns the sorted sets of LLM FunctionType names and AgentType names
// added or modified between mainOnt and branchOnt.
func detectModifiedAIPTargets(mainOnt, branchOnt *spec.CompiledOntology) (modifiedLogic map[string]bool, modifiedAgents map[string]bool) {
	modifiedLogic = map[string]bool{}
	modifiedAgents = map[string]bool{}
	if branchOnt == nil {
		return modifiedLogic, modifiedAgents
	}
	for name, bft := range branchOnt.FunctionTypes {
		if bft == nil || !bft.IsLLM() {
			continue
		}
		var mft *spec.FunctionType
		if mainOnt != nil {
			mft = mainOnt.FunctionTypes[name]
		}
		if mft == nil || !reflect.DeepEqual(normalizeFunctionForDiff(mft), normalizeFunctionForDiff(bft)) {
			modifiedLogic[name] = true
		}
	}
	for name, bag := range branchOnt.AgentTypes {
		if bag == nil {
			continue
		}
		var mag *spec.AgentType
		if mainOnt != nil {
			mag = mainOnt.AgentTypes[name]
		}
		if mag == nil || !reflect.DeepEqual(normalizeAgentForDiff(mag), normalizeAgentForDiff(bag)) {
			modifiedAgents[name] = true
		}
	}
	return modifiedLogic, modifiedAgents
}

func normalizeFunctionForDiff(ft *spec.FunctionType) spec.FunctionType {
	cp := *ft
	cp.Pos = spec.SourcePos{}
	return cp
}

func normalizeAgentForDiff(ag *spec.AgentType) spec.AgentType {
	cp := *ag
	cp.Pos = spec.SourcePos{}
	return cp
}

func (s *Store) listPersistedEvalSuites(ctx context.Context, ontology string) ([]EvalSuiteSummary, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
SELECT id, ontology, name, target_kind, target_name, prompt_version
FROM agent.eval_suite
WHERE org_id = $1 AND ontology = $2
ORDER BY name`, orgID, ontology)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EvalSuiteSummary, 0)
	for rows.Next() {
		var st EvalSuiteSummary
		if err := rows.Scan(&st.ID, &st.Ontology, &st.Name, &st.TargetKind, &st.TargetName, &st.PromptVersion); err != nil {
			return nil, err
		}
		if st.TargetKind == "" {
			st.TargetKind = "AIP_LOGIC"
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func sortedBoolMapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SDKConsumerImpactIssue describes one breaking schema or contract drift impacting a registered OSDK application.
type SDKConsumerImpactIssue struct {
	Kind      string `json:"kind"`      // MISSING_ASSET | RENAMED_OBJECT_TYPE | DROPPED_PROPERTY | CHANGED_PROPERTY_TYPE | CHANGED_ACTION_PARAM | CHANGED_FUNCTION_SIG | CHANGED_PRIMARY_KEY
	AssetKind string `json:"assetKind"` // objectType | interface | linkType | actionType | functionType | agentType
	AssetName string `json:"assetName"`
	Field     string `json:"field,omitempty"`
	Message   string `json:"message"`
}

// SDKConsumerImpact summarizes all breaking drifts affecting one registered SDKApplication on a proposal branch.
type SDKConsumerImpact struct {
	AppID            string                   `json:"appId"`
	APIName          string                   `json:"apiName"`
	DisplayName      string                   `json:"displayName"`
	LatestSDKVersion string                   `json:"latestSdkVersion"`
	Issues           []SDKConsumerImpactIssue `json:"issues"`
}

// evaluateSDKConsumerCompatibility inspects every registered SDKApplication against mainOnt -> branchOnt
// to detect deleted assets, dropped/retyped properties, and incompatible action/function signatures.
func evaluateSDKConsumerCompatibility(mainOnt, branchOnt *spec.CompiledOntology, apps []SDKApplication) []SDKConsumerImpact {
	if mainOnt == nil || branchOnt == nil || len(apps) == 0 {
		return nil
	}
	renamedTo := map[string]string{}
	for _, m := range branchOnt.Migrations {
		if m.Type == spec.MigRenameObjectType && m.From != "" && m.To != "" &&
			mainOnt.ObjectTypes[m.From] != nil && branchOnt.ObjectTypes[m.From] == nil && branchOnt.ObjectTypes[m.To] != nil {
			renamedTo[m.From] = m.To
		}
	}
	impacts := make([]SDKConsumerImpact, 0)
	for _, app := range apps {
		subSpec := app.toSubsetSpec("")
		mainDrift := map[string]bool{}
		for _, d := range codegen.DetectDrift(mainOnt, subSpec) {
			mainDrift[d.AssetKind+":"+d.AssetName] = true
		}

		var issues []SDKConsumerImpactIssue
		seenIssue := map[string]bool{}
		addIssue := func(it SDKConsumerImpactIssue) {
			k := it.Kind + "|" + it.AssetKind + "|" + it.AssetName + "|" + it.Field
			if seenIssue[k] {
				return
			}
			seenIssue[k] = true
			issues = append(issues, it)
		}

		// 1. Newly missing or renamed explicit SDK scope assets on candidate branch.
		for _, d := range codegen.DetectDrift(branchOnt, subSpec) {
			if mainDrift[d.AssetKind+":"+d.AssetName] {
				continue
			}
			if d.AssetKind == "objectType" {
				if toName, ok := renamedTo[d.AssetName]; ok {
					addIssue(SDKConsumerImpactIssue{
						Kind:      "RENAMED_OBJECT_TYPE",
						AssetKind: "objectType",
						AssetName: d.AssetName,
						Field:     toName,
						Message:   fmt.Sprintf("object type %q renamed to %q on candidate branch (breaking OSDK change)", d.AssetName, toName),
					})
					continue
				}
			}
			addIssue(SDKConsumerImpactIssue{
				Kind:      "MISSING_ASSET",
				AssetKind: d.AssetKind,
				AssetName: d.AssetName,
				Message:   d.Message,
			})
		}

		// 2. Breaking property/signature changes across the app's main transitive closure.
		_, mainClosure, err := codegen.Subset(mainOnt, &subSpec)
		if err == nil {
			otNames := append(append([]string(nil), mainClosure.ExplicitObjectTypes...), mainClosure.InferredObjectTypes...)
			for _, name := range otNames {
				oldOT := mainOnt.ObjectTypes[name]
				if oldOT == nil {
					continue
				}
				newOT := branchOnt.ObjectTypes[name]
				if newOT == nil {
					if toName, ok := renamedTo[name]; ok {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "RENAMED_OBJECT_TYPE",
							AssetKind: "objectType",
							AssetName: name,
							Field:     toName,
							Message:   fmt.Sprintf("object type %q renamed to %q on candidate branch (breaking OSDK change)", name, toName),
						})
						continue
					}
					addIssue(SDKConsumerImpactIssue{
						Kind:      "MISSING_ASSET",
						AssetKind: "objectType",
						AssetName: name,
						Message:   fmt.Sprintf("object type %q removed on candidate branch", name),
					})
					continue
				}
				if oldOT.PrimaryKey != newOT.PrimaryKey {
					addIssue(SDKConsumerImpactIssue{
						Kind:      "CHANGED_PRIMARY_KEY",
						AssetKind: "objectType",
						AssetName: name,
						Field:     oldOT.PrimaryKey,
						Message:   fmt.Sprintf("objectType %s primaryKey changed %s -> %s", name, oldOT.PrimaryKey, newOT.PrimaryKey),
					})
				}
				for _, pn := range oldOT.PropertyOrder {
					op := oldOT.Properties[pn]
					if op == nil {
						continue
					}
					np := newOT.Properties[pn]
					if np == nil {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "DROPPED_PROPERTY",
							AssetKind: "objectType",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("property %s.%s removed", name, pn),
						})
					} else if op.Type.String() != np.Type.String() {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "CHANGED_PROPERTY_TYPE",
							AssetKind: "objectType",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("property %s.%s type changed %s -> %s", name, pn, op.Type, np.Type),
						})
					}
				}
			}

			ifNames := append(append([]string(nil), mainClosure.ExplicitInterfaces...), mainClosure.InferredInterfaces...)
			for _, name := range ifNames {
				oldIF := mainOnt.InterfaceTypes[name]
				if oldIF == nil {
					continue
				}
				newIF := branchOnt.InterfaceTypes[name]
				if newIF == nil {
					addIssue(SDKConsumerImpactIssue{
						Kind:      "MISSING_ASSET",
						AssetKind: "interface",
						AssetName: name,
						Message:   fmt.Sprintf("interface %q removed on candidate branch", name),
					})
					continue
				}
				for pn, op := range oldIF.Properties {
					if op == nil {
						continue
					}
					np := newIF.Properties[pn]
					if np == nil {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "DROPPED_PROPERTY",
							AssetKind: "interface",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("interface property %s.%s removed", name, pn),
						})
					} else if op.Type.String() != np.Type.String() {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "CHANGED_PROPERTY_TYPE",
							AssetKind: "interface",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("interface property %s.%s type changed %s -> %s", name, pn, op.Type, np.Type),
						})
					}
				}
			}

			ltNames := append(append([]string(nil), mainClosure.ExplicitLinkTypes...), mainClosure.InferredLinkTypes...)
			for _, name := range ltNames {
				oldLT := mainOnt.LinkTypes[name]
				if oldLT == nil {
					continue
				}
				newLT := branchOnt.LinkTypes[name]
				if newLT == nil {
					addIssue(SDKConsumerImpactIssue{
						Kind:      "MISSING_ASSET",
						AssetKind: "linkType",
						AssetName: name,
						Message:   fmt.Sprintf("link type %q removed on candidate branch", name),
					})
					continue
				}
				for pn, op := range oldLT.Properties {
					if op == nil {
						continue
					}
					np := newLT.Properties[pn]
					if np == nil {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "DROPPED_PROPERTY",
							AssetKind: "linkType",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("link property %s.%s removed", name, pn),
						})
					} else if op.Type.String() != np.Type.String() {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "CHANGED_PROPERTY_TYPE",
							AssetKind: "linkType",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("link property %s.%s type changed %s -> %s", name, pn, op.Type, np.Type),
						})
					}
				}
			}

			for _, name := range mainClosure.ExplicitActionTypes {
				oldAT := mainOnt.ActionTypes[name]
				if oldAT == nil {
					continue
				}
				newAT := branchOnt.ActionTypes[name]
				if newAT == nil {
					addIssue(SDKConsumerImpactIssue{
						Kind:      "MISSING_ASSET",
						AssetKind: "actionType",
						AssetName: name,
						Message:   fmt.Sprintf("action type %q removed on candidate branch", name),
					})
					continue
				}
				for pn, op := range oldAT.Parameters {
					if op == nil {
						continue
					}
					np := newAT.Parameters[pn]
					if np == nil {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "CHANGED_ACTION_PARAM",
							AssetKind: "actionType",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("action %s parameter %q removed", name, pn),
						})
					} else if op.Type.String() != np.Type.String() || (!op.Required && np.Required) {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "CHANGED_ACTION_PARAM",
							AssetKind: "actionType",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("action %s parameter %q contract narrowed/changed", name, pn),
						})
					}
				}
				for pn, np := range newAT.Parameters {
					if np != nil && np.Required && oldAT.Parameters[pn] == nil {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "CHANGED_ACTION_PARAM",
							AssetKind: "actionType",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("action %s added new required parameter %q", name, pn),
						})
					}
				}
			}

			for _, name := range mainClosure.ExplicitFunctionTypes {
				oldFT := mainOnt.FunctionTypes[name]
				if oldFT == nil {
					continue
				}
				newFT := branchOnt.FunctionTypes[name]
				if newFT == nil {
					addIssue(SDKConsumerImpactIssue{
						Kind:      "MISSING_ASSET",
						AssetKind: "functionType",
						AssetName: name,
						Message:   fmt.Sprintf("function type %q removed on candidate branch", name),
					})
					continue
				}
				for pn, op := range oldFT.Parameters {
					if op == nil {
						continue
					}
					np := newFT.Parameters[pn]
					if np == nil || op.Type.String() != np.Type.String() || (!op.Required && np.Required) {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "CHANGED_FUNCTION_SIG",
							AssetKind: "functionType",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("function %s parameter %q signature changed", name, pn),
						})
					}
				}
				for pn, np := range newFT.Parameters {
					if np != nil && np.Required && oldFT.Parameters[pn] == nil {
						addIssue(SDKConsumerImpactIssue{
							Kind:      "CHANGED_FUNCTION_SIG",
							AssetKind: "functionType",
							AssetName: name,
							Field:     pn,
							Message:   fmt.Sprintf("function %s added required parameter %q", name, pn),
						})
					}
				}
				if oldFT.Output.Type.String() != newFT.Output.Type.String() {
					addIssue(SDKConsumerImpactIssue{
						Kind:      "CHANGED_FUNCTION_SIG",
						AssetKind: "functionType",
						AssetName: name,
						Field:     "output",
						Message:   fmt.Sprintf("function %s output type changed %s -> %s", name, oldFT.Output.Type, newFT.Output.Type),
					})
				}
			}
		}

		if len(issues) > 0 {
			sort.Slice(issues, func(i, j int) bool {
				if issues[i].AssetKind != issues[j].AssetKind {
					return issues[i].AssetKind < issues[j].AssetKind
				}
				if issues[i].AssetName != issues[j].AssetName {
					return issues[i].AssetName < issues[j].AssetName
				}
				return issues[i].Field < issues[j].Field
			})
			impacts = append(impacts, SDKConsumerImpact{
				AppID:            app.ID,
				APIName:          app.APIName,
				DisplayName:      app.DisplayName,
				LatestSDKVersion: app.LatestSDKVersion,
				Issues:           issues,
			})
		}
	}
	sort.Slice(impacts, func(i, j int) bool { return impacts[i].APIName < impacts[j].APIName })
	return impacts
}

func (s *Service) evaluateAIPEvalRegressionGate(
	ctx context.Context,
	ontology, sourceBranch string,
	prot *BranchProtection,
	mainOnt, branchOnt *spec.CompiledOntology,
) (ProposalCheck, string) {
	mode := EvalGateModeReplay
	if prot != nil && strings.TrimSpace(prot.EvalGateMode) != "" {
		mode = strings.ToLower(strings.TrimSpace(prot.EvalGateMode))
	}
	if mode == EvalGateModeOff {
		return ProposalCheck{
			Name:    "aip_eval_regression",
			Status:  CheckPass,
			Summary: "AIP evaluation regression gate disabled by branch protection policy (off)",
			Details: map[string]any{"mode": EvalGateModeOff, "skipped": true, "runs": []EvalSuiteGateRun{}},
		}, ""
	}

	modifiedLogic, modifiedAgents := detectModifiedAIPTargets(mainOnt, branchOnt)
	if len(modifiedLogic) == 0 && len(modifiedAgents) == 0 {
		return ProposalCheck{
			Name:    "aip_eval_regression",
			Status:  CheckPass,
			Summary: "No EvalSuite-bound AIP Logic function or AgentType modified on candidate branch",
			Details: map[string]any{"mode": mode, "matchedSuites": 0, "runs": []EvalSuiteGateRun{}},
		}, ""
	}

	var (
		suites []EvalSuiteSummary
		err    error
	)
	if s.evalGate != nil {
		suites, err = s.evalGate.ListSuites(ctx, ontology)
	} else {
		suites, err = s.store.listPersistedEvalSuites(ctx, ontology)
	}
	if err != nil {
		var ae *apperr.Error
		if errors.As(err, &ae) && ae.Code == "LLM_PROVIDER_NOT_CONFIGURED" {
			return ProposalCheck{
				Name:    "aip_eval_regression",
				Status:  CheckFail,
				Summary: "Live LLM provider is not configured (503 LLM_PROVIDER_NOT_CONFIGURED)",
				Details: map[string]any{"mode": mode, "errorCode": "LLM_PROVIDER_NOT_CONFIGURED", "errorMessage": ae.Message},
			}, "aip_eval_provider_not_configured"
		}
		return ProposalCheck{
			Name:    "aip_eval_regression",
			Status:  CheckFail,
			Summary: "AIP evaluation service unavailable while loading suites",
			Details: map[string]any{"mode": mode, "errorCode": "AGENT_EVAL_UNAVAILABLE", "errorMessage": err.Error()},
		}, "aip_eval_unavailable"
	}

	var matched []EvalSuiteSummary
	for _, st := range suites {
		kind := strings.ToUpper(strings.TrimSpace(st.TargetKind))
		if kind == "" {
			kind = "AIP_LOGIC"
		}
		if (kind == "AIP_LOGIC" && modifiedLogic[st.TargetName]) || (kind == "AGENT_TYPE" && modifiedAgents[st.TargetName]) {
			matched = append(matched, st)
		}
	}
	if len(matched) == 0 {
		return ProposalCheck{
			Name:    "aip_eval_regression",
			Status:  CheckPass,
			Summary: "Modified AIP assets have no bound EvalSuite configured",
			Details: map[string]any{
				"mode":           mode,
				"matchedSuites":  0,
				"modifiedLogic":  sortedBoolMapKeys(modifiedLogic),
				"modifiedAgents": sortedBoolMapKeys(modifiedAgents),
				"runs":           []EvalSuiteGateRun{},
			},
		}, ""
	}
	if s.evalGate == nil {
		return ProposalCheck{
			Name:    "aip_eval_regression",
			Status:  CheckFail,
			Summary: fmt.Sprintf("%d bound EvalSuite(s) require agent-service runner, but ONTO_AGENT_URL is not configured", len(matched)),
			Details: map[string]any{"mode": mode, "matchedSuites": len(matched), "errorCode": "AGENT_EVAL_UNAVAILABLE"},
		}, "aip_eval_unavailable"
	}

	runs := make([]EvalSuiteGateRun, 0, len(matched))
	failedSuites := 0
	var totalPassRate, totalAvgScore float64
	for _, st := range matched {
		r, rerr := s.evalGate.RunSuite(ctx, ontology, sourceBranch, st, mode)
		if rerr != nil {
			var ae *apperr.Error
			if errors.As(rerr, &ae) && ae.Code == "LLM_PROVIDER_NOT_CONFIGURED" {
				return ProposalCheck{
					Name:    "aip_eval_regression",
					Status:  CheckFail,
					Summary: fmt.Sprintf("Suite %q blocked in live mode: 503 LLM_PROVIDER_NOT_CONFIGURED", st.Name),
					Details: map[string]any{
						"mode":          mode,
						"matchedSuites": len(matched),
						"errorCode":     "LLM_PROVIDER_NOT_CONFIGURED",
						"errorMessage":  ae.Message,
						"runs":          runs,
					},
				}, "aip_eval_provider_not_configured"
			}
			return ProposalCheck{
				Name:    "aip_eval_regression",
				Status:  CheckFail,
				Summary: fmt.Sprintf("Failed to run EvalSuite %q: %v", st.Name, rerr),
				Details: map[string]any{
					"mode":          mode,
					"matchedSuites": len(matched),
					"errorCode":     "AGENT_EVAL_UNAVAILABLE",
					"errorMessage":  rerr.Error(),
					"runs":          runs,
				},
			}, "aip_eval_unavailable"
		}
		runs = append(runs, *r)
		totalPassRate += r.PassRate
		totalAvgScore += r.AvgScore
		if !strings.EqualFold(r.Status, "PASSED") {
			failedSuites++
		}
	}

	avgPassRate := totalPassRate / float64(len(runs))
	avgScore := totalAvgScore / float64(len(runs))
	if failedSuites > 0 {
		return ProposalCheck{
			Name:    "aip_eval_regression",
			Status:  CheckFail,
			Summary: fmt.Sprintf("%d / %d EvalSuite(s) failed regression gate in %s mode (pass rate %.0f%%, score %.2f)", failedSuites, len(runs), mode, avgPassRate*100, avgScore),
			Details: map[string]any{
				"mode":          mode,
				"matchedSuites": len(runs),
				"failedSuites":  failedSuites,
				"passRate":      avgPassRate,
				"avgScore":      avgScore,
				"runs":          runs,
			},
		}, "aip_eval_regression_failed"
	}
	return ProposalCheck{
		Name:    "aip_eval_regression",
		Status:  CheckPass,
		Summary: fmt.Sprintf("All %d EvalSuite(s) passed in %s mode (pass rate %.0f%%, score %.2f)", len(runs), mode, avgPassRate*100, avgScore),
		Details: map[string]any{
			"mode":          mode,
			"matchedSuites": len(runs),
			"failedSuites":  0,
			"passRate":      avgPassRate,
			"avgScore":      avgScore,
			"runs":          runs,
		},
	}, ""
}
