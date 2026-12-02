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
    client.actions.assignWorkOrder.apply(workOrder="WO-1")  # type: ignore[call-arg]
    client.objects.Aircraft.links("B-1", "engines")  # type: ignore[arg-type]


if __name__ == "__main__":
    main()
