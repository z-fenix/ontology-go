import {
  Button,
  Callout,
  Checkbox,
  Divider,
  HTMLSelect,
  HTMLTable,
  Icon,
  InputGroup,
  Intent,
  NonIdealState,
  SandboxComparisonValue,
  Spinner,
  SupplyDisruptionChain,
  Tab,
  Tabs,
  Tag,
  type DisruptionChainNode,
} from "../components/WatchdeskPrimitives";
import { useEffect, useMemo, useState } from "react";
import { Bar, BarChart, Cell, ResponsiveContainer, Tooltip as ReTooltip, XAxis, YAxis } from "recharts";
import {
  assembleContext,
  executeControlTowerAction,
  loadActionLogsForObject,
  runAssessDisruptionImpact,
  type ControlTowerSession,
} from "../api";
import type {
  ContextResult,
  DisruptionImpactOutput,
  InventoryPositionProps,
  MaterialProps,
  ObjectView,
  PlantProps,
  ShipmentProps,
  SupplyAlertProps,
  SupplyOrderProps,
  WarehouseProps,
} from "../types";

interface AlertInboxViewProps {
  session: ControlTowerSession;
  regionFilter: string;
  alerts: ObjectView<SupplyAlertProps>[];
  orders: ObjectView<SupplyOrderProps>[];
  shipments: ObjectView<ShipmentProps>[];
  plants: ObjectView<PlantProps>[];
  warehouses: ObjectView<WarehouseProps>[];
  materials: ObjectView<MaterialProps>[];
  inventory: ObjectView<InventoryPositionProps>[];
  onRefresh: () => Promise<void>;
}

function sevIntent(sev: string): Intent {
  if (sev === "CRITICAL") return Intent.DANGER;
  if (sev === "HIGH") return Intent.WARNING;
  if (sev === "MEDIUM") return Intent.PRIMARY;
  return Intent.NONE;
}

function statusIntent(st: string): Intent {
  if (st === "OPEN" || st === "ESCALATED") return Intent.DANGER;
  if (st === "ACKNOWLEDGED") return Intent.WARNING;
  if (st === "MITIGATING") return Intent.PRIMARY;
  if (st === "RESOLVED") return Intent.SUCCESS;
  return Intent.NONE;
}

function fmtUsd(v?: number | null): string {
  if (v === null || v === undefined) return "—";
  if (v >= 1_000_000) return `$${(v / 1_000_000).toFixed(2)}M`;
  if (v >= 1_000) return `$${(v / 1_000).toFixed(0)}K`;
  return `$${v.toFixed(0)}`;
}

export function AlertInboxView({
  session,
  regionFilter,
  alerts,
  orders,
  shipments,
  plants,
  warehouses,
  materials,
  inventory,
  onRefresh,
}: AlertInboxViewProps) {
  const [sevFilters, setSevFilters] = useState<Record<string, boolean>>({});
  const [statusFilters, setStatusFilters] = useState<Record<string, boolean>>({});
  const [query, setQuery] = useState("");
  const [selectedId, setSelectedId] = useState<string>("");
  const [drawerTab, setDrawerTab] = useState("triage");

  // Live FunctionType assessDisruptionImpact output
  const [impact, setImpact] = useState<DisruptionImpactOutput | null>(null);
  const [impactLoading, setImpactLoading] = useState(false);

  // Action feedback & inline controls
  const [acting, setActing] = useState(false);
  const [actionMsg, setActionMsg] = useState<{ intent: Intent; text: string } | null>(null);
  const [rerouteCarrier, setRerouteCarrier] = useState("Lufthansa Cargo Air Bridge");
  const [reallocPosId, setReallocPosId] = useState("");
  const [reallocQty, setReallocQty] = useState("");
  const [resolutionNote, setResolutionNote] = useState("Mitigation verified; alternate capacity secured.");

  // AIP Context & Virtual [Log]
  const [ctxRes, setCtxRes] = useState<ContextResult | null>(null);
  const [ctxLoading, setCtxLoading] = useState(false);
  const [logs, setLogs] = useState<ObjectView[]>([]);

  const filtered = useMemo(() => {
    const activeSevs = Object.keys(sevFilters).filter((k) => sevFilters[k]);
    const activeStatuses = Object.keys(statusFilters).filter((k) => statusFilters[k]);
    const q = query.trim().toLowerCase();
    return alerts
      .filter((a) => {
        const p = a.properties;
        if (regionFilter !== "ALL" && p.region !== regionFilter) return false;
        if (activeSevs.length > 0 && !activeSevs.includes(p.severity)) return false;
        if (activeStatuses.length > 0 && !activeStatuses.includes(p.status)) return false;
        if (q && !`${a.pk} ${p.title} ${p.disruptionType} ${p.plantName ?? ""} ${p.orderNumber ?? ""}`.toLowerCase().includes(q)) {
          return false;
        }
        return true;
      })
      .sort((a, b) => {
        const rank: Record<string, number> = { CRITICAL: 0, HIGH: 1, MEDIUM: 2, LOW: 3 };
        return (rank[a.properties.severity] ?? 9) - (rank[b.properties.severity] ?? 9);
      });
  }, [alerts, regionFilter, sevFilters, statusFilters, query]);

  useEffect(() => {
    if (!selectedId || !filtered.some((a) => a.pk === selectedId)) {
      setSelectedId(filtered[0]?.pk ?? "");
    }
  }, [filtered, selectedId]);

  const selectedAlert = filtered.find((a) => a.pk === selectedId) ?? alerts.find((a) => a.pk === selectedId) ?? null;
  const linkedOrder = orders.find((o) => o.pk === selectedAlert?.properties.orderId) ?? null;
  const linkedShipment = shipments.find((s) => s.pk === selectedAlert?.properties.shipmentId) ?? null;
  const linkedOriginWarehouse = linkedShipment
    ? warehouses.find((w) => w.pk === linkedShipment.properties.originWarehouseId) ?? null
    : null;
  const linkedPlant = plants.find((p) => p.pk === selectedAlert?.properties.plantId) ?? null;
  const linkedMaterial = materials.find((m) => m.pk === selectedAlert?.properties.materialId) ?? null;

  const disruptionChainNodes = useMemo<DisruptionChainNode[]>(() => {
    if (!selectedAlert) return [];
    const list: DisruptionChainNode[] = [];
    if (linkedOriginWarehouse) {
      list.push({ id: linkedOriginWarehouse.pk, kindLabel: "仓库", title: linkedOriginWarehouse.properties.facilityName });
    }
    if (linkedShipment) {
      const delay = linkedShipment.properties.delayHours ?? 0;
      list.push({
        id: linkedShipment.pk,
        kindLabel: "运单",
        title: `${linkedShipment.pk} (${linkedShipment.properties.transportMode})`,
        delayHours: delay,
        bottleneck: delay > 0 || linkedShipment.properties.status === "DELAYED" || linkedShipment.properties.status === "CUSTOMS_HOLD",
      });
    }
    if (linkedPlant) {
      list.push({
        id: linkedPlant.pk,
        kindLabel: "工厂",
        title: linkedPlant.properties.facilityName,
        bottleneck: linkedPlant.properties.status !== "OPERATIONAL",
      });
    }
    if (linkedOrder) {
      list.push({
        id: linkedOrder.pk,
        kindLabel: "订单",
        title: linkedOrder.properties.orderNumber,
        bottleneck: linkedOrder.properties.status === "AT_RISK",
      });
    }
    list.push({
      id: selectedAlert.pk,
      kindLabel: "预警",
      title: selectedAlert.properties.disruptionType,
      bottleneck: selectedAlert.properties.severity === "CRITICAL",
    });
    return list;
  }, [selectedAlert, linkedOriginWarehouse, linkedShipment, linkedPlant, linkedOrder]);

  const upstreamRestricted = Boolean(
    selectedAlert &&
      ((selectedAlert.properties.shipmentId && !linkedShipment) ||
        (linkedShipment?.properties.originWarehouseId && !linkedOriginWarehouse)),
  );
  const materialStocks = useMemo(
    () =>
      inventory
        .filter((i) => i.properties.materialId === selectedAlert?.properties.materialId)
        .sort((a, b) => (b.properties.availableQty ?? 0) - (a.properties.availableQty ?? 0)),
    [inventory, selectedAlert],
  );

  // Auto-run governed FunctionType assessDisruptionImpact whenever selected alert or scenario changes
  useEffect(() => {
    if (!selectedAlert) {
      setImpact(null);
      setCtxRes(null);
      return;
    }
    setImpactLoading(true);
    setActionMsg(null);
    runAssessDisruptionImpact(session, selectedAlert.pk, "AIR_FREIGHT")
      .then((out) => {
        setImpact(out);
        if (out.bestBackupPositionId) setReallocPosId(out.bestBackupPositionId);
        if (out.shortageUnits > 0) setReallocQty(String(out.shortageUnits));
      })
      .catch(() => setImpact(null))
      .finally(() => setImpactLoading(false));

    // Fetch virtual [Log] history from ActionLogs
    Promise.all([
      loadActionLogsForObject(session, "ReallocateWarehouseStockLog"),
      loadActionLogsForObject(session, "RerouteShipmentLog"),
      loadActionLogsForObject(session, "AcknowledgeSupplyAlertLog"),
      loadActionLogsForObject(session, "ResolveSupplyAlertLog"),
    ]).then((groups) => {
      setLogs(groups.flat().slice(0, 15));
    });
  }, [selectedAlert?.pk, session.scenarioId, session.actor, session.groups]);

  const severityChartData = useMemo(() => {
    const counts: Record<string, number> = { CRITICAL: 0, HIGH: 0, MEDIUM: 0, LOW: 0 };
    for (const a of filtered) {
      counts[a.properties.severity] = (counts[a.properties.severity] ?? 0) + 1;
    }
    return [
      { name: "CRITICAL", count: counts.CRITICAL, color: "#cd4246" },
      { name: "HIGH", count: counts.HIGH, color: "#c87619" },
      { name: "MEDIUM", count: counts.MEDIUM, color: "#2d72d2" },
      { name: "LOW", count: counts.LOW, color: "#5f6b7c" },
    ];
  }, [filtered]);

  const runAction = async (actionName: string, params: Record<string, unknown>, label: string) => {
    setActing(true);
    setActionMsg(null);
    try {
      await executeControlTowerAction(session, actionName, params);
      await onRefresh();
      if (selectedAlert) {
        runAssessDisruptionImpact(session, selectedAlert.pk, "AIR_FREIGHT").then(setImpact).catch(() => undefined);
      }
      setActionMsg({
        intent: Intent.SUCCESS,
        text: session.scenarioId
          ? `Simulated "${label}" inside Scenario ${session.scenarioId} (CoW isolated).`
          : `Committed "${label}" to Production Baseline (virtual [Log] recorded).`,
      });
    } catch (e) {
      setActionMsg({ intent: Intent.DANGER, text: (e as Error).message });
    } finally {
      setActing(false);
    }
  };

  const loadAipContext = async () => {
    if (!selectedAlert) return;
    setCtxLoading(true);
    try {
      const res = await assembleContext(session, [{ type: "SupplyAlert", pk: selectedAlert.pk }], 2);
      setCtxRes(res);
    } finally {
      setCtxLoading(false);
    }
  };

  return (
    <div className="ct-split-3">
      {/* Left Workshop Facet Filter Sidebar */}
      <aside className="ct-pane ct-pane-left">
        <div style={{ fontWeight: 700, fontSize: 11, textTransform: "uppercase", color: "#5f6b7c", marginBottom: 8 }}>
          Alert Inbox Filters
        </div>
        <InputGroup
          small
          leftIcon="search"
          placeholder="Search alert, plant, order…"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          style={{ marginBottom: 12 }}
        />

        <div style={{ fontWeight: 600, fontSize: 11.5, marginBottom: 4 }}>Severity</div>
        {["CRITICAL", "HIGH", "MEDIUM", "LOW"].map((sev) => (
          <Checkbox
            key={sev}
            label={sev}
            checked={Boolean(sevFilters[sev])}
            onChange={(e) => setSevFilters({ ...sevFilters, [sev]: e.currentTarget.checked })}
            style={{ marginBottom: 4 }}
          />
        ))}

        <Divider style={{ margin: "10px 0" }} />

        <div style={{ fontWeight: 600, fontSize: 11.5, marginBottom: 4 }}>Workflow Status</div>
        {["OPEN", "ACKNOWLEDGED", "MITIGATING", "ESCALATED", "RESOLVED"].map((st) => (
          <Checkbox
            key={st}
            label={st}
            checked={Boolean(statusFilters[st])}
            onChange={(e) => setStatusFilters({ ...statusFilters, [st]: e.currentTarget.checked })}
            style={{ marginBottom: 4 }}
          />
        ))}

        <Divider style={{ margin: "10px 0" }} />

        <div style={{ fontWeight: 600, fontSize: 11.5, marginBottom: 6 }}>Severity Distribution</div>
        <div style={{ height: 120, width: "100%" }}>
          <ResponsiveContainer width="100%" height="100%">
            <BarChart data={severityChartData} margin={{ top: 4, right: 4, left: -24, bottom: 0 }}>
              <XAxis dataKey="name" tick={{ fontSize: 9.5 }} />
              <YAxis allowDecimals={false} tick={{ fontSize: 9.5 }} />
              <ReTooltip contentStyle={{ fontSize: 11 }} />
              <Bar dataKey="count" radius={[2, 2, 0, 0]}>
                {severityChartData.map((d) => (
                  <Cell key={d.name} fill={d.color} />
                ))}
              </Bar>
            </BarChart>
          </ResponsiveContainer>
        </div>
      </aside>

      {/* Center Workshop Alert Triage Grid */}
      <section className="ct-pane ct-pane-center">
        <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", marginBottom: 8 }}>
          <div style={{ fontWeight: 600, fontSize: 13, display: "flex", alignItems: "center", gap: 6 }}>
            <Icon icon="notifications" color="#cd4246" />
            <span>Supply Disruption Inbox</span>
            <Tag minimal>{filtered.length}</Tag>
          </div>
        </div>

        <div className="ct-table-wrap">
          <HTMLTable compact striped interactive>
            <thead>
              <tr>
                <th>Severity</th>
                <th>Alert &amp; Context</th>
                <th style={{ textAlign: "right" }}>Status / Impact</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((a) => {
                const p = a.properties;
                const isSel = selectedAlert?.pk === a.pk;
                return (
                  <tr
                    key={a.pk}
                    onClick={() => setSelectedId(a.pk)}
                    style={{ background: isSel ? "var(--sc-accent-bg)" : undefined }}
                  >
                    <td style={{ whiteSpace: "nowrap" }}>
                      <Tag intent={sevIntent(p.severity)} style={{ fontSize: 10 }}>
                        {p.severity}
                      </Tag>
                    </td>
                    <td>
                      <div style={{ fontWeight: 600, lineHeight: 1.3 }}>{p.title}</div>
                      <div className="ct-mono ct-muted" style={{ fontSize: 10.5, marginTop: 2 }}>
                        {a.pk} · {p.plantName || p.plantId} · {p.orderNumber || p.orderId}
                      </div>
                    </td>
                    <td style={{ whiteSpace: "nowrap", textAlign: "right" }}>
                      <div>
                        <Tag minimal intent={statusIntent(p.status)} style={{ fontSize: 9.5 }}>
                          {p.status}
                        </Tag>
                      </div>
                      <div className="ct-mono" style={{ fontWeight: 600, marginTop: 3 }}>
                        {fmtUsd(p.impactSummary?.revenueAtRiskUsd)}
                        {p.impactSummary?.delayHours ? ` · +${p.impactSummary.delayHours}h` : ""}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </HTMLTable>
        </div>
      </section>

      {/* Right 360° Alert Decision & Kinetic Action Drawer */}
      <aside className="ct-pane ct-pane-right">
        {!selectedAlert ? (
          <NonIdealState icon="inbox" title="Select a Supply Alert" />
        ) : (
          <>
            <div style={{ marginBottom: 10 }}>
              <div style={{ display: "flex", alignItems: "center", gap: 6, marginBottom: 4 }}>
                <Tag intent={sevIntent(selectedAlert.properties.severity)}>{selectedAlert.properties.severity}</Tag>
                <Tag minimal intent={statusIntent(selectedAlert.properties.status)}>
                  {selectedAlert.properties.status}
                </Tag>
                <span className="ct-mono ct-muted">{selectedAlert.pk}</span>
              </div>
              <div style={{ fontWeight: 700, fontSize: 14 }}>{selectedAlert.properties.title}</div>
              <div className="ct-muted" style={{ fontSize: 12, marginTop: 3 }}>
                {selectedAlert.properties.rootCause}
              </div>
              <div style={{ marginTop: 8 }}>
                <SupplyDisruptionChain nodes={disruptionChainNodes} upstreamRestricted={upstreamRestricted} />
              </div>
            </div>

            {actionMsg && (
              <Callout intent={actionMsg.intent} style={{ marginBottom: 10, padding: "7px 10px", fontSize: 12 }}>
                {actionMsg.text}
              </Callout>
            )}

            <Tabs id="alert-drawer-tabs" selectedTabId={drawerTab} onChange={(id) => setDrawerTab(String(id))}>
              <Tab
                id="triage"
                title="Decision & Actions"
                panel={
                  <div>
                    {/* Governed FunctionType Impact Card */}
                    <div className="ct-card" style={{ borderLeft: "3px solid #2d72d2" }}>
                      <div className="ct-card-title">
                        <span>
                          <Icon icon="function" size={12} color="#2d72d2" style={{ marginRight: 5 }} />
                          Function: assessDisruptionImpact
                        </span>
                        <Tag minimal intent={session.scenarioId ? Intent.SANDBOX : Intent.PRIMARY} style={{ fontSize: 10 }}>
                          {session.scenarioId ? "沙箱覆盖 (Scenario)" : "生产基线"}
                        </Tag>
                      </div>
                      {impactLoading ? (
                        <Spinner size={18} />
                      ) : impact ? (
                        <>
                          <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr 1fr", gap: 6, marginBottom: 8 }}>
                            <div>
                              <div className="ct-muted" style={{ fontSize: 10.5 }}>Risk Score</div>
                              <strong style={{ fontSize: 16, color: impact.riskScore >= 70 ? "#cd4246" : "#1c6e42" }}>
                                {impact.riskScore}/100
                              </strong>
                            </div>
                            <div>
                              <div className="ct-muted" style={{ fontSize: 10.5 }}>Recovery ETA</div>
                              <strong style={{ fontSize: 16 }}>{impact.estimatedRecoveryHours}h</strong>
                            </div>
                            <div>
                              <div className="ct-muted" style={{ fontSize: 10.5 }}>Best Backup Qty</div>
                              <strong style={{ fontSize: 16 }}>{impact.availableBackupQty}</strong>
                            </div>
                          </div>
                          <Callout intent={Intent.PRIMARY} icon="lightbulb" style={{ padding: "7px 9px", fontSize: 11.5 }}>
                            {impact.recommendedAction}
                          </Callout>
                        </>
                      ) : (
                        <div className="ct-muted">Impact calculation unavailable.</div>
                      )}
                    </div>

                    {/* Linked Context Summary */}
                    <div className="ct-card">
                      <div className="ct-card-title">Linked Ontology Context</div>
                      <div style={{ display: "flex", flexDirection: "column", gap: 5, fontSize: 12 }}>
                        {linkedPlant && (
                          <div>
                            <strong>Plant:</strong> {linkedPlant.properties.facilityName} ({linkedPlant.properties.city}) ·{" "}
                            <Tag minimal>{linkedPlant.properties.status}</Tag> · Util {linkedPlant.properties.utilizationPct}%
                          </div>
                        )}
                        {linkedOrder && (
                          <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                            <strong>Order:</strong> <span className="ct-mono">{linkedOrder.properties.orderNumber}</span> (
                            {linkedOrder.properties.customerName}) · Qty {linkedOrder.properties.requestedQty} ·{" "}
                            <SandboxComparisonValue
                              redacted={(linkedOrder.__redacted ?? []).includes("totalValueUsd")}
                              baselineValue={fmtUsd(linkedOrder.properties.totalValueUsd)}
                            />
                            <Tag minimal intent={linkedOrder.properties.status === "AT_RISK" ? Intent.DANGER : Intent.SUCCESS}>
                              {linkedOrder.properties.status}
                            </Tag>
                          </div>
                        )}
                        {linkedShipment && (
                          <div>
                            <strong>Shipment:</strong> <span className="ct-mono">{linkedShipment.pk}</span> (
                            {linkedShipment.properties.carrierName} / {linkedShipment.properties.transportMode}) · Delay{" "}
                            <strong>+{linkedShipment.properties.delayHours ?? 0}h</strong>
                          </div>
                        )}
                        {linkedMaterial && (
                          <div>
                            <strong>Part / Material:</strong> {linkedMaterial.properties.materialName} (
                            <span className="ct-mono">{linkedMaterial.properties.sku}</span>)
                          </div>
                        )}
                      </div>
                    </div>

                    {/* Kinetic Decision #1: Multi-Warehouse Stock Reallocation */}
                    {linkedOrder && materialStocks.length > 0 && (
                      <div className="ct-card">
                        <div className="ct-card-title">
                          <span>1. Reallocate Backup Warehouse Stock</span>
                          <Tag minimal intent={Intent.SUCCESS} style={{ fontSize: 10 }}>
                            Go Action · Atomic
                          </Tag>
                        </div>
                        <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                          <HTMLSelect
                            fill
                            value={reallocPosId}
                            onChange={(e) => setReallocPosId(e.target.value)}
                          >
                            {materialStocks.map((st) => {
                              const wh = warehouses.find((w) => w.pk === st.properties.warehouseId);
                              return (
                                <option key={st.pk} value={st.pk}>
                                  {wh?.properties.facilityName || st.properties.warehouseId} ({st.pk}) — Avail:{" "}
                                  {st.properties.availableQty ?? st.properties.onHandQty - st.properties.allocatedQty}
                                </option>
                              );
                            })}
                          </HTMLSelect>
                          <div style={{ display: "flex", gap: 6 }}>
                            <InputGroup
                              small
                              value={reallocQty}
                              onChange={(e) => setReallocQty(e.target.value)}
                              placeholder="Qty"
                              style={{ width: 95 }}
                            />
                            <Button
                              small
                              fill
                              intent={session.scenarioId ? Intent.SANDBOX : Intent.PRIMARY}
                              icon="swap-horizontal"
                              loading={acting}
                              onClick={() =>
                                void runAction(
                                  "reallocateWarehouseStock",
                                  {
                                    sourcePosition: reallocPosId || materialStocks[0].pk,
                                    order: linkedOrder.pk,
                                    quantity: parseInt(reallocQty, 10) || linkedOrder.properties.requestedQty,
                                    carrierName: "DHL Global Air Express",
                                    note: `Mitigating ${selectedAlert.pk}`,
                                  },
                                  "Reallocate Warehouse Stock",
                                )
                              }
                            >
                              {session.scenarioId ? "Simulate Stock Reallocation" : "Execute Stock Reallocation"}
                            </Button>
                          </div>
                        </div>
                      </div>
                    )}

                    {/* Kinetic Decision #2: Reroute Delayed Shipment */}
                    {linkedShipment && (
                      <div className="ct-card">
                        <div className="ct-card-title">2. Reroute Shipment to Air Freight</div>
                        <div style={{ display: "flex", gap: 6 }}>
                          <InputGroup
                            small
                            fill
                            value={rerouteCarrier}
                            onChange={(e) => setRerouteCarrier(e.target.value)}
                          />
                          <Button
                            small
                            intent={Intent.PRIMARY}
                            icon="airplane"
                            loading={acting}
                            onClick={() =>
                              void runAction(
                                "rerouteShipment",
                                {
                                  shipment: linkedShipment.pk,
                                  transportMode: "AIR_FREIGHT",
                                  carrierName: rerouteCarrier,
                                  newDelayHours: 4,
                                  newEtaHours: 16,
                                },
                                "Reroute Shipment to Air Freight",
                              )
                            }
                          >
                            Reroute
                          </Button>
                        </div>
                      </div>
                    )}

                    {/* Kinetic Decision #3: Alert Workflow Actions */}
                    <div className="ct-card">
                      <div className="ct-card-title">3. Alert Lifecycle Actions</div>
                      <InputGroup
                        small
                        value={resolutionNote}
                        onChange={(e) => setResolutionNote(e.target.value)}
                        style={{ marginBottom: 8 }}
                      />
                      <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                        <Button
                          small
                          outlined
                          icon="endorsed"
                          loading={acting}
                          onClick={() =>
                            void runAction(
                              "acknowledgeSupplyAlert",
                              {
                                alert: selectedAlert.pk,
                                assignedTo: session.actor,
                                rootCause: selectedAlert.properties.rootCause || "Triage confirmed by control tower",
                              },
                              "Acknowledge Alert",
                            )
                          }
                        >
                          Acknowledge
                        </Button>
                        <Button
                          small
                          intent={Intent.SUCCESS}
                          icon="tick"
                          loading={acting}
                          onClick={() =>
                            void runAction(
                              "resolveSupplyAlert",
                              { alert: selectedAlert.pk, resolutionNote },
                              "Resolve Alert",
                            )
                          }
                        >
                          Resolve
                        </Button>
                        <Button
                          small
                          intent={Intent.DANGER}
                          outlined
                          icon="arrow-up"
                          loading={acting}
                          onClick={() =>
                            void runAction(
                              "escalateSupplyAlert",
                              { alert: selectedAlert.pk, note: resolutionNote },
                              "Escalate Alert",
                            )
                          }
                        >
                          Escalate
                        </Button>
                      </div>
                    </div>
                  </div>
                }
              />

              <Tab
                id="logs"
                title={`[Log] Audit (${logs.length})`}
                panel={
                  logs.length === 0 ? (
                    <div className="ct-muted">
                      No committed baseline ActionLogs recorded yet. Commit a Scenario or execute a baseline Action to
                      see zero-copy virtual <code>[Log]</code> records.
                    </div>
                  ) : (
                    <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                      {logs.map((l) => (
                        <div key={l.rid} className="ct-card" style={{ marginBottom: 0, padding: "8px 10px" }}>
                          <div style={{ display: "flex", justifyContent: "space-between" }}>
                            <strong className="ct-mono">{String(l.properties.actionType ?? l.type)}</strong>
                            <Tag minimal intent={Intent.SUCCESS} style={{ fontSize: 10 }}>
                              {String(l.properties.status ?? "COMMITTED")}
                            </Tag>
                          </div>
                          <div className="ct-mono ct-muted" style={{ fontSize: 10.5, marginTop: 2 }}>
                            actor: {String(l.properties.actorId ?? "—")} · {l.pk}
                          </div>
                        </div>
                      ))}
                    </div>
                  )
                }
              />

              <Tab
                id="aip"
                title="AIP Context"
                panel={
                  <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                    <div className="ct-muted" style={{ fontSize: 11.5 }}>
                      Deterministic subgraph context assembled via <code>POST /objects/context</code> for external LLM /
                      MCP agents.
                    </div>
                    <Button small intent={Intent.PRIMARY} icon="cube-add" loading={ctxLoading} onClick={() => void loadAipContext()}>
                      Package Alert 2-Hop Context
                    </Button>
                    {ctxRes && (
                      <>
                        <div style={{ display: "flex", gap: 6 }}>
                          <Tag minimal intent={Intent.PRIMARY}>
                            {ctxRes.nodes.length} nodes
                          </Tag>
                          <Tag minimal>{ctxRes.edges.length} edges</Tag>
                          <Tag minimal>
                            {ctxRes.usedTokens}/{ctxRes.maxTokens} tokens
                          </Tag>
                        </div>
                        <pre className="ct-code">{ctxRes.markdown || JSON.stringify(ctxRes, null, 2)}</pre>
                      </>
                    )}
                  </div>
                }
              />
            </Tabs>
          </>
        )}
      </aside>
    </div>
  );
}
