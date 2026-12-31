// Type-checked in CI against the SDK generated from examples/ontology (see ci.yml).
// It is also a usage example.
import { batchRef, createClient, geo, OntologyError, type GeoShape, type WorkOrder, type WorkOrderProperties } from "./mro";

async function main(): Promise<void> {
  const client = createClient({
    queryUrl: "http://localhost:8082",
    actionUrl: "http://localhost:8081",
    agentUrl: "http://localhost:8086",
    headers: { "X-Actor": "alice" }, // dev backend; use `token: () => accessToken` in production
  });

  // Typed filters: field names are checked against WorkOrderProperties.
  // 1-hop single-valued FK linked fields are strictly typed for orderBy, groupBy, and metrics.
  const page = await client.objects.WorkOrder.search({
    where: {
      and: [
        { eq: { field: "status", value: "OPEN" } },
        { link: { path: "aircraft", where: { eq: { field: "baseAirport", value: "SIN" } } } },
      ],
    },
    orderBy: [{ field: "aircraft.baseAirport", direction: "asc" }, { field: "priority", direction: "desc" }],
    asOf: "2026-01-01T00:00:00Z",
    pageSize: 20,
  });

  const first: WorkOrder | undefined = page.data[0];
  if (first) {
    const status: "OPEN" | "IN_PROGRESS" | "DONE" | "CANCELLED" | null = first.properties.status;
    const cost: string | null = first.properties.estimatedCost; // null when redacted
    console.log(first.pk, status, cost, first.__redacted ?? []);
    const aircraft = await client.objects.WorkOrder.links(first.pk, "aircraft", 10, { asOf: "2026-01-01T00:00:00Z" });
    console.log(aircraft.data.length, aircraft.data[0]?.linkProperties, aircraft.data[0]?.__linkRedacted ?? []);
  }

  // Time-Travel history & point-in-time snapshot + federated external timeseries.
  const hist = await client.objects.WorkOrder.history("WO-1", { limit: 10 });
  const pastWo = await client.objects.WorkOrder.getAt("WO-1", "2026-01-01T00:00:00Z");
  const egt = await client.objects.Aircraft.timeseries("B-1234", "engineEgtSeries", { interval: "1h", agg: "avg", limit: 24 });
  console.log(hist.snapshots.length, pastWo.version, egt.points.length);

  // Live ObjectSet SSE subscription (async iterator).
  const ac = new AbortController();
  for await (const ev of client.objects.WorkOrder.asExpr().filter({ eq: { field: "status", value: "OPEN" } }).subscribe({ signal: ac.signal })) {
    console.log(ev.event, ev.seq, ev.op, ev.pk);
    ac.abort();
    break;
  }

  // AIP Logic function call with explicit provider mode ("replay" | "live").
  const triage = await client.functions.triageWorkOrderLogic.execute({ workOrder: "WO-1" }, { providerMode: "replay" });
  console.log(triage.output.riskLevel, triage.output.recommendedAction, triage.output.confidence);

  // Multi-stage approvals, multi-scenario comparison, and Media Sets RAG search.
  const approvals = await client.approvals.list({ status: "PENDING_APPROVAL" });
  if (approvals[0]) {
    await client.approvals.approve(approvals[0].id, "Approved via TypeScript OSDK");
  }
  const cmp = await client.scenarios.compare({
    scenarioIds: ["sc-1", "sc-2"],
    metrics: [{ id: "m1", objectType: "WorkOrder", property: "priority", op: "avg" }],
  });
  const mediaDoc = await client.mediaSets.upload("ms-manuals", {
    filename: "amm-excerpt.txt",
    contentType: "text/plain",
    contentBase64: "RUdUIHRocmVzaG9sZCA3MDBD",
  });
  const mediaHits = await client.mediaSets.search({ query: "EGT temperature threshold", mode: "hybrid", topK: 5 });
  console.log(cmp.scenarios.length, mediaDoc.id, mediaHits.hits.length);

  // Scoped AI Agent client (createSession, sendMessage, submitFeedback).
  const copilotSession = await client.agents.mroCopilot.createSession({ title: "Shift Handoff" });
  const copilotReply = await client.agents.mroCopilot.sendMessage(
    copilotSession.sessionId,
    "Summarize high-priority open work orders",
    { permissionMode: "plan" },
  );
  const firstMsg = copilotReply.messages?.[0];
  if (firstMsg) {
    await client.agents.mroCopilot.submitFeedback(copilotSession.sessionId, firstMsg.messageId, {
      rating: "UP",
      comment: "Accurate triage",
    });
  }

  for await (const wo of client.objects.WorkOrder.all({ where: { isNull: { field: "technicianId" } } })) {
    console.log(wo.pk);
  }

  // Higher-order aggregation over 1-hop linked field + countDistinct + percentile + range buckets + asOf.
  const stats = await client.objects.WorkOrder.aggregate({
    groupBy: ["aircraft.baseAirport"],
    groupByBuckets: [{ kind: "range", field: "priority", name: "priorityBand", ranges: [{ label: "urgent", from: 1, to: 3 }] }],
    metrics: [
      { op: "count", name: "total" },
      { op: "countDistinct", field: "aircraft.tailNumber", name: "uniqueAircraft" },
      { op: "percentile", field: "priority", percentile: 0.95, name: "p95Priority" },
    ],
    asOf: "2026-01-01T00:00:00Z",
  });
  console.log(stats.groups.length);

  // Saved ObjectSets & Time-Series Formula Engine.
  const savedSets = await client.savedObjectSets.list({ visibility: "SHARED" });
  if (savedSets[0]) {
    const savedPage = await client.savedObjectSets.search(savedSets[0].objectSetId, { asOf: "2026-01-01T00:00:00Z", pageSize: 10 });
    const savedAgg = await client.savedObjectSets.aggregate(savedSets[0].objectSetId, { metrics: [{ op: "count", name: "total" }] });
    console.log(savedPage.data.length, savedAgg.groups.length);
  }
  const tsFormula = await client.timeseries.formula({
    series: [{ alias: "egt", objectType: "Aircraft", pk: "B-1234", property: "engineEgtSeries" }],
    steps: [{ op: "rollingMean", input: "egt", window: 6, output: "avg6" }],
  });
  console.log(tsFormula.series.length);

  // Full-text, semantic, and hybrid RRF search with typed scalar pre-filters.
  const hits = await client.objects.WorkOrder.hybridSearch({
    query: "hydraulic leak",
    where: { eq: { field: "status", value: "OPEN" } },
    pageSize: 10,
  });
  for (const hit of hits.data) {
    console.log(hit.pk, hit.score, hit.properties.summary);
  }

  // Polymorphic interface search across Aircraft and WorkOrder.
  const tracked = await client.interfaces.StatusTracked.search({
    where: { eq: { field: "status", value: "OPEN" } },
    pageSize: 10,
  });
  for (const item of tracked.data) {
    const t: "Aircraft" | "WorkOrder" = item.type;
    console.log(t, item.pk, item.properties.status);
  }

  // Interface GROUP BY aggregation (Interfaces v2 UNION ALL).
  const trackedAgg = await client.interfaces.StatusTracked.aggregate({
    groupBy: ["status"],
    metrics: [{ op: "count" }],
  });
  console.log(trackedAgg.groups.length);

  // Composable ObjectSet algebra: multi-hop searchAround with edgeWhere + set operations + 24h-TTL handle.
  const sinWorkOrders = client.objects.Aircraft.asExpr()
    .filter({ eq: { field: "baseAirport", value: "SIN" } })
    .searchAround<"WorkOrder", WorkOrderProperties>("workOrders", { eq: { field: "role", value: "PRIMARY" } })
    .filter({ eq: { field: "status", value: "OPEN" } });
  const handle = await sinWorkOrders.register();
  const osPage = await client.objectSets
    .fromRef<"WorkOrder", WorkOrderProperties>(handle.objectSetId)
    .search({ orderBy: [{ field: "priority", direction: "desc" }], pageSize: 10 });
  console.log(handle.objectSetId, osPage.data.length);

  // Copy-on-Write Scenario sandbox + global branch context + spatial GeoShape filters + S3 attachment staging.
  const geofence: GeoShape = {
    type: "Polygon",
    coordinates: [[[103.5, 1.1], [104.2, 1.1], [104.2, 1.6], [103.5, 1.6], [103.5, 1.1]]],
  };
  const branchClient = client.withBranch("feat/spatial-check").withPurpose("MAINTENANCE_OPS");
  const renderedRep = await branchClient.reports.render("rpt-fleet", { parameters: { region: "SIN" } });
  const dossierJob = await branchClient.reports.generateDossiers("rpt-fleet", {
    mode: "BATCH_ZIP",
    items: [{ parameters: { region: "SIN" } }],
  });
  const hetBatch = await branchClient.applyBatch(
    [
      { id: "step1", actionType: "assignWorkOrder", parameters: { workOrder: "WO-1", technician: "T-1" } },
      { id: "step2", actionType: "assignWorkOrder", parameters: { workOrder: batchRef("step1"), technician: "T-2" } },
    ],
    { atomic: true },
  );
  const clarifyRes = await branchClient.agents.mroCopilot.clarify("sess-1", "clr-1", { priority: "HIGH" });
  console.log(renderedRep.reportId, dossierJob.jobId, hetBatch.results.length, clarifyRes.status);
  await branchClient.objects.Aircraft.search({
    where: {
      and: [
        geo.withinPolygon("baseAirport", geofence),
        geo.intersects("baseAirport", geofence),
        geo.geoContains("baseAirport", geofence),
      ],
    },
  });
  const scenario = await client.scenarios.create({ name: "Night Shift Plan" });
  const sandbox = client.withContext({ scenarioId: scenario.scenarioId, branch: "main" });
  await sandbox.actions.assignWorkOrder.apply({ workOrder: "WO-1", technician: "T-1" });
  const sandboxWo = await sandbox.objects.WorkOrder.get("WO-1");
  console.log(scenario.scenarioId, sandboxWo.properties.technicianId);
  await client.scenarios.discard(scenario.scenarioId);

  const staged = await client.attachments.upload("inspection report", {
    filename: "report.txt",
    contentType: "text/plain",
  });
  const dl = await client.attachments.download(staged.attachmentId);
  console.log(staged.attachmentId, dl.downloadUrl);

  // Deterministic, permission-filtered, token-budgeted subgraph context packager.
  const ctx = await client.objectsContext({
    seeds: [{ type: "WorkOrder", pk: "WO-1" }],
    maxHops: 2,
    maxTokens: 2048,
    includeLogs: true,
    includeAttachments: true,
  });
  console.log(ctx.usedTokens, ctx.citations.length, ctx.markdown);

  try {
    const res = await client.actions.assignWorkOrder.apply(
      { workOrder: "WO-1", technician: "T-1", note: "night shift" },
      { idempotencyKey: "assign-WO-1-T-1" },
    );
    const batch = await client.actions.assignWorkOrder.applyBatch(
      [{ workOrder: "WO-1", technician: "T-1" }],
      { atomic: true },
    );
    if (res.actionRid) {
      const undone = await client.undoAction(res.actionRid, { reason: "reassigned shift" });
      console.log(undone.status);
    }
    console.log(res.status, res.edits.modified, batch.results.length);
  } catch (e) {
    if (e instanceof OntologyError && e.errorCode === "SUBMISSION_CRITERIA_FAILED") {
      console.log("precondition failed:", e.message);
    } else {
      throw e;
    }
  }
}

void main;

// @ts-expect-error unknown property name must not type-check
void (() => createClient({ queryUrl: "" }).objects.WorkOrder.search({ where: { eq: { field: "nope", value: 1 } } }));
// @ts-expect-error target Where inside link must check against AircraftProperties, not WorkOrderProperties
void (() => createClient({ queryUrl: "" }).objects.WorkOrder.search({ where: { link: { path: "aircraft", where: { eq: { field: "priority", value: 1 } } } } }));
// @ts-expect-error interface search only allows properties declared on StatusTracked
void (() => createClient({ queryUrl: "" }).interfaces.StatusTracked.search({ where: { eq: { field: "tailNumber", value: "B-1" } } }));
// @ts-expect-error required action parameter "technician" is missing
void (() => createClient({ queryUrl: "" }).actions.assignWorkOrder.apply({ workOrder: "WO-1" }));
// @ts-expect-error unknown link name
void (() => createClient({ queryUrl: "" }).objects.Aircraft.links("B-1", "engines"));
// @ts-expect-error 1-hop linked field must not be used in scalar Where filter
void (() => createClient({ queryUrl: "" }).objects.WorkOrder.search({ where: { eq: { field: "aircraft.baseAirport", value: "SIN" } } }));
// @ts-expect-error unknown 1-hop linked field in orderBy
void (() => createClient({ queryUrl: "" }).objects.WorkOrder.search({ orderBy: [{ field: "aircraft.unknownProp", direction: "asc" }] }));
