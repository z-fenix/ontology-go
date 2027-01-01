package graphqlgw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/acme/ontology/internal/auth"
	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/mcp"
	"github.com/acme/ontology/internal/spec"
)

func loadOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("example: %v", d.Codes())
	}
	ont.Version = 5
	return ont
}

type fixedOnt struct{ o *spec.CompiledOntology }

func (f fixedOnt) Active(context.Context) (*spec.CompiledOntology, error) { return f.o, nil }

type call struct {
	op, typ, auth, scenario string
	body                    map[string]any
	idem                    string
}

type fakeBackend struct {
	mu    sync.Mutex
	calls []call
}

func (f *fakeBackend) record(c call) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *fakeBackend) last() call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func (f *fakeBackend) lastOp(op string) (call, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].op == op {
			return f.calls[i], true
		}
	}
	return call{}, false
}

func workOrder(pk string) map[string]any {
	return map[string]any{"type": "WorkOrder", "pk": pk, "rid": "ri.wo." + pk, "version": float64(3),
		"properties": map[string]any{"status": "OPEN", "priority": float64(3), "estimatedCost": nil, "tailNumber": "B-1234"},
		"__redacted": []any{"estimatedCost"}}
}

func (f *fakeBackend) GetObject(_ context.Context, h http.Header, typ, pk string) (map[string]any, error) {
	f.record(call{op: "get", typ: typ, auth: h.Get("Authorization")})
	if typ == "WorkOrder" && pk == "WO-1" {
		return workOrder(pk), nil
	}
	return nil, &mcp.BackendError{Status: http.StatusNotFound, Code: "OBJECT_NOT_FOUND", Message: "not found"}
}

func (f *fakeBackend) GetObjectAt(_ context.Context, h http.Header, typ, pk, asOf string) (map[string]any, error) {
	f.record(call{op: "getAt", typ: typ, auth: h.Get("Authorization"), body: map[string]any{"pk": pk, "asOf": asOf}})
	if typ == "WorkOrder" && pk == "WO-1" {
		return workOrder(pk), nil
	}
	return nil, &mcp.BackendError{Status: http.StatusNotFound, Code: "OBJECT_NOT_FOUND", Message: "not found"}
}

func (f *fakeBackend) Links(ctx context.Context, h http.Header, typ, pk, link string, pageSize int) (map[string]any, error) {
	return f.LinksAt(ctx, h, typ, pk, link, pageSize, "")
}

func (f *fakeBackend) LinksAt(_ context.Context, h http.Header, typ, pk, link string, pageSize int, asOf string) (map[string]any, error) {
	f.record(call{op: "links:" + link, typ: typ, auth: h.Get("Authorization"), body: map[string]any{"pageSize": pageSize, "asOf": asOf}})
	switch link {
	case "aircraft":
		return map[string]any{"data": []any{map[string]any{"type": "Aircraft", "pk": "B-1234", "version": float64(1),
			"properties": map[string]any{"tailNumber": "B-1234", "status": "ACTIVE", "flightHours": 12.5}}}}, nil
	case "technician":
		return map[string]any{"data": []any{}}, nil
	}
	return map[string]any{"data": []any{workOrder("WO-2")}}, nil
}

func (f *fakeBackend) Search(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "search", typ: typ, auth: h.Get("Authorization"), body: body})
	return map[string]any{"data": []any{workOrder("WO-1")}, "nextPageToken": "t2", "ontologyVersion": float64(5), "visibility": "pushdown"}, nil
}

func (f *fakeBackend) Aggregate(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "aggregate", typ: typ, body: body})
	return map[string]any{"groups": []any{map[string]any{"group": map[string]any{"tailNumber": "B-1234"}, "metrics": map[string]any{"count": float64(2)}}},
		"truncated": false, "ontologyVersion": float64(5), "visibility": "none"}, nil
}

func (f *fakeBackend) TextSearch(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "textSearch", typ: typ, auth: h.Get("Authorization"), body: body})
	hit := workOrder("WO-1")
	hit["score"] = 2.5
	return map[string]any{"data": []any{hit}, "ontologyVersion": float64(5), "visibility": "pushdown"}, nil
}

func (f *fakeBackend) SemanticSearch(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "semanticSearch", typ: typ, auth: h.Get("Authorization"), body: body})
	hit := workOrder("WO-1")
	hit["score"] = 0.91
	return map[string]any{"data": []any{hit}, "ontologyVersion": float64(5), "visibility": "pushdown"}, nil
}

func (f *fakeBackend) HybridSearch(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "hybridSearch", typ: typ, auth: h.Get("Authorization"), body: body})
	hit := workOrder("WO-1")
	hit["score"] = 0.032
	return map[string]any{"data": []any{hit}, "ontologyVersion": float64(5), "visibility": "pushdown"}, nil
}

func (f *fakeBackend) InterfaceSearch(_ context.Context, h http.Header, iface string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "interfaceSearch", typ: iface, auth: h.Get("Authorization"), body: body})
	return map[string]any{"data": []any{workOrder("WO-1")}, "ontologyVersion": float64(5), "visibility": "scatter"}, nil
}

func (f *fakeBackend) InterfaceAggregate(_ context.Context, _ http.Header, iface string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "interfaceAggregate", typ: iface, body: body})
	return map[string]any{"groups": []any{map[string]any{"group": map[string]any{"status": "OPEN"}, "metrics": map[string]any{"count": float64(4)}}},
		"truncated": false, "ontologyVersion": float64(5), "visibility": "pushdown"}, nil
}

func (f *fakeBackend) GetObjectSet(_ context.Context, h http.Header, id string) (map[string]any, error) {
	f.record(call{op: "getObjectSet", typ: id, auth: h.Get("Authorization")})
	if id == "os-1" {
		return map[string]any{"objectSetId": "os-1", "resultKind": "objectType", "objectType": "WorkOrder"}, nil
	}
	return nil, &mcp.BackendError{Status: http.StatusNotFound, Code: "OBJECT_SET_NOT_FOUND", Message: "not found"}
}

func (f *fakeBackend) ObjectSetSearch(_ context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "objectSetSearch", auth: h.Get("Authorization"), body: body})
	return map[string]any{"data": []any{workOrder("WO-1")}, "nextPageToken": "os-t2", "ontologyVersion": float64(5), "visibility": "pushdown"}, nil
}

func (f *fakeBackend) ObjectSetAggregate(_ context.Context, _ http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "objectSetAggregate", body: body})
	return map[string]any{"groups": []any{map[string]any{"group": map[string]any{"status": "OPEN"}, "metrics": map[string]any{"count": float64(2)}}},
		"truncated": false, "ontologyVersion": float64(5), "visibility": "pushdown"}, nil
}

func (f *fakeBackend) ListSavedObjectSets(_ context.Context, h http.Header, q, kind, visibility, projectID string) (map[string]any, error) {
	f.record(call{op: "listSavedObjectSets", auth: h.Get("Authorization"), body: map[string]any{"q": q, "kind": kind, "visibility": visibility, "projectId": projectID}})
	return map[string]any{
		"data": []any{
			map[string]any{"objectSetId": "sos_1", "ontology": "mro", "name": "Open SIN Orders", "kind": "DYNAMIC", "resultType": "WorkOrder", "visibility": "ORG"},
		},
	}, nil
}

func (f *fakeBackend) GetSavedObjectSet(_ context.Context, h http.Header, id string) (map[string]any, error) {
	f.record(call{op: "getSavedObjectSet", typ: id, auth: h.Get("Authorization")})
	if id == "sos_1" {
		return map[string]any{"objectSetId": "sos_1", "ontology": "mro", "name": "Open SIN Orders", "kind": "DYNAMIC", "resultType": "WorkOrder", "visibility": "ORG"}, nil
	}
	return nil, &mcp.BackendError{Status: http.StatusNotFound, Code: "OBJECT_SET_NOT_FOUND", Message: "not found"}
}

func (f *fakeBackend) SavedObjectSetSearch(_ context.Context, h http.Header, id string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "savedObjectSetSearch", typ: id, auth: h.Get("Authorization"), body: body})
	return map[string]any{"data": []any{workOrder("WO-1")}, "nextPageToken": "sos-t2", "ontologyVersion": float64(5), "visibility": "pushdown"}, nil
}

func (f *fakeBackend) SavedObjectSetAggregate(_ context.Context, h http.Header, id string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "savedObjectSetAggregate", typ: id, auth: h.Get("Authorization"), body: body})
	return map[string]any{"groups": []any{map[string]any{"group": map[string]any{"aircraft.baseAirport": "SIN"}, "metrics": map[string]any{"p95": float64(4)}}},
		"truncated": false, "ontologyVersion": float64(5), "visibility": "pushdown"}, nil
}

func (f *fakeBackend) TimeSeriesFormula(_ context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "timeseriesFormula", auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"ontologyVersion": float64(5),
		"series": []any{
			map[string]any{
				"alias":        "egt_ma",
				"op":           "rollingMean",
				"unit":         "C",
				"anomalyCount": float64(0),
				"points":       []any{map[string]any{"ts": "2026-01-01T00:00:00Z", "value": 642.5}},
			},
		},
	}, nil
}

func (f *fakeBackend) TimeSeriesRollup(_ context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "timeSeriesRollup", auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"objectType":       "Aircraft",
		"property":         "engineEgtSeries",
		"source":           "telemetry_api",
		"unit":             "°C",
		"interval":         "15m",
		"perObjectAgg":     "avg",
		"fleetMetrics":     []any{"mean", "min", "max", "p50", "p95", "count"},
		"evaluatedObjects": float64(3),
		"seriesWithData":   float64(2),
		"emptySeriesCount": float64(1),
		"ontologyVersion":  float64(5),
		"buckets": []any{
			map[string]any{
				"ts":      "2026-01-01T00:00:00Z",
				"count":   float64(2),
				"metrics": map[string]any{"mean": 635.0, "min": 610.0, "max": 660.0, "p50": 635.0, "p95": 657.5, "count": 2.0},
			},
		},
	}, nil
}

func (f *fakeBackend) BatchTimeSeriesPoints(_ context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "batchTimeSeriesPoints", auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"ontologyVersion": float64(5),
		"results": []any{
			map[string]any{
				"objectType": "Aircraft",
				"pk":         "9V-SKA",
				"property":   "engineEgtSeries",
				"source":     "dataset:telemetry",
				"points":     []any{map[string]any{"ts": "2026-06-01T10:00:00Z", "value": 642.5}},
			},
		},
	}, nil
}

func (f *fakeBackend) SuggestObjects(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "suggestObjects", typ: typ, auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"ontologyVersion": float64(5),
		"suggestions": []any{
			map[string]any{
				"objectType":   "Aircraft",
				"pk":           "9V-SKA",
				"rid":          "ri.mro.aircraft.9V-SKA",
				"title":        "Airbus A350-900",
				"matchedField": "model",
				"score":        0.92,
			},
		},
	}, nil
}

func (f *fakeBackend) ScanDuplicates(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "scanDuplicates", typ: typ, auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"objectType": typ, "ontologyVersion": int64(1), "threshold": 0.78,
		"scannedObjects": 250, "candidatePairsEvaluated": 12, "matchedPairs": 2,
		"newlyCreated": 2, "updatedPending": 0, "reactivated": 0, "suppressedDismissed": 1,
		"skippedMerged": 0, "prunedStale": 0,
	}, nil
}

func (f *fakeBackend) ListDuplicateCandidates(_ context.Context, h http.Header, typ, status string, minScore float64, limit, offset int) (map[string]any, error) {
	f.record(call{op: "listDuplicateCandidates", typ: typ, auth: h.Get("Authorization"), body: map[string]any{"status": status, "minScore": minScore, "limit": limit, "offset": offset}})
	if status == "" {
		status = "PENDING_REVIEW"
	}
	return map[string]any{
		"objectType": typ, "ontologyVersion": int64(1), "status": status,
		"candidates": []any{
			map[string]any{
				"left":  map[string]any{"type": typ, "pk": "WO-1", "properties": map[string]any{"title": "Valve"}},
				"right": map[string]any{"type": typ, "pk": "WO-2", "properties": map[string]any{"title": "Valve A"}},
				"score": 0.89, "status": status, "pairFingerprint": "fp-123",
				"fieldScores": []any{
					map[string]any{"property": "title", "matcher": "jaro_winkler", "weight": 1.0, "score": 0.89, "leftValue": "Valve", "rightValue": "Valve A"},
				},
			},
		},
	}, nil
}

func (f *fakeBackend) DismissDuplicateCandidate(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "dismissDuplicateCandidate", typ: typ, auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"objectType": typ, "ontologyVersion": int64(1),
		"leftPk": body["leftPk"], "rightPk": body["rightPk"],
		"status": "DISMISSED", "pairFingerprint": "fp-123",
		"decidedBy": "alice", "decisionReason": body["reason"],
	}, nil
}

func (f *fakeBackend) PreviewEntityMerge(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "previewEntityMerge", typ: typ, auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"objectType": typ, "ontologyVersion": int64(1),
		"target":  map[string]any{"type": typ, "pk": body["targetPk"]},
		"sources": []any{map[string]any{"type": typ, "pk": "WO-2"}},
		"fields": []any{
			map[string]any{"property": "title", "strategy": "MOST_RECENT_EDIT", "winnerPk": "WO-2", "resolvedValue": "Valve A", "explanation": "most recent edit on WO-2"},
		},
	}, nil
}

func (f *fakeBackend) GetObjectProvenance(_ context.Context, h http.Header, typ, pk string) (map[string]any, error) {
	f.record(call{op: "provenance", typ: typ, auth: h.Get("Authorization"), body: map[string]any{"pk": pk}})
	return map[string]any{
		"ontology":        "mro",
		"ontologyVersion": int64(1),
		"objectType":      typ,
		"pk":              pk,
		"version":         int64(3),
		"properties": map[string]any{
			"title": map[string]any{"source": "ACTION", "actor": "alice", "actionRid": "ri.action.run.1", "updatedAt": "2026-04-01T12:00:00Z"},
		},
	}, nil
}

func (f *fakeBackend) MultiObjectHybridSearch(_ context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "multiObjectHybridSearch", auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"ontologyVersion": int64(1),
		"visibility":      "pushdown",
		"data": []any{
			map[string]any{
				"type":       "WorkOrder",
				"pk":         "WO-1",
				"score":      0.92,
				"properties": map[string]any{"workOrderId": "WO-1", "summary": "Hydraulic valve check"},
				"highlights": map[string]any{"summary": []any{"<mark>Hydraulic</mark> valve check"}},
			},
		},
		"facets": map[string]any{
			"_objectType": []any{map[string]any{"value": "WorkOrder", "count": 1}},
		},
	}, nil
}

func (f *fakeBackend) AnalyzeProcessFlow(_ context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error) {
	sc := scenarioID
	if sc == "" {
		sc = h.Get("X-Onto-Scenario")
	}
	f.record(call{op: "processFlow", auth: h.Get("Authorization"), scenario: sc, body: body})
	objType, _ := body["objectType"].(string)
	if objType == "" {
		objType = "WorkOrder"
	}
	stateProp, _ := body["stateProperty"].(string)
	if stateProp == "" {
		stateProp = "status"
	}
	return map[string]any{
		"objectType":          objType,
		"stateProperty":       stateProp,
		"from":                "2026-01-01T00:00:00Z",
		"to":                  "2026-03-31T00:00:00Z",
		"slaThresholdSeconds": float64(3600),
		"nodes": []any{
			map[string]any{
				"state":           "OPEN",
				"enteredCount":    int64(4),
				"currentWipCount": int64(1),
				"avgDwellSeconds": float64(1800),
				"p50DwellSeconds": float64(1500),
				"p90DwellSeconds": float64(3200),
				"p95DwellSeconds": float64(3400),
				"slaBreachCount":  int64(0),
				"slaBreachRate":   float64(0),
				"isTerminal":      false,
			},
			map[string]any{
				"state":           "CLOSED",
				"enteredCount":    int64(3),
				"currentWipCount": int64(0),
				"avgDwellSeconds": float64(0),
				"p50DwellSeconds": float64(0),
				"p90DwellSeconds": float64(0),
				"p95DwellSeconds": float64(0),
				"slaBreachCount":  int64(0),
				"slaBreachRate":   float64(0),
				"isTerminal":      true,
			},
		},
		"edges": []any{
			map[string]any{
				"fromState":               "OPEN",
				"toState":                 "CLOSED",
				"count":                   int64(3),
				"ratio":                   float64(1),
				"medianTransitionSeconds": float64(1500),
				"isRework":                false,
			},
		},
		"topVariants": []any{
			map[string]any{
				"path":                  []any{"OPEN", "CLOSED"},
				"caseCount":             int64(3),
				"share":                 float64(0.75),
				"medianEndToEndSeconds": float64(1500),
				"samplePks":             []any{"WO-1", "WO-2", "WO-3"},
			},
		},
		"stageFunnel": []any{
			map[string]any{
				"stageIndex": 0, "objectType": objType, "reachedCases": int64(4),
				"conversionFromStart": 1.0, "conversionFromPrev": 1.0,
				"medianHandoffWaitSeconds": 0.0, "p90HandoffWaitSeconds": 0.0,
				"p95HandoffWaitSeconds": 0.0, "medianStageDwellSeconds": 600.0,
			},
		},
		"rootCauseAttributions": []any{
			map[string]any{
				"dimension": "region", "value": "EMEA", "supportCount": int64(2),
				"supportShare": 0.5, "violatedCount": int64(2), "violationRate": 1.0,
				"baselineViolationRate": 0.5, "liftRatio": 2.0, "medianCycleSeconds": 7200.0,
			},
		},
		"summary": map[string]any{
			"totalCases":         int64(4),
			"totalTransitions":   int64(3),
			"reworkRate":         float64(0),
			"medianCycleSeconds": float64(1500),
			"p50CycleSeconds":    float64(1500),
			"p90CycleSeconds":    float64(3200),
			"p95CycleSeconds":    float64(3400),
			"violatedCases":      int64(1),
			"violationRate":      float64(0.25),
			"scenarioId":         sc,
		},
		"ontologyVersion": float64(5),
		"visibility":      "pushdown",
	}, nil
}

func (f *fakeBackend) TimeSeriesCorrelate(_ context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "timeseriesCorrelate", auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"ontologyVersion":     float64(5),
		"interval":            "1h",
		"stepIntervalSeconds": 3600.0,
		"alignedPointCount":   24,
		"maxLagSteps":         6,
		"bestPearsonLag":      3,
		"bestPearson":         0.995,
		"bestSpearmanLag":     3,
		"bestSpearman":        0.991,
		"lags": []any{
			map[string]any{"lagSteps": 3, "lagOffsetSeconds": 10800.0, "overlapCount": 21, "pearson": 0.995, "spearman": 0.991},
		},
	}, nil
}

func (f *fakeBackend) TimeSeriesEventsOverlay(_ context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error) {
	f.record(call{op: "timeseriesEventsOverlay", auth: h.Get("Authorization"), scenario: scenarioID, body: body})
	return map[string]any{
		"objectType":      "Aircraft",
		"pk":              "B-1234",
		"ontologyVersion": float64(5),
		"events": []any{
			map[string]any{
				"ts": "2026-12-01T10:00:00Z", "kind": "STATE_TRANSITION", "objectType": "Aircraft", "pk": "B-1234",
				"property": "status", "fromValue": "ACTIVE", "toValue": "AOG", "summary": "status: ACTIVE -> AOG",
			},
		},
	}, nil
}

func (f *fakeBackend) GraphAnalytics(_ context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error) {
	f.record(call{op: "graphAnalytics", auth: h.Get("Authorization"), scenario: scenarioID, body: body})
	return map[string]any{
		"ontologyVersion":        float64(5),
		"scenarioId":             scenarioID,
		"algorithms":             []any{"pagerank", "degree", "betweenness", "components"},
		"nodeCount":              4,
		"edgeCount":              3,
		"componentCount":         2,
		"baselineComponentCount": 1,
		"componentSplitDelta":    1,
		"nodes": []any{
			map[string]any{
				"objectType": "Aircraft", "pk": "B-1234", "title": "B-1234", "hop": 0,
				"inDegree": 1, "outDegree": 2, "totalDegree": 3, "pageRank": 0.42, "betweenness": 0.66,
				"componentId": 0, "componentSize": 2,
			},
		},
		"components": []any{
			map[string]any{"componentId": 0, "size": 2, "sampleNodes": []any{map[string]any{"objectType": "Aircraft", "pk": "B-1234"}}},
		},
	}, nil
}

func (f *fakeBackend) GraphMotifs(_ context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error) {
	f.record(call{op: "graphMotifs", auth: h.Get("Authorization"), scenario: scenarioID, body: body})
	return map[string]any{
		"ontologyVersion": float64(5),
		"scenarioId":      scenarioID,
		"matchCount":      1,
		"truncated":       false,
		"exploredNodes":   3,
		"exploredEdges":   2,
		"paths": []any{
			map[string]any{
				"nodes": []any{map[string]any{"objectType": "Aircraft", "pk": "B-1234"}},
				"edges": []any{},
			},
		},
	}, nil
}

func (f *fakeBackend) ObjectsContext(_ context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "objectsContext", auth: h.Get("Authorization"), scenario: h.Get("X-Onto-Scenario"), body: body})
	return map[string]any{
		"nodes":           []any{map[string]any{"type": "WorkOrder", "pk": "WO-1"}},
		"edges":           []any{},
		"citations":       []any{map[string]any{"rid": "ri.wo.WO-1", "type": "WorkOrder", "pk": "WO-1", "hop": 0}},
		"markdown":        "# Ontology Context\n## WorkOrder WO-1 [ri.wo.WO-1]",
		"usedTokens":      16,
		"maxTokens":       1000,
		"truncated":       false,
		"ontologyVersion": float64(5),
	}, nil
}

func (f *fakeBackend) ExecuteFunction(_ context.Context, h http.Header, fn string, params map[string]any) (map[string]any, error) {
	f.record(call{op: "function:" + fn, auth: h.Get("Authorization"), scenario: h.Get("X-Onto-Scenario"), body: params})
	return map[string]any{
		"function": fn,
		"output": map[string]any{
			"totalUsd": 4200.5,
			"count":    2,
			"nearest":  map[string]any{"lat": 31.14, "lon": 121.8},
		},
		"ontologyVersion": float64(5),
	}, nil
}

func (f *fakeBackend) Validate(_ context.Context, h http.Header, action string, params map[string]any) (map[string]any, error) {
	f.record(call{op: "validate:" + action, auth: h.Get("Authorization"), body: params})
	return map[string]any{"status": "VALID", "ontologyVersion": float64(5), "validation": map[string]any{"result": "VALID", "criteria": []any{}}}, nil
}

func (f *fakeBackend) Apply(_ context.Context, h http.Header, action string, params map[string]any, idem string) (map[string]any, error) {
	return f.ApplyWithOptions(context.Background(), h, action, params, idem, false)
}

func (f *fakeBackend) ApplyWithOptions(_ context.Context, h http.Header, action string, params map[string]any, idem string, returnEdits bool) (map[string]any, error) {
	rec := map[string]any{"parameters": params}
	if returnEdits {
		rec["returnEdits"] = true
	}
	f.record(call{op: "apply:" + action, auth: h.Get("Authorization"), body: params, idem: idem})
	if params["workOrder"] == "WO-DONE" {
		return nil, &mcp.BackendError{Status: http.StatusUnprocessableEntity, Code: "SUBMISSION_CRITERIA_FAILED", Message: "只有 OPEN 状态的工单可以指派"}
	}
	out := map[string]any{"actionRid": "ri.run.1", "status": "COMMITTED", "ontologyVersion": float64(5),
		"validation": map[string]any{"result": "VALID", "criteria": []any{map[string]any{"index": float64(0), "passed": true}}},
		"edits":      map[string]any{"modified": []any{map[string]any{"type": "WorkOrder", "pk": "WO-1"}}}}
	if returnEdits {
		out["modifiedObjects"] = []any{
			map[string]any{"type": "WorkOrder", "pk": "WO-1", "version": float64(2), "properties": map[string]any{"status": "ASSIGNED"}, "__redacted": []any{"cost"}},
		}
		out["hiddenEditCount"] = 0
	}
	return out, nil
}

func (f *fakeBackend) WatchObjectSet(_ context.Context, _ http.Header, _ map[string]any, _ string) (*http.Response, error) {
	return nil, &mcp.BackendError{Status: http.StatusNotImplemented, Code: "WATCH_UNAVAILABLE", Message: "watch not configured in fakeBackend"}
}

func (f *fakeBackend) ApplyBatch(_ context.Context, h http.Header, action string, requests []map[string]any, atomic bool) (map[string]any, error) {
	f.record(call{op: "applyBatch:" + action, auth: h.Get("Authorization"), body: map[string]any{"atomic": atomic, "requests": requests}})
	return map[string]any{
		"atomic": atomic,
		"results": []any{
			map[string]any{
				"index": float64(0),
				"result": map[string]any{
					"actionRid":       "ri.run.batch.0",
					"status":          "COMMITTED",
					"ontologyVersion": float64(5),
					"validation":      map[string]any{"result": "VALID", "criteria": []any{}},
					"edits":           map[string]any{"modified": []any{}},
				},
			},
		},
	}, nil
}

func (f *fakeBackend) ApplyHeterogeneousBatch(_ context.Context, h http.Header, requests []map[string]any, atomic bool) (map[string]any, error) {
	f.record(call{op: "applyHeterogeneousBatch", auth: h.Get("Authorization"), body: map[string]any{"atomic": atomic, "requests": requests, "purpose": h.Get("X-Onto-Purpose")}})
	return map[string]any{
		"atomic": atomic,
		"results": []any{
			map[string]any{"index": float64(0), "id": "createStep", "result": map[string]any{"actionRid": "ri.run.hb.0", "status": "COMMITTED"}},
			map[string]any{"index": float64(1), "id": "assignStep", "result": map[string]any{"actionRid": "ri.run.hb.1", "status": "COMMITTED"}},
		},
	}, nil
}

func (f *fakeBackend) RenderReport(_ context.Context, h http.Header, reportID string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "renderReport:" + reportID, auth: h.Get("Authorization"), body: map[string]any{"payload": body, "purpose": h.Get("X-Onto-Purpose")}})
	return map[string]any{"reportId": reportID, "title": "Fleet Summary", "sections": []any{}}, nil
}

func (f *fakeBackend) GenerateReportDossiers(_ context.Context, h http.Header, reportID string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "generateDossiers:" + reportID, auth: h.Get("Authorization"), body: body})
	return map[string]any{"jobId": "dos_1", "reportId": reportID, "status": "COMPLETED", "itemCount": 2}, nil
}

func (f *fakeBackend) ClarifyAgentSession(_ context.Context, h http.Header, sessionID string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "clarifyAgentSession:" + sessionID, auth: h.Get("Authorization"), body: body})
	return map[string]any{"sessionId": sessionID, "status": "IDLE", "clarificationAccepted": true}, nil
}

func (f *fakeBackend) UndoAction(_ context.Context, h http.Header, actionRID string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "undo:" + actionRID, auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"undoActionRid":     "ri.run.undo.1",
		"revertedActionRid": actionRID,
		"status":            "COMMITTED",
		"ontologyVersion":   float64(5),
		"edits":             map[string]any{"modified": []any{map[string]any{"type": "WorkOrder", "pk": "WO-1"}}},
		"notices":           []any{"reverted cleanly"},
	}, nil
}

func (f *fakeBackend) GetObjectMediaReferenceMeta(_ context.Context, h http.Header, typ, pk, prop string) (map[string]any, error) {
	f.record(call{op: "mediaRefMeta:" + typ + "/" + pk + "/" + prop, auth: h.Get("Authorization")})
	return map[string]any{
		"objectType": typ,
		"pk":         pk,
		"property":   prop,
		"reference": map[string]any{
			"mediaSet":    "mro_manuals",
			"documentId":  "doc-101",
			"versionNum":  2,
			"filename":    "manual.pdf",
			"mimeType":    "application/pdf",
			"contentType": "application/pdf",
			"sizeBytes":   int64(4096),
		},
		"mediaSet":   map[string]any{"apiName": "mro_manuals"},
		"document":   map[string]any{"id": "doc-101", "title": "Engine Manual"},
		"chunks":     []any{map[string]any{"chunkId": "c1", "text": "Inspect turbine blade"}},
		"contentUrl": "/api/v1/ontologies/mro/objects/" + typ + "/" + pk + "/media/" + prop,
	}, nil
}

func (f *fakeBackend) ListWorkshopSavedViews(_ context.Context, h http.Header, appName, pageID string) (map[string]any, error) {
	f.record(call{op: "workshopSavedViews:" + appName + "/" + pageID, auth: h.Get("Authorization")})
	return map[string]any{
		"data": []any{
			map[string]any{
				"viewId":                 "wsv_1",
				"ontology":               "mro",
				"appName":                appName,
				"pageId":                 pageID,
				"name":                   "Critical Hangar Queue",
				"visibility":             "SHARED",
				"ownerId":                "alice",
				"isDefault":              true,
				"ontologyVersion":        int64(5),
				"currentOntologyVersion": int64(5),
				"state":                  map[string]any{"filters": map[string]any{"orders": map[string]any{"status": "OPEN"}}},
				"staleProperties":        []any{},
				"schemaOutdated":         false,
				"myRole":                 "EDITOR",
			},
		},
	}, nil
}

func (f *fakeBackend) ListScheduledActions(_ context.Context, h http.Header, status string, limit int) (map[string]any, error) {
	f.record(call{op: "scheduledActions:" + status, auth: h.Get("Authorization"), body: map[string]any{"limit": limit}})
	return map[string]any{
		"scheduledActions": []any{
			map[string]any{
				"id":          "sch_01",
				"ontology":    "mro",
				"actionType":  "assignWorkOrder",
				"parameters":  map[string]any{"workOrder": "WO-1", "technician": "TECH-1"},
				"actorId":     "alice",
				"actorKind":   "USER",
				"scheduledAt": "2026-12-27T12:00:00Z",
				"status":      "SCHEDULED",
			},
		},
	}, nil
}

func (f *fakeBackend) CancelScheduledAction(_ context.Context, h http.Header, id, reason string) (map[string]any, error) {
	f.record(call{op: "cancelScheduledAction:" + id, auth: h.Get("Authorization"), body: map[string]any{"reason": reason}})
	return map[string]any{
		"id":           id,
		"ontology":     "mro",
		"actionType":   "assignWorkOrder",
		"scheduledAt":  "2026-12-27T12:00:00Z",
		"status":       "CANCELLED",
		"cancelReason": reason,
		"cancelledBy":  "alice",
	}, nil
}

func (f *fakeBackend) ComposeScenarios(_ context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "composeScenarios", auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"scenario": map[string]any{
			"scenarioId": "ri.scenario.composed-1",
			"name":       body["name"],
			"status":     "OPEN",
		},
		"sourceScenarioIds": []any{"sc-1", "sc-2"},
		"replayedSteps":     2,
		"resolvedConflicts": 1,
	}, nil
}

func (f *fakeBackend) SweepScenarios(_ context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "sweepScenarios", auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"ontology":        "mro",
		"ontologyVersion": int64(5),
		"actionType":      body["actionType"],
		"ephemeral":       true,
		"totalVariants":   2,
		"validVariants":   2,
		"metrics":         []any{},
		"variants": []any{
			map[string]any{
				"variantIndex": 0, "name": "v0", "gridValues": map[string]any{"priority": 1},
				"parameters": map[string]any{"priority": 1}, "valid": true, "status": "EPHEMERAL",
				"stepCount": 1, "pendingEffectCount": 0, "metrics": []any{}, "isParetoOptimal": true,
			},
		},
		"scenarios":   []any{},
		"objectDiffs": []any{},
	}, nil
}

func (f *fakeBackend) MaterializeScenarioSweep(_ context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	f.record(call{op: "materializeScenarioSweep", auth: h.Get("Authorization"), body: body})
	return map[string]any{
		"scenarioId": "ri.scenario.swept-1",
		"name":       body["name"],
		"status":     "OPEN",
	}, nil
}

// authFunc accepts a request when the function returns nil.
type authFunc func(r *http.Request) error

func (f authFunc) Authenticate(r *http.Request) (auth.Principal, error) {
	if err := f(r); err != nil {
		return auth.Principal{}, err
	}
	return auth.Principal{ID: "alice", Kind: auth.KindUser}, nil
}

type gqlResp struct {
	Status int
	Data   map[string]any
	Errors []struct {
		Message    string         `json:"message"`
		Extensions map[string]any `json:"extensions"`
	}
}

func newGateway(t *testing.T, lim Limits) (*Gateway, *fakeBackend, string) {
	t.Helper()
	be := &fakeBackend{}
	g := &Gateway{Ontologies: fixedOnt{loadOntology(t)}, Backend: be, Limits: lim}
	srv := httptest.NewServer(g.Routes())
	t.Cleanup(srv.Close)
	return g, be, srv.URL
}

func do(t *testing.T, base, query string, vars map[string]any) gqlResp {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	req, _ := http.NewRequest(http.MethodPost, base+"/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer user-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out gqlResp
	_ = json.NewDecoder(resp.Body).Decode(&out)
	out.Status = resp.StatusCode
	return out
}

func TestQueryObjectAndLinks(t *testing.T) {
	_, be, url := newGateway(t, Limits{})
	out := do(t, url, `{ workOrder(pk: "WO-1") { pk version status priority estimatedCost redacted
		aircraft { pk tailNumber status flightHours } technician { pk } } }`, nil)
	if out.Status != 200 || len(out.Errors) > 0 {
		t.Fatalf("%d %+v", out.Status, out.Errors)
	}
	wo := out.Data["workOrder"].(map[string]any)
	if wo["pk"] != "WO-1" || wo["status"] != "OPEN" || wo["priority"] != float64(3) || wo["estimatedCost"] != nil || wo["version"] != float64(3) {
		t.Errorf("workOrder = %v", wo)
	}
	if r := wo["redacted"].([]any); len(r) != 1 || r[0] != "estimatedCost" {
		t.Errorf("redacted = %v", r)
	}
	if a := wo["aircraft"].(map[string]any); a["tailNumber"] != "B-1234" || a["status"] != "ACTIVE" || a["flightHours"] != 12.5 {
		t.Errorf("aircraft = %v", a)
	}
	if wo["technician"] != nil {
		t.Errorf("no visible technician must be null: %v", wo["technician"])
	}
	if be.calls[0].auth != "Bearer user-token" {
		t.Errorf("credentials not forwarded: %+v", be.calls[0])
	}
	missing := do(t, url, `{ workOrder(pk: "WO-404") { pk } }`, nil)
	if len(missing.Errors) > 0 || missing.Data["workOrder"] != nil {
		t.Errorf("a missing or hidden object is null without an error: %+v", missing)
	}
}

func TestSearchAndAggregate(t *testing.T) {
	_, be, url := newGateway(t, Limits{})
	out := do(t, url, `query($w: JSON) { workOrderSearch(where: $w, orderBy: [{field: priority, direction: DESC}], pageSize: 5) {
		data { pk } nextPageToken visibility } }`, map[string]any{"w": map[string]any{"eq": map[string]any{"field": "status", "value": "OPEN"}}})
	if len(out.Errors) > 0 {
		t.Fatalf("%+v", out.Errors)
	}
	page := out.Data["workOrderSearch"].(map[string]any)
	if page["nextPageToken"] != "t2" || page["visibility"] != "pushdown" || len(page["data"].([]any)) != 1 {
		t.Errorf("page = %v", page)
	}
	body := be.last().body
	raw, _ := json.Marshal(body)
	if !strings.Contains(string(raw), `"orderBy":[{"direction":"desc","field":"priority"}]`) || body["pageSize"] != 5 ||
		!strings.Contains(string(raw), `"where":{"eq":{"field":"status","value":"OPEN"}}`) {
		t.Errorf("search body = %s", raw)
	}
	agg := do(t, url, `{ workOrderAggregate(groupBy: [tailNumber], metrics: [{op: COUNT}]) { groups { group metrics } truncated visibility } }`, nil)
	if len(agg.Errors) > 0 {
		t.Fatalf("%+v", agg.Errors)
	}
	raw, _ = json.Marshal(be.last().body)
	if !strings.Contains(string(raw), `"groupBy":["tailNumber"]`) || !strings.Contains(string(raw), `"op":"count"`) {
		t.Errorf("aggregate body = %s", raw)
	}
}

func TestMutations(t *testing.T) {
	_, be, url := newGateway(t, Limits{})
	out := do(t, url, `mutation { assignWorkOrder(parameters: {workOrder: "WO-1", technician: "T-1"}, idempotencyKey: "k1") {
		actionRid status validation { result criteria { index passed } } edits } }`, nil)
	if len(out.Errors) > 0 {
		t.Fatalf("%+v", out.Errors)
	}
	res := out.Data["assignWorkOrder"].(map[string]any)
	if res["status"] != "COMMITTED" || res["actionRid"] != "ri.run.1" {
		t.Errorf("result = %v", res)
	}
	c := be.last()
	if c.op != "apply:assignWorkOrder" || c.idem != "k1" || c.body["workOrder"] != "WO-1" || c.body["technician"] != "T-1" || c.auth != "Bearer user-token" {
		t.Errorf("apply call = %+v", c)
	}
	do(t, url, `mutation { assignWorkOrder(parameters: {workOrder: "WO-1", technician: "T-1"}, validateOnly: true) { status } }`, nil)
	if be.last().op != "validate:assignWorkOrder" {
		t.Errorf("validateOnly must call validate: %+v", be.last())
	}
	bad := do(t, url, `mutation { assignWorkOrder(parameters: {workOrder: "WO-DONE", technician: "T-1"}) { status } }`, nil)
	if len(bad.Errors) != 1 || bad.Errors[0].Extensions["code"] != "SUBMISSION_CRITERIA_FAILED" || bad.Errors[0].Extensions["status"] != float64(422) {
		t.Errorf("backend errors keep their code: %+v", bad.Errors)
	}
	missing := do(t, url, `mutation { assignWorkOrder(parameters: {workOrder: "WO-1"}) { status } }`, nil)
	if len(missing.Errors) == 0 {
		t.Error("a missing required parameter must fail validation")
	}
}

func TestLimits(t *testing.T) {
	_, _, url := newGateway(t, Limits{MaxDepth: 4, MaxComplexity: 500})
	deep := do(t, url, `{ workOrder(pk: "WO-1") { technician { workOrders { technician { workOrders { pk } } } } } }`, nil)
	if deep.Status != 400 || deep.Errors[0].Extensions["code"] != "QUERY_TOO_DEEP" {
		t.Errorf("deep: %d %+v", deep.Status, deep.Errors)
	}
	costly := do(t, url, `{ workOrderSearch(pageSize: 1000) { data { pk status } } }`, nil)
	if costly.Status != 400 || costly.Errors[0].Extensions["code"] != "QUERY_TOO_COMPLEX" {
		t.Errorf("costly: %d %+v", costly.Status, costly.Errors)
	}
	viaFragment := do(t, url, `query { workOrderSearch(pageSize: 1000) { ...F } } fragment F on WorkOrderPage { data { pk status } }`, nil)
	if viaFragment.Status != 400 {
		t.Errorf("fragments must count: %d", viaFragment.Status)
	}
	// Introspection is exempt from the depth limit.
	intro := do(t, url, `{ __schema { types { name fields { name type { name ofType { name ofType { name } } } } } } }`, nil)
	if intro.Status != 200 || len(intro.Errors) > 0 {
		t.Errorf("introspection: %d %+v", intro.Status, intro.Errors)
	}
}

func TestTransport(t *testing.T) {
	g, _, base := newGateway(t, Limits{})
	resp, _ := http.Get(base + "/graphql?query=" + url.QueryEscape(`mutation { assignWorkOrder(parameters: {workOrder: "WO-1", technician: "T-1"}) { status } }`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("mutation over GET: %d", resp.StatusCode)
	}
	resp, _ = http.Get(base + "/graphql?query=" + url.QueryEscape(`{ ontology { apiName version } }`))
	var out gqlResp
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != 200 || out.Data["ontology"].(map[string]any)["apiName"] != "mro" {
		t.Errorf("query over GET: %d %+v", resp.StatusCode, out)
	}
	resp, _ = http.Post(base+"/graphql", "application/x-www-form-urlencoded", strings.NewReader("query={ontology{apiName}}"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("form post: %d", resp.StatusCode)
	}

	ont := loadOntology(t)
	a, _ := g.schemaFor(ont)
	b, _ := g.schemaFor(ont)
	if a != b {
		t.Error("the schema must be cached per ontology version")
	}
}

func TestAuthenticationRequired(t *testing.T) {
	g := &Gateway{Ontologies: fixedOnt{loadOntology(t)}, Backend: &fakeBackend{}, Auth: authFunc(func(r *http.Request) error {
		if r.Header.Get("Authorization") == "" {
			return errors.New("missing token")
		}
		return nil
	})}
	srv := httptest.NewServer(g.Routes())
	defer srv.Close()
	resp, _ := http.Post(srv.URL+"/graphql", "application/json", strings.NewReader(`{"query":"{ ontology { apiName } }"}`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("unauthenticated: %d", resp.StatusCode)
	}
	if out := do(t, srv.URL, `{ ontology { apiName } }`, nil); out.Status != 200 {
		t.Errorf("authenticated: %d", out.Status)
	}
}

func TestSchemaForExample(t *testing.T) {
	b, err := buildSchema(loadOntology(t), &fakeBackend{}, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"workOrderSearch", "objectSetSearch", "workOrders", "parts"} {
		if !b.listFields[f] {
			t.Errorf("%s must count as a list field", f)
		}
	}
	if b.listFields["technician"] {
		t.Error("a to-one link is not a list field")
	}
	if b.schema.QueryType().Fields()["workOrder"] == nil || b.schema.MutationType().Fields()["groundAircraft"] == nil {
		t.Error("query and mutation fields missing")
	}
	if b.schema.Type("WorkOrderStatus") == nil {
		t.Error("value-type enums become GraphQL enums")
	}
}

func TestInterfaceAndHybridSearchQueries(t *testing.T) {
	ont := loadOntology(t)
	ont.ObjectTypes["WorkOrder"].Search = &spec.SearchConfig{
		Enabled:    true,
		TextFields: []string{"summary", "description"},
	}
	be := &fakeBackend{}
	g := &Gateway{Ontologies: fixedOnt{ont}, Backend: be}
	srv := httptest.NewServer(g.Routes())
	defer srv.Close()

	// Interface search + inline fragment on concrete WorkOrder member + aggregate.
	ifOut := do(t, srv.URL, `{
		statusTrackedSearch(where: {eq: {field: "status", value: "OPEN"}}, orderBy: [{field: status, direction: ASC}], pageSize: 5) {
			visibility
			data {
				type
				pk
				status
				object {
					... on WorkOrder { priority tailNumber }
					... on Aircraft { flightHours }
				}
			}
		}
		statusTrackedAggregate(groupBy: [status], metrics: [{op: COUNT}], limit: 10) {
			visibility
			groups { group metrics }
		}
	}`, nil)
	if ifOut.Status != 200 || len(ifOut.Errors) > 0 {
		t.Fatalf("interface query: %d %+v", ifOut.Status, ifOut.Errors)
	}
	stPage := ifOut.Data["statusTrackedSearch"].(map[string]any)
	if stPage["visibility"] != "scatter" {
		t.Errorf("visibility = %v", stPage["visibility"])
	}
	first := stPage["data"].([]any)[0].(map[string]any)
	if first["type"] != "WorkOrder" || first["pk"] != "WO-1" || first["status"] != "OPEN" {
		t.Errorf("interface item = %v", first)
	}
	concrete := first["object"].(map[string]any)
	if concrete["priority"] != float64(3) || concrete["tailNumber"] != "B-1234" {
		t.Errorf("inline fragment = %v", concrete)
	}

	// Text, semantic, and hybrid RRF search with where filter.
	hybOut := do(t, srv.URL, `query($w: JSON) {
		workOrderTextSearch(query: "leak", where: $w, pageSize: 3) {
			data { score object { pk status } }
		}
		workOrderSemanticSearch(query: "leak", where: $w, k: 4) {
			data { score object { pk } }
		}
		workOrderHybridSearch(query: "leak", where: $w, pageSize: 5, k: 10, textWeight: 1.5, vectorWeight: 0.5) {
			visibility
			data { score object { pk priority } }
		}
	}`, map[string]any{"w": map[string]any{"eq": map[string]any{"field": "status", "value": "OPEN"}}})
	if hybOut.Status != 200 || len(hybOut.Errors) > 0 {
		t.Fatalf("search query: %d %+v", hybOut.Status, hybOut.Errors)
	}
	hybPage := hybOut.Data["workOrderHybridSearch"].(map[string]any)
	hybHit := hybPage["data"].([]any)[0].(map[string]any)
	if hybHit["score"] != 0.032 || hybHit["object"].(map[string]any)["pk"] != "WO-1" {
		t.Errorf("hybrid hit = %v", hybHit)
	}
	last, ok := be.lastOp("hybridSearch")
	if !ok || last.typ != "WorkOrder" || last.body["textWeight"] != 1.5 || last.body["vectorWeight"] != 0.5 {
		t.Errorf("hybrid backend call = %+v (found=%v)", last, ok)
	}

	// ObjectSet queries (handle lookup, inline/ref search with concrete fragment, aggregate).
	osAst := map[string]any{
		"searchAround": map[string]any{
			"from": map[string]any{"base": map[string]any{"objectType": "Aircraft"}},
			"link": "workOrders",
		},
	}
	osOut := do(t, srv.URL, `query($os: JSON!) {
		found: objectSet(id: "os-1")
		missing: objectSet(id: "os-404")
		objectSetSearch(objectSet: $os, orderBy: [{field: "priority", direction: DESC}], pageSize: 5) {
			nextPageToken
			visibility
			data {
				type
				pk
				properties
				object {
					... on WorkOrder { status priority }
				}
			}
		}
		objectSetAggregate(objectSet: $os, groupBy: ["status"], metrics: [{op: COUNT}], limit: 10) {
			groups { group metrics }
			visibility
		}
	}`, map[string]any{"os": osAst})
	if osOut.Status != 200 || len(osOut.Errors) > 0 {
		t.Fatalf("objectSet query: %d %+v", osOut.Status, osOut.Errors)
	}
	if osOut.Data["found"].(map[string]any)["objectSetId"] != "os-1" || osOut.Data["missing"] != nil {
		t.Errorf("objectSet lookup = %v / %v", osOut.Data["found"], osOut.Data["missing"])
	}
	osPage := osOut.Data["objectSetSearch"].(map[string]any)
	osItem := osPage["data"].([]any)[0].(map[string]any)
	if osPage["nextPageToken"] != "os-t2" || osItem["pk"] != "WO-1" || osItem["object"].(map[string]any)["priority"] != float64(3) {
		t.Errorf("objectSetSearch = %v", osPage)
	}
	osAgg := osOut.Data["objectSetAggregate"].(map[string]any)
	if len(osAgg["groups"].([]any)) != 1 {
		t.Errorf("objectSetAggregate = %v", osAgg)
	}
}

func TestFunctionTypesStructGeoPointAndScenarioHeader(t *testing.T) {
	ont := loadOntology(t)
	ont.ObjectTypes["WorkOrder"].Properties["location"] = &spec.Property{
		APIName:     "location",
		Type:        spec.TypeRef{Base: spec.TGeoPoint},
		Sensitivity: spec.SensInternal,
	}
	ont.ObjectTypes["WorkOrder"].Properties["hangarSpec"] = &spec.Property{
		APIName:     "hangarSpec",
		Type:        spec.TypeRef{Base: spec.TStruct},
		Sensitivity: spec.SensInternal,
		FieldOrder:  []string{"bay", "dimensions"},
		Fields: map[string]*spec.StructField{
			"bay": {APIName: "bay", Type: spec.TypeRef{Base: spec.TString}, Required: true},
			"dimensions": {
				APIName:    "dimensions",
				Type:       spec.TypeRef{Base: spec.TStruct},
				FieldOrder: []string{"spanM"},
				Fields: map[string]*spec.StructField{
					"spanM": {APIName: "spanM", Type: spec.TypeRef{Base: spec.TDouble}, Required: true},
				},
			},
		},
	}
	ont.ObjectTypes["WorkOrder"].PropertyOrder = append(ont.ObjectTypes["WorkOrder"].PropertyOrder, "location", "hangarSpec")
	ont.FunctionTypes = map[string]*spec.FunctionType{
		"estimateFleetCost": {
			APIName:     "estimateFleetCost",
			DisplayName: "Estimate Fleet Cost",
			ParamOrder:  []string{"orders", "center", "options"},
			Parameters: map[string]*spec.FunctionParam{
				"orders": {APIName: "orders", Type: spec.FunctionDataType{Kind: spec.FKindObjectSet, ObjectType: "WorkOrder"}, Required: true},
				"center": {APIName: "center", Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TGeoPoint}}},
				"options": {
					APIName:    "options",
					Type:       spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
					FieldOrder: []string{"markup"},
					Fields: map[string]*spec.StructField{
						"markup": {APIName: "markup", Type: spec.TypeRef{Base: spec.TDouble}, Required: true},
					},
				},
			},
			Output: spec.FunctionOutput{
				Type:       spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
				FieldOrder: []string{"totalUsd", "count", "nearest"},
				Fields: map[string]*spec.StructField{
					"totalUsd": {APIName: "totalUsd", Type: spec.TypeRef{Base: spec.TDouble}, Required: true},
					"count":    {APIName: "count", Type: spec.TypeRef{Base: spec.TInteger}, Required: true},
					"nearest":  {APIName: "nearest", Type: spec.TypeRef{Base: spec.TGeoPoint}},
				},
			},
		},
	}

	be := &fakeBackend{}
	g := &Gateway{Ontologies: fixedOnt{ont}, Backend: be}
	srv := httptest.NewServer(g.Routes())
	defer srv.Close()

	q := `query($os: JSON!) {
		estimateFleetCost(orders: $os, center: {lat: 31.14, lon: 121.8}, options: {markup: 1.15}) {
			totalUsd
			count
			nearest { lat lon }
		}
	}`
	body, _ := json.Marshal(map[string]any{
		"query":     q,
		"variables": map[string]any{"os": map[string]any{"base": map[string]any{"objectType": "WorkOrder"}}},
	})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer user-token")
	req.Header.Set("X-Onto-Scenario", "scn-99")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out gqlResp
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 200 || len(out.Errors) > 0 {
		t.Fatalf("status=%d errors=%+v", resp.StatusCode, out.Errors)
	}
	fnRes := out.Data["estimateFleetCost"].(map[string]any)
	if fnRes["totalUsd"] != 4200.5 || fnRes["count"] != float64(2) {
		t.Fatalf("estimateFleetCost = %v", fnRes)
	}
	if nearest := fnRes["nearest"].(map[string]any); nearest["lat"] != 31.14 || nearest["lon"] != 121.8 {
		t.Errorf("nearest = %v", nearest)
	}
	last := be.last()
	if last.op != "function:estimateFleetCost" || last.scenario != "scn-99" {
		t.Fatalf("backend call = %+v", last)
	}

	// Verify typed struct & GeoPoint GraphQL object types were generated on WorkOrder.
	built, err := g.schemaFor(ont)
	if err != nil {
		t.Fatal(err)
	}
	if built.schema.Type("WorkOrderHangarSpec") == nil || built.schema.Type("WorkOrderHangarSpecDimensions") == nil {
		t.Errorf("expected typed struct GraphQL types on WorkOrder")
	}
	if built.schema.Type("GeoPoint") == nil {
		t.Errorf("expected GeoPoint GraphQL type")
	}

	ctxOut := do(t, srv.URL, `{ objectsContext(seeds: [{type: "WorkOrder", pk: "WO-1"}], maxHops: 1, maxTokens: 1000) { markdown usedTokens citations { rid type pk } } }`, nil)
	if ctxOut.Status != 200 || len(ctxOut.Errors) > 0 {
		t.Fatalf("objectsContext: %d %+v", ctxOut.Status, ctxOut.Errors)
	}
	if !strings.Contains(ctxOut.Data["objectsContext"].(map[string]any)["markdown"].(string), "ri.wo.WO-1") {
		t.Errorf("objectsContext = %v", ctxOut.Data["objectsContext"])
	}
}

type limitedAuth []string

func (l limitedAuth) Authenticate(*http.Request) (auth.Principal, error) {
	return auth.Principal{ID: "alice", Kind: auth.KindUser, AllowedOntologies: l}, nil
}

func TestTokensOfOtherOntologiesAreRefused(t *testing.T) {
	for ont, want := range map[string]int{"mro": http.StatusOK, "supply_chain": http.StatusForbidden} {
		g := &Gateway{Ontologies: fixedOnt{loadOntology(t)}, Backend: &fakeBackend{}, Auth: limitedAuth{ont}}
		srv := httptest.NewServer(g.Routes())
		if out := do(t, srv.URL, `{ ontology { apiName } }`, nil); out.Status != want {
			t.Errorf("token limited to %s: %d, want %d", ont, out.Status, want)
		}
		srv.Close()
	}
	g := &Gateway{Ontologies: fixedOnt{loadOntology(t)}, Backend: &fakeBackend{}, Auth: authFunc(func(*http.Request) error { return auth.OntologyNotAllowed("mro") })}
	srv := httptest.NewServer(g.Routes())
	defer srv.Close()
	if out := do(t, srv.URL, `{ ontology { apiName } }`, nil); out.Status != http.StatusForbidden {
		t.Errorf("signed in without the right: %d, want 403", out.Status)
	}
}

func TestLinkedFieldsAnalyticsAsOfSavedObjectSetsFormulaBatchAndUndo(t *testing.T) {
	_, be, base := newGateway(t, Limits{})

	// 1. 1-hop single-valued FK linked orderBy & groupBy + COUNT_DISTINCT + PERCENTILE + groupByBuckets + asOf.
	out := do(t, base, `{
		workOrder(pk: "WO-1", asOf: "2026-01-01T00:00:00Z") {
			pk
			aircraft(asOf: "2026-01-01T00:00:00Z") { pk tailNumber }
		}
		workOrderSearch(
			orderBy: [{ field: aircraft_baseAirport, direction: ASC }, { field: priority, direction: DESC }],
			pageSize: 5,
			asOf: "2026-01-01T00:00:00Z"
		) {
			data { pk }
		}
		workOrderAggregate(
			groupBy: [aircraft_baseAirport],
			groupByBuckets: [
				{ field: "dueAt", kind: DATE_HISTOGRAM, interval: MONTH, timeZone: "UTC", name: "dueMonth" },
				{ field: "priority", kind: RANGE, name: "prioBand", ranges: [{ label: "low", to: 3 }, { label: "high", from: 3 }] }
			],
			metrics: [
				{ op: COUNT, name: "total" },
				{ op: COUNT_DISTINCT, field: "tailNumber", name: "distinctTails" },
				{ op: PERCENTILE, field: "priority", percentile: 0.95, name: "p95Priority" }
			],
			asOf: "2026-01-01T00:00:00Z"
		) {
			groups { group metrics }
		}
	}`, nil)
	if out.Status != 200 || len(out.Errors) > 0 {
		t.Fatalf("linked/analytics/asOf query: %d %+v", out.Status, out.Errors)
	}
	getAtCall, ok := be.lastOp("getAt")
	if !ok || getAtCall.body["asOf"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("expected getAt with asOf, got %+v", getAtCall)
	}
	linkCall, ok := be.lastOp("links:aircraft")
	if !ok || linkCall.body["asOf"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("expected links:aircraft with asOf, got %+v", linkCall)
	}
	searchCall, ok := be.lastOp("search")
	if !ok {
		t.Fatalf("missing search call")
	}
	rawSearch, _ := json.Marshal(searchCall.body)
	if !strings.Contains(string(rawSearch), `"field":"aircraft.baseAirport"`) || !strings.Contains(string(rawSearch), `"asOf":"2026-01-01T00:00:00Z"`) {
		t.Errorf("search body = %s", rawSearch)
	}
	aggCall, ok := be.lastOp("aggregate")
	if !ok {
		t.Fatalf("missing aggregate call")
	}
	rawAgg, _ := json.Marshal(aggCall.body)
	for _, want := range []string{
		`"groupBy":["aircraft.baseAirport"]`,
		`"kind":"dateHistogram"`,
		`"interval":"month"`,
		`"kind":"range"`,
		`"op":"countDistinct"`,
		`"op":"percentile"`,
		`"percentile":0.95`,
		`"asOf":"2026-01-01T00:00:00Z"`,
	} {
		if !strings.Contains(string(rawAgg), want) {
			t.Errorf("aggregate body missing %s: %s", want, rawAgg)
		}
	}

	// 2. SavedObjectSets list/get/search/aggregate + timeseriesFormula.
	sosOut := do(t, base, `{
		savedObjectSets(kind: "DYNAMIC", visibility: "ORG") { objectSetId name kind resultType }
		found: savedObjectSet(id: "sos_1") { objectSetId name }
		missing: savedObjectSet(id: "sos_404") { objectSetId }
		savedObjectSetSearch(id: "sos_1", orderBy: [{ field: "aircraft.baseAirport", direction: ASC }], pageSize: 5, asOf: "2026-01-01T00:00:00Z") {
			nextPageToken
			data { pk }
		}
		savedObjectSetAggregate(id: "sos_1", groupBy: ["aircraft.baseAirport"], metrics: [{ op: P95, field: "priority", name: "p95" }], asOf: "2026-01-01T00:00:00Z") {
			groups { group metrics }
		}
		timeseriesFormula(
			series: [{ alias: "egt", objectType: "Aircraft", pk: "B-1234", property: "engineEgtSeries", interval: "1h", agg: "avg" }],
			steps: [{ output: "egt_ma", op: "rollingMean", input: "egt", window: 3 }],
			limit: 50
		) {
			ontologyVersion
			series { alias op unit points { ts value } }
		}
	}`, nil)
	if sosOut.Status != 200 || len(sosOut.Errors) > 0 {
		t.Fatalf("savedObjectSets & formula query: %d %+v", sosOut.Status, sosOut.Errors)
	}
	if sosOut.Data["missing"] != nil || sosOut.Data["found"].(map[string]any)["objectSetId"] != "sos_1" {
		t.Errorf("savedObjectSet lookup = %v / %v", sosOut.Data["found"], sosOut.Data["missing"])
	}
	tsRes := sosOut.Data["timeseriesFormula"].(map[string]any)
	if len(tsRes["series"].([]any)) != 1 {
		t.Errorf("timeseriesFormula = %v", tsRes)
	}

	// 3. Atomic batch action & undoAction mutations.
	mutOut := do(t, base, `mutation {
		assignWorkOrderBatch(
			inputs: [{ workOrder: "WO-1", technician: "T-1" }, { workOrder: "WO-2", technician: "T-2" }],
			atomic: true
		) {
			atomic
			results { index result { actionRid status } }
		}
		undoAction(actionRid: "ri.run.batch.0", reason: "rollback test", force: true) {
			undoActionRid
			revertedActionRid
			status
			notices
		}
	}`, nil)
	if mutOut.Status != 200 || len(mutOut.Errors) > 0 {
		t.Fatalf("batch/undo mutation: %d %+v", mutOut.Status, mutOut.Errors)
	}
	batchRes := mutOut.Data["assignWorkOrderBatch"].(map[string]any)
	if batchRes["atomic"] != true || len(batchRes["results"].([]any)) != 1 {
		t.Errorf("batchRes = %v", batchRes)
	}
	batchCall, ok := be.lastOp("applyBatch:assignWorkOrder")
	if !ok || batchCall.body["atomic"] != true {
		t.Errorf("batchCall = %+v", batchCall)
	}
	undoRes := mutOut.Data["undoAction"].(map[string]any)
	if undoRes["undoActionRid"] != "ri.run.undo.1" || undoRes["revertedActionRid"] != "ri.run.batch.0" {
		t.Errorf("undoRes = %v", undoRes)
	}
	undoCall, ok := be.lastOp("undo:ri.run.batch.0")
	if !ok || undoCall.body["reason"] != "rollback test" || undoCall.body["force"] != true {
		t.Errorf("undoCall = %+v", undoCall)
	}
}
