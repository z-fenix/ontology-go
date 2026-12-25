package oms

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/automate"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func (h *Handler) listAutomationRuns(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := automate.ListRunHistory(r.Context(), pool, ont.APIName, r.URL.Query().Get("automation"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) { // object keys and error texts are for owners, like the dead-letter list
		for i := range runs {
			runs[i].PK, runs[i].ErrorMessage = "", ""
		}
	}
	names := make([]string, 0, len(ont.Automations))
	for k := range ont.Automations {
		names = append(names, k)
	}
	sort.Strings(names)
	autos := make([]*spec.AutomationType, 0, len(names))
	for _, n := range names {
		autos = append(autos, ont.Automations[n])
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":    ont.APIName,
		"automations": autos,
		"runs":        runs,
	})
}

func (h *Handler) dryRunAutomation(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	autoName := chi.URLParam(r, "name")
	at := ont.Automations[autoName]
	if at == nil {
		httpx.WriteError(w, r, apperr.NotFound("automation %q not found", autoName))
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	var targetOT string
	var targetIface string
	switch {
	case at.Trigger.Event != nil:
		targetOT = at.Trigger.Event.ObjectType
		targetIface = at.Trigger.Event.InterfaceType
	case at.Trigger.ObjectSet != nil:
		targetOT = at.Trigger.ObjectSet.ObjectType
		targetIface = at.Trigger.ObjectSet.InterfaceType
	case at.Trigger.TimeSeries != nil:
		targetOT = at.Trigger.TimeSeries.ObjectType
	}

	var targetTypes []string
	if targetOT != "" {
		if ot := ont.ObjectTypes[targetOT]; ot != nil && !ot.IsVirtual() {
			targetTypes = []string{targetOT}
		}
	} else if targetIface != "" {
		for name, ot := range ont.ObjectTypes {
			if ot != nil && !ot.IsVirtual() && ot.ImplementsInterface(targetIface) {
				targetTypes = append(targetTypes, name)
			}
		}
		sort.Strings(targetTypes)
	}

	var candidates []*objstore.Object
	var objStore *objstore.Store
	if len(targetTypes) > 0 {
		objStore = objstore.New(pool)
		needCandidates := at.Trigger.ObjectSet == nil || at.Trigger.ObjectSet.Mode != "THRESHOLD"
		if !needCandidates {
			for _, tn := range targetTypes {
				if _, ok := automate.TranslateConditionToWhere(ont.ObjectTypes[tn], at.Trigger.ObjectSet.Condition); !ok {
					needCandidates = true
					break
				}
			}
		}
		if needCandidates {
			perLimit := 100 / len(targetTypes)
			if perLimit < 10 {
				perLimit = 10
			}
			for _, tn := range targetTypes {
				objs, _, serr := objStore.Search(r.Context(), ont, tn, objstore.SearchQuery{Limit: perLimit})
				if serr != nil {
					httpx.WriteError(w, r, serr)
					return
				}
				candidates = append(candidates, objs...)
			}
		}
	}
	historyOT := targetOT
	if historyOT == "" && targetIface != "" {
		historyOT = "@" + targetIface
	}

	started := time.Now()
	// It reads what the automation reads: the same addresses, credentials and egress policy.
	series := automate.SeriesReader{HTTP: h.egress.Client(8 * time.Second), Egress: h.egress}
	if h.secrets != nil {
		series.Secrets = h.secrets
	}
	res, err := automate.DryRunWithStore(r.Context(), ont, at, objStore, candidates, series)
	if err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("DRY_RUN_FAILED", "%v", err))
		return
	}
	_ = automate.RecordRunHistory(r.Context(), pool, automate.RunHistoryEntry{
		Ontology:       ont.APIName,
		AutomationName: at.APIName,
		TriggerKind:    res.TriggerKind,
		Status:         "DRY_RUN",
		ObjectType:     historyOT,
		ActionType:     at.Action.Type,
		Summary:        res.Summary,
		DurationMs:     int(time.Since(started).Milliseconds()),
	})
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) listAutomationDLQ(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := automate.ListDeadLetters(r.Context(), pool, chi.URLParam(r, "ont"), r.URL.Query().Get("status"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": items})
}

func (h *Handler) replayAutomationDLQ(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id := chi.URLParam(r, "id")
	entry, err := automate.GetDeadLetter(r.Context(), pool, ont.APIName, id)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteError(w, r, apperr.NotFound("automation dead-letter %q not found", id))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	actionBase := strings.TrimRight(os.Getenv("ONTO_ACTION_URL"), "/")
	if actionBase == "" {
		actionBase = "http://action-service:8081"
	}
	body, _ := json.Marshal(map[string]any{"parameters": entry.RenderedParams})
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/actions/%s/apply", actionBase, ont.APIName, entry.ActionType),
		bytes.NewReader(body))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if authHdr := r.Header.Get("Authorization"); authHdr != "" {
		req.Header.Set("Authorization", authHdr)
	} else {
		p := principalFrom(r)
		req.Header.Set("X-Actor", p.ID)
		req.Header.Set("X-Actor-Kind", "SERVICE")
	}
	req.Header.Set(tenant.OrgHeader, tenant.OrgFrom(r.Context()))

	started := time.Now()
	resp, derr := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	durMs := int(time.Since(started).Milliseconds())
	if derr != nil {
		_ = automate.UpdateDeadLetterStatus(r.Context(), pool, ont.APIName, id, "PENDING", derr.Error())
		httpx.WriteError(w, r, apperr.New(http.StatusBadGateway, "REPLAY_FAILED", "action replay failed: %v", derr))
		return
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		errMsg := fmt.Sprintf("action-service HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
		_ = automate.UpdateDeadLetterStatus(r.Context(), pool, ont.APIName, id, "PENDING", errMsg)
		_ = automate.RecordRunHistory(r.Context(), pool, automate.RunHistoryEntry{
			Ontology: ont.APIName, AutomationName: entry.AutomationName, TriggerKind: entry.TriggerKind,
			Status: "FAILED", ObjectType: entry.ObjectType, PK: entry.PK, ActionType: entry.ActionType,
			Summary: "DLQ replay failed", ErrorMessage: errMsg, DurationMs: durMs,
		})
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"replayed": false, "error": errMsg})
		return
	}

	var actionOut struct {
		ActionRID  string `json:"actionRid"`
		Status     string `json:"status"`
		ApprovalID string `json:"approvalId"`
	}
	_ = json.Unmarshal(rawResp, &actionOut)
	status, summary := "SUCCEEDED", "DLQ replay succeeded"
	out := map[string]any{"replayed": true, "actionRid": actionOut.ActionRID}
	if actionOut.Status == "PENDING_APPROVAL" { // nothing has changed yet
		status, summary = actionOut.Status, "DLQ replay waits for approval "+actionOut.ApprovalID
		out["status"], out["approvalId"] = actionOut.Status, actionOut.ApprovalID
	}
	_ = automate.UpdateDeadLetterStatus(r.Context(), pool, ont.APIName, id, "REPLAYED", "")
	_ = automate.RecordRunHistory(r.Context(), pool, automate.RunHistoryEntry{
		Ontology: ont.APIName, AutomationName: entry.AutomationName, TriggerKind: entry.TriggerKind,
		Status: status, ObjectType: entry.ObjectType, PK: entry.PK, ActionType: entry.ActionType,
		ActionRID: actionOut.ActionRID, Summary: summary, DurationMs: durMs,
	})
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) discardAutomationDLQ(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := automate.UpdateDeadLetterStatus(r.Context(), pool, chi.URLParam(r, "ont"), chi.URLParam(r, "id"), "DISCARDED", ""); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, r, apperr.NotFound("automation dead-letter %q not found", chi.URLParam(r, "id")))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"discarded": true})
}
