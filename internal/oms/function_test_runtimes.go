package oms

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/fnhost"
	"github.com/acme/ontology/internal/tenant"
)

// FunctionTestRuntimes finds the function runtimes that contract tests call, and serves what the functions read
// during a test.
type FunctionTestRuntimes struct {
	Store *Store
	// Releases lists the releases of hosted functions (fnhost.BuildRoutingSnapshot); nil without function hosting.
	Releases func(ctx context.Context) ([]fnhost.RoutingEntry, error)
	// Secret reads the token that a registered runtime refers to (authTokenRef).
	Secret func(ctx context.Context, ref string) (string, error)
	// Static are the URLs of ONTO_FUNCTION_RUNTIMES by "<ontology>:<runtime>" or "<runtime>".
	Static map[string]string
	// Token is for the runtimes that have none of their own (ONTO_FUNCTION_RUNTIME_TOKEN).
	Token   string
	Timeout time.Duration
	// CallbackURL is where the runtimes reach the CallbackHandler of this very process: it alone knows its running tests.
	CallbackURL string

	callbacks *action.FunctionCallbacks
}

// SetFunctionTestRuntimes attaches the runtimes that contract tests call. Without them only functions with an
// expression can be tested.
func (s *Service) SetFunctionTestRuntimes(f *FunctionTestRuntimes) {
	f.callbacks = action.NewFunctionCallbacks() // no webhook executor: a test calls no other system
	f.callbacks.OSDKHandler = mockObjectAPI()
	s.functionTestRuntimes = f
}

// CallbackHandler serves the reads of running tests; mount it at /internal/function-reads.
func (f *FunctionTestRuntimes) CallbackHandler() http.Handler { return f.callbacks.Handler() }

// runtime returns the runtime that serves the functions of name on branch. A runtime registered on the branch itself
// comes first, then the release that the branch is pinned to, then what main uses. Tests always call the same release:
// they take no part in a canary rollout, and their failures do not count towards its rollback.
func (f *FunctionTestRuntimes) runtime(ctx context.Context, ontology, branch, name string) (*action.RemoteRuntime, error) {
	build := func(url, token string, timeoutMs int) *action.RemoteRuntime {
		return &action.RemoteRuntime{Name: name, URL: strings.TrimRight(url, "/"), Token: cmp.Or(token, f.Token),
			Timeout: cmp.Or(time.Duration(timeoutMs)*time.Millisecond, f.Timeout), CallbackURL: f.CallbackURL, Callbacks: f.callbacks}
	}
	direct := func(rec *FunctionRuntimeRecord) (*action.RemoteRuntime, error) {
		if !strings.EqualFold(rec.Status, "ACTIVE") {
			return nil, fmt.Errorf("the function runtime %q is disabled on branch %q", name, rec.Branch)
		}
		token := ""
		if rec.AuthTokenRef != "" && f.Secret != nil {
			token, _ = f.Secret(ctx, rec.AuthTokenRef) // without a value it is the common token, as for real calls
		}
		return build(rec.BaseURL, token, rec.TimeoutMs), nil
	}
	registered := func(branch string) (*FunctionRuntimeRecord, error) {
		if f.Store == nil {
			return nil, nil
		}
		list, err := f.Store.ListRuntimes(tenant.WithBranch(ctx, branch), ontology)
		if err != nil {
			return nil, err
		}
		for i := range list {
			if list[i].RuntimeName == name {
				return &list[i], nil
			}
		}
		return nil, nil
	}
	rec, err := registered(branch)
	if err != nil {
		return nil, err
	}
	if branch != MainBranch {
		if rec == nil {
			if main, err := registered(MainBranch); err != nil {
				return nil, err
			} else if main != nil {
				return nil, fmt.Errorf("branch %q removes the function runtime %q", branch, name)
			}
		} else if rec.Branch == branch && rec.BaseURL != "" && rec.TargetReleaseVersion == "" {
			return direct(rec)
		}
	}
	if f.Releases != nil {
		entries, err := f.Releases(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the releases of function runtime %q: %w", name, err)
		}
		for _, e := range entries {
			if e.Ontology != ontology || e.RuntimeName != name || !strings.EqualFold(e.Status, "ACTIVE") {
				continue
			}
			version, pinned := e.ActiveVersion, false
			if branch != MainBranch {
				for _, rule := range e.RolloutRules {
					if rule.Kind == fnhost.RuleKindBranch && rule.MatchValue == branch {
						version, pinned = rule.TargetVersion, true
						break
					}
				}
				if pin := e.BranchPins[branch]; pin != "" {
					version, pinned = pin, true
				}
			}
			if target := e.Targets[version]; len(target.Endpoints) > 0 {
				return build(target.Endpoints[0], e.BearerToken, e.TimeoutMs), nil
			}
			if pinned {
				return nil, fmt.Errorf("release %q of function runtime %q, which branch %q uses, is not running", version, name, branch)
			}
		}
	}
	if rec != nil && rec.BaseURL != "" && rec.TargetReleaseVersion == "" {
		return direct(rec)
	}
	if url := cmp.Or(f.Static[ontology+":"+name], f.Static[name]); url != "" {
		return build(url, "", 0), nil
	}
	return nil, fmt.Errorf("no active function runtime %q is registered for ontology %q", name, ontology)
}
