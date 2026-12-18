import { useEffect, useState } from "react";
import Board from "./board/Board.tsx";
import SemanticSearchTab from "./components/SemanticSearchTab.tsx";
import { demoQuickLogin, ensureValidSession, logoutSSO, OIDC_CLIENT_ID, onSessionEnded, startPKCELogin } from "./oidc.ts";

type Tab = "board" | "search";

export default function App() {
  const [tab, setTab] = useState<Tab>("board");
  const [actor, setActor] = useState<string>(import.meta.env.VITE_ACTOR || "alice");
  const [ready, setReady] = useState<boolean>(false);
  const [hasToken, setHasToken] = useState<boolean>(false);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        let s = await ensureValidSession(OIDC_CLIENT_ID);
        if (!s) {
          s = await demoQuickLogin(OIDC_CLIENT_ID, import.meta.env.VITE_ACTOR || "alice").catch(() => null);
        }
        if (!cancelled && s) {
          setActor(s.user.sub);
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

  useEffect(() => onSessionEnded(() => setHasToken(false)), []);

  return (
    <div className={tab === "board" ? "app app-board" : "app app-plain"}>
      <nav className="topnav">
        <div className="brand">
          <span className="brand-mark">✈</span> MRO
        </div>
        <div className="nav-tabs">
          <button className={tab === "board" ? "active" : ""} onClick={() => setTab("board")}>
            看板
          </button>
          <button className={tab === "search" ? "active" : ""} onClick={() => setTab("search")}>
            语义搜索
          </button>
        </div>
        <div className="nav-user" style={{ display: "flex", alignItems: "center", gap: 8 }}>
          <span className="avatar" style={{ background: "#6e5dc6", width: 28, height: 28, fontSize: 11 }} title={`OIDC SSO: ${actor}`}>
            {actor.slice(0, 2).toUpperCase()}
          </span>
          {hasToken ? (
            <button type="button" style={{ fontSize: 11, cursor: "pointer" }} onClick={() => void logoutSSO(OIDC_CLIENT_ID)}>
              登出
            </button>
          ) : (
            <button type="button" style={{ fontSize: 11, cursor: "pointer" }} onClick={() => void startPKCELogin(OIDC_CLIENT_ID)}>
              SSO 登录
            </button>
          )}
        </div>
      </nav>
      {!ready ? (
        <main className="plain-page">正在通过 OIDC SSO 验证身份...</main>
      ) : !hasToken ? (
        <main className="plain-page">
          <p>请先通过内置统一身份认证 (OIDC PKCE) 登录 MRO 应用。</p>
          <button type="button" onClick={() => void startPKCELogin(OIDC_CLIENT_ID)}>
            前往统一 SSO 登录 (:8087)
          </button>
        </main>
      ) : tab === "board" ? (
        <Board />
      ) : (
        <main className="plain-page">
          <SemanticSearchTab />
        </main>
      )}
    </div>
  );
}
