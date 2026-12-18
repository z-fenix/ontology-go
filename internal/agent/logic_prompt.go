package agent

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/spec"
)

// DeclaredPromptVersion names the prompt written in the ontology definition of a
// function, whatever version label the definition gives it.
const DeclaredPromptVersion = "declared"

// logicPrompt returns the prompt a live call of ft runs with: the texts given in
// the request, else the requested version, else the activated version, else the
// prompt declared in the ontology.
func (rt *Runtime) logicPrompt(ctx context.Context, ontology string, ft *spec.FunctionType, req LogicExecuteRequest) (PromptVersion, error) {
	declared := PromptVersion{
		VersionTag:     firstNonEmptyStr(ft.LLM.PromptVersion, DeclaredPromptVersion),
		SystemPrompt:   ft.LLM.Prompt.System,
		PromptTemplate: ft.LLM.Prompt.Template,
		Temperature:    ft.LLM.Model.Temperature,
	}
	if strings.TrimSpace(req.SystemPromptOverride) != "" || strings.TrimSpace(req.PromptTemplateOverride) != "" {
		given := declared
		given.VersionTag = firstNonEmptyStr(req.PromptVersion, declared.VersionTag)
		given.SystemPrompt = firstNonEmptyStr(req.SystemPromptOverride, declared.SystemPrompt)
		given.PromptTemplate = firstNonEmptyStr(req.PromptTemplateOverride, declared.PromptTemplate)
		return given, nil
	}
	want := strings.TrimSpace(req.PromptVersion)
	if want == DeclaredPromptVersion || (want != "" && want == ft.LLM.PromptVersion) {
		return declared, nil
	}
	if rt.DomainGov != nil {
		versions, err := rt.DomainGov.ListPromptVersions(ctx, ontology, ft.APIName)
		if err != nil {
			return PromptVersion{}, &LogicError{
				Status:  http.StatusServiceUnavailable,
				Code:    "PROMPT_STORE_UNAVAILABLE",
				Message: fmt.Sprintf("read the prompt versions of %s: %v", ft.APIName, err),
			}
		}
		for _, v := range versions {
			if (want == "" && v.IsActive) || (want != "" && v.VersionTag == want) {
				v.SystemPrompt = firstNonEmptyStr(v.SystemPrompt, declared.SystemPrompt)
				v.PromptTemplate = firstNonEmptyStr(v.PromptTemplate, declared.PromptTemplate)
				if v.Temperature == nil {
					v.Temperature = declared.Temperature
				}
				return v, nil
			}
		}
	}
	if want != "" {
		return PromptVersion{}, &LogicError{
			Status:  http.StatusNotFound,
			Code:    "PROMPT_VERSION_NOT_FOUND",
			Message: fmt.Sprintf("function %s has no prompt version %q", ft.APIName, want),
		}
	}
	return declared, nil
}

// declaresPromptVersion reports whether the version tag of pv already names the
// prompt declared in the ontology for that function.
func (rt *Runtime) declaresPromptVersion(ctx context.Context, pv PromptVersion) (bool, error) {
	tag := strings.TrimSpace(pv.VersionTag)
	if tag == DeclaredPromptVersion {
		return true, nil
	}
	ont, err := rt.Ontologies.Active(omsclient.WithOntology(ctx, pv.Ontology))
	if err != nil {
		return false, fmt.Errorf("load ontology %q: %w", pv.Ontology, err)
	}
	ft := ont.FunctionTypes[pv.FunctionName]
	return ft != nil && ft.LLM != nil && tag != "" && ft.LLM.PromptVersion == tag, nil
}
