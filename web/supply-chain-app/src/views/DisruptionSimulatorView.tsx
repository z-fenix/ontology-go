import {
  Button,
  Callout,
  HTMLTable,
  Icon,
  InputGroup,
  Intent,
  NonIdealState,
  Tag,
} from "../components/WatchdeskPrimitives";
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
  const [versionConflictError, setVersionConflictError] = useState<string | null>(null);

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

  const handleLifecycle = async (op: "propose" | "commit" | "discard" | "upgrade") => {
    if (!session.scenarioId) return;
    setBusy(true);
    setMsg(null);
    if (op === "upgrade") setVersionConflictError(null);
    try {
      const res = await transitionScenario(session, session.scenarioId, op);
      const commit = res.commit as { status?: string; approvalId?: string } | undefined;
      if (commit?.status === "PENDING_APPROVAL") {
        await onRefresh();
        setMsg({ intent: Intent.SANDBOX, text: `已提交审批单 (${commit.approvalId})，审批通过后将自动合入生产基线。` });
        return;
      }
      if (op === "commit" || op === "discard") {
        onSelectScenario("");
      } else {
        await onRefresh();
      }
      setMsg({
        intent: Intent.SUCCESS,
        text: op === "upgrade" ? "已按用户确认升级沙箱本体版本基线。" : `Scenario ${op.toUpperCase()} completed.`,
      });
    } catch (e) {
      const errText = (e as Error).message;
      if (errText.includes("SCENARIO_VERSION_CHANGED") || errText.includes("HTTP_409") || errText.includes("409")) {
        setVersionConflictError(errText);
      } else {
        setMsg({ intent: Intent.DANGER, text: errText });
      }
    } finally {
      setBusy(false);
    }
  };

  const requiresVersionUpgrade =
    Boolean(versionConflictError) || activeScenarioDetail?.status === "SCHEMA_OUTDATED";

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

      {requiresVersionUpgrade && session.scenarioId && (
        <div style={{ marginBottom: 10 }} data-testid="scenario-version-changed-gate">
          <Callout intent={Intent.DANGER} title="409 SCENARIO_VERSION_CHANGED — 本体版本已变更，已阻断静默迁移">
            <div style={{ marginBottom: 8 }}>
              当前沙箱基于旧版 Ontology Schema 创建，系统禁止静默自动升级或覆盖。请核对变更影响后，显式确认是否将本沙箱升级适配至最新版本体定义。
              {versionConflictError && <div className="ct-mono" style={{ marginTop: 4 }}>{versionConflictError}</div>}
            </div>
            <div style={{ display: "flex", gap: 8 }}>
              <Button
                small
                intent={Intent.SANDBOX}
                loading={busy}
                onClick={() => void handleLifecycle("upgrade")}
                data-testid="confirm-scenario-upgrade-btn"
              >
                确认升级沙箱基线
              </Button>
              <Button small minimal onClick={() => setVersionConflictError(null)}>
                暂不升级
              </Button>
            </div>
          </Callout>
        </div>
      )}

      {/* One-Click Palantir Playbooks + Custom Scenario Creator */}
      <div style={{ display: "grid", gridTemplateColumns: "1.3fr 1fr", gap: 12, marginBottom: 12 }}>
        <div className="ct-card" style={{ marginBottom: 0 }}>
          <div className="ct-card-title">
            <span>
              <Icon icon="predictive-analysis" color="var(--sc-sandbox)" style={{ marginRight: 6 }} />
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
                background: "var(--sc-subtle)",
                borderRadius: 3,
                border: "1px solid var(--sc-line)",
              }}
            >
              <div>
                <strong>Playbook A: Yantian Port Congestion → Singapore Air Bridge</strong>
                <div className="ct-muted" style={{ fontSize: 11.5 }}>
                  Reallocates 1,800 7nm MCUs from <code>WH-SG</code> to <code>ORD-8801</code> &amp; reroutes{" "}
                  <code>SHP-9001</code> to Air Freight.
                </div>
              </div>
              <Button small intent={Intent.SANDBOX} icon="play" loading={busy} onClick={() => void runPlaybook("yantian")}>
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
                background: "var(--sc-subtle)",
                borderRadius: 3,
                border: "1px solid var(--sc-line)",
              }}
            >
              <div>
                <strong>Playbook B: Austin LiDAR Stockout → Tokyo Narita Buffer Transfer</strong>
                <div className="ct-muted" style={{ fontSize: 11.5 }}>
                  Reallocates 750 Gen4 LiDAR units from <code>WH-NRT</code> to <code>ORD-8803</code> &amp; reroutes{" "}
                  <code>SHP-9003</code>.
                </div>
              </div>
              <Button small intent={Intent.SANDBOX} icon="play" loading={busy} onClick={() => void runPlaybook("austin")}>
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
                      border: isActive ? "1px solid var(--sc-sandbox)" : "1px solid var(--sc-line)",
                      background: isActive ? "var(--sc-sandbox-bg)" : "var(--sc-canvas)",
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
                  <Icon icon="comparison" color="var(--sc-sandbox)" style={{ marginRight: 6 }} />
                  Baseline vs Scenario: {activeScenarioDetail.name}
                </span>
                <div style={{ display: "flex", gap: 6 }}>
                  {activeScenarioDetail.status === "OPEN" && (
                    <Button small intent={Intent.SANDBOX} outlined loading={busy} onClick={() => void handleLifecycle("propose")}>
                      提交沙箱审批
                    </Button>
                  )}
                  {(activeScenarioDetail.status === "OPEN" || activeScenarioDetail.status === "PENDING_APPROVAL") && (
                    <>
                      <Button small intent={Intent.SUCCESS} icon="tick" loading={busy} onClick={() => void handleLifecycle("commit")}>
                        合入生产基线
                      </Button>
                      <Button small intent={Intent.DANGER} minimal icon="trash" loading={busy} onClick={() => void handleLifecycle("discard")}>
                        废弃沙箱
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
                      <Bar dataKey="Baseline" fill="#818b98" radius={[2, 2, 0, 0]} />
                      <Bar dataKey="Scenario" fill="#7a3e8e" radius={[2, 2, 0, 0]} />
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
