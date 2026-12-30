//go:build integration

package query

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
)

// purchaseOrderText repeats the table header, because replay reads only the rows that share a chunk with it.
func purchaseOrderText(poID string, rows int) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "poId: %s\nvendor: SkyWorks GmbH\ntotalAmount: 300.0\n", poID)
	for i := 1; i <= rows; i++ {
		if i%5 == 1 {
			sb.WriteString("\n| lineId | sku | amount |\n| --- | --- | --- |\n")
		}
		fmt.Fprintf(&sb, "| %s-L%d | SKU-%d | %d.0 |\n", poID, i, i, i)
	}
	return sb.String()
}

func orderLine(n int, fields map[string]any) map[string]any {
	return map[string]any{
		"stepId": fmt.Sprintf("line_%d", n), "relationName": "lines", "rowIndex": n - 1,
		"targetObjectType": "POLineItem", "targetActionType": "addPOLine", "fields": fields,
	}
}

func validOrderLine(n int) map[string]any {
	return orderLine(n, map[string]any{"lineId": fmt.Sprintf("LN-%d", n), "poId": "{{$batch.root}}", "sku": "SEAL-1", "amount": 1.0})
}

func subgraphOf(lines ...map[string]any) map[string]any {
	return map[string]any{"rootStepId": "root", "children": lines}
}

func (e *draftCommitEnv) openScenarios() []objstore.ScenarioMeta {
	e.t.Helper()
	list, err := e.scenarios.ListScenarios(e.ctx, e.ontName, "")
	if err != nil {
		e.t.Fatal(err)
	}
	var open []objstore.ScenarioMeta
	for _, m := range list {
		if m.Status == objstore.ScenarioOpen {
			open = append(open, m)
		}
	}
	return open
}

func (e *draftCommitEnv) scenarioSteps(id string) int {
	e.t.Helper()
	rec, err := e.scenarios.GetScenario(e.ctx, e.ontName, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return len(rec.Actions)
}

func (e *draftCommitEnv) draft(id any) map[string]any {
	e.t.Helper()
	resp, out := e.doJSON(http.MethodGet, fmt.Sprintf("/media-sets/drafts/%v", id), nil)
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("get draft status=%d body=%+v", resp.StatusCode, out)
	}
	return out
}

func TestIntegrationDraftWithTheMostRowsIsCommitted(t *testing.T) {
	env := newDraftCommitEnv(t)
	docID := env.ingest("po.md", purchaseOrderText("PO-1", 1))
	lines := make([]map[string]any, media.MaxSubgraphChildRows)
	for i := range lines {
		lines[i] = validOrderLine(i + 1)
	}
	for _, stage := range []bool{true, false} {
		draft := env.extract(docID, media.ExtractionModeSubgraph)
		resp, out := env.commit(draft["id"], map[string]any{"subgraphPayload": subgraphOf(lines...), "stageInScenario": stage})
		if resp.StatusCode != http.StatusOK || out["failedSteps"] != nil {
			t.Fatalf("stage=%v: status=%d body=%+v", stage, resp.StatusCode, out)
		}
	}
	if orders, got := env.productionRows(); orders != 1 || got != len(lines) {
		t.Errorf("production has po=%d lines=%d, want 1 and %d", orders, got, len(lines))
	}
}

func TestIntegrationPipelineLeavesDocumentsWithTooManyRowsToTheReviewer(t *testing.T) {
	env := newDraftCommitEnv(t)
	resp, pipe := env.doJSON(http.MethodPost, "/media-sets/"+env.mediaSetID+"/pipelines", map[string]any{
		"name": "orders", "targetObjectType": "PurchaseOrder", "targetActionType": "createPO", "providerMode": "replay",
		"extractionMode": "SUBGRAPH", "subgraphBlueprint": purchaseOrderBlueprint(),
		"autoCommitEnabled": true, "autoCommitThreshold": 0.5, "triggerOnIngest": false,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create pipeline: status=%d body=%+v", resp.StatusCode, pipe)
	}
	run := func(docID string) map[string]any {
		t.Helper()
		resp, out := env.doJSON(http.MethodPost, fmt.Sprintf("/media-sets/%s/pipelines/%v/run", env.mediaSetID, pipe["id"]), map[string]any{"documentId": docID})
		if resp.StatusCode >= 400 {
			t.Fatalf("run pipeline: status=%d body=%+v", resp.StatusCode, out)
		}
		return out
	}

	out := run(env.ingest("long.md", purchaseOrderText("PO-LONG", 120)))
	draft, _ := out["draft"].(map[string]any)
	payload, _ := draft["subgraphPayload"].(map[string]any)
	if children, _ := payload["children"].([]any); len(children) != media.MaxSubgraphChildRows {
		t.Errorf("the draft has %d rows, want %d", len(children), media.MaxSubgraphChildRows)
	}
	if warnings, _ := draft["warnings"].([]any); out["outcome"] != "PENDING_REVIEW" || len(warnings) != 1 {
		t.Errorf("outcome = %v, warnings = %v, want PENDING_REVIEW with one warning about the rows", out["outcome"], draft["warnings"])
	}
	if orders, lines := env.productionRows(); orders != 0 || lines != 0 {
		t.Errorf("production has po=%d lines=%d, want none", orders, lines)
	}

	if out := run(env.ingest("short.md", purchaseOrderText("PO-SHORT", 3))); out["outcome"] != "AUTO_COMMITTED" {
		t.Errorf("outcome of a short document = %v, want AUTO_COMMITTED", out["outcome"])
	}
	if orders, lines := env.productionRows(); orders != 1 || lines != 3 {
		t.Errorf("production has po=%d lines=%d, want 1 and 3", orders, lines)
	}
}

func TestIntegrationDraftWithTooManyRowsIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	env := newDraftCommitEnv(t)
	docID := env.ingest("po.md", purchaseOrderText("PO-1", 1))
	lines := make([]map[string]any, media.MaxSubgraphChildRows+1)
	for i := range lines {
		lines[i] = validOrderLine(i + 1)
	}
	for _, stage := range []bool{false, true} {
		draft := env.extract(docID, media.ExtractionModeSubgraph)
		resp, out := env.commit(draft["id"], map[string]any{"subgraphPayload": subgraphOf(lines...), "stageInScenario": stage})
		if resp.StatusCode != http.StatusBadRequest || out["errorCode"] != "SUBGRAPH_TOO_MANY_ROWS" {
			t.Errorf("stage=%v: status=%d body=%+v, want 400 SUBGRAPH_TOO_MANY_ROWS", stage, resp.StatusCode, out)
		}
		if got := env.openScenarios(); len(got) != 0 {
			t.Errorf("stage=%v: the refused commit left scenarios %+v", stage, got)
		}
	}
	if orders, lines := env.productionRows(); orders != 0 || lines != 0 {
		t.Errorf("production has po=%d lines=%d, want none", orders, lines)
	}
}

func TestIntegrationStagingReportsActionsThatFailed(t *testing.T) {
	env := newDraftCommitEnv(t)
	docID := env.ingest("po.md", purchaseOrderText("PO-1", 1))

	complete := env.extract(docID, media.ExtractionModeSubgraph)
	resp, out := env.commit(complete["id"], map[string]any{"stageInScenario": true})
	if resp.StatusCode != http.StatusOK || out["stagingStatus"] != "SUCCEEDED" || out["failedSteps"] != nil {
		t.Fatalf("complete staging: status=%d body=%+v, want stagingStatus SUCCEEDED and no failedSteps", resp.StatusCode, out)
	}

	partial := env.extract(docID, media.ExtractionModeSubgraph)
	noSKU := orderLine(2, map[string]any{"lineId": "LN-2", "poId": "{{$batch.root}}", "amount": 1.0})
	resp, out = env.commit(partial["id"], map[string]any{"stageInScenario": true, "subgraphPayload": subgraphOf(validOrderLine(1), noSKU)})
	if resp.StatusCode != http.StatusOK || out["stagedInScenario"] != true || out["stagingStatus"] != "PARTIAL_FAILED" {
		t.Fatalf("partial staging: status=%d body=%+v, want 200 with stagingStatus PARTIAL_FAILED", resp.StatusCode, out)
	}
	failed, _ := out["failedSteps"].([]any)
	if len(failed) != 1 {
		t.Fatalf("failedSteps = %+v, want the line without sku", out["failedSteps"])
	}
	step, _ := failed[0].(map[string]any)
	if step["stepId"] != "line_2" || step["actionType"] != "addPOLine" || fmt.Sprint(step["errorCode"]) == "" || fmt.Sprint(step["message"]) == "" {
		t.Errorf("failed step = %+v", step)
	}
	if got := env.scenarioSteps(fmt.Sprint(out["scenarioId"])); got != 2 {
		t.Errorf("the scenario holds %d actions, want the order and the valid line", got)
	}
	saved, _ := env.draft(partial["id"])["actionResponse"].(map[string]any)
	if saved["stagingStatus"] != "PARTIAL_FAILED" {
		t.Errorf("the draft keeps %+v, want the partial failure", saved)
	}
}

func TestIntegrationStagingThatStagesNothingFails(t *testing.T) {
	env := newDraftCommitEnv(t)
	draft := env.extract(env.ingest("po.md", purchaseOrderText("PO-1", 1)), media.ExtractionModeSubgraph)

	// Without the order the line has no parent, so nothing can be staged.
	resp, out := env.commit(draft["id"], map[string]any{"stageInScenario": true, "parameters": map[string]any{"vendor": nil}})
	if resp.StatusCode != http.StatusUnprocessableEntity || out["errorCode"] != "SCENARIO_STAGING_FAILED" {
		t.Fatalf("status=%d body=%+v, want 422 SCENARIO_STAGING_FAILED", resp.StatusCode, out)
	}
	details, _ := out["details"].(map[string]any)
	if failed, _ := details["failedSteps"].([]any); len(failed) != 2 {
		t.Errorf("details = %+v, want both failed steps", details)
	}
	if got := env.openScenarios(); len(got) != 0 {
		t.Errorf("the failed staging left scenarios %+v", got)
	}
	if after := env.draft(draft["id"]); after["status"] != "PENDING_REVIEW" {
		t.Errorf("draft status = %v, want PENDING_REVIEW", after["status"])
	}
}

func TestIntegrationSingleDraftIsStagedInScenario(t *testing.T) {
	env := newDraftCommitEnv(t)
	draft := env.extract(env.ingest("po.md", purchaseOrderText("PO-1", 0)), media.ExtractionModeSingle)

	resp, out := env.commit(draft["id"], map[string]any{"stageInScenario": true, "scenarioName": "Dry run"})
	if orders, _ := env.productionRows(); orders != 0 {
		t.Errorf("stageInScenario wrote %d orders to production", orders)
	}
	if resp.StatusCode != http.StatusOK || out["stagedInScenario"] != true || out["stagingStatus"] != "SUCCEEDED" {
		t.Fatalf("status=%d body=%+v, want the order staged", resp.StatusCode, out)
	}
	if got := env.scenarioSteps(fmt.Sprint(out["scenarioId"])); got != 1 {
		t.Errorf("the scenario holds %d actions, want 1", got)
	}
	if after := env.draft(draft["id"]); after["status"] != "PENDING_REVIEW" {
		t.Errorf("draft status = %v, want PENDING_REVIEW so that it can still be committed", after["status"])
	}
	if resp, out := env.commit(draft["id"], map[string]any{}); resp.StatusCode != http.StatusOK {
		t.Fatalf("commit after staging: status=%d body=%+v", resp.StatusCode, out)
	}
	if orders, _ := env.productionRows(); orders != 1 {
		t.Errorf("production has %d orders after the commit, want 1", orders)
	}
}

func (e *draftCommitEnv) newScenario() string {
	e.t.Helper()
	resp, out := e.send(http.MethodPost, e.actionURL, "/scenarios", "alice", "sys_admin", map[string]any{"name": "active"})
	if resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("create scenario: status=%d body=%+v", resp.StatusCode, out)
	}
	return fmt.Sprint(out["scenarioId"])
}

// The console sends X-Onto-Scenario with every request while a scenario is selected.
func TestIntegrationCommitInAnActiveScenarioLeavesTheDraftInReview(t *testing.T) {
	env := newDraftCommitEnv(t)
	active := env.newScenario()
	steps := 0
	for mode, actions := range map[string]int{media.ExtractionModeSingle: 1, media.ExtractionModeSubgraph: 2} {
		draft := env.extract(env.ingest("po-"+mode+".md", purchaseOrderText("PO-"+mode, 1)), mode)
		path := fmt.Sprintf("/media-sets/drafts/%v/commit", draft["id"])

		resp, out := env.sendInScenario(active, http.MethodPost, env.queryURL, path, "alice", "sys_admin", map[string]any{})
		if resp.StatusCode != http.StatusOK || out["stagedInScenario"] != true || out["scenarioId"] != active || out["stagingStatus"] != "SUCCEEDED" {
			t.Errorf("%s: status=%d body=%+v, want the draft staged in %s", mode, resp.StatusCode, out, active)
		}
		if steps += actions; env.scenarioSteps(active) != steps {
			t.Errorf("%s: the scenario holds %d actions, want %d", mode, env.scenarioSteps(active), steps)
		}
		if after := env.draft(draft["id"]); after["status"] != "PENDING_REVIEW" {
			t.Errorf("%s: draft status = %v, want PENDING_REVIEW", mode, after["status"])
		}
	}
	if orders, lines := env.productionRows(); orders != 0 || lines != 0 {
		t.Errorf("production has po=%d lines=%d, want none", orders, lines)
	}

	// A scenario that the request names comes before the active one.
	named := env.newScenario()
	draft := env.extract(env.ingest("po-named.md", purchaseOrderText("PO-NAMED", 0)), media.ExtractionModeSingle)
	resp, out := env.sendInScenario(active, http.MethodPost, env.queryURL, fmt.Sprintf("/media-sets/drafts/%v/commit", draft["id"]), "alice", "sys_admin",
		map[string]any{"stageInScenario": true, "scenarioId": named})
	if resp.StatusCode != http.StatusOK || out["scenarioId"] != named || env.scenarioSteps(named) != 1 || env.scenarioSteps(active) != steps {
		t.Errorf("status=%d body=%+v, want the draft staged only in %s", resp.StatusCode, out, named)
	}
}

func TestIntegrationPipelineDoesNotCommitInAnActiveScenario(t *testing.T) {
	env := newDraftCommitEnv(t)
	active := env.newScenario()
	for _, mode := range []string{media.ExtractionModeSingle, media.ExtractionModeSubgraph} {
		body := map[string]any{
			"name": "orders-" + mode, "targetObjectType": "PurchaseOrder", "targetActionType": "createPO", "providerMode": "replay",
			"extractionMode": mode, "autoCommitEnabled": true, "autoCommitThreshold": 0.5, "triggerOnIngest": false,
		}
		if mode == media.ExtractionModeSubgraph {
			body["subgraphBlueprint"] = purchaseOrderBlueprint()
		}
		resp, pipe := env.doJSON(http.MethodPost, "/media-sets/"+env.mediaSetID+"/pipelines", body)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create pipeline: status=%d body=%+v", resp.StatusCode, pipe)
		}
		docID := env.ingest("po-"+mode+".md", purchaseOrderText("PO-"+mode, 1))
		resp, out := env.sendInScenario(active, http.MethodPost, env.queryURL, fmt.Sprintf("/media-sets/%s/pipelines/%v/run", env.mediaSetID, pipe["id"]),
			"alice", "sys_admin", map[string]any{"documentId": docID})
		if resp.StatusCode >= 400 {
			t.Fatalf("run pipeline: status=%d body=%+v", resp.StatusCode, out)
		}
		draft, _ := out["draft"].(map[string]any)
		if out["outcome"] != "PENDING_REVIEW" || draft["status"] != "PENDING_REVIEW" || !strings.Contains(fmt.Sprint(draft["warnings"]), active) {
			t.Errorf("%s: outcome=%v draft=%v warnings=%v, want PENDING_REVIEW with a warning that names the scenario", mode, out["outcome"], draft["status"], draft["warnings"])
		}
	}
	if got := env.scenarioSteps(active); got != 0 {
		t.Errorf("the scenario holds %d actions, want none", got)
	}
	if orders, lines := env.productionRows(); orders != 0 || lines != 0 {
		t.Errorf("production has po=%d lines=%d, want none", orders, lines)
	}
}

func TestIntegrationStagedDraftKeepsItsSourceAttachment(t *testing.T) {
	env := newDraftCommitEnv(t)
	draft := env.extract(env.ingest("po.md", purchaseOrderText("PO-1", 0)), media.ExtractionModeSingle)
	fields, _ := draft["extractedFields"].(map[string]any)
	if _, err := env.media.SaveDraftScenarioStaged(env.ctx, env.ontName, fmt.Sprint(draft["id"]), "alice", "", "att_source", fields, nil, nil); err != nil {
		t.Fatal(err)
	}
	if resp, out := env.commit(draft["id"], map[string]any{}); resp.StatusCode != http.StatusOK {
		t.Fatalf("commit: status=%d body=%+v", resp.StatusCode, out)
	}
	if after := env.draft(draft["id"]); after["boundAttachmentId"] != "att_source" {
		t.Errorf("boundAttachmentId = %v, want the attachment that was made when the draft was staged", after["boundAttachmentId"])
	}
}

// A client that streams the body sends no Content-Length.
func TestIntegrationStagingIsReadFromABodyOfUnknownLength(t *testing.T) {
	env := newDraftCommitEnv(t)
	for _, mode := range []string{media.ExtractionModeSingle, media.ExtractionModeSubgraph} {
		draft := env.extract(env.ingest("po-"+mode+".md", purchaseOrderText("PO-"+mode, 1)), mode)
		body := io.MultiReader(strings.NewReader(`{"stageInScenario":`), strings.NewReader(`true}`))
		req, _ := http.NewRequestWithContext(env.ctx, http.MethodPost,
			fmt.Sprintf("%s/api/v1/ontologies/%s/media-sets/drafts/%v/commit", env.queryURL, env.ontName, draft["id"]), body)
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Org-Id", env.orgID)
		req.Header.Set("X-Actor-Groups", "sys_admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"stagedInScenario":true`) {
			t.Errorf("%s: status=%d body=%s, want the draft staged", mode, resp.StatusCode, raw)
		}
	}
	if orders, lines := env.productionRows(); orders != 0 || lines != 0 {
		t.Errorf("production has po=%d lines=%d, want none", orders, lines)
	}
}

func TestIntegrationDraftsAreStagedInAnExistingScenario(t *testing.T) {
	env := newDraftCommitEnv(t)
	create := func(actor string) string {
		t.Helper()
		resp, out := env.send(http.MethodPost, env.actionURL, "/scenarios", actor, "", map[string]any{"name": actor + "'s plan"})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create scenario: status=%d body=%+v", resp.StatusCode, out)
		}
		return fmt.Sprint(out["scenarioId"])
	}
	commitAsAlice := func(draft map[string]any, body map[string]any) (*http.Response, map[string]any) {
		t.Helper()
		return env.send(http.MethodPost, env.queryURL, fmt.Sprintf("/media-sets/drafts/%v/commit", draft["id"]), "alice", "", body)
	}
	docID := env.ingest("po.md", purchaseOrderText("PO-1", 1))
	mine := create("alice")

	resp, out := commitAsAlice(env.extract(docID, media.ExtractionModeSubgraph), map[string]any{"stageInScenario": true, "scenarioId": mine})
	if resp.StatusCode != http.StatusOK || out["scenarioId"] != mine {
		t.Fatalf("status=%d body=%+v, want the draft staged in %s", resp.StatusCode, out, mine)
	}
	second := env.extract(env.ingest("po2.md", purchaseOrderText("PO-2", 0)), media.ExtractionModeSingle)
	if resp, out := commitAsAlice(second, map[string]any{"stageInScenario": true, "scenarioId": mine}); resp.StatusCode != http.StatusOK || out["scenarioId"] != mine {
		t.Fatalf("status=%d body=%+v, want the second draft staged in %s", resp.StatusCode, out, mine)
	}
	if got := env.scenarioSteps(mine); got != 3 {
		t.Errorf("the scenario holds %d actions, want 3", got)
	}
	if got := env.openScenarios(); len(got) != 1 {
		t.Errorf("open scenarios = %+v, want only the one that was named", got)
	}

	theirs, viewOnly, closed := create("bob"), create("bob"), create("alice")
	if resp, out := env.send(http.MethodPost, env.actionURL, "/scenarios/"+viewOnly+"/shares", "bob", "", map[string]any{"subjectType": "USER", "subjectId": "alice", "role": "VIEWER"}); resp.StatusCode >= 400 {
		t.Fatalf("share: status=%d body=%+v", resp.StatusCode, out)
	}
	if resp, out := env.send(http.MethodPost, env.actionURL, "/scenarios/"+closed+"/discard", "alice", "", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("discard: status=%d body=%+v", resp.StatusCode, out)
	}
	for name, tc := range map[string]struct {
		body   map[string]any
		status int
		code   string
	}{
		"someone else's":       {map[string]any{"stageInScenario": true, "scenarioId": theirs}, http.StatusNotFound, "SCENARIO_NOT_FOUND"},
		"only shared to view":  {map[string]any{"stageInScenario": true, "scenarioId": viewOnly}, http.StatusForbidden, "SCENARIO_PERMISSION_DENIED"},
		"discarded":            {map[string]any{"stageInScenario": true, "scenarioId": closed}, http.StatusConflict, "SCENARIO_NOT_OPEN"},
		"without staging":      {map[string]any{"scenarioId": mine}, http.StatusBadRequest, "INVALID_SCENARIO_STAGING"},
		"with a scenario name": {map[string]any{"stageInScenario": true, "scenarioId": mine, "scenarioName": "x"}, http.StatusBadRequest, "INVALID_SCENARIO_STAGING"},
	} {
		for _, mode := range []string{media.ExtractionModeSingle, media.ExtractionModeSubgraph} {
			resp, out := commitAsAlice(env.extract(docID, mode), tc.body)
			if resp.StatusCode != tc.status || out["errorCode"] != tc.code {
				t.Errorf("%s, %s: status=%d body=%+v, want %d %s", name, mode, resp.StatusCode, out, tc.status, tc.code)
			}
		}
	}
	if got := env.scenarioSteps(mine) + env.scenarioSteps(theirs) + env.scenarioSteps(viewOnly); got != 3 {
		t.Errorf("the refused commits changed a scenario: %d actions, want 3", got)
	}
	if orders, lines := env.productionRows(); orders != 0 || lines != 0 {
		t.Errorf("production has po=%d lines=%d, want none", orders, lines)
	}
}
