package oms

import (
	"context"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// LineageResponse is returned by GET /api/v1/ontologies/{ont}/lineage.
type LineageResponse struct {
	Ontology  string             `json:"ontology"`
	Version   int64              `json:"version"`
	Node      string             `json:"node,omitempty"`
	Direction string             `json:"direction,omitempty"`
	Depth     int                `json:"depth,omitempty"`
	Nodes     []spec.LineageNode `json:"nodes"`
	Edges     []spec.LineageEdge `json:"edges"`
}

// ImpactRequest optionally specifies the comparison base or candidate draft files for blast-radius analysis.
type ImpactRequest struct {
	AgainstVersion *int64       `json:"againstVersion,omitempty"`
	TargetVersion  *int64       `json:"targetVersion,omitempty"`
	Branch         string       `json:"branch,omitempty"`
	Files          []SourceFile `json:"files,omitempty"`
}

// GetLineage returns the full or node-filtered static lineage graph for a compiled ontology.
func (s *Service) GetLineage(ctx context.Context, ont *spec.CompiledOntology, nodeID, direction string, depth int) LineageResponse {
	g := ont.Lineage
	if g == nil {
		g = spec.BuildLineage(ont)
	}
	sub := g.Subgraph(nodeID, direction, depth)
	if sub.Nodes == nil {
		sub.Nodes = []spec.LineageNode{}
	}
	if sub.Edges == nil {
		sub.Edges = []spec.LineageEdge{}
	}
	return LineageResponse{
		Ontology:  ont.APIName,
		Version:   ont.Version,
		Node:      nodeID,
		Direction: direction,
		Depth:     depth,
		Nodes:     sub.Nodes,
		Edges:     sub.Edges,
	}
}

// AnalyzeImpact compares baseOnt against candidateOnt (which may be a published version, a branch head,
// or newly supplied draft YAML files) and returns the downstream blast radius report.
func (s *Service) AnalyzeImpact(ctx context.Context, ontology string, baseVer int64, req ImpactRequest) (*spec.ImpactReport, error) {
	var baseOnt *spec.CompiledOntology
	var err error
	if req.AgainstVersion != nil && *req.AgainstVersion > 0 {
		baseOnt, err = s.store.GetCompiled(ctx, ontology, *req.AgainstVersion)
		if err != nil {
			return nil, err
		}
		if baseOnt == nil {
			return nil, apperr.NotFound("base version %d not found", *req.AgainstVersion)
		}
	} else if baseVer > 0 {
		baseOnt, err = s.store.GetCompiled(ctx, ontology, baseVer)
		if err != nil {
			return nil, err
		}
		if baseOnt == nil {
			return nil, apperr.NotFound("version %d not found", baseVer)
		}
	} else {
		baseOnt, err = s.store.GetActiveCompiled(ctx, ontology)
		if err != nil {
			return nil, err
		}
	}

	var targetOnt *spec.CompiledOntology
	switch {
	case len(req.Files) > 0:
		compiled, diags := compileFiles(req.Files)
		if diags.HasErrors(false) {
			return nil, apperr.BadRequest("VALIDATION_FAILED", "candidate ontology failed validation").
				WithDetails(map[string]any{"diagnostics": diags})
		}
		targetOnt = compiled
	case req.Branch != "":
		b, berr := s.store.GetBranch(ctx, ontology, req.Branch)
		if berr != nil {
			return nil, berr
		}
		if b == nil {
			return nil, apperr.NotFound("branch %q not found", req.Branch)
		}
		targetOnt, err = s.branchCompiled(ctx, ontology, req.Branch, b.HeadVersion)
		if err != nil {
			return nil, err
		}
	case req.TargetVersion != nil && *req.TargetVersion > 0:
		targetOnt, err = s.store.GetCompiled(ctx, ontology, *req.TargetVersion)
		if err != nil {
			return nil, err
		}
		if targetOnt == nil {
			return nil, apperr.NotFound("target version %d not found", *req.TargetVersion)
		}
	default:
		// Comparing version V against V-1 when invoked on /versions/{v}/impact with an empty body.
		if baseVer > 1 {
			prev, perr := s.store.GetCompiled(ctx, ontology, baseVer-1)
			if perr != nil {
				return nil, perr
			}
			if prev != nil {
				targetOnt = baseOnt
				baseOnt = prev
			} else {
				targetOnt = baseOnt
			}
		} else {
			targetOnt = baseOnt
		}
	}

	rep := spec.AnalyzeImpact(baseOnt, targetOnt)
	return &rep, nil
}

func (h *Handler) getLineage(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	nodeID := r.URL.Query().Get("node")
	direction := r.URL.Query().Get("direction")
	depth := 0
	if ds := r.URL.Query().Get("depth"); ds != "" {
		d, perr := strconv.Atoi(ds)
		if perr != nil || d < 1 || d > 20 {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_QUERY", "depth must be between 1 and 20"))
			return
		}
		depth = d
	}
	res := h.svc.GetLineage(r.Context(), c, nodeID, direction, depth)
	setVersionHeader(w, c.Version)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) versionImpact(w http.ResponseWriter, r *http.Request) {
	v, err := parseVersion(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req ImpactRequest
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	rep, err := h.svc.AnalyzeImpact(r.Context(), chi.URLParam(r, "ont"), v, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func (h *Handler) diffImpact(w http.ResponseWriter, r *http.Request) {
	var req ImpactRequest
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	rep, err := h.svc.AnalyzeImpact(r.Context(), chi.URLParam(r, "ont"), 0, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func (h *Handler) branchImpact(w http.ResponseWriter, r *http.Request) {
	rep, err := h.svc.AnalyzeImpact(r.Context(), chi.URLParam(r, "ont"), 0, ImpactRequest{
		Branch: chi.URLParam(r, "branch"),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}
