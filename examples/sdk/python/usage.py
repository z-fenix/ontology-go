"""Type-checked in CI (mypy --strict) against the SDK generated from examples/ontology; also a usage example.

    ontoctl sdk generate examples/ontology --lang python --out examples/sdk/python/mro.py
    cd examples/sdk/python && mypy usage.py
"""

from mro import OntologyError, WorkOrder, create_client


def main() -> None:
    client = create_client(
        "http://localhost:8082",
        action_url="http://localhost:8081",
        headers={"X-Actor": "alice"},  # dev backend; use token=lambda: access_token in production
    )
    wo = client.objects.WorkOrder
    aircraft = client.objects.Aircraft

    # Typed filters: field names are checked against WorkOrderField.
    page = wo.search(
        where=wo.and_(
            wo.eq("status", "OPEN"),
            wo.link("aircraft", aircraft.eq("baseAirport", "SIN")),
        ),
        order_by=[wo.desc("priority")],
        page_size=20,
    )
    print(page.visibility, page.scan_limited)

    if page.data:
        first: WorkOrder = page.data[0]
        status = first.properties.status  # Optional[Literal["OPEN", "IN_PROGRESS", "DONE", "CANCELLED"]]
        cost = first.properties.estimatedCost  # None when redacted
        print(first.pk, status, cost, first.redacted)
        linked = wo.links_aircraft(first.pk)
        for a in linked.data:
            print(a.properties.tailNumber, a.properties.flightHours)

    for o in wo.all(where=wo.is_null("technicianId")):
        print(o.pk)

    stats = wo.aggregate(group_by=["tailNumber"], metrics=[wo.count()])
    print(len(stats.groups))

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

    # Copy-on-Write Scenario sandbox + two-phase S3 attachment staging.
    scenario = client.scenarios.create("Night Shift Plan")
    sandbox = client.with_scenario(scenario.scenario_id)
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
        print(res.status, res.edits.modified)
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


if __name__ == "__main__":
    main()
