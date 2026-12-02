import { useState } from "react";
import WorkOrderBoard from "./components/WorkOrderBoard.tsx";
import SemanticSearchTab from "./components/SemanticSearchTab.tsx";

type Tab = "board" | "search";

export default function App() {
  const [tab, setTab] = useState<Tab>("board");
  return (
    <div className="app">
      <h1>MRO 维修工单（Spec 7.1 示例前端）</h1>
      <div className="tabs">
        <button className={tab === "board" ? "active" : ""} onClick={() => setTab("board")}>
          工单看板
        </button>
        <button className={tab === "search" ? "active" : ""} onClick={() => setTab("search")}>
          语义搜索
        </button>
      </div>
      {tab === "board" ? <WorkOrderBoard /> : <SemanticSearchTab />}
    </div>
  );
}
