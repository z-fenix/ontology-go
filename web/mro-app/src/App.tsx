import { useEffect, useMemo, useState } from "react";
import {
  Button as AriaButton,
  Dialog,
  Heading,
  Menu,
  MenuItem,
  MenuTrigger,
  Modal,
  ModalOverlay,
  Popover,
} from "react-aria-components";
import {
  ExternalLink,
  Globe,
  Kanban,
  LogIn,
  LogOut,
  Moon,
  Plane,
  Search,
  Sun,
} from "lucide-react";
import Board from "./board/Board.tsx";
import SemanticSearchTab from "./components/SemanticSearchTab.tsx";
import { deployment } from "./deployment.ts";
import {
  demoQuickLogin,
  ensureValidSession,
  logoutSSO,
  OIDC_CLIENT_ID,
  onSessionEnded,
  startPKCELogin,
} from "./oidc.ts";

type Tab = "board" | "search";

export default function App() {
  const [lang, setLang] = useState<"zh-CN" | "en-US">(() =>
    localStorage.getItem("mro_lang") === "en-US" ? "en-US" : "zh-CN",
  );
  const [theme, setTheme] = useState<"light" | "dark">(() =>
    localStorage.getItem("mro_theme") === "dark" ? "dark" : "light",
  );
  const isEn = lang === "en-US";

  useEffect(() => {
    document.documentElement.setAttribute("data-theme", theme);
    localStorage.setItem("mro_theme", theme);
  }, [theme]);

  useEffect(() => {
    localStorage.setItem("mro_lang", lang);
  }, [lang]);

  const [tab, setTab] = useState<Tab>("board");
  const [actor, setActor] = useState<string>("");
  const [displayName, setDisplayName] = useState<string>("");
  const [ready, setReady] = useState<boolean>(false);
  const [hasToken, setHasToken] = useState<boolean>(false);
  const [sessionExpired, setSessionExpired] = useState<boolean>(false);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        let s = await ensureValidSession(OIDC_CLIENT_ID);
        if (!s && import.meta.env.VITE_DEMO_AUTO_LOGIN === "true") {
          s = await demoQuickLogin(OIDC_CLIENT_ID, import.meta.env.VITE_ACTOR || "alice").catch(() => null);
        }
        if (!cancelled && s) {
          setActor(s.user.sub);
          setDisplayName(s.user.name || s.user.sub);
          setHasToken(true);
        }
      } finally {
        if (!cancelled) setReady(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => onSessionEnded(() => setSessionExpired(true)), []);

  // Switch-App menu targets — rendered ONLY when configured, with Business Portal fixed first.
  const switchAppTargets = useMemo(() => {
    const out: Array<{ id: string; label: string; url: string }> = [];
    const portalUrl = deployment.portalUrl || import.meta.env.VITE_PORTAL_URL || "";
    const wbUrl = deployment.enterpriseWorkbenchUrl || import.meta.env.VITE_ENTERPRISE_WORKBENCH_URL || "";
    const scUrl = deployment.supplyChainUrl || import.meta.env.VITE_SUPPLY_CHAIN_URL || "";
    if (portalUrl) out.push({ id: "portal", label: isEn ? "Business Portal" : "业务门户", url: portalUrl });
    if (wbUrl) out.push({ id: "workbench", label: isEn ? "Enterprise Workbench" : "企业智能体工作台", url: wbUrl });
    if (scUrl) out.push({ id: "supply", label: isEn ? "Supply Chain Control Tower" : "供应链控制塔", url: scUrl });
    return out;
  }, [isEn]);

  return (
    <div className={tab === "board" ? "app app-board" : "app app-plain"} data-testid="mro-app-shell">
      <header className="mro-topbar">
        <div className="mro-topbar-left">
          <div className="mro-brand">
            <Plane size={17} aria-hidden="true" />
            <span>{isEn ? "Aviation MRO Dispatch" : "航空维修工单看板"}</span>
          </div>
          <nav className="mro-nav-tabs" aria-label="MRO views">
            <button
              type="button"
              className={`mro-nav-tab ${tab === "board" ? "active" : ""}`}
              onClick={() => setTab("board")}
            >
              <Kanban size={14} aria-hidden="true" /> {isEn ? "Board" : "调度看板"}
            </button>
            <button
              type="button"
              className={`mro-nav-tab ${tab === "search" ? "active" : ""}`}
              onClick={() => setTab("search")}
            >
              <Search size={14} aria-hidden="true" /> {isEn ? "Semantic Search" : "语义搜索"}
            </button>
          </nav>

          {switchAppTargets.length > 0 && (
            <div data-testid="mro-switch-app">
              <MenuTrigger>
                <AriaButton className="mro-top-btn">
                  {isEn ? "Switch App" : "切换应用"} <ExternalLink size={12} aria-hidden="true" />
                </AriaButton>
                <Popover className="mro-popover" placement="bottom start">
                  <Menu className="mro-menu" aria-label={isEn ? "Switch App" : "切换应用"}>
                    {switchAppTargets.map((target) => (
                      <MenuItem key={target.id} id={target.id} href={target.url} className="mro-menu-item">
                        <span>{target.label}</span>
                        <ExternalLink size={12} aria-hidden="true" />
                      </MenuItem>
                    ))}
                  </Menu>
                </Popover>
              </MenuTrigger>
            </div>
          )}
        </div>

        <div className="mro-topbar-right">
          <button
            type="button"
            className="mro-top-btn"
            onClick={() => setLang((l) => (l === "en-US" ? "zh-CN" : "en-US"))}
          >
            <Globe size={13} aria-hidden="true" /> {isEn ? "中文" : "EN"}
          </button>
          <button
            type="button"
            className="mro-top-btn"
            aria-label={theme === "dark" ? "切换浅色主题" : "切换深色主题"}
            onClick={() => setTheme((t) => (t === "dark" ? "light" : "dark"))}
          >
            {theme === "dark" ? <Sun size={13} /> : <Moon size={13} />}
          </button>

          {hasToken ? (
            <>
              <span className="mro-mono" style={{ fontSize: 12, color: "rgba(255,255,255,0.9)" }} data-testid="mro-signed-in-user">
                {displayName || actor}
              </span>
              <button
                type="button"
                className="mro-top-btn"
                onClick={() => void logoutSSO(OIDC_CLIENT_ID)}
              >
                <LogOut size={13} aria-hidden="true" /> {isEn ? "Sign Out" : "登出"}
              </button>
            </>
          ) : (
            <button
              type="button"
              className="mro-top-btn"
              onClick={() => void startPKCELogin(OIDC_CLIENT_ID)}
            >
              <LogIn size={13} aria-hidden="true" /> {isEn ? "SSO Sign In" : "SSO 登录"}
            </button>
          )}
        </div>
      </header>

      {!ready ? (
        <main className="plain-page" style={{ color: "#ffffff" }}>
          {isEn ? "Verifying OIDC SSO session..." : "正在验证企业统一身份会话..."}
        </main>
      ) : !hasToken && !sessionExpired ? (
        <main className="plain-page">
          <div className="card" style={{ maxWidth: 420, margin: "48px auto", padding: 24, cursor: "default" }}>
            <h2 style={{ margin: "0 0 8px", fontSize: 18 }}>
              {isEn ? "Aviation MRO Dispatch Board" : "航空维修工单看板"}
            </h2>
            <p className="muted" style={{ margin: "0 0 16px" }}>
              {isEn
                ? "Sign in with enterprise OIDC SSO to manage work orders, technician assignments, and aircraft grounding."
                : "请使用企业统一身份认证（OIDC PKCE）登录，进入机库工单调度与停场处置看板。"}
            </p>
            <button
              type="button"
              className="btn btn-primary"
              onClick={() => void startPKCELogin(OIDC_CLIENT_ID)}
            >
              <LogIn size={14} aria-hidden="true" /> {isEn ? "Sign in with SSO" : "使用 SSO 登录"}
            </button>
          </div>
        </main>
      ) : tab === "board" ? (
        <Board />
      ) : (
        <main className="plain-page">
          <SemanticSearchTab />
        </main>
      )}

      {/* In-place Session Expired Dialog preserving unsaved board/dialog state */}
      <ModalOverlay isOpen={sessionExpired} className="mro-modal-overlay">
        <Modal className="mro-modal" data-testid="mro-session-expired-dialog">
          <Dialog className="mro-dialog" role="alertdialog">
            <Heading slot="title" className="mro-dialog-title">
              {isEn ? "Session Expired" : "登录会话已过期"}
            </Heading>
            <p className="muted" style={{ margin: 0 }}>
              {isEn
                ? "Your authentication session has expired. Unsaved dialog state is preserved on screen; sign in again to resume."
                : "当前身份会话已过期。页面上未提交的弹窗内容已原地保留，重新登录后可继续操作。"}
            </p>
            <div className="actions">
              <button
                type="button"
                className="btn btn-primary"
                onClick={() => void startPKCELogin(OIDC_CLIENT_ID)}
              >
                <LogIn size={14} aria-hidden="true" /> {isEn ? "Sign in again" : "重新登录"}
              </button>
            </div>
          </Dialog>
        </Modal>
      </ModalOverlay>
    </div>
  );
}
