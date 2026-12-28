import { useCallback, useEffect, useMemo, useState } from "react";
import {
  ExternalLink,
  GitBranch,
  Globe,
  LogIn,
  LogOut,
  Moon,
  RefreshCw,
  Sun,
} from "lucide-react";
import {
  getScenarioDetail,
  listScenarios,
  loadControlTowerSnapshot,
  runNetworkResilience,
  type ControlTowerSession,
} from "./api";
import {
  Button,
  Callout,
  HTMLSelect,
  Icon,
  Intent,
  SessionExpiredDialog,
  Spinner,
  Tag,
  WatchdeskKpiStrip,
} from "./components/WatchdeskPrimitives";
import { deployment } from "./deployment";
import {
  demoQuickLogin,
  ensureValidSession,
  logoutSSO,
  OIDC_CLIENT_ID,
  onSessionEnded,
  startPKCELogin,
} from "./oidc";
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

export function App() {
  const [lang, setLang] = useState<"zh-CN" | "en-US">(() =>
    localStorage.getItem("sc_lang") === "en-US" ? "en-US" : "zh-CN",
  );
  const [theme, setTheme] = useState<"light" | "dark">(() =>
    localStorage.getItem("sc_theme") === "dark" ? "dark" : "light",
  );
  const isEn = lang === "en-US";

  useEffect(() => {
    document.documentElement.setAttribute("data-theme", theme);
    localStorage.setItem("sc_theme", theme);
  }, [theme]);

  useEffect(() => {
    localStorage.setItem("sc_lang", lang);
  }, [lang]);

  const [view, setView] = useState<ViewKey>("inbox");
  const [regionFilter, setRegionFilter] = useState<string>("ALL");
  const [authReady, setAuthReady] = useState<boolean>(false);
  const [sessionExpired, setSessionExpired] = useState<boolean>(false);
  const [session, setSession] = useState<ControlTowerSession>({
    actor: "",
    groups: "",
    token: "",
    scenarioId: "",
  });

  // Real OIDC PKCE verification only — zero impersonation switcher in formal UI.
  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        let s = await ensureValidSession(OIDC_CLIENT_ID);
        if (!s && import.meta.env.VITE_DEMO_AUTO_LOGIN === "true") {
          s = await demoQuickLogin(OIDC_CLIENT_ID, import.meta.env.VITE_ACTOR || "alice").catch(() => null);
        }
        if (!cancelled && s) {
          setSession((prev) => ({
            ...prev,
            actor: s.user.sub,
            groups: s.user.groups.join(","),
            token: s.accessToken,
          }));
        }
      } finally {
        if (!cancelled) setAuthReady(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => onSessionEnded(() => setSessionExpired(true)), []);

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

  // Switch-App links rendered ONLY when configured, with Business Portal fixed first.
  const switchAppTargets = useMemo(() => {
    const out: Array<{ id: string; label: string; url: string }> = [];
    const portalUrl = deployment.portalUrl || import.meta.env.VITE_PORTAL_URL || "";
    const wbUrl = deployment.enterpriseWorkbenchUrl || import.meta.env.VITE_ENTERPRISE_WORKBENCH_URL || "";
    const mroUrl = deployment.mroUrl || import.meta.env.VITE_MRO_URL || "";
    if (portalUrl) out.push({ id: "portal", label: isEn ? "Business Portal" : "业务门户", url: portalUrl });
    if (wbUrl) out.push({ id: "workbench", label: isEn ? "Enterprise Workbench" : "企业智能体工作台", url: wbUrl });
    if (mroUrl) out.push({ id: "mro", label: isEn ? "Aviation MRO Board" : "航空维修看板", url: mroUrl });
    return out;
  }, [isEn]);

  const openCriticalCount = alerts.filter(
    (a) => a.properties.severity === "CRITICAL" && a.properties.status !== "RESOLVED",
  ).length;
  const openScenarios = scenarios.filter(
    (s) => s.status === "OPEN" || s.status === "PENDING_APPROVAL" || s.status === "SCHEMA_OUTDATED",
  );
  const kpis = activeKpis ?? baselineKpis;
  const sandboxActive = Boolean(session.scenarioId);

  if (authReady && !session.token && !sessionExpired) {
    return (
      <div
        style={{
          height: "100%",
          display: "flex",
          alignItems: "center",
          justifyContent: "center",
          background: "var(--sc-subtle)",
          padding: 24,
        }}
        data-testid="sc-login-gate"
      >
        <div className="ct-card" style={{ width: 420, maxWidth: "100%", padding: 24 }}>
          <h1 style={{ margin: "0 0 8px", fontSize: 17 }}>
            {isEn ? "Supply Chain Control Tower" : "供应链控制塔"}
          </h1>
          <p className="ct-muted" style={{ margin: "0 0 16px" }}>
            {isEn
              ? "Sign in via enterprise OIDC SSO to triage disruptions, inspect network risk, and run isolated What-If sandboxes."
              : "请通过企业统一身份认证（OIDC PKCE）登录，进入全球供应链异常处置与沙箱推演值班台。"}
          </p>
          <Button intent={Intent.PRIMARY} fill icon="log-in" onClick={() => void startPKCELogin(OIDC_CLIENT_ID)}>
            {isEn ? "Sign in with SSO" : "使用 SSO 登录"}
          </Button>
        </div>
      </div>
    );
  }

  return (
    <div className="ct-layout" data-testid="watchdesk-shell">
      {/* 176px Dark Graphite Left Rail */}
      <aside className="ct-rail" aria-label="Control tower navigation">
        <div>
          <div className="ct-rail-brand">
            <div className="ct-brand-badge">SC</div>
            <div>
              <div>{isEn ? "Control Tower" : "供应链控制塔"}</div>
              <div style={{ fontSize: 10, color: "var(--sc-rail-muted)", fontWeight: 400 }}>
                {isEn ? "Operations Watchdesk" : "值班调度台"}
              </div>
            </div>
          </div>

          <div className="ct-nav-section">
            <div className="ct-nav-label">{isEn ? "Watchdesk Views" : "控制塔视图"}</div>
            <button type="button" className={`ct-nav-btn ${view === "inbox" ? "active" : ""}`} onClick={() => setView("inbox")}>
              <Icon icon="inbox" size={14} />
              <span>{isEn ? "Alert Inbox" : "告警收件箱"}</span>
              {openCriticalCount > 0 && <span className="ct-badge">{openCriticalCount}</span>}
            </button>
            <button type="button" className={`ct-nav-btn ${view === "map" ? "active" : ""}`} onClick={() => setView("map")}>
              <Icon icon="globe-network" size={14} />
              <span>{isEn ? "Network Map" : "全球网络地图"}</span>
            </button>
            <button type="button" className={`ct-nav-btn ${view === "graph" ? "active" : ""}`} onClick={() => setView("graph")}>
              <Icon icon="graph" size={14} />
              <span>{isEn ? "Dependency Graph" : "依赖影响图"}</span>
            </button>
            <button type="button" className={`ct-nav-btn ${view === "inventory" ? "active" : ""}`} onClick={() => setView("inventory")}>
              <Icon icon="th-list" size={14} />
              <span>{isEn ? "Orders & Stock" : "订单与库存"}</span>
            </button>
            <button type="button" className={`ct-nav-btn ${view === "simulator" ? "active" : ""}`} onClick={() => setView("simulator")}>
              <Icon icon="predictive-analysis" size={14} color="var(--sc-sandbox)" />
              <span>{isEn ? "What-If Sandbox" : "中断沙箱推演"}</span>
              {openScenarios.length > 0 && (
                <Tag intent={Intent.SANDBOX} style={{ marginLeft: "auto", fontSize: 10 }}>
                  {openScenarios.length}
                </Tag>
              )}
            </button>
          </div>
        </div>

        {/* Conditional bottom Switch-App block — hidden unless URLs are configured */}
        <div>
          {switchAppTargets.length > 0 && (
            <div className="ct-nav-section" style={{ borderTop: "1px solid rgba(255,255,255,0.1)", paddingTop: 8 }} data-testid="sc-switch-app">
              <div className="ct-nav-label">{isEn ? "Switch App" : "切换应用"}</div>
              {switchAppTargets.map((target) => (
                <a key={target.id} className="ct-nav-btn" href={target.url}>
                  <span>{target.label}</span>
                  <ExternalLink size={12} style={{ marginLeft: "auto", opacity: 0.7 }} aria-hidden="true" />
                </a>
              ))}
            </div>
          )}

          <div style={{ padding: "8px 12px", borderTop: "1px solid rgba(255,255,255,0.08)", fontSize: 10.5, color: "var(--sc-rail-muted)" }}>
            <div className="ct-mono">supply_chain</div>
          </div>
        </div>
      </aside>

      {/* Main Column */}
      <div className="ct-main">
        {/* 44px Top Bar — switches to purple sandbox-bg when sandboxActive */}
        <header className={`ct-topbar ${sandboxActive ? "sandbox-active" : ""}`} data-testid="watchdesk-topbar">
          <div style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 0 }}>
            {sandboxActive ? (
              <>
                <GitBranch size={15} style={{ color: "var(--sc-sandbox)" }} aria-hidden="true" />
                <strong style={{ color: "var(--sc-sandbox)" }}>
                  {isEn ? "Sandbox Mode:" : "沙箱推演中："} {activeScenarioDetail?.name || session.scenarioId}
                </strong>
                <Tag intent={Intent.SANDBOX} className="ct-mono">
                  {session.scenarioId}
                </Tag>
                <Button small intent={Intent.SANDBOX} outlined onClick={() => setView("simulator")}>
                  {isEn ? "Review & Commit" : "评审差异 / 提交"}
                </Button>
                <Button small minimal onClick={() => setSession((p) => ({ ...p, scenarioId: "" }))}>
                  {isEn ? "Exit Sandbox" : "退出沙箱"}
                </Button>
              </>
            ) : (
              <>
                <strong style={{ fontSize: 13.5 }}>{isEn ? "Operations Watchdesk" : "供应链控制塔值班台"}</strong>
                <Tag intent={Intent.PRIMARY}>{isEn ? "Production Baseline" : "生产基线"}</Tag>
              </>
            )}
          </div>

          <div style={{ display: "flex", alignItems: "center", gap: 6, flexShrink: 0 }}>
            <HTMLSelect
              minimal
              aria-label="区域筛选"
              value={regionFilter}
              onChange={(e) => setRegionFilter(e.target.value)}
            >
              <option value="ALL">全球 (ALL)</option>
              <option value="APAC">APAC</option>
              <option value="EMEA">EMEA</option>
              <option value="AMER">AMER</option>
            </HTMLSelect>

            <HTMLSelect
              minimal
              aria-label="切换推演沙箱"
              value={session.scenarioId}
              onChange={(e) => setSession((prev) => ({ ...prev, scenarioId: e.target.value }))}
              style={{ maxWidth: 200 }}
            >
              <option value="">{isEn ? "Baseline (Production)" : "生产基线 (Baseline)"}</option>
              {openScenarios.map((s) => (
                <option key={s.scenarioId} value={s.scenarioId}>
                  沙箱: {s.name} [{s.status}]
                </option>
              ))}
            </HTMLSelect>

            <Button small intent={Intent.SANDBOX} onClick={() => setView("simulator")}>
              {isEn ? "Playbooks" : "推演预案"}
            </Button>

            <Button small minimal onClick={() => setLang((l) => (l === "en-US" ? "zh-CN" : "en-US"))}>
              <Globe size={13} /> {isEn ? "中文" : "EN"}
            </Button>

            <Button
              small
              minimal
              title={theme === "dark" ? "切换浅色模式" : "切换深色模式"}
              onClick={() => setTheme((t) => (t === "dark" ? "light" : "dark"))}
            >
              {theme === "dark" ? <Sun size={13} /> : <Moon size={13} />}
            </Button>

            <Button small minimal loading={loading} title="刷新数据" onClick={() => void refresh()}>
              <RefreshCw size={13} />
            </Button>

            {session.token ? (
              <>
                <span className="ct-mono ct-muted" style={{ fontSize: 11.5 }} data-testid="sc-signed-in-user">
                  {session.actor}
                </span>
                <Button small minimal title="登出" onClick={() => void logoutSSO(OIDC_CLIENT_ID)}>
                  <LogOut size={13} />
                </Button>
              </>
            ) : (
              <Button small intent={Intent.PRIMARY} onClick={() => void startPKCELogin(OIDC_CLIENT_ID)}>
                <LogIn size={13} /> SSO
              </Button>
            )}
          </div>
        </header>

        {/* 64px 5-Column Watchdesk KPI Strip with explicit "变好"/"变差" semantics */}
        {kpis && (
          <WatchdeskKpiStrip
            kpis={kpis}
            baselineKpis={baselineKpis}
            sandboxActive={sandboxActive}
            isEn={isEn}
          />
        )}

        <main className="ct-body">
          {err && (
            <div style={{ padding: 12 }}>
              <Callout intent={Intent.DANGER} title={isEn ? "Control Tower Error" : "控制塔接口异常"}>
                {err}
              </Callout>
            </div>
          )}

          {loading && alerts.length === 0 ? (
            <div style={{ padding: 48, textAlign: "center" }}>
              <Spinner size={28} />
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

      <SessionExpiredDialog
        open={sessionExpired}
        onSignIn={() => void startPKCELogin(OIDC_CLIENT_ID)}
      />
    </div>
  );
}
