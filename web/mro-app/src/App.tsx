import { useState } from "react";
import Board from "./board/Board.tsx";
import SemanticSearchTab from "./components/SemanticSearchTab.tsx";

type Tab = "board" | "search";

const ACTOR = import.meta.env.VITE_ACTOR || "alice";

export default function App() {
  const [tab, setTab] = useState<Tab>("board");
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
        <div className="nav-user" title={`开发身份：${ACTOR}`}>
          <span className="avatar" style={{ background: "#6e5dc6", width: 28, height: 28, fontSize: 11 }}>
            {ACTOR.slice(0, 2).toUpperCase()}
          </span>
        </div>
      </nav>
      {tab === "board" ? (
        <Board />
      ) : (
        <main className="plain-page">
          <SemanticSearchTab />
        </main>
      )}
    </div>
  );
}
