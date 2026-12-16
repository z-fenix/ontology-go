import { Button, Callout, HTMLSelect, HTMLTable, Icon, InputGroup, Intent, ProgressBar, Tag } from "@blueprintjs/core";
import { useState } from "react";
import { executeControlTowerAction, type ControlTowerSession } from "../api";
import type { InventoryPositionProps, ObjectView, SupplyOrderProps } from "../types";

interface OrdersInventoryViewProps {
  session: ControlTowerSession;
  orders: ObjectView<SupplyOrderProps>[];
  inventory: ObjectView<InventoryPositionProps>[];
  onRefresh: () => Promise<void>;
}

export function OrdersInventoryView({ session, orders, inventory, onRefresh }: OrdersInventoryViewProps) {
  const [selectedOrderId, setSelectedOrderId] = useState<string>(orders[0]?.pk ?? "");
  const [selectedPosId, setSelectedPosId] = useState<string>(inventory[0]?.pk ?? "");
  const [qty, setQty] = useState<string>("500");
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<{ intent: Intent; text: string } | null>(null);

  const selectedOrder = orders.find((o) => o.pk === selectedOrderId) ?? orders[0];
  const compatiblePositions = selectedOrder
    ? inventory.filter((i) => i.properties.materialId === selectedOrder.properties.materialId)
    : inventory;

  const runExpedite = async (orderId: string) => {
    setBusy(true);
    setMsg(null);
    try {
      await executeControlTowerAction(session, "expediteSupplyOrder", { order: orderId, riskScore: 18 });
      await onRefresh();
      setMsg({
        intent: Intent.SUCCESS,
        text: `Expedited ${orderId} (${session.scenarioId ? `Scenario ${session.scenarioId}` : "Production Baseline"}).`,
      });
    } catch (e) {
      setMsg({ intent: Intent.DANGER, text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  };

  const runReallocate = async () => {
    if (!selectedOrder) return;
    const pos = compatiblePositions.find((p) => p.pk === selectedPosId) ?? compatiblePositions[0];
    if (!pos) return;
    setBusy(true);
    setMsg(null);
    try {
      await executeControlTowerAction(session, "reallocateWarehouseStock", {
        sourcePosition: pos.pk,
        order: selectedOrder.pk,
        quantity: parseInt(qty, 10) || selectedOrder.properties.requestedQty,
        carrierName: "DHL Global Air Express",
        note: "Manual multi-warehouse stock rebalance",
      });
      await onRefresh();
      setMsg({
        intent: Intent.SUCCESS,
        text: `Reallocated stock from ${pos.pk} to ${selectedOrder.pk} (${session.scenarioId ? "Scenario sandbox" : "Baseline committed"}).`,
      });
    } catch (e) {
      setMsg({ intent: Intent.DANGER, text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  };

  return (
    <div style={{ flex: 1, overflowY: "auto", padding: 14 }}>
      {msg && (
        <Callout intent={msg.intent} style={{ marginBottom: 10 }}>
          {msg.text}
        </Callout>
      )}

      {/* Quick Multi-Warehouse Reallocation Action Strip */}
      <div className="ct-card">
        <div className="ct-card-title">
          <span>
            <Icon icon="swap-horizontal" color="#2d72d2" style={{ marginRight: 6 }} />
            Multi-Warehouse Stock Reallocation Workbench
          </span>
          <Tag minimal intent={session.scenarioId ? Intent.WARNING : Intent.PRIMARY}>
            Target: {session.scenarioId ? `Scenario ${session.scenarioId}` : "Baseline"}
          </Tag>
        </div>
        <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
          <HTMLSelect
            value={selectedOrder?.pk ?? ""}
            onChange={(e) => {
              setSelectedOrderId(e.target.value);
              const nextOrd = orders.find((o) => o.pk === e.target.value);
              if (nextOrd) {
                setQty(String(nextOrd.properties.requestedQty));
                const firstMatch = inventory.find((i) => i.properties.materialId === nextOrd.properties.materialId);
                if (firstMatch) setSelectedPosId(firstMatch.pk);
              }
            }}
          >
            {orders.map((o) => (
              <option key={o.pk} value={o.pk}>
                Order {o.properties.orderNumber} · {o.properties.materialId} ({o.properties.status})
              </option>
            ))}
          </HTMLSelect>
          <span>←</span>
          <HTMLSelect value={selectedPosId} onChange={(e) => setSelectedPosId(e.target.value)}>
            {compatiblePositions.map((p) => (
              <option key={p.pk} value={p.pk}>
                {p.properties.warehouseName || p.properties.warehouseId} ({p.pk}) — Avail{" "}
                {p.properties.availableQty ?? p.properties.onHandQty - p.properties.allocatedQty}
              </option>
            ))}
          </HTMLSelect>
          <InputGroup small style={{ width: 90 }} value={qty} onChange={(e) => setQty(e.target.value)} />
          <Button small intent={Intent.PRIMARY} icon="play" loading={busy} onClick={() => void runReallocate()}>
            Reallocate &amp; Dispatch Air Transfer
          </Button>
        </div>
      </div>

      {/* Supply Orders Table */}
      <div className="ct-card">
        <div className="ct-card-title">
          <span>Supply Orders ({orders.length})</span>
          <span className="ct-muted" style={{ fontSize: 11 }}>
            <code>totalValueUsd</code> is CONFIDENTIAL (toggle Finance Clearance in top bar to observe live redaction)
          </span>
        </div>
        <div className="ct-table-wrap">
          <HTMLTable compact striped>
            <thead>
              <tr>
                <th>Order #</th>
                <th>Customer</th>
                <th>Plant (Derived)</th>
                <th>Material (Derived)</th>
                <th>Qty</th>
                <th>Status</th>
                <th>Risk Score</th>
                <th>Total Value (USD)</th>
                <th>Action</th>
              </tr>
            </thead>
            <tbody>
              {orders.map((o) => {
                const p = o.properties;
                const isRedacted = (o.__redacted ?? []).includes("totalValueUsd");
                return (
                  <tr key={o.pk}>
                    <td className="ct-mono" style={{ fontWeight: 600 }}>
                      {p.orderNumber}
                    </td>
                    <td>{p.customerName}</td>
                    <td>{p.plantName || p.plantId}</td>
                    <td>{p.materialName || p.materialId}</td>
                    <td className="ct-mono">{p.requestedQty}</td>
                    <td>
                      <Tag
                        minimal
                        intent={
                          p.status === "AT_RISK"
                            ? Intent.DANGER
                            : p.status === "DELAYED"
                              ? Intent.WARNING
                              : p.status === "EXPEDITED"
                                ? Intent.PRIMARY
                                : Intent.SUCCESS
                        }
                      >
                        {p.status}
                      </Tag>
                    </td>
                    <td style={{ width: 110 }}>
                      <ProgressBar
                        stripes={false}
                        animate={false}
                        value={(p.shortageRiskScore ?? 0) / 100}
                        intent={(p.shortageRiskScore ?? 0) >= 70 ? Intent.DANGER : (p.shortageRiskScore ?? 0) >= 40 ? Intent.WARNING : Intent.SUCCESS}
                      />
                    </td>
                    <td className="ct-mono">
                      {isRedacted ? (
                        <Tag minimal intent={Intent.WARNING} icon="lock">
                          REDACTED
                        </Tag>
                      ) : p.totalValueUsd != null ? (
                        `$${p.totalValueUsd.toLocaleString()}`
                      ) : (
                        "—"
                      )}
                    </td>
                    <td>
                      <Button
                        small
                        minimal
                        intent={Intent.PRIMARY}
                        disabled={busy || p.status === "EXPEDITED" || p.status === "FULFILLED"}
                        onClick={() => void runExpedite(o.pk)}
                      >
                        Expedite
                      </Button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </HTMLTable>
        </div>
      </div>

      {/* Multi-Warehouse Inventory Matrix */}
      <div className="ct-card">
        <div className="ct-card-title">
          <span>Global Warehouse Stock Positions ({inventory.length})</span>
          <Tag minimal intent={Intent.PRIMARY}>
            availableQty = SQL Derived (onHandQty - allocatedQty)
          </Tag>
        </div>
        <div className="ct-table-wrap">
          <HTMLTable compact striped>
            <thead>
              <tr>
                <th>Position</th>
                <th>Warehouse (Derived)</th>
                <th>Material (Derived)</th>
                <th>On Hand</th>
                <th>Allocated</th>
                <th>Available (Derived)</th>
                <th>Safety Stock</th>
                <th>Buffer Health</th>
              </tr>
            </thead>
            <tbody>
              {inventory.map((inv) => {
                const p = inv.properties;
                const avail = p.availableQty ?? p.onHandQty - p.allocatedQty;
                const ratio = p.safetyStockQty > 0 ? avail / p.safetyStockQty : 1;
                return (
                  <tr key={inv.pk}>
                    <td className="ct-mono" style={{ fontWeight: 600 }}>
                      {inv.pk}
                    </td>
                    <td>{p.warehouseName || p.warehouseId}</td>
                    <td>{p.materialName || p.materialId}</td>
                    <td className="ct-mono">{p.onHandQty.toLocaleString()}</td>
                    <td className="ct-mono">{p.allocatedQty.toLocaleString()}</td>
                    <td className="ct-mono" style={{ fontWeight: 700, color: ratio < 0.5 ? "#cd4246" : "#1c6e42" }}>
                      {avail.toLocaleString()}
                    </td>
                    <td className="ct-mono">{p.safetyStockQty.toLocaleString()}</td>
                    <td>
                      <Tag minimal intent={ratio < 0.4 ? Intent.DANGER : ratio < 1 ? Intent.WARNING : Intent.SUCCESS}>
                        {ratio < 0.4 ? "CRITICAL BUFFER" : ratio < 1 ? "BELOW SAFETY" : "HEALTHY SURPLUS"}
                      </Tag>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </HTMLTable>
        </div>
      </div>
    </div>
  );
}
