package com.acme.ontology.mro;

import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.Map;

import com.acme.ontology.mro.MroOntology.ActionResult;
import com.acme.ontology.mro.MroOntology.AgentFeedback;
import com.acme.ontology.mro.MroOntology.AgentSendResult;
import com.acme.ontology.mro.MroOntology.AgentSession;
import com.acme.ontology.mro.MroOntology.AggregateResult;
import com.acme.ontology.mro.MroOntology.AircraftField;
import com.acme.ontology.mro.MroOntology.AircraftLink;
import com.acme.ontology.mro.MroOntology.AircraftProperties;
import com.acme.ontology.mro.MroOntology.ApprovalRequest;
import com.acme.ontology.mro.MroOntology.AssignWorkOrderParams;
import com.acme.ontology.mro.MroOntology.Attachment;
import com.acme.ontology.mro.MroOntology.AttachmentDownload;
import com.acme.ontology.mro.MroOntology.BatchItem;
import com.acme.ontology.mro.MroOntology.Client;
import com.acme.ontology.mro.MroOntology.ClientOptions;
import com.acme.ontology.mro.MroOntology.CompareScenariosResult;
import com.acme.ontology.mro.MroOntology.ContextResult;
import com.acme.ontology.mro.MroOntology.Fn_TriageWorkOrderLogicOutput;
import com.acme.ontology.mro.MroOntology.Fn_TriageWorkOrderLogicParams;
import com.acme.ontology.mro.MroOntology.FunctionResult;
import com.acme.ontology.mro.MroOntology.GeoShape;
import com.acme.ontology.mro.MroOntology.GroupBucket;
import com.acme.ontology.mro.MroOntology.HeterogeneousBatchStep;
import com.acme.ontology.mro.MroOntology.MediaDocument;
import com.acme.ontology.mro.MroOntology.MediaSearchResponse;
import com.acme.ontology.mro.MroOntology.Metric;
import com.acme.ontology.mro.MroOntology.ObjectHistoryResult;
import com.acme.ontology.mro.MroOntology.ObjectRef;
import com.acme.ontology.mro.MroOntology.ObjectSetExpr;
import com.acme.ontology.mro.MroOntology.ObjectSetHandle;
import com.acme.ontology.mro.MroOntology.OntologyException;
import com.acme.ontology.mro.MroOntology.OntologyObject;
import com.acme.ontology.mro.MroOntology.OrderBy;
import com.acme.ontology.mro.MroOntology.Page;
import com.acme.ontology.mro.MroOntology.RangeBucket;
import com.acme.ontology.mro.MroOntology.SavedObjectSet;
import com.acme.ontology.mro.MroOntology.Scenario;
import com.acme.ontology.mro.MroOntology.ScenarioCompareMetricSpec;
import com.acme.ontology.mro.MroOntology.SearchHit;
import com.acme.ontology.mro.MroOntology.SearchResultPage;
import com.acme.ontology.mro.MroOntology.StatusTrackedField;
import com.acme.ontology.mro.MroOntology.StatusTrackedProperties;
import com.acme.ontology.mro.MroOntology.TimeSeriesFormulaRef;
import com.acme.ontology.mro.MroOntology.TimeSeriesFormulaResult;
import com.acme.ontology.mro.MroOntology.TimeSeriesFormulaStep;
import com.acme.ontology.mro.MroOntology.TimeSeriesPointsResult;
import com.acme.ontology.mro.MroOntology.UndoActionResult;
import com.acme.ontology.mro.MroOntology.Where;
import com.acme.ontology.mro.MroOntology.WorkOrderField;
import com.acme.ontology.mro.MroOntology.WorkOrderLinkedField;
import com.acme.ontology.mro.MroOntology.WorkOrderOrderField;
import com.acme.ontology.mro.MroOntology.WorkOrderProperties;
import com.acme.ontology.mro.MroOntology.WorkOrderSet;

/**
 * Compiled in CI (javac, Java 17) against the SDK generated from examples/ontology; also a usage example.
 *
 * <pre>
 * ontoctl sdk generate examples/ontology --lang java --out examples/sdk/java/MroOntology.java
 * javac -encoding UTF-8 -d build/java-sdk examples/sdk/java/*.java
 * </pre>
 */
public final class Usage {
    private Usage() {
    }

    public static void main(String[] args) {
        Client client = MroOntology.create(new ClientOptions("http://localhost:8082")
                .actionUrl("http://localhost:8081")
                .agentUrl("http://localhost:8086")
                .header("X-Actor", "alice")); // dev backend; use .token(() -> accessToken) in production
        WorkOrderSet wo = client.objects.WorkOrder;

        // Typed filters: WorkOrder search accepts WorkOrderField names, and orderBy also accepts 1-hop linked fields + asOf.
        Where<WorkOrderField> open = Where.and(
                Where.eq(WorkOrderField.status, "OPEN"),
                wo.linkAircraft(Where.eq(AircraftField.baseAirport, "SIN")));
        List<OrderBy<? extends WorkOrderOrderField>> sort = List.of(
                OrderBy.asc(WorkOrderLinkedField.aircraft_baseAirport),
                OrderBy.desc(WorkOrderField.priority));
        Page<OntologyObject<WorkOrderProperties>> page = wo.search(open, sort, 20, null, "2026-01-01T00:00:00Z");
        System.out.println(page.visibility() + " " + page.scanLimited());

        if (!page.data().isEmpty()) {
            OntologyObject<WorkOrderProperties> first = page.data().get(0);
            String status = first.properties().status();
            String cost = first.properties().estimatedCost(); // null when redacted
            System.out.println(first.pk() + " " + status + " " + cost + " " + first.redacted());
            Page<OntologyObject<AircraftProperties>> aircraft = wo.linksAircraft(first.pk(), 10, "2026-01-01T00:00:00Z");
            for (OntologyObject<AircraftProperties> a : aircraft.data()) {
                System.out.println(a.properties().tailNumber() + " " + a.properties().flightHours() + " " + a.linkProperties());
            }
        }

        // Time-Travel history & point-in-time snapshot + federated external timeseries.
        ObjectHistoryResult hist = wo.history("WO-1", 10);
        OntologyObject<WorkOrderProperties> pastWo = wo.getAt("WO-1", "2026-01-01T00:00:00Z");
        TimeSeriesPointsResult egt = client.objects.Aircraft.timeseries("B-1234", "engineEgtSeries", null, null, "1h", "avg", 24);
        System.out.println(hist.snapshots().size() + " " + pastWo.version() + " " + egt.points().size());

        // Live ObjectSet SSE subscription.
        client.objectSets.subscribe(wo.asExpr().filter(Where.eq(WorkOrderField.status, "OPEN")), null, ev ->
                System.out.println(ev.event() + " " + ev.seq() + " " + ev.op() + " " + ev.pk()));

        // AIP Logic function call with explicit provider mode ("replay" | "live").
        FunctionResult<Fn_TriageWorkOrderLogicOutput> triage = client.functions.triageWorkOrderLogic.execute(
                new Fn_TriageWorkOrderLogicParams("WO-1"), "replay");
        System.out.println(triage.output().riskLevel() + " " + triage.output().recommendedAction() + " " + triage.output().confidence());

        // Multi-stage approvals, multi-scenario comparison, and Media Sets RAG search.
        List<ApprovalRequest> approvals = client.approvals.list("PENDING_APPROVAL", null);
        if (!approvals.isEmpty()) {
            client.approvals.approve(approvals.get(0).id(), "Approved via Java OSDK");
        }
        CompareScenariosResult cmp = client.scenarios.compare(
                List.of("sc-1", "sc-2"),
                List.of(new ScenarioCompareMetricSpec("m1", "Avg Priority", "WorkOrder", "priority", "avg")));
        MediaDocument uploadedDoc = client.mediaSets.upload("ms-manuals", "amm.txt",
                "EGT threshold 700C".getBytes(StandardCharsets.UTF_8), null, "text/plain", "Aircraft", "B-1234", null, null);
        MediaSearchResponse mediaHits = client.mediaSets.search("EGT temperature threshold", null, null, null, "hybrid", null, 5);
        System.out.println(cmp.scenarios().size() + " " + uploadedDoc.id() + " " + mediaHits.hits().size());

        // Scoped AI Agent client (createSession, sendMessage, submitFeedback).
        AgentSession copilotSession = client.agents.mroCopilot.createSession("Shift Handoff", "plan", null, null);
        AgentSendResult copilotReply = client.agents.mroCopilot.sendMessage(copilotSession.sessionId(), "Summarize urgent work orders");
        if (!copilotReply.messages().isEmpty()) {
            AgentFeedback fb = client.agents.mroCopilot.submitFeedback(
                    copilotSession.sessionId(), copilotReply.messages().get(0).messageId(), "UP", List.of("accurate"), "Good summary", null);
            System.out.println(fb.id());
        }

        for (OntologyObject<WorkOrderProperties> o : wo.all(Where.isNull(WorkOrderField.technicianId))) {
            System.out.println(o.pk());
        }

        // Higher-order aggregation over 1-hop linked field + countDistinct + percentile + range buckets + asOf.
        List<Metric<? extends WorkOrderOrderField>> metrics = List.of(
                Metric.count(),
                Metric.countDistinct(WorkOrderLinkedField.aircraft_tailNumber).as("uniqueAircraft"),
                Metric.percentile(WorkOrderField.priority, 0.95).as("p95Priority"));
        List<GroupBucket<? extends WorkOrderOrderField>> buckets = List.of(
                GroupBucket.range(WorkOrderField.priority, "priorityBand", List.of(new RangeBucket("urgent", 1.0, 3.0))));
        AggregateResult stats = wo.aggregate(null, List.of(WorkOrderLinkedField.aircraft_baseAirport), buckets, metrics, 50, "2026-01-01T00:00:00Z");
        System.out.println(stats.groups().size());

        // Saved ObjectSets & Time-Series Formula Engine.
        List<SavedObjectSet> savedSets = client.savedObjectSets.list(null, null, null, null);
        if (!savedSets.isEmpty()) {
            Page<OntologyObject<Map<String, Object>>> savedPage = client.savedObjectSets.search(
                    savedSets.get(0).objectSetId(), null, 10, null, "2026-01-01T00:00:00Z");
            AggregateResult savedAgg = client.savedObjectSets.aggregate(
                    savedSets.get(0).objectSetId(), null, null, List.of(Metric.count()), 10, "2026-01-01T00:00:00Z");
            System.out.println(savedPage.data().size() + " " + savedAgg.groups().size());
        }
        TimeSeriesFormulaResult tsFormula = client.timeseries.formula(
                List.of(new TimeSeriesFormulaRef("egt", "Aircraft", "B-1234", "engineEgtSeries", "1h", "avg")),
                List.of(new TimeSeriesFormulaStep("avg6", "rolling_mean", "egt", null, null, null, Integer.valueOf(6), null, null)),
                null, null, Integer.valueOf(100));
        System.out.println(tsFormula.series().size());

        SearchResultPage<WorkOrderProperties> hits = wo.hybridSearch(
                "hydraulic leak", Where.eq(WorkOrderField.status, "OPEN"), 10, null, null, null);
        for (SearchHit<WorkOrderProperties> hit : hits.data()) {
            System.out.println(hit.pk() + " " + hit.score() + " " + hit.properties().summary());
        }

        Page<OntologyObject<StatusTrackedProperties>> tracked = client.interfaces.StatusTracked.search(
                Where.eq(StatusTrackedField.status, "OPEN"));
        for (OntologyObject<StatusTrackedProperties> item : tracked.data()) {
            System.out.println(item.type() + " " + item.pk() + " " + item.properties().status());
        }
        AggregateResult trackedAgg = client.interfaces.StatusTracked.aggregate(
                null, List.of(StatusTrackedField.status), List.of(Metric.count()));
        System.out.println(trackedAgg.groups().size());

        // Composable ObjectSet algebra: multi-hop searchAround with edgeWhere + 24h-TTL handle.
        ObjectSetExpr sinWorkOrders = client.objects.Aircraft.asExpr()
                .filter(Where.eq(AircraftField.baseAirport, "SIN"))
                .searchAround(AircraftLink.workOrders, Where.eq(WorkOrderField.status, "OPEN"))
                .filter(Where.eq(WorkOrderField.status, "OPEN"));
        ObjectSetHandle handle = client.objectSets.create(sinWorkOrders);
        Page<OntologyObject<Map<String, Object>>> osPage = client.objectSets.search(
                ObjectSetExpr.ref(handle.objectSetId()), List.of(OrderBy.desc(WorkOrderField.priority)), 10, null);
        System.out.println(handle.objectSetId() + " " + osPage.data().size());

        // Copy-on-Write Scenario sandbox + global branch context + spatial GeoShape filters + S3 attachment staging.
        GeoShape geofence = GeoShape.polygon(List.of(List.of(
                List.of(103.5, 1.1), List.of(104.2, 1.1), List.of(104.2, 1.6), List.of(103.5, 1.6), List.of(103.5, 1.1))));
        Client branchClient = client.withBranch("feat/spatial-check").withPurpose("MAINTENANCE_OPS");
        Map<String, Object> repOut = branchClient.reports().render("rpt-fleet", Map.of("region", "SIN"));
        Map<String, Object> dosOut = branchClient.reports().generateDossiers("rpt-fleet", Map.of("mode", "SINGLE_PDF"));
        Map<String, Object> hetOut = branchClient.applyBatch(List.of(
                new HeterogeneousBatchStep("step1", "assignWorkOrder", Map.of("workOrder", "WO-1", "technician", "T-1"), null, Boolean.TRUE),
                new HeterogeneousBatchStep("step2", "assignWorkOrder", Map.of("workOrder", MroOntology.batchRef("step1"), "technician", "T-2"), null, null)
        ), true);
        AgentSendResult clrOut = branchClient.agents.mroCopilot.clarify("sess-1", "clr-1", Map.of("priority", "HIGH"), true);
        System.out.println(repOut.size() + " " + dosOut.size() + " " + hetOut.size() + " " + clrOut.status());
        branchClient.objects.Aircraft.search(Where.and(
                Where.withinPolygon(AircraftField.baseAirport, geofence),
                Where.intersects(AircraftField.baseAirport, geofence),
                Where.geoContains(AircraftField.baseAirport, geofence)));
        Scenario scenario = client.scenarios.create("Night Shift Plan", null);
        Client sandbox = client.withContext(scenario.scenarioId(), "main");
        sandbox.actions.assignWorkOrder.apply(new AssignWorkOrderParams("WO-1", "T-1", null));
        OntologyObject<WorkOrderProperties> sandboxWo = sandbox.objects.WorkOrder.get("WO-1");
        System.out.println(scenario.scenarioId() + " " + sandboxWo.properties().technicianId());
        client.scenarios.discard(scenario.scenarioId());

        Attachment staged = client.attachments.upload("inspection report".getBytes(StandardCharsets.UTF_8), "report.txt", "text/plain");
        AttachmentDownload dl = client.attachments.download(staged.attachmentId());
        System.out.println(staged.attachmentId() + " " + dl.downloadUrl());

        ContextResult ctx = client.objectsContext(List.of(new ObjectRef("WorkOrder", "WO-1")), 2, 2048);
        System.out.println(ctx.usedTokens() + " " + ctx.citations().size() + " " + ctx.markdown());

        try {
            ActionResult res = client.actions.assignWorkOrder.apply(
                    new AssignWorkOrderParams("WO-1", "T-1", "night shift"), "assign-WO-1-T-1");
            List<BatchItem> batch = client.actions.assignWorkOrder.applyBatch(
                    List.of(new AssignWorkOrderParams("WO-1", "T-1", "night shift")), true);
            UndoActionResult undone = client.undoAction(res.actionRid(), "reassigned shift", false, false);
            System.out.println(res.status() + " " + res.modified() + " " + batch.size() + " " + undone.status());
        } catch (OntologyException e) {
            if ("SUBMISSION_CRITERIA_FAILED".equals(e.errorCode)) {
                System.out.println("precondition failed: " + e.getMessage());
            } else {
                throw e;
            }
        }
    }
}
