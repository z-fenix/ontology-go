import { Icon, Intent, Tag } from "@blueprintjs/core";
import { Background, Controls, MarkerType, MiniMap, ReactFlow, type Edge, type Node } from "@xyflow/react";
import { useMemo } from "react";
import type {
  ObjectView,
  PlantProps,
  ScenarioDetail,
  ShipmentProps,
  SupplyAlertProps,
  SupplyOrderProps,
  WarehouseProps,
} from "../types";

interface DependencyGraphViewProps {
  warehouses: ObjectView<WarehouseProps>[];
  shipments: ObjectView<ShipmentProps>[];
  plants: ObjectView<PlantProps>[];
  orders: ObjectView<SupplyOrderProps>[];
  alerts: ObjectView<SupplyAlertProps>[];
  scenarioDetail: ScenarioDetail | null;
}

export function DependencyGraphView({
  warehouses,
  shipments,
  plants,
  orders,
  alerts,
  scenarioDetail,
}: DependencyGraphViewProps) {
  const dirtyKeys = useMemo(() => {
    const s = new Set<string>();
    for (const o of scenarioDetail?.objects ?? []) {
      s.add(`${o.objectType}:${o.objectPk}`);
    }
    return s;
  }, [scenarioDetail]);

  const { nodes, edges } = useMemo(() => {
    const ns: Node[] = [];
    const es: Edge[] = [];

    const addColumn = (
      x: number,
      list: Array<{ key: string; type: string; pk: string; title: string; badge: string; critical?: boolean }>,
    ) => {
      list.forEach((it, idx) => {
        const isDirty = dirtyKeys.has(it.key);
        ns.push({
          id: it.key,
          position: { x, y: idx * 115 + 24 },
          data: {
            label: (
              <div className={`rf-sc-node ${isDirty ? "dirty" : ""} ${it.critical ? "critical" : ""}`}>
                <div
                  style={{
                    padding: "5px 8px",
                    background: "#f6f7f9",
                    borderBottom: "1px solid #edeff2",
                    display: "flex",
                    justifyContent: "space-between",
                    alignItems: "center",
                    gap: 4,
                  }}
                >
                  <Tag minimal intent={isDirty ? Intent.WARNING : it.critical ? Intent.DANGER : Intent.PRIMARY} style={{ fontSize: 9.5 }}>
                    {it.type}
                  </Tag>
                  <span className="ct-mono" style={{ fontSize: 10 }}>{it.pk}</span>
                </div>
                <div style={{ padding: "6px 8px" }}>
                  <div style={{ fontWeight: 600, fontSize: 11.5 }}>{it.title}</div>
                  <div style={{ marginTop: 3, display: "flex", gap: 4, flexWrap: "wrap" }}>
                    <Tag minimal intent={it.critical ? Intent.DANGER : Intent.NONE} style={{ fontSize: 9.5 }}>
                      {it.badge}
                    </Tag>
                    {isDirty && (
                      <Tag intent={Intent.WARNING} style={{ fontSize: 9.5 }}>
                        Scenario Delta
                      </Tag>
                    )}
                  </div>
                </div>
              </div>
            ),
          },
          style: { background: "transparent", border: "none", padding: 0, width: "auto" },
        });
      });
    };

    addColumn(
      20,
      warehouses.map((w) => ({
        key: `Warehouse:${w.pk}`,
        type: "Warehouse",
        pk: w.pk,
        title: w.properties.facilityName,
        badge: `${w.properties.totalOnHandUnits ?? 0} units`,
      })),
    );
    addColumn(
      300,
      shipments.map((s) => ({
        key: `Shipment:${s.pk}`,
        type: "Shipment",
        pk: s.pk,
        title: `${s.properties.carrierName} (${s.properties.transportMode})`,
        badge: `${s.properties.status} +${s.properties.delayHours ?? 0}h`,
        critical: s.properties.status === "DELAYED" || s.properties.status === "CUSTOMS_HOLD",
      })),
    );
    addColumn(
      590,
      plants.map((p) => ({
        key: `Plant:${p.pk}`,
        type: "Plant",
        pk: p.pk,
        title: p.properties.facilityName,
        badge: `${p.properties.status} · ${p.properties.atRiskOrderCount ?? 0} at-risk`,
        critical: p.properties.status !== "OPERATIONAL",
      })),
    );
    addColumn(
      880,
      orders.slice(0, 6).map((o) => ({
        key: `SupplyOrder:${o.pk}`,
        type: "SupplyOrder",
        pk: o.pk,
        title: `${o.properties.orderNumber} (${o.properties.customerName})`,
        badge: `${o.properties.status} · Risk ${o.properties.shortageRiskScore ?? 0}`,
        critical: o.properties.status === "AT_RISK",
      })),
    );
    addColumn(
      1180,
      alerts.map((a) => ({
        key: `SupplyAlert:${a.pk}`,
        type: "SupplyAlert",
        pk: a.pk,
        title: a.properties.disruptionType,
        badge: `${a.properties.severity} · ${a.properties.status}`,
        critical: a.properties.severity === "CRITICAL" && a.properties.status !== "RESOLVED",
      })),
    );

    const nodeIds = new Set(ns.map((n) => n.id));
    const addEdge = (src: string, dst: string, label: string, critical = false) => {
      if (!nodeIds.has(src) || !nodeIds.has(dst)) return;
      es.push({
        id: `${src}->${dst}`,
        source: src,
        target: dst,
        label,
        animated: critical || dirtyKeys.has(src) || dirtyKeys.has(dst),
        markerEnd: { type: MarkerType.ArrowClosed, width: 13, height: 13, color: critical ? "#cd4246" : "#5f6b7c" },
        style: { stroke: critical ? "#cd4246" : "#8f99a8", strokeWidth: critical ? 2 : 1.3 },
        labelStyle: { fontSize: 9.5, fill: "#5f6b7c" },
      });
    };

    for (const s of shipments) {
      const crit = s.properties.status === "DELAYED" || s.properties.status === "CUSTOMS_HOLD";
      addEdge(`Warehouse:${s.properties.originWarehouseId}`, `Shipment:${s.pk}`, "ships", crit);
      addEdge(`Shipment:${s.pk}`, `Plant:${s.properties.destinationPlantId}`, "delivers", crit);
    }
    for (const o of orders) {
      addEdge(`Plant:${o.properties.plantId}`, `SupplyOrder:${o.pk}`, "fulfills", o.properties.status === "AT_RISK");
    }
    for (const a of alerts) {
      if (a.properties.orderId) {
        addEdge(
          `SupplyOrder:${a.properties.orderId}`,
          `SupplyAlert:${a.pk}`,
          "triggers",
          a.properties.severity === "CRITICAL" && a.properties.status !== "RESOLVED",
        );
      }
    }

    return { nodes: ns, edges: es };
  }, [warehouses, shipments, plants, orders, alerts, dirtyKeys]);

  return (
    <div style={{ flex: 1, display: "flex", flexDirection: "column", minHeight: 0 }}>
      <div
        style={{
          padding: "8px 14px",
          background: "#fff",
          borderBottom: "1px solid #d3d8de",
          display: "flex",
          justifyContent: "space-between",
          alignItems: "center",
        }}
      >
        <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
          <Icon icon="graph" color="#2d72d2" />
          <strong>Supply Chain Ripple-Effect Dependency Graph (Vertex View)</strong>
          <Tag minimal>Warehouse → Shipment → Plant → Order → Alert</Tag>
        </div>
        <div style={{ display: "flex", gap: 6 }}>
          <Tag minimal intent={Intent.DANGER}>Red = Bottleneck / Critical Disruption</Tag>
          <Tag minimal intent={Intent.WARNING}>Amber = Active Scenario Delta</Tag>
        </div>
      </div>

      <div style={{ flex: 1, background: "#f6f7f9" }}>
        <ReactFlow nodes={nodes} edges={edges} fitView>
          <Background color="#d3d8de" gap={18} />
          <Controls />
          <MiniMap nodeColor="#2d72d2" />
        </ReactFlow>
      </div>
    </div>
  );
}
