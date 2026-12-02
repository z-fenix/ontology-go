import { useState } from "react";
import { semanticSearch, ApiError } from "../api";
import type { SemanticHit } from "../types";

// Semantic search needs the object type's search.enabled turned on with a vector(N)+derivedFrom
// property (Spec 4.2); the example ontology ships descriptionEmbedding on WorkOrder but leaves
// search.enabled off, and the indexer must have synced at least once after it is turned on and
// OpenSearch started (`make search-up && make run-indexer`). SEARCH_NOT_CONFIGURED /
// SEARCH_UNAVAILABLE below are not errors in this app — they mean that setup step is still
// pending, so the message explains it instead of just showing a raw error.
export default function SemanticSearchTab() {
  const [query, setQuery] = useState("");
  const [hits, setHits] = useState<SemanticHit[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function run() {
    if (!query.trim()) return;
    setBusy(true);
    setError(null);
    try {
      setHits(await semanticSearch("WorkOrder", query));
    } catch (e) {
      if (e instanceof ApiError && (e.code === "SEARCH_NOT_CONFIGURED" || e.code === "SEARCH_UNAVAILABLE")) {
        setError(
          "语义搜索还没有配置好：WorkOrder 的 search.enabled 需要打开，OpenSearch 和 indexer 都要跑起来，" +
            "见 web/mro-app/README.md。原始错误：" + e.message,
        );
      } else {
        setError(e instanceof ApiError ? `${e.code ? `[${e.code}] ` : ""}${e.message}` : String(e));
      }
      setHits(null);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div>
      <div className="toolbar">
        <input
          style={{ flex: 1 }}
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          onKeyDown={(e) => e.key === "Enter" && run()}
          placeholder="例如：刹车异响"
        />
        <button onClick={run} disabled={busy}>
          {busy ? "搜索中…" : "搜索"}
        </button>
      </div>
      {error && <div className="err">{error}</div>}
      {hits &&
        (hits.length === 0 ? (
          <p className="hint">没有命中。</p>
        ) : (
          hits.map((h) => (
            <div className="hit" key={`${h.type}:${h.pk}`}>
              <span className="score">相关度 {h.score.toFixed(3)}</span>
              <div className="id">{String(h.properties.workOrderId ?? h.pk)}</div>
              <div>{String(h.properties.summary ?? "")}</div>
              <div className="meta">{String(h.properties.description ?? "")}</div>
            </div>
          ))
        ))}
    </div>
  );
}
