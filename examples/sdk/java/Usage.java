package com.acme.ontology.mro;

import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.Map;

import com.acme.ontology.mro.MroOntology.ActionResult;
import com.acme.ontology.mro.MroOntology.AggregateResult;
import com.acme.ontology.mro.MroOntology.AircraftField;
import com.acme.ontology.mro.MroOntology.AircraftLink;
import com.acme.ontology.mro.MroOntology.AircraftProperties;
import com.acme.ontology.mro.MroOntology.AssignWorkOrderParams;
import com.acme.ontology.mro.MroOntology.Attachment;
import com.acme.ontology.mro.MroOntology.AttachmentDownload;
import com.acme.ontology.mro.MroOntology.Client;
import com.acme.ontology.mro.MroOntology.ClientOptions;
import com.acme.ontology.mro.MroOntology.ContextResult;
import com.acme.ontology.mro.MroOntology.Metric;
import com.acme.ontology.mro.MroOntology.ObjectRef;
import com.acme.ontology.mro.MroOntology.ObjectSetExpr;
import com.acme.ontology.mro.MroOntology.ObjectSetHandle;
import com.acme.ontology.mro.MroOntology.OntologyException;
import com.acme.ontology.mro.MroOntology.OntologyObject;
import com.acme.ontology.mro.MroOntology.OrderBy;
import com.acme.ontology.mro.MroOntology.Page;
import com.acme.ontology.mro.MroOntology.Scenario;
import com.acme.ontology.mro.MroOntology.SearchHit;
import com.acme.ontology.mro.MroOntology.SearchResultPage;
import com.acme.ontology.mro.MroOntology.StatusTrackedField;
import com.acme.ontology.mro.MroOntology.StatusTrackedProperties;
import com.acme.ontology.mro.MroOntology.Where;
import com.acme.ontology.mro.MroOntology.WorkOrderField;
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
                .header("X-Actor", "alice")); // dev backend; use .token(() -> accessToken) in production
        WorkOrderSet wo = client.objects.WorkOrder;

        // Typed filters: WorkOrder search accepts WorkOrderField names, and linkAircraft enforces AircraftField.
        Where<WorkOrderField> open = Where.and(
                Where.eq(WorkOrderField.status, "OPEN"),
                wo.linkAircraft(Where.eq(AircraftField.baseAirport, "SIN")));
        Page<OntologyObject<WorkOrderProperties>> page = wo.search(open, List.of(OrderBy.desc(WorkOrderField.priority)), 20, null);
        System.out.println(page.visibility() + " " + page.scanLimited());

        if (!page.data().isEmpty()) {
            OntologyObject<WorkOrderProperties> first = page.data().get(0);
            String status = first.properties().status();
            String cost = first.properties().estimatedCost(); // null when redacted
            System.out.println(first.pk() + " " + status + " " + cost + " " + first.redacted());
            Page<OntologyObject<AircraftProperties>> aircraft = wo.linksAircraft(first.pk());
            for (OntologyObject<AircraftProperties> a : aircraft.data()) {
                System.out.println(a.properties().tailNumber() + " " + a.properties().flightHours());
            }
        }

        for (OntologyObject<WorkOrderProperties> o : wo.all(Where.isNull(WorkOrderField.technicianId))) {
            System.out.println(o.pk());
        }

        List<Metric<WorkOrderField>> metrics = List.of(Metric.count(), Metric.<WorkOrderField>sum(WorkOrderField.priority).as("p"));
        AggregateResult stats = wo.aggregate(null, List.of(WorkOrderField.tailNumber), metrics);
        System.out.println(stats.groups().size());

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

        // Composable ObjectSet algebra: multi-hop searchAround + 24h-TTL handle.
        ObjectSetExpr sinWorkOrders = client.objects.Aircraft.asExpr()
                .filter(Where.eq(AircraftField.baseAirport, "SIN"))
                .searchAround(AircraftLink.workOrders)
                .filter(Where.eq(WorkOrderField.status, "OPEN"));
        ObjectSetHandle handle = client.objectSets.create(sinWorkOrders);
        Page<OntologyObject<Map<String, Object>>> osPage = client.objectSets.search(
                ObjectSetExpr.ref(handle.objectSetId()), List.of(OrderBy.desc(WorkOrderField.priority)), 10, null);
        System.out.println(handle.objectSetId() + " " + osPage.data().size());

        // Copy-on-Write Scenario sandbox + two-phase S3 attachment staging.
        Scenario scenario = client.scenarios.create("Night Shift Plan", null);
        Client sandbox = client.withScenario(scenario.scenarioId());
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
            System.out.println(res.status() + " " + res.modified());
        } catch (OntologyException e) {
            if ("SUBMISSION_CRITERIA_FAILED".equals(e.errorCode)) {
                System.out.println("precondition failed: " + e.getMessage());
            } else {
                throw e;
            }
        }
    }
}
