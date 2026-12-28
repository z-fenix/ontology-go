import { Background, Controls, MarkerType, MiniMap, ReactFlow, type Edge, type Node } from "@xyflow/react";
import { useMemo, useState } from "react";
import { Button, ButtonGroup, HTMLTable, Icon, Intent, Tag } from "../components/WatchdeskPrimitives";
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
  const [viewMode, setViewMode] = useState<"graph" | "list">("graph");

  const dirtyKeys = useMemo(() => {
    const s = new Set<string>();
    for (const o of scenarioDetail?.objects ?? []) {
      s.add(`${o.objectType}:${o.objectPk}`);
    }
    return s;
  }, [scenarioDetail]);

  const { nodes, edges, edgeRows } = useMemo(() => {
    const ns: Node[] = [];
    const es: Edge[] = [];
    const rows: Array<{ source: string; link: string; target: string; critical: boolean; sandboxModified: boolean }> = [];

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
                    background: "var(--sc-subtle)",
                    borderBottom: "1px solid var(--sc-line)",
                    display: "flex",
                    justifyContent: "space-between",
                    alignItems: "center",
                    gap: 4,
                  }}
                >
                  <Tag minimal intent={isDirty ? Intent.SANDBOX : it.critical ? Intent.DANGER : Intent.PRIMARY} style={{ fontSize: 9.5 }}>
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
                      <Tag intent={Intent.SANDBOX} style={{ fontSize: 9.5 }}>
                        沙箱变更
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
      const sandboxMod = dirtyKeys.has(src) || dirtyKeys.has(dst);
      rows.push({ source: src, link: label, target: dst, critical, sandboxModified: sandboxMod });
      es.push({
        id: `${src}->${dst}`,
        source: src,
        target: dst,
        label,
        animated: critical || sandboxMod,
        markerEnd: {
          type: MarkerType.ArrowClosed,
          width: 13,
          height: 13,
          color: sandboxMod ? "#7a3e8e" : critical ? "#b42318" : "#64707d",
        },
        style: {
          stroke: sandboxMod ? "#7a3e8e" : critical ? "#b42318" : "#818b98",
          strokeWidth: critical || sandboxMod ? 2 : 1.3,
        },
        labelStyle: { fontSize: 9.5, fill: "#525d6a" },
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

    return { nodes: ns, edges: es, edgeRows: rows };
  }, [warehouses, shipments, plants, orders, alerts, dirtyKeys]);

  return (
    <div style={{ flex: 1, display: "flex", flexDirection: "column", minHeight: 0 }}>
      <div
        style={{
          padding: "8px 14px",
          background: "var(--sc-canvas)",
          borderBottom: "1px solid var(--sc-line)",
          display: "flex",
          justifyContent: "space-between",
          alignItems: "center",
          gap: 10,
          flexWrap: "wrap",
        }}
      >
        <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
          <Icon icon="graph" color="var(--sc-accent)" />
          <strong>供应链传播影响依赖图</strong>
          <Tag>仓库 → 运单 → 工厂 → 订单 → 预警</Tag>
        </div>
        <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
          <Tag intent={Intent.DANGER}>红线 = 瓶颈 / 严重中断</Tag>
          <Tag intent={Intent.SANDBOX}>紫框 = 沙箱覆盖节点</Tag>
          <ButtonGroup>
            <Button small intent={viewMode === "graph" ? Intent.PRIMARY : Intent.NONE} onClick={() => setViewMode("graph")}>
              图谱视图
            </Button>
            <Button small intent={viewMode === "list" ? Intent.PRIMARY : Intent.NONE} onClick={() => setViewMode("list")}>
              列表视图
            </Button>
          </ButtonGroup>
        </div>
      </div>

      {viewMode === "graph" ? (
        <div style={{ flex: 1, background: "var(--sc-subtle)" }}>
          <ReactFlow nodes={nodes} edges={edges} fitView>
            <Background color="#9aa4b2" gap={18} />
            <Controls />
            <MiniMap nodeColor="#1f61b8" />
          </ReactFlow>
        </div>
      ) : (
        <div style={{ flex: 1, overflow: "auto", padding: 14 }} data-testid="dependency-list-view">
          <div className="ct-table-wrap">
            <HTMLTable>
              <thead>
                <tr>
                  <th>上游对象</th>
                  <th>关联关系</th>
                  <th>下游对象</th>
                  <th>风险状态</th>
                </tr>
              </thead>
              <tbody>
                {edgeRows.map((row) => (
                  <tr key={`${row.source}->${row.target}`}>
                    <td className="ct-mono">{row.source}</td>
                    <td><Tag>{row.link}</Tag></td>
                    <td className="ct-mono">{row.target}</td>
                    <td>
                      {row.sandboxModified && <Tag intent={Intent.SANDBOX} style={{ marginRight: 4 }}>沙箱变更</Tag>}
                      <Tag intent={row.critical ? Intent.DANGER : Intent.SUCCESS}>
                        {row.critical ? "瓶颈阻断" : "正常"}
                      </Tag>
                    </td>
                  </tr>
                ))}
              </tbody>
            </HTMLTable>
          </div>
        </div>
      )}
    </div>
  );
}
