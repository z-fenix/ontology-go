import { useCallback, useEffect, useMemo, useState } from "react";
import {
  applyAction,
  createScenario,
  getObject,
  getScenarioDetail,
  listScenarios,
  searchObjects,
  transitionScenario,
  validateAction,
  type SessionConfig,
} from "../api";
import type {
  ActionParam,
  ActionType,
  ApplyResult,
  CompiledOntology,
  ObjectView,
  ScenarioDetail,
  ScenarioMeta,
} from "../types";

interface Props {
  ontology: CompiledOntology;
  session: SessionConfig;
  onPinScenario: (scenarioId: string) => void;
  onRefreshScenariosCount?: (pendingCount: number) => void;
}

export function ScenarioActionView({ ontology, session, onPinScenario, onRefreshScenariosCount }: Props) {
  const actions = useMemo(
    () => Object.values(ontology.actionTypes ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology],
  );
  const [selectedActionName, setSelectedActionName] = useState<string>(actions[0]?.apiName ?? "");
  const [formValues, setFormValues] = useState<Record<string, string>>({});
  const [refSuggestions, setRefSuggestions] = useState<Record<string, ObjectView[]>>({});
  const [idemKey, setIdemKey] = useState<string>("");
  const [actionOut, setActionOut] = useState<ApplyResult | null>(null);
  const [actionErr, setActionErr] = useState<string>("");

  // Scenario Desk state
  const [scenarios, setScenarios] = useState<ScenarioMeta[]>([]);
  const [statusFilter, setStatusFilter] = useState<string>("ALL");
  const [selectedScnId, setSelectedScnId] = useState<string>(session.scenarioId || "");
  const [detail, setDetail] = useState<ScenarioDetail | null>(null);
  const [baselineCompare, setBaselineCompare] = useState<Record<string, ObjectView | null>>({});
  const [newScnName, setNewScnName] = useState<string>("");
  const [newScnDesc, setNewScnDesc] = useState<string>("");
  const [scnMsg, setScnMsg] = useState<string>("");
  const [scnErr, setScnErr] = useState<string>("");

  useEffect(() => {
    if (!ontology.actionTypes?.[selectedActionName] && actions.length > 0) {
      setSelectedActionName(actions[0].apiName);
    }
  }, [ontology, selectedActionName, actions]);

  const activeAction: ActionType | undefined = ontology.actionTypes?.[selectedActionName];

  // Load candidate primary keys for objectRef<T> parameters automatically.
  useEffect(() => {
    if (!activeAction) return;
    setFormValues({});
    setActionOut(null);
    setActionErr("");
    const refTypes = new Set<string>();
    for (const p of Object.values(activeAction.parameters)) {
      if ((p.type.kind === "objectRef" || p.type.kind === "objectRefList") && p.type.objectType) {
        refTypes.add(p.type.objectType);
      }
    }
    for (const t of refTypes) {
      searchObjects(session, t, { pageSize: 20 })
        .then((page) => setRefSuggestions((prev) => ({ ...prev, [t]: page.data ?? [] })))
        .catch(() => undefined);
    }
  }, [activeAction, session]);

  const refreshScenarios = useCallback(async () => {
    try {
      const list = await listScenarios(session);
      setScenarios(list);
      const pending = list.filter((s) => s.status === "PENDING_APPROVAL").length;
      onRefreshScenariosCount?.(pending);
      if (!selectedScnId && list.length > 0) {
        setSelectedScnId(list[0].scenarioId);
      }
    } catch (e) {
      setScnErr((e as Error).message);
    }
  }, [session, selectedScnId, onRefreshScenariosCount]);

  const loadDetail = useCallback(
    async (id: string) => {
      if (!id) {
        setDetail(null);
        return;
      }
      setScnErr("");
      try {
        const d = await getScenarioDetail(session, id);
        setDetail(d);
        // Fetch live baseline values for modified objects to show side-by-side Baseline vs Scenario diff.
        const baseMap: Record<string, ObjectView | null> = {};
        await Promise.all(
          (d.objects ?? []).slice(0, 12).map(async (ov) => {
            const k = `${ov.objectType}:${ov.objectPk}`;
            try {
              baseMap[k] = await getObject(session, ov.objectType, ov.objectPk, false);
            } catch {
              baseMap[k] = null;
            }
          }),
        );
        setBaselineCompare(baseMap);
      } catch (e) {
        setScnErr((e as Error).message);
      }
    },
    [session],
  );

  useEffect(() => {
    void refreshScenarios();
  }, [session.ontology, session.actor]);

  useEffect(() => {
    if (selectedScnId) void loadDetail(selectedScnId);
  }, [selectedScnId, loadDetail]);

  const buildActionParams = (at: ActionType): Record<string, unknown> => {
    const out: Record<string, unknown> = {};
    for (const pn of at.paramOrder ?? Object.keys(at.parameters)) {
      const p = at.parameters[pn];
      const raw = formValues[pn];
      if (raw === undefined || raw === "") continue;
      out[pn] = coerceParam(p, raw);
    }
    return out;
  };

  const resolveEnum = (p: ActionParam): string[] => {
    if (p.constraints?.enum?.length) return p.constraints.enum;
    if (p.valueType && ontology.valueTypes?.[p.valueType]?.constraints?.enum?.length) {
      return ontology.valueTypes[p.valueType].constraints!.enum!;
    }
    return [];
  };

  const handleRunAction = async (mode: "validate" | "scenario" | "live") => {
    if (!activeAction) return;
    setActionErr("");
    setActionOut(null);
    try {
      const params = buildActionParams(activeAction);
      if (mode === "validate") {
        const res = await validateAction(session, activeAction.apiName, params);
        setActionOut(res);
      } else if (mode === "scenario") {
        const targetScn = selectedScnId || session.scenarioId;
        if (!targetScn) {
          setActionErr("请先在右侧创建或选择一个 OPEN 状态的推演沙箱 (Scenario)");
          return;
        }
        const res = await applyAction(session, activeAction.apiName, params, { scenarioId: targetScn });
        setActionOut(res);
        await loadDetail(targetScn);
        await refreshScenarios();
      } else {
        const res = await applyAction(session, activeAction.apiName, params, {
          scenarioId: "",
          idempotencyKey: idemKey.trim() || undefined,
        });
        setActionOut(res);
      }
    } catch (e) {
      setActionErr((e as Error).message);
    }
  };

  const handleCreateScenario = async () => {
    if (!newScnName.trim()) return;
    setScnErr("");
    try {
      const created = await createScenario(session, newScnName.trim(), newScnDesc.trim());
      setNewScnName("");
      setNewScnDesc("");
      setSelectedScnId(created.scenarioId);
      onPinScenario(created.scenarioId);
      await refreshScenarios();
      await loadDetail(created.scenarioId);
    } catch (e) {
      setScnErr((e as Error).message);
    }
  };

  const handleTransition = async (op: "propose" | "commit" | "discard" | "upgrade") => {
    if (!selectedScnId) return;
    if (op === "upgrade") {
      const ok = window.confirm(
        `确认将沙箱 ${selectedScnId} 从基线版本 v${detail?.baseOntologyVersion ?? "?"} 升级适配至当前激活本体版本 v${ontology.version}？`,
      );
      if (!ok) return;
    }
    setScnErr("");
    setScnMsg("");
    try {
      await transitionScenario(session, selectedScnId, op);
      if ((op === "commit" || op === "discard") && session.scenarioId === selectedScnId) {
        onPinScenario("");
      }
      setScnMsg(
        op === "propose"
          ? "已提交为 PENDING_APPROVAL 待审批提案"
          : op === "commit"
            ? "已通过乐观锁校验、重放外部写回并原子合并至主库"
            : op === "upgrade"
              ? `已按用户确认将沙箱基线升级适配至本体版本 v${ontology.version}`
              : "已丢弃沙箱变更，主库未受影响",
      );
      await refreshScenarios();
      await loadDetail(selectedScnId);
    } catch (e) {
      setScnErr((e as Error).message);
    }
  };

  const filteredScenarios = scenarios.filter((s) => statusFilter === "ALL" || s.status === statusFilter);
  const pendingCount = scenarios.filter((s) => s.status === "PENDING_APPROVAL").length;

  return (
    <div className="module-layout">
      <div className="split-pane">
        {/* Left: Metadata-Driven Dynamic Action Form */}
        <div className="panel">
          <h3>元数据驱动动态 Action 表单 ({actions.length})</h3>
          {actions.length === 0 ? (
            <div className="empty-box">当前本体未定义 ActionType</div>
          ) : (
            <>
              <div className="form-row">
                <label>动作类型</label>
                <select value={selectedActionName} onChange={(e) => setSelectedActionName(e.target.value)}>
                  {actions.map((a) => (
                    <option key={a.apiName} value={a.apiName}>
                      {a.displayName || a.apiName} ({a.apiName})
                    </option>
                  ))}
                </select>
              </div>

              {activeAction && (
                <div className="dynamic-form">
                  <div className="tag-row">
                    {activeAction.function ? (
                      <span className="badge badge-purple">Function ({activeAction.function.runtime})</span>
                    ) : (
                      <span className="badge badge-blue">Declarative Rules</span>
                    )}
                    {activeAction.sideEffects?.some((s) => s.mode === "WRITEBACK") && (
                      <span className="badge sens-confidential">External WRITEBACK</span>
                    )}
                    {activeAction.ai?.exposeToAgents && <span className="badge badge-teal">MCP Agent Exposed</span>}
                    {activeAction.ai?.requireHumanConfirmation && (
                      <span className="badge sens-restricted">Human Confirmation</span>
                    )}
                  </div>
                  {activeAction.description && <p className="desc-text">{activeAction.description}</p>}

                  {(activeAction.submissionCriteria?.length ?? 0) > 0 && (
                    <div className="criteria-box">
                      <strong>CEL 前置条件 (Submission Criteria):</strong>
                      <ul>
                        {activeAction.submissionCriteria!.map((c, idx) => (
                          <li key={idx}>
                            <code>{c.expr}</code> {c.message ? `— ${c.message}` : ""}
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}

                  {(activeAction.paramOrder ?? Object.keys(activeAction.parameters)).map((pn) => {
                    const p = activeAction.parameters[pn];
                    if (!p) return null;
                    const enums = resolveEnum(p);
                    const refCandidates = p.type.objectType ? refSuggestions[p.type.objectType] ?? [] : [];
                    return (
                      <div key={pn} className="form-row">
                        <label>
                          <code>{pn}</code>{" "}
                          <span className="muted">
                            ({p.type.kind === "scalar" ? p.type.base : `${p.type.kind}<${p.type.objectType}>`})
                          </span>
                          {p.required && <span className="req-star">*</span>}
                        </label>
                        {enums.length > 0 ? (
                          <select
                            value={formValues[pn] ?? ""}
                            onChange={(e) => setFormValues({ ...formValues, [pn]: e.target.value })}
                          >
                            <option value="">-- 请选择 --</option>
                            {enums.map((v) => (
                              <option key={v} value={v}>{v}</option>
                            ))}
                          </select>
                        ) : p.type.base === "boolean" ? (
                          <select
                            value={formValues[pn] ?? ""}
                            onChange={(e) => setFormValues({ ...formValues, [pn]: e.target.value })}
                          >
                            <option value="">-- 请选择 --</option>
                            <option value="true">true</option>
                            <option value="false">false</option>
                          </select>
                        ) : p.type.kind === "objectRef" && refCandidates.length > 0 ? (
                          <div className="combo-row">
                            <input
                              placeholder={`输入或选择 ${p.type.objectType} 主键`}
                              value={formValues[pn] ?? ""}
                              onChange={(e) => setFormValues({ ...formValues, [pn]: e.target.value })}
                            />
                            <select
                              value=""
                              onChange={(e) => {
                                if (e.target.value) setFormValues({ ...formValues, [pn]: e.target.value });
                              }}
                            >
                              <option value="">快速选取 ({refCandidates.length})</option>
                              {refCandidates.map((o) => (
                                <option key={o.pk} value={o.pk}>{o.pk}</option>
                              ))}
                            </select>
                          </div>
                        ) : (
                          <input
                            type={p.type.base === "date" ? "date" : "text"}
                            placeholder={p.type.kind === "objectRefList" ? "逗号分隔多个主键，如 PK-1, PK-2" : ""}
                            value={formValues[pn] ?? ""}
                            onChange={(e) => setFormValues({ ...formValues, [pn]: e.target.value })}
                          />
                        )}
                      </div>
                    );
                  })}

                  <div className="form-row">
                    <label>幂等键 (Idempotency-Key，可选)</label>
                    <input
                      placeholder="留空每次生成新执行"
                      value={idemKey}
                      onChange={(e) => setIdemKey(e.target.value)}
                    />
                  </div>

                  <div className="action-btn-bar">
                    <button className="btn-secondary" onClick={() => void handleRunAction("validate")}>
                      1. 仅校验 (Validate)
                    </button>
                    <button className="btn-accent" onClick={() => void handleRunAction("scenario")}>
                      2. 在沙箱中试跑 (CoW Scenario)
                    </button>
                    <button className="btn-primary" onClick={() => void handleRunAction("live")}>
                      3. 直接提交至主库
                    </button>
                  </div>

                  {actionErr && <div className="alert-error">{actionErr}</div>}
                  {actionOut && (
                    <div className="result-card">
                      <div>
                        状态: <strong>{actionOut.status}</strong>
                        {actionOut.scenarioId && <span className="badge badge-purple">沙箱已记录 (写回已拦截)</span>}
                      </div>
                      <pre className="code-block compact">{JSON.stringify(actionOut, null, 2)}</pre>
                    </div>
                  )}
                </div>
              )}
            </>
          )}
        </div>

        {/* Right: Copy-on-Write Scenario Simulation, Diff & AI Proposal Approval Desk */}
        <div className="panel">
          <div className="toolbar-row">
            <h3>
              Scenarios 推演与 AI 提案审批台
              {pendingCount > 0 && <span className="badge sens-restricted" style={{ marginLeft: 8 }}>{pendingCount} 待审批</span>}
            </h3>
            <button className="btn-secondary" onClick={() => void refreshScenarios()}>刷新</button>
          </div>

          <div className="create-scn-bar">
            <input
              placeholder="新建推演沙箱名称（如：夜班航班停场应急预案）"
              value={newScnName}
              onChange={(e) => setNewScnName(e.target.value)}
            />
            <input
              placeholder="说明（可选）"
              value={newScnDesc}
              onChange={(e) => setNewScnDesc(e.target.value)}
            />
            <button className="btn-primary" onClick={() => void handleCreateScenario()}>新建沙箱</button>
          </div>

          <div className="pill-tabs" style={{ marginBottom: 10 }}>
            {["ALL", "PENDING_APPROVAL", "OPEN", "COMMITTED", "DISCARDED", "SCHEMA_OUTDATED"].map((st) => (
              <button key={st} className={statusFilter === st ? "active" : ""} onClick={() => setStatusFilter(st)}>
                {st === "ALL" ? "全部" : st}
              </button>
            ))}
          </div>

          {scnErr && <div className="alert-error">{scnErr}</div>}
          {scnMsg && <div className="alert-ok">{scnMsg}</div>}

          <table className="data-table compact">
            <thead>
              <tr><th>沙箱名称</th><th>状态</th><th>基线版本</th><th>创建人</th><th>全局读视图</th></tr>
            </thead>
            <tbody>
              {filteredScenarios.map((s) => {
                const pinned = session.scenarioId === s.scenarioId;
                return (
                  <tr
                    key={s.scenarioId}
                    onClick={() => setSelectedScnId(s.scenarioId)}
                    className={s.scenarioId === selectedScnId ? "row-selected" : ""}
                  >
                    <td>
                      <strong>{s.name}</strong>
                      <div className="muted mono">{s.scenarioId.slice(0, 22)}…</div>
                    </td>
                    <td><span className={`badge status-${s.status.toLowerCase()}`}>{s.status}</span></td>
                    <td>
                      v{s.baseOntologyVersion}
                      {(s.status === "OPEN" || s.status === "PENDING_APPROVAL") && s.baseOntologyVersion !== ontology.version && (
                        <span className="badge sens-confidential" style={{ marginLeft: 6 }} title="需显式确认版本升级适配">
                          → v{ontology.version} 待确认
                        </span>
                      )}
                    </td>
                    <td>{s.createdBy}</td>
                    <td>
                      <button
                        className={pinned ? "btn-accent" : "btn-secondary"}
                        onClick={(e) => {
                          e.stopPropagation();
                          onPinScenario(pinned ? "" : s.scenarioId);
                        }}
                      >
                        {pinned ? "已挂载 Overlay" : "挂载预览"}
                      </button>
                    </td>
                  </tr>
                );
              })}
              {filteredScenarios.length === 0 && (
                <tr><td colSpan={5} className="empty-cell">暂无匹配的推演沙箱或 AI 提案</td></tr>
              )}
            </tbody>
          </table>

          {detail && (
            <div className="scenario-detail-box">
              <div className="toolbar-row">
                <div>
                  <h4>{detail.name} <span className={`badge status-${detail.status.toLowerCase()}`}>{detail.status}</span></h4>
                  {detail.description && <div className="muted">{detail.description}</div>}
                </div>
                <div className="inline-controls">
                  {detail.status === "OPEN" && (
                    <button className="btn-accent" onClick={() => void handleTransition("propose")}>
                      提交审批 (Propose)
                    </button>
                  )}
                  {(detail.status === "OPEN" || detail.status === "PENDING_APPROVAL") && (
                    <>
                      <button className="btn-primary" onClick={() => void handleTransition("commit")}>
                        批准并合并至主库 (Commit)
                      </button>
                      <button className="btn-danger" onClick={() => void handleTransition("discard")}>
                        驳回/丢弃 (Discard)
                      </button>
                    </>
                  )}
                </div>
              </div>

              {(detail.status === "OPEN" || detail.status === "PENDING_APPROVAL") &&
                detail.baseOntologyVersion !== ontology.version && (
                  <div className="alert-error" style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 12 }}>
                    <div>
                      <strong>本体版本已演进（沙箱基线 v{detail.baseOntologyVersion} → 当前激活 v{ontology.version}）</strong>：
                      系统禁止静默跨版本前移（默认返回 <code>409 SCENARIO_VERSION_CHANGED</code>）。请确认兼容后显式升级适配至新版本。
                    </div>
                    <button className="btn-accent" onClick={() => void handleTransition("upgrade")}>
                      确认升级适配至 v{ontology.version}
                    </button>
                  </div>
                )}

              <div className="summary-strip">
                <span>动作步数: <strong>{detail.steps?.length ?? 0}</strong></span>
                <span>新建对象: <strong>{detail.summary?.created?.length ?? 0}</strong></span>
                <span>修改对象: <strong>{detail.summary?.modified?.length ?? 0}</strong></span>
                <span>删除对象: <strong>{detail.summary?.deleted?.length ?? 0}</strong></span>
                <span>拦截待重放写回: <strong>{detail.pendingEffects?.length ?? 0}</strong></span>
              </div>

              {(detail.steps?.length ?? 0) > 0 && (
                <>
                  <h5>1. 多步推演动作序列</h5>
                  <ol className="step-list">
                    {detail.steps.map((st) => (
                      <li key={st.seq}>
                        <code>#{st.seq} {st.actionType}</code> by <strong>{st.actorId}</strong> —{" "}
                        <span className="mono">{JSON.stringify(st.parameters)}</span>
                      </li>
                    ))}
                  </ol>
                </>
              )}

              {(detail.objects?.length ?? 0) > 0 && (
                <>
                  <h5>2. 基线 vs 沙箱对象状态对比 (CoW Delta)</h5>
                  <table className="data-table compact">
                    <thead>
                      <tr><th>对象</th><th>操作</th><th>主库基线版本 → 沙箱</th><th>属性变更对比 (Baseline → Scenario)</th></tr>
                    </thead>
                    <tbody>
                      {detail.objects.map((ov) => {
                        const k = `${ov.objectType}:${ov.objectPk}`;
                        const baseObj = baselineCompare[k];
                        const deltaEntries = Object.entries(ov.propsDelta ?? ov.fullProps ?? {});
                        return (
                          <tr key={k}>
                            <td><code>{ov.objectType}/{ov.objectPk}</code></td>
                            <td><span className="badge badge-blue">{ov.op}</span></td>
                            <td className="mono">
                              base v{ov.baseVersion}
                              {baseObj && baseObj.version !== ov.baseVersion ? (
                                <span className="badge sens-restricted" title="主库版本已变化，提交将触发 409 STALE_OBJECT">
                                  当前主库 v{baseObj.version} !
                                </span>
                              ) : null}
                            </td>
                            <td className="mono">
                              {ov.deleted
                                ? "(标记删除)"
                                : deltaEntries.map(([pk, pv]) => (
                                    <div key={pk}>
                                      {pk}: <span className="muted">{JSON.stringify(baseObj?.properties?.[pk] ?? null)}</span>{" "}
                                      → <strong>{JSON.stringify(pv)}</strong>
                                    </div>
                                  ))}
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </>
              )}

              {(detail.pendingEffects?.length ?? 0) > 0 && (
                <>
                  <h5>3. 已拦截的外部系统写回与通知（仅在 Commit 审批通过后真实触发）</h5>
                  <ul className="step-list">
                    {detail.pendingEffects!.map((ef, i) => (
                      <li key={i}>
                        <span className="badge sens-confidential">{ef.mode}</span> <code>{ef.name}</code>{" "}
                        {ef.url ? `${ef.method || "POST"} ${ef.url}` : ef.notifyTo?.join(", ")}
                      </li>
                    ))}
                  </ul>
                </>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function coerceParam(p: ActionParam, raw: string): unknown {
  if (p.type.kind === "objectRefList") {
    return raw
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
  }
  switch (p.type.base) {
    case "integer":
    case "long":
    case "double":
      return Number(raw);
    case "boolean":
      return raw === "true";
    default:
      return raw;
  }
}
