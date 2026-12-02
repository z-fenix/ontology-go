package com.acme.ontology.mro;

import java.util.List;

import com.acme.ontology.mro.MroOntology.ActionResult;
import com.acme.ontology.mro.MroOntology.AggregateResult;
import com.acme.ontology.mro.MroOntology.AircraftField;
import com.acme.ontology.mro.MroOntology.AircraftProperties;
import com.acme.ontology.mro.MroOntology.AssignWorkOrderParams;
import com.acme.ontology.mro.MroOntology.Client;
import com.acme.ontology.mro.MroOntology.ClientOptions;
import com.acme.ontology.mro.MroOntology.Metric;
import com.acme.ontology.mro.MroOntology.OntologyException;
import com.acme.ontology.mro.MroOntology.OntologyObject;
import com.acme.ontology.mro.MroOntology.OrderBy;
import com.acme.ontology.mro.MroOntology.Page;
import com.acme.ontology.mro.MroOntology.Where;
import com.acme.ontology.mro.MroOntology.WorkOrderField;
import com.acme.ontology.mro.MroOntology.WorkOrderLink;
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

        // Typed filters: a WorkOrder search only accepts WorkOrderField names.
        Where<WorkOrderField> open = Where.and(
                Where.eq(WorkOrderField.status, "OPEN"),
                Where.link(WorkOrderLink.aircraft, Where.eq(AircraftField.baseAirport, "SIN")));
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
