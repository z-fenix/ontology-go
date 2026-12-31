"""Type-checked in CI (mypy --strict) against the SDK generated from examples/ontology; also a usage example.

    ontoctl sdk generate examples/ontology --lang python --out examples/sdk/python/mro.py
    cd examples/sdk/python && mypy usage.py
"""

from mro import (
    AssignWorkOrderParams,
    GeoShape,
    OntologyError,
    RangeBucket,
    TimeSeriesFormulaRef,
    TimeSeriesFormulaStep,
    WorkOrder,
    batch_ref,
    create_client,
)


def main() -> None:
    client = create_client(
        "http://localhost:8082",
        action_url="http://localhost:8081",
        agent_url="http://localhost:8086",
        headers={"X-Actor": "alice"},  # dev backend; use token=lambda: access_token in production
    )
    wo = client.objects.WorkOrder
    aircraft = client.objects.Aircraft

    # Typed filters: field names are checked against WorkOrderField; order_by also accepts 1-hop linked fields.
    page = wo.search(
        where=wo.and_(
            wo.eq("status", "OPEN"),
            wo.link("aircraft", aircraft.eq("baseAirport", "SIN")),
        ),
        order_by=[wo.asc("aircraft.baseAirport"), wo.desc("priority")],
        as_of="2026-01-01T00:00:00Z",
        page_size=20,
    )
    print(page.visibility, page.scan_limited)

    if page.data:
        first: WorkOrder = page.data[0]
        status = first.properties.status  # Optional[Literal["OPEN", "IN_PROGRESS", "DONE", "CANCELLED"]]
        cost = first.properties.estimatedCost  # None when redacted
        print(first.pk, status, cost, first.redacted)
        linked = wo.links_aircraft(first.pk, as_of="2026-01-01T00:00:00Z")
        for a in linked.data:
            print(a.properties.tailNumber, a.properties.flightHours, a.link_properties, a.link_redacted)

    # Time-Travel history & point-in-time snapshot + federated external timeseries.
    hist = wo.history("WO-1", limit=10)
    past_wo = wo.get_at("WO-1", "2026-01-01T00:00:00Z")
    egt = aircraft.timeseries("B-1234", "engineEgtSeries", interval="1h", agg="avg", limit=24)
    print(len(hist.snapshots), past_wo.version, len(egt.points))

    # Live ObjectSet SSE subscription.
    for ev in wo.as_expr().filter(wo.eq("status", "OPEN")).subscribe():
        print(ev.event, ev.seq, ev.op, ev.pk)
        break

    # AIP Logic function execution with explicit provider mode ("replay" | "live").
    triage = client.functions.triageWorkOrderLogic.execute(workOrder="WO-1", provider_mode="replay")
    print(triage.output["riskLevel"], triage.output["recommendedAction"], triage.output["confidence"])

    # Multi-stage approvals, multi-scenario comparison, and Media Sets RAG search.
    approvals = client.approvals.list(status="PENDING_APPROVAL")
    if approvals:
        client.approvals.approve(approvals[0].id, "Approved via Python OSDK")
    cmp = client.scenarios.compare(["sc-1", "sc-2"])
    media_doc = client.media_sets.upload("ms-manuals", "amm.txt", content_bytes=b"EGT threshold 700C", content_type="text/plain")
    media_hits = client.media_sets.search("EGT temperature threshold", mode="hybrid", top_k=5)
    print(len(cmp.scenarios), media_doc.id, len(media_hits.hits))

    # Scoped AI Agent client (create_session, send_message, submit_feedback).
    copilot_session = client.agents.mroCopilot.create_session(title="Shift Handoff")
    copilot_reply = client.agents.mroCopilot.send_message(
        copilot_session.session_id,
        "Summarize high-priority open work orders",
        permission_mode="plan",
    )
    if copilot_reply.messages:
        client.agents.mroCopilot.submit_feedback(
            copilot_session.session_id,
            copilot_reply.messages[0].message_id,
            rating="UP",
            comment="Accurate triage",
        )

    for o in wo.all(where=wo.is_null("technicianId")):
        print(o.pk)

    # Higher-order aggregation over 1-hop linked field + count_distinct + percentile + range buckets + as_of.
    stats = wo.aggregate(
        group_by=["aircraft.baseAirport"],
        group_by_buckets=[wo.range_bucket("priority", [RangeBucket(label="urgent", from_val=1.0, to_val=3.0)], name="priorityBand")],
        metrics=[
            wo.count("total"),
            wo.count_distinct("aircraft.tailNumber", "uniqueAircraft"),
            wo.percentile("priority", 0.95, "p95Priority"),
        ],
        as_of="2026-01-01T00:00:00Z",
    )
    print(len(stats.groups))

    # Saved ObjectSets & Time-Series Formula Engine.
    saved_sets = client.saved_object_sets.list(visibility="SHARED")
    if saved_sets:
        saved_page = client.saved_object_sets.search(saved_sets[0].object_set_id, as_of="2026-01-01T00:00:00Z", page_size=10)
        saved_agg = client.saved_object_sets.aggregate(saved_sets[0].object_set_id, metrics=[wo.count("total")])
        print(len(saved_page.data), len(saved_agg.groups))
    ts_formula = client.timeseries.formula(
        series=[TimeSeriesFormulaRef(alias="egt", object_type="Aircraft", pk="B-1234", property="engineEgtSeries")],
        steps=[TimeSeriesFormulaStep(output="avg6", op="rollingMean", input="egt", window=6)],
    )
    print(len(ts_formula.series))

    hits = wo.hybrid_search("hydraulic leak", where=wo.eq("status", "OPEN"), page_size=10)
    for hit in hits.data:
        print(hit.pk, hit.score, hit.properties.summary)

    tracked = client.interfaces.StatusTracked
    tracked_page = tracked.search(where=tracked.eq("status", "OPEN"), page_size=10)
    for item in tracked_page.data:
        print(item.type, item.pk, item.properties.status)
    tracked_agg = tracked.aggregate(group_by=["status"], metrics=[tracked.count()])
    print(len(tracked_agg.groups))

    # Composable ObjectSet algebra: multi-hop searchAround + 24h-TTL handle.
    sin_wos = (
        aircraft.as_expr()
        .filter(aircraft.eq("baseAirport", "SIN"))
        .search_around("workOrders")
        .filter(wo.eq("status", "OPEN"))
    )
    handle = sin_wos.register()
    os_page = client.object_sets.from_ref(handle.object_set_id).search(order_by=[wo.desc("priority")], page_size=10)
    print(handle.object_set_id, len(os_page.data))

    # Copy-on-Write Scenario sandbox + global branch context + spatial GeoShape filters + S3 attachment staging.
    geofence: GeoShape = {
        "type": "Polygon",
        "coordinates": [[[103.5, 1.1], [104.2, 1.1], [104.2, 1.6], [103.5, 1.6], [103.5, 1.1]]],
    }
    branch_client = client.with_branch("feat/spatial-check").with_purpose("MAINTENANCE_OPS")
    _ = branch_client.objects.Aircraft.search_around("workOrders", edge_where=branch_client.objects.WorkOrder.eq("status", "OPEN"))
    _ = branch_client.reports.render("rpt-fleet", parameters={"region": "SIN"})
    _ = branch_client.reports.generate_dossiers("rpt-fleet", {"mode": "BATCH_ZIP", "items": [{"parameters": {"region": "SIN"}}]})
    _ = branch_client.apply_batch(
        [
            {"id": "step1", "actionType": "assignWorkOrder", "parameters": {"workOrder": "WO-1", "technician": "T-1"}},
            {"id": "step2", "actionType": "assignWorkOrder", "parameters": {"workOrder": batch_ref("step1"), "technician": "T-2"}},
        ],
        atomic=True,
    )
    _ = branch_client.agents.mroCopilot.clarify("sess-1", "clr-1", {"priority": "HIGH"})
    branch_ac = branch_client.objects.Aircraft
    branch_ac.search(
        where=branch_ac.and_(
            branch_ac.within_polygon("baseAirport", shape=geofence),
            branch_ac.intersects("baseAirport", shape=geofence),
            branch_ac.geo_contains("baseAirport", shape=geofence),
        )
    )
    scenario = client.scenarios.create("Night Shift Plan")
    sandbox = client.with_context(scenario_id=scenario.scenario_id, branch="main")
    sandbox.actions.assignWorkOrder.apply(workOrder="WO-1", technician="T-1")
    sandbox_wo = sandbox.objects.WorkOrder.get("WO-1")
    print(scenario.scenario_id, sandbox_wo.properties.technicianId)
    client.scenarios.discard(scenario.scenario_id)

    staged = client.attachments.upload(b"inspection report", filename="report.txt", content_type="text/plain")
    dl = client.attachments.download(staged.attachment_id)
    print(staged.attachment_id, dl.download_url)

    ctx = client.objects_context(
        [{"type": "WorkOrder", "pk": "WO-1"}],
        max_hops=2,
        max_tokens=2048,
        include_logs=True,
        include_attachments=True,
    )
    print(ctx.used_tokens, len(ctx.citations), ctx.markdown)

    try:
        res = client.actions.assignWorkOrder.apply(
            workOrder="WO-1", technician="T-1", note="night shift", idempotency_key="assign-WO-1-T-1")
        batch = client.actions.assignWorkOrder.apply_batch(
            [AssignWorkOrderParams(workOrder="WO-1", technician="T-1")], atomic=True)
        if res.action_rid:
            undone = client.undo_action(res.action_rid, reason="reassigned shift")
            print(undone.status)
        print(res.status, res.edits.modified, len(batch))
    except OntologyError as e:
        if e.error_code == "SUBMISSION_CRITERIA_FAILED":
            print("precondition failed:", e.message)
        else:
            raise


def wrong_names_do_not_type_check() -> None:
    # Each line must produce exactly the ignored error (mypy warn_unused_ignores fails otherwise).
    client = create_client("")
    wo = client.objects.WorkOrder
    wo.search(where=wo.eq("nope", 1))  # type: ignore[arg-type]
    client.objects.Part.link("installedOn", wo.eq("priority", 1))  # type: ignore[arg-type]
    client.interfaces.StatusTracked.eq("tailNumber", "B-1")  # type: ignore[arg-type]
    client.actions.assignWorkOrder.apply(workOrder="WO-1")  # type: ignore[call-arg]
    client.objects.Aircraft.links("B-1", "engines")  # type: ignore[arg-type]
    wo.eq("aircraft.baseAirport", "SIN")  # type: ignore[arg-type]
    wo.asc("aircraft.unknownProp")  # type: ignore[arg-type]


if __name__ == "__main__":
    main()
