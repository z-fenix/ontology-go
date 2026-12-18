import { Button, Callout, HTMLTable, Icon, InputGroup, Intent, NonIdealState, Tag } from "@blueprintjs/core";
import { useState } from "react";
import { Bar, BarChart, Legend, ResponsiveContainer, Tooltip as ReTooltip, XAxis, YAxis } from "recharts";
import {
  createScenario,
  executeControlTowerAction,
  transitionScenario,
  type ControlTowerSession,
} from "../api";
import type { ResilienceKpisOutput, ScenarioDetail, ScenarioMeta } from "../types";

interface DisruptionSimulatorViewProps {
  session: ControlTowerSession;
  scenarios: ScenarioMeta[];
  activeScenarioDetail: ScenarioDetail | null;
  baselineKpis: ResilienceKpisOutput | null;
  scenarioKpis: ResilienceKpisOutput | null;
  onSelectScenario: (scenarioId: string) => void;
  onRefresh: () => Promise<void>;
}

export function DisruptionSimulatorView({
  session,
  scenarios,
  activeScenarioDetail,
  baselineKpis,
  scenarioKpis,
  onSelectScenario,
  onRefresh,
}: DisruptionSimulatorViewProps) {
  const [name, setName] = useState("");
  const [desc, setDesc] = useState("");
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<{ intent: Intent; text: string } | null>(null);

  const launchCustomScenario = async () => {
    if (!name.trim()) return;
    setBusy(true);
    setMsg(null);
    try {
      const meta = await createScenario(session, name.trim(), desc.trim());
      setName("");
      setDesc("");
      onSelectScenario(meta.scenarioId);
      setMsg({ intent: Intent.SUCCESS, text: `Created & mounted Scenario "${meta.name}" (${meta.scenarioId}).` });
    } catch (e) {
      setMsg({ intent: Intent.DANGER, text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  };

  const runPlaybook = async (kind: "yantian" | "austin") => {
    setBusy(true);
    setMsg(null);
    try {
      if (kind === "yantian") {
        const meta = await createScenario(
          session,
          "Yantian Port Bypass — Singapore Air Bridge",
          "Reallocate 1,800 7nm MCUs from Singapore Jurong Hub to Shenzhen Gigafactory and reroute SHP-9001 to Air Freight.",
        );
        await executeControlTowerAction(
          session,
          "reallocateWarehouseStock",
          {
            sourcePosition: "INV-SG-MCU",
            order: "ORD-8801",
            quantity: 1800,
            carrierName: "Singapore Airlines Cargo Bridge",
            note: "Simulated Yantian typhoon bypass",
          },
          meta.scenarioId,
        );
        await executeControlTowerAction(
          session,
          "rerouteShipment",
          {
            shipment: "SHP-9001",
            transportMode: "AIR_FREIGHT",
            carrierName: "Cathay Cargo Charter",
            newDelayHours: 4,
            newEtaHours: 14,
          },
          meta.scenarioId,
        );
        onSelectScenario(meta.scenarioId);
        setMsg({
          intent: Intent.SUCCESS,
          text: `Simulated Yantian Port Bypass Playbook in Scenario ${meta.scenarioId} — inspect Baseline vs Scenario KPI deltas below!`,
        });
      } else {
        const meta = await createScenario(
          session,
          "Austin LiDAR Recovery — Tokyo Narita Buffer Transfer",
          "Reallocate 750 Gen4 LiDAR arrays from Tokyo Narita Depot to Austin Robotics Plant and reroute SHP-9003.",
        );
        await executeControlTowerAction(
          session,
          "reallocateWarehouseStock",
          {
            sourcePosition: "INV-NRT-LDR",
            order: "ORD-8803",
            quantity: 750,
            carrierName: "ANA Cargo Express",
            note: "Simulated Austin LiDAR stockout mitigation",
          },
          meta.scenarioId,
        );
        await executeControlTowerAction(
          session,
          "rerouteShipment",
          {
            shipment: "SHP-9003",
            transportMode: "AIR_FREIGHT",
            carrierName: "FedEx Trans-Pacific Air",
            newDelayHours: 6,
            newEtaHours: 18,
          },
          meta.scenarioId,
        );
        onSelectScenario(meta.scenarioId);
        setMsg({
          intent: Intent.SUCCESS,
          text: `Simulated Austin LiDAR Recovery Playbook in Scenario ${meta.scenarioId}!`,
        });
      }
    } catch (e) {
      setMsg({ intent: Intent.DANGER, text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  };

  const handleLifecycle = async (op: "propose" | "commit" | "discard") => {
    if (!session.scenarioId) return;
    setBusy(true);
    setMsg(null);
    try {
      const res = await transitionScenario(session, session.scenarioId, op);
      const commit = res.commit as { status?: string; approvalId?: string } | undefined;
      if (commit?.status === "PENDING_APPROVAL") {
        await onRefresh();
        setMsg({ intent: Intent.WARNING, text: `A staged action needs approval (${commit.approvalId}); the scenario commits once it is approved.` });
        return;
      }
      if (op === "commit" || op === "discard") {
        onSelectScenario("");
      } else {
        await onRefresh();
      }
      setMsg({ intent: Intent.SUCCESS, text: `Scenario ${op.toUpperCase()} completed.` });
    } catch (e) {
      setMsg({ intent: Intent.DANGER, text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  };

  const chartData =
    baselineKpis && scenarioKpis
      ? [
          { metric: "Fill Rate %", Baseline: baselineKpis.networkFillRatePct, Scenario: scenarioKpis.networkFillRatePct },
          { metric: "Avg Delay (h)", Baseline: baselineKpis.avgDelayHours, Scenario: scenarioKpis.avgDelayHours },
          {
            metric: "Rev At Risk ($100K)",
            Baseline: Number((baselineKpis.totalRevenueAtRiskUsd / 100000).toFixed(1)),
            Scenario: Number((scenarioKpis.totalRevenueAtRiskUsd / 100000).toFixed(1)),
          },
          { metric: "At-Risk Orders", Baseline: baselineKpis.atRiskOrders, Scenario: scenarioKpis.atRiskOrders },
        ]
      : [];

  return (
    <div style={{ flex: 1, overflowY: "auto", padding: 14 }}>
      {msg && (
        <Callout intent={msg.intent} style={{ marginBottom: 10 }}>
          {msg.text}
        </Callout>
      )}

      {/* One-Click Palantir Playbooks + Custom Scenario Creator */}
      <div style={{ display: "grid", gridTemplateColumns: "1.3fr 1fr", gap: 12, marginBottom: 12 }}>
        <div className="ct-card" style={{ marginBottom: 0 }}>
          <div className="ct-card-title">
            <span>
              <Icon icon="predictive-analysis" color="#c87619" style={{ marginRight: 6 }} />
              One-Click Disruption Simulation Playbooks (Copy-on-Write)
            </span>
          </div>
          <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
            <div
              style={{
                display: "flex",
                justifyContent: "space-between",
                alignItems: "center",
                gap: 10,
                padding: "8px 10px",
                background: "#f6f7f9",
                borderRadius: 3,
                border: "1px solid #e5e8eb",
              }}
            >
              <div>
                <strong>Playbook A: Yantian Port Congestion → Singapore Air Bridge</strong>
                <div className="ct-muted" style={{ fontSize: 11.5 }}>
                  Reallocates 1,800 7nm MCUs from <code>WH-SG</code> to <code>ORD-8801</code> &amp; reroutes{" "}
                  <code>SHP-9001</code> to Air Freight.
                </div>
              </div>
              <Button small intent={Intent.WARNING} icon="play" loading={busy} onClick={() => void runPlaybook("yantian")}>
                Simulate Playbook A
              </Button>
            </div>

            <div
              style={{
                display: "flex",
                justifyContent: "space-between",
                alignItems: "center",
                gap: 10,
                padding: "8px 10px",
                background: "#f6f7f9",
                borderRadius: 3,
                border: "1px solid #e5e8eb",
              }}
            >
              <div>
                <strong>Playbook B: Austin LiDAR Stockout → Tokyo Narita Buffer Transfer</strong>
                <div className="ct-muted" style={{ fontSize: 11.5 }}>
                  Reallocates 750 Gen4 LiDAR units from <code>WH-NRT</code> to <code>ORD-8803</code> &amp; reroutes{" "}
                  <code>SHP-9003</code>.
                </div>
              </div>
              <Button small intent={Intent.WARNING} icon="play" loading={busy} onClick={() => void runPlaybook("austin")}>
                Simulate Playbook B
              </Button>
            </div>
          </div>
        </div>

        <div className="ct-card" style={{ marginBottom: 0 }}>
          <div className="ct-card-title">Create Blank What-If Scenario</div>
          <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
            <InputGroup small placeholder="Scenario name…" value={name} onChange={(e) => setName(e.target.value)} />
            <InputGroup small placeholder="Disruption hypothesis…" value={desc} onChange={(e) => setDesc(e.target.value)} />
            <Button small intent={Intent.PRIMARY} icon="git-branch" loading={busy} onClick={() => void launchCustomScenario()}>
              Create &amp; Mount Scenario
            </Button>
          </div>
        </div>
      </div>

      {/* Baseline vs Scenario Side-by-Side Comparison */}
      <div style={{ display: "grid", gridTemplateColumns: "250px minmax(0, 1fr)", gap: 12 }}>
        <div className="ct-card" style={{ marginBottom: 0 }}>
          <div className="ct-card-title">Saved Scenarios ({scenarios.length})</div>
          {scenarios.length === 0 ? (
            <div className="ct-muted">Launch a Playbook above to create your first CoW Scenario.</div>
          ) : (
            <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
              {scenarios.map((s) => {
                const isActive = session.scenarioId === s.scenarioId;
                return (
                  <div
                    key={s.scenarioId}
                    onClick={() => onSelectScenario(isActive ? "" : s.scenarioId)}
                    style={{
                      padding: "8px 10px",
                      borderRadius: 3,
                      border: isActive ? "1px solid #d9822b" : "1px solid #e5e8eb",
                      background: isActive ? "#fff7eb" : "#fff",
                      cursor: "pointer",
                    }}
                  >
                    <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 4 }}>
                      <strong style={{ fontSize: 12 }}>{s.name}</strong>
                      <Tag
                        minimal
                        intent={
                          s.status === "COMMITTED"
                            ? Intent.SUCCESS
                            : s.status === "PENDING_APPROVAL"
                              ? Intent.WARNING
                              : Intent.PRIMARY
                        }
                        style={{ fontSize: 9.5 }}
                      >
                        {s.status}
                      </Tag>
                    </div>
                    <div className="ct-mono ct-muted" style={{ fontSize: 10.5, marginTop: 2 }}>
                      {s.scenarioId} · by {s.createdBy}
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>

        <div className="ct-card" style={{ marginBottom: 0 }}>
          {!activeScenarioDetail ? (
            <NonIdealState
              icon="comparison"
              title="No Active Scenario Mounted"
              description="Run a Playbook or click any Scenario on the left to compare Baseline vs Scenario KPIs side-by-side."
            />
          ) : (
            <>
              <div className="ct-card-title">
                <span>
                  <Icon icon="comparison" color="#c87619" style={{ marginRight: 6 }} />
                  Baseline vs Scenario: {activeScenarioDetail.name}
                </span>
                <div style={{ display: "flex", gap: 6 }}>
                  {activeScenarioDetail.status === "OPEN" && (
                    <Button small intent={Intent.WARNING} outlined loading={busy} onClick={() => void handleLifecycle("propose")}>
                      Submit for Approval
                    </Button>
                  )}
                  {(activeScenarioDetail.status === "OPEN" || activeScenarioDetail.status === "PENDING_APPROVAL") && (
                    <>
                      <Button small intent={Intent.SUCCESS} icon="tick" loading={busy} onClick={() => void handleLifecycle("commit")}>
                        Commit to Production
                      </Button>
                      <Button small intent={Intent.DANGER} minimal icon="trash" loading={busy} onClick={() => void handleLifecycle("discard")}>
                        Discard
                      </Button>
                    </>
                  )}
                </div>
              </div>

              {chartData.length > 0 && (
                <div style={{ height: 200, width: "100%", marginBottom: 14 }}>
                  <ResponsiveContainer width="100%" height="100%">
                    <BarChart data={chartData} margin={{ top: 8, right: 16, left: -12, bottom: 0 }}>
                      <XAxis dataKey="metric" tick={{ fontSize: 11 }} />
                      <YAxis tick={{ fontSize: 11 }} />
                      <ReTooltip contentStyle={{ fontSize: 11.5 }} />
                      <Legend wrapperStyle={{ fontSize: 11.5 }} />
                      <Bar dataKey="Baseline" fill="#8f99a8" radius={[2, 2, 0, 0]} />
                      <Bar dataKey="Scenario" fill="#2d72d2" radius={[2, 2, 0, 0]} />
                    </BarChart>
                  </ResponsiveContainer>
                </div>
              )}

              <div style={{ fontWeight: 600, fontSize: 12, marginBottom: 6 }}>
                Coalesced Object Overlay Deltas ({activeScenarioDetail.objects?.length ?? 0} objects ·{" "}
                {activeScenarioDetail.steps?.length ?? 0} simulated actions)
              </div>
              <div className="ct-table-wrap">
                <HTMLTable compact striped>
                  <thead>
                    <tr>
                      <th>Object</th>
                      <th>Op</th>
                      <th>Simulated State Changes</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(activeScenarioDetail.objects ?? []).map((o) => (
                      <tr key={`${o.objectType}:${o.objectPk}`}>
                        <td className="ct-mono" style={{ fontWeight: 600 }}>
                          {o.objectType}/{o.objectPk}
                        </td>
                        <td>
                          <Tag minimal intent={o.op === "CREATE" ? Intent.SUCCESS : Intent.WARNING}>
                            {o.op}
                          </Tag>
                        </td>
                        <td className="ct-mono" style={{ fontSize: 11 }}>
                          {JSON.stringify(o.propsDelta ?? o.fullProps ?? {})}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
              </div>
            </>
          )}
        </div>
      </div>
    </div>
  );
}
