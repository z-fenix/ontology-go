import { Button, Callout, Classes, HTMLSelect, Icon, Intent, Spinner, Switch, Tag } from "@blueprintjs/core";
import { useCallback, useEffect, useState } from "react";
import {
  getScenarioDetail,
  listScenarios,
  loadControlTowerSnapshot,
  runNetworkResilience,
  type ControlTowerSession,
} from "./api";
import { deployment } from "./deployment";
import { demoQuickLogin, ensureValidSession, impersonateSession, logoutSSO, OIDC_CLIENT_ID, onSessionEnded, startPKCELogin } from "./oidc";
import type {
  InventoryPositionProps,
  MaterialProps,
  ObjectView,
  PlantProps,
  ResilienceKpisOutput,
  ScenarioDetail,
  ScenarioMeta,
  ShipmentProps,
  SupplyAlertProps,
  SupplyOrderProps,
  WarehouseProps,
} from "./types";
import { AlertInboxView } from "./views/AlertInboxView";
import { DependencyGraphView } from "./views/DependencyGraphView";
import { DisruptionSimulatorView } from "./views/DisruptionSimulatorView";
import { NetworkMapView } from "./views/NetworkMapView";
import { OrdersInventoryView } from "./views/OrdersInventoryView";

type ViewKey = "inbox" | "map" | "graph" | "inventory" | "simulator";

const CONSOLE_URL = deployment.consoleUrl || import.meta.env.VITE_CONSOLE_URL || "http://127.0.0.1:5174/";
const MRO_URL = deployment.mroUrl || import.meta.env.VITE_MRO_URL || "http://127.0.0.1:5173/";
function formatDelta(base: number, cur: number, unit = "", lowerIsBetter = false) {
  const diff = Number((cur - base).toFixed(1));
  if (diff === 0) return null;
  const good = lowerIsBetter ? diff < 0 : diff > 0;
  return (
    <span className={`ct-kpi-delta ${good ? "good" : "bad"}`}>
      {diff > 0 ? `+${diff}` : diff}
      {unit}
    </span>
  );
}

export function App() {
  const [view, setView] = useState<ViewKey>("inbox");
  const [regionFilter, setRegionFilter] = useState<string>("ALL");
  const [financeClearance, setFinanceClearance] = useState<boolean>(true);
  const [authReady, setAuthReady] = useState<boolean>(false);
  const [session, setSession] = useState<ControlTowerSession>({
    actor: import.meta.env.VITE_ACTOR || "alice",
    groups: import.meta.env.VITE_ACTOR_GROUPS || "finance,approvers",
    token: "",
    scenarioId: "",
  });

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        let s = await ensureValidSession(OIDC_CLIENT_ID);
        if (!s) {
          s = await demoQuickLogin(OIDC_CLIENT_ID, import.meta.env.VITE_ACTOR || "alice").catch(() => null);
        }
        if (!cancelled && s) {
          setSession((prev) => ({ ...prev, actor: s.user.sub, groups: s.user.groups.join(","), token: s.accessToken }));
        }
      } finally {
        if (!cancelled) setAuthReady(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  const [plants, setPlants] = useState<ObjectView<PlantProps>[]>([]);
  const [warehouses, setWarehouses] = useState<ObjectView<WarehouseProps>[]>([]);
  const [materials, setMaterials] = useState<ObjectView<MaterialProps>[]>([]);
  const [inventory, setInventory] = useState<ObjectView<InventoryPositionProps>[]>([]);
  const [orders, setOrders] = useState<ObjectView<SupplyOrderProps>[]>([]);
  const [shipments, setShipments] = useState<ObjectView<ShipmentProps>[]>([]);
  const [alerts, setAlerts] = useState<ObjectView<SupplyAlertProps>[]>([]);

  const [scenarios, setScenarios] = useState<ScenarioMeta[]>([]);
  const [activeScenarioDetail, setActiveScenarioDetail] = useState<ScenarioDetail | null>(null);
  const [baselineKpis, setBaselineKpis] = useState<ResilienceKpisOutput | null>(null);
  const [activeKpis, setActiveKpis] = useState<ResilienceKpisOutput | null>(null);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");

  useEffect(() => {
    if (!authReady) return;
    // Toggle between alice (CONFIDENTIAL finance clearance) and ops_wang (INTERNAL clearance) via real audited IAM tokens.
    const wantUser = financeClearance ? "alice" : "ops_wang";
    if (session.actor === wantUser && session.token) return;
    void impersonateSession(OIDC_CLIENT_ID, wantUser, session.token)
      .then((s) => setSession((prev) => ({ ...prev, actor: s.user.sub, groups: s.user.groups.join(","), token: s.accessToken })))
      .catch(() => {});
  }, [authReady, financeClearance]);

  useEffect(
    () =>
      onSessionEnded(() => {
        setErr("登录已结束，请重新登录。");
        setSession((prev) => ({ ...prev, token: "" }));
      }),
    [],
  );

  const refresh = useCallback(async () => {
    if (!authReady || !session.token) return;
    setLoading(true);
    setErr("");
    try {
      const [snap, scnList, baseKpi, curKpi] = await Promise.all([
        loadControlTowerSnapshot(session),
        listScenarios(session).catch(() => [] as ScenarioMeta[]),
        runNetworkResilience({ ...session, scenarioId: "" }, regionFilter, false).catch(() => null),
        runNetworkResilience(session, regionFilter, Boolean(session.scenarioId)).catch(() => null),
      ]);
      setPlants(snap.plants);
      setWarehouses(snap.warehouses);
      setMaterials(snap.materials);
      setInventory(snap.inventory);
      setOrders(snap.orders);
      setShipments(snap.shipments);
      setAlerts(snap.alerts);
      setScenarios(scnList);
      setBaselineKpis(baseKpi);
      setActiveKpis(curKpi ?? baseKpi);

      if (session.scenarioId) {
        getScenarioDetail(session, session.scenarioId)
          .then(setActiveScenarioDetail)
          .catch(() => setActiveScenarioDetail(null));
      } else {
        setActiveScenarioDetail(null);
      }
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, [authReady, session, regionFilter]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const openCriticalCount = alerts.filter(
    (a) => a.properties.severity === "CRITICAL" && a.properties.status !== "RESOLVED",
  ).length;
  const openScenarios = scenarios.filter((s) => s.status === "OPEN" || s.status === "PENDING_APPROVAL");
  const kpis = activeKpis ?? baselineKpis;

  return (
    <div className="ct-layout">
      {/* Foundry Workshop Dark Left Rail */}
      <aside className={`ct-rail ${Classes.DARK}`}>
        <div className="ct-rail-brand">
          <div className="ct-brand-badge">SC</div>
          <div>
            <div>Supply Chain Tower</div>
            <div style={{ fontSize: 10, color: "#8f99a8", fontWeight: 400 }}>Foundry Workshop App</div>
          </div>
        </div>

        <div className="ct-nav-section">
          <div className="ct-nav-label">Control Tower Views</div>
          <button type="button" className={`ct-nav-btn ${view === "inbox" ? "active" : ""}`} onClick={() => setView("inbox")}>
            <Icon icon="inbox" size={14} />
            <span>Alert Inbox</span>
            {openCriticalCount > 0 && <span className="ct-badge">{openCriticalCount}</span>}
          </button>
          <button type="button" className={`ct-nav-btn ${view === "map" ? "active" : ""}`} onClick={() => setView("map")}>
            <Icon icon="globe-network" size={14} />
            <span>Global Network Map</span>
          </button>
          <button type="button" className={`ct-nav-btn ${view === "graph" ? "active" : ""}`} onClick={() => setView("graph")}>
            <Icon icon="graph" size={14} />
            <span>Dependency Graph</span>
          </button>
          <button type="button" className={`ct-nav-btn ${view === "inventory" ? "active" : ""}`} onClick={() => setView("inventory")}>
            <Icon icon="th-list" size={14} />
            <span>Orders &amp; Stock Matrix</span>
          </button>
          <button type="button" className={`ct-nav-btn ${view === "simulator" ? "active" : ""}`} onClick={() => setView("simulator")}>
            <Icon icon="predictive-analysis" size={14} color="#ffb366" />
            <span>What-If Simulator</span>
            {openScenarios.length > 0 && (
              <Tag minimal intent={Intent.WARNING} style={{ marginLeft: "auto", fontSize: 10 }}>
                {openScenarios.length}
              </Tag>
            )}
          </button>
        </div>

        <div className="ct-nav-section" style={{ marginTop: 10 }}>
          <div className="ct-nav-label">Foundry Platform</div>
          <a className="ct-nav-btn" href={CONSOLE_URL} target="_blank" rel="noreferrer">
            <Icon icon="cube" size={14} color="#4c90f0" />
            <span>Foundry Ontology Suite</span>
            <Icon icon="share" size={11} style={{ marginLeft: "auto", opacity: 0.6 }} />
          </a>
          <a className="ct-nav-btn" href={MRO_URL} target="_blank" rel="noreferrer">
            <Icon icon="wrench" size={14} color="#8abbff" />
            <span>MRO Dispatch Board</span>
            <Icon icon="share" size={11} style={{ marginLeft: "auto", opacity: 0.6 }} />
          </a>
        </div>

        <div style={{ marginTop: "auto", padding: "10px 14px", borderTop: "1px solid #2f343c", fontSize: 11, color: "#8f99a8" }}>
          <div>Ontology: <code style={{ color: "#ced9e0" }}>supply_chain</code></div>
          <div style={{ marginTop: 3 }}>PostGIS · CoW Scenarios · Go Functions</div>
        </div>
      </aside>

      {/* Main Workshop Control Tower Column */}
      <div className="ct-main">
        <header className="ct-topbar">
          <div style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 0, whiteSpace: "nowrap" }}>
            <Icon icon="globe-network" color="#2d72d2" style={{ flexShrink: 0 }} />
            <strong style={{ fontSize: 13.5 }}>Control Tower</strong>
            <Tag minimal intent={Intent.PRIMARY} style={{ flexShrink: 0 }}>
              Workshop
            </Tag>
          </div>

          <div style={{ display: "flex", alignItems: "center", gap: 8, flexShrink: 0 }}>
            <HTMLSelect minimal value={regionFilter} onChange={(e) => setRegionFilter(e.target.value)} style={{ fontWeight: 600, fontSize: 12 }}>
              <option value="ALL">Global (ALL)</option>
              <option value="APAC">APAC</option>
              <option value="EMEA">EMEA</option>
              <option value="AMER">AMER</option>
            </HTMLSelect>

            <HTMLSelect
              minimal
              value={session.scenarioId}
              onChange={(e) => setSession((prev) => ({ ...prev, scenarioId: e.target.value }))}
              style={{
                maxWidth: 210,
                fontSize: 12,
                fontWeight: session.scenarioId ? 600 : 400,
                color: session.scenarioId ? "#935610" : undefined,
              }}
            >
              <option value="">Baseline (Production)</option>
              {openScenarios.map((s) => (
                <option key={s.scenarioId} value={s.scenarioId}>
                  Scenario: {s.name} [{s.status}]
                </option>
              ))}
            </HTMLSelect>

            <Switch
              checked={financeClearance}
              label="Finance"
              onChange={(e) => setFinanceClearance(e.currentTarget.checked)}
              style={{ marginBottom: 0, fontSize: 11.5, whiteSpace: "nowrap" }}
            />

            <Button small intent={Intent.WARNING} icon="predictive-analysis" onClick={() => setView("simulator")} style={{ whiteSpace: "nowrap" }}>
              Playbooks
            </Button>
            {session.token ? (
              <Button small minimal icon="log-out" title={`OIDC SSO (${session.actor}) — 点击登出`} onClick={() => void logoutSSO(OIDC_CLIENT_ID)}>
                {session.actor}
              </Button>
            ) : (
              <Button small intent={Intent.PRIMARY} icon="log-in" onClick={() => void startPKCELogin(OIDC_CLIENT_ID)}>
                SSO 登录
              </Button>
            )}
            <Button small minimal icon="refresh" loading={loading} onClick={() => void refresh()} />
          </div>
        </header>

        {session.scenarioId && (
          <div className="ct-scenario-bar">
            <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
              <Icon icon="git-branch" color="#c87619" />
              <strong>What-If Disruption Sandbox Mounted:</strong>
              <span>{activeScenarioDetail?.name || session.scenarioId}</span>
              <Tag minimal intent={Intent.WARNING} className="ct-mono">
                X-Onto-Scenario: {session.scenarioId}
              </Tag>
            </div>
            <div style={{ display: "flex", gap: 6 }}>
              <Button small intent={Intent.WARNING} outlined onClick={() => setView("simulator")}>
                Review Diff &amp; Commit
              </Button>
              <Button small minimal icon="cross" onClick={() => setSession((p) => ({ ...p, scenarioId: "" }))}>
                Return to Baseline
              </Button>
            </div>
          </div>
        )}

        {/* Live Resilience KPI Strip powered by Go FunctionType simulateNetworkResilience */}
        {kpis && (
          <div className="ct-kpi-strip">
            <div className="ct-kpi">
              <div className="ct-kpi-label">Network Fill Rate</div>
              <div className="ct-kpi-val">
                {kpis.networkFillRatePct.toFixed(1)}%
                {session.scenarioId && baselineKpis && formatDelta(baselineKpis.networkFillRatePct, kpis.networkFillRatePct, "%")}
              </div>
            </div>
            <div className="ct-kpi">
              <div className="ct-kpi-label">Orders At Risk</div>
              <div className="ct-kpi-val" style={{ color: kpis.atRiskOrders > 0 ? "#cd4246" : "#1c6e42" }}>
                {kpis.atRiskOrders} / {kpis.totalOrders}
                {session.scenarioId && baselineKpis && formatDelta(baselineKpis.atRiskOrders, kpis.atRiskOrders, "", true)}
              </div>
            </div>
            <div className="ct-kpi">
              <div className="ct-kpi-label">Open / Critical Alerts</div>
              <div className="ct-kpi-val">
                {kpis.openAlerts} ({kpis.criticalAlerts} crit)
                {session.scenarioId && baselineKpis && formatDelta(baselineKpis.openAlerts, kpis.openAlerts, "", true)}
              </div>
            </div>
            <div className="ct-kpi">
              <div className="ct-kpi-label">Avg Shipment Delay</div>
              <div className="ct-kpi-val">
                {kpis.avgDelayHours.toFixed(1)}h
                {session.scenarioId && baselineKpis && formatDelta(baselineKpis.avgDelayHours, kpis.avgDelayHours, "h", true)}
              </div>
            </div>
            <div className="ct-kpi">
              <div className="ct-kpi-label">Revenue At Risk</div>
              <div className="ct-kpi-val" style={{ color: kpis.totalRevenueAtRiskUsd > 0 ? "#c87619" : "#1c6e42" }}>
                ${(kpis.totalRevenueAtRiskUsd / 1_000_000).toFixed(2)}M
                {session.scenarioId &&
                  baselineKpis &&
                  formatDelta(
                    Number((baselineKpis.totalRevenueAtRiskUsd / 1_000_000).toFixed(2)),
                    Number((kpis.totalRevenueAtRiskUsd / 1_000_000).toFixed(2)),
                    "M",
                    true,
                  )}
              </div>
            </div>
          </div>
        )}

        <main className="ct-body">
          {err && (
            <div style={{ padding: 14 }}>
              <Callout intent={Intent.DANGER} title="Control Tower Backend Error">
                {err}
              </Callout>
            </div>
          )}

          {loading && alerts.length === 0 ? (
            <div style={{ padding: 50, textAlign: "center" }}>
              <Spinner size={30} />
            </div>
          ) : (
            <>
              {view === "inbox" && (
                <AlertInboxView
                  session={session}
                  regionFilter={regionFilter}
                  alerts={alerts}
                  orders={orders}
                  shipments={shipments}
                  plants={plants}
                  warehouses={warehouses}
                  materials={materials}
                  inventory={inventory}
                  onRefresh={refresh}
                />
              )}
              {view === "map" && (
                <NetworkMapView
                  session={session}
                  regionFilter={regionFilter}
                  plants={plants}
                  warehouses={warehouses}
                  shipments={shipments}
                />
              )}
              {view === "graph" && (
                <DependencyGraphView
                  warehouses={warehouses}
                  shipments={shipments}
                  plants={plants}
                  orders={orders}
                  alerts={alerts}
                  scenarioDetail={activeScenarioDetail}
                />
              )}
              {view === "inventory" && (
                <OrdersInventoryView session={session} orders={orders} inventory={inventory} onRefresh={refresh} />
              )}
              {view === "simulator" && (
                <DisruptionSimulatorView
                  session={session}
                  scenarios={scenarios}
                  activeScenarioDetail={activeScenarioDetail}
                  baselineKpis={baselineKpis}
                  scenarioKpis={activeKpis}
                  onSelectScenario={(id) => setSession((p) => ({ ...p, scenarioId: id }))}
                  onRefresh={refresh}
                />
              )}
            </>
          )}
        </main>
      </div>
    </div>
  );
}
