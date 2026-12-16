import { useEffect, useMemo, useState } from "react";
import {
  Button,
  Callout,
  Checkbox,
  FormGroup,
  HTMLSelect,
  HTMLTable,
  InputGroup,
  Intent,
  Tag,
  TextArea,
} from "@blueprintjs/core";
import {
  applyAction,
  askInTaskAssistant,
  exportReconReport,
  getAttachmentDownloadUrl,
  searchObjects,
} from "../api";
import {
  DataLevelTag,
  ReconConclusionTag,
  ReviewStatusTag,
  TaskStatusTag,
} from "../components/StatusTags";
import { TaskAgentPanel } from "../components/TaskAgentPanel";
import type { DeliveryProps, ObjectView, Persona, ReconItemProps, WorkbenchTaskProps } from "../types";

interface Props {
  persona: Persona;
  task: ObjectView<WorkbenchTaskProps>;
  rules: ObjectView<Record<string, unknown>>[];
  onBack: () => void;
  onRefreshParent: () => Promise<void>;
  onNotice: (msg: string, intent?: Intent) => void;
}

export function FinanceReviewView({
  persona,
  task,
  rules,
  onBack,
  onRefreshParent,
  onNotice,
}: Props) {
  const [items, setItems] = useState<ObjectView<ReconItemProps>[]>([]);
  const [deliveries, setDeliveries] = useState<ObjectView<DeliveryProps>[]>([]);
  const [filter, setFilter] = useState<"ALL" | "MATCHED" | "EXCEPTION" | "UNABLE" | "RECHECK">("ALL");
  const [selectedPk, setSelectedPk] = useState<string>("");
  const [checkedPks, setCheckedPks] = useState<Record<string, boolean>>({});
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);

  // Rule switch / T05 / T07
  const [targetRuleId, setTargetRuleId] = useState(task.properties.ruleId || "RULE-FIN-TOL2-V2");

  // R07 In-task Assistant
  const [prompt, setPrompt] = useState("解释当前差异项的计算依据与双侧源行，并起草审核确认说明");
  const [assistantResp, setAssistantResp] = useState<Record<string, unknown> | null>(null);
  const [asking, setAsking] = useState(false);

  // Delivery export (F08 / R04-R06)
  const [allowGap, setAllowGap] = useState(false);
  const [gapNote, setGapNote] = useState("");
  const [exporting, setExporting] = useState(false);

  async function loadTaskData() {
    try {
      const [its, dels] = await Promise.all([
        searchObjects<ReconItemProps>(persona, "ReconciliationItem", {
          eq: { field: "taskId", value: task.pk },
        }),
        searchObjects<DeliveryProps>(persona, "TaskDelivery", {
          eq: { field: "taskId", value: task.pk },
        }),
      ]);
      its.sort((a, b) => a.pk.localeCompare(b.pk));
      setItems(its);
      setDeliveries(dels);
      if (its.length > 0 && !its.some((x) => x.pk === selectedPk)) {
        setSelectedPk(its[0].pk);
      }
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    }
  }

  useEffect(() => {
    void loadTaskData();
  }, [persona.userId, task.pk]);

  const filtered = useMemo(() => {
    return items.filter((it) => {
      const p = it.properties;
      if (filter === "MATCHED") return p.conclusion === "MATCHED";
      if (filter === "UNABLE") return p.conclusion === "UNABLE_TO_RECONCILE";
      if (filter === "EXCEPTION")
        return p.conclusion === "QTY_DIFF" || p.conclusion === "SUSPECTED_MISSING" || p.conclusion === "CONSUMPTION_ONLY";
      if (filter === "RECHECK") return p.reviewStatus === "NEEDS_RECHECK";
      return true;
    });
  }, [items, filter]);

  const selected = items.find((x) => x.pk === selectedPk) ?? filtered[0] ?? null;

  useEffect(() => {
    if (selected) {
      setNote(selected.properties.dispositionNote || "");
    }
  }, [selected?.pk]);

  // Keyboard navigation ↑ / ↓ (PRD R01)
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      if (e.target instanceof HTMLInputElement || e.target instanceof HTMLTextAreaElement || e.target instanceof HTMLSelectElement) {
        return;
      }
      if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
      const idx = filtered.findIndex((x) => x.pk === selected?.pk);
      if (idx < 0) return;
      const next = e.key === "ArrowDown" ? Math.min(filtered.length - 1, idx + 1) : Math.max(0, idx - 1);
      setSelectedPk(filtered[next].pk);
      e.preventDefault();
    }
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [filtered, selected?.pk]);

  const selectedIds = Object.entries(checkedPks)
    .filter(([, v]) => v)
    .map(([k]) => k);

  function selectAllMatched() {
    const next: Record<string, boolean> = {};
    for (const it of items) {
      if (it.properties.conclusion === "MATCHED" && it.properties.reviewStatus !== "CONFIRMED") {
        next[it.pk] = true;
      }
    }
    setCheckedPks(next);
  }

  async function handleBatchConfirm() {
    const ids = selectedIds.length > 0 ? selectedIds : items.filter((x) => x.properties.conclusion === "MATCHED").map((x) => x.pk);
    if (ids.length === 0) {
      onNotice("请先勾选需要批量确认的条目", Intent.WARNING);
      return;
    }
    setBusy(true);
    try {
      await applyAction(persona, "batchConfirmItems", {
        task: task.pk,
        itemIds: ids.join(","),
        note: "R01 批量确认符合规则的标准一致项（服务端已二次重检排除异常与无法核对项）",
      });
      setCheckedPks({});
      await loadTaskData();
      await onRefreshParent();
      onNotice(`R01 批量确认完成（提交 ${ids.length} 项，仅 MATCHED 合规项通过）`, Intent.SUCCESS);
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusy(false);
    }
  }

  async function handleReviewDecision(decision: "CONFIRMED" | "RETURNED") {
    if (!selected) return;
    setBusy(true);
    try {
      await applyAction(persona, "reviewReconciliationItem", {
        item: selected.pk,
        decision,
        dispositionNote: note.trim() || (decision === "CONFIRMED" ? "已核对双侧明细，确认差异并保留原差额留痕" : "退回补充原始单据"),
      });
      await loadTaskData();
      await onRefreshParent();
      onNotice(`已${decision === "CONFIRMED" ? "确认" : "退回"} ${selected.pk}（原差异额完整保留）`, Intent.SUCCESS);
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusy(false);
    }
  }

  async function handleRuleRecheck() {
    setBusy(true);
    try {
      await applyAction(persona, "impactRecheckTask", {
        task: task.pk,
        triggerKind: "RULE_CHANGED",
        newRuleId: targetRuleId,
        forceExpandAll: false,
      });
      await loadTaskData();
      await onRefreshParent();
      onNotice(`R03/T05/T07 规则切换重算完成：仅受新规则 ${targetRuleId} 影响的条目已标为 NEEDS_RECHECK`, Intent.PRIMARY);
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusy(false);
    }
  }

  async function handleAskAssistant() {
    setAsking(true);
    try {
      const res = await askInTaskAssistant(persona, task.pk, prompt, selected?.pk ?? "");
      setAssistantResp(res as unknown as Record<string, unknown>);
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setAsking(false);
    }
  }

  async function handleExport(kind: "DRAFT" | "OFFICIAL") {
    setExporting(true);
    try {
      const res = await exportReconReport(persona, task.pk, kind, allowGap, gapNote);
      await loadTaskData();
      await onRefreshParent();
      onNotice(
        `已通过 excelize 生成真实 .xlsx ${kind === "DRAFT" ? "草稿" : "正式锁定"}报告 ${res.fileName}（${res.sizeBytes} bytes）并归档至 MinIO S3`,
        Intent.SUCCESS,
      );
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setExporting(false);
    }
  }

  async function handleDownloadDelivery(d: ObjectView<DeliveryProps>) {
    if (!d.properties.fileAttachmentId) {
      onNotice("该交付记录未绑定 S3 附件 ID", Intent.WARNING);
      return;
    }
    try {
      const dl = await getAttachmentDownloadUrl(persona, d.properties.fileAttachmentId);
      window.open(dl.downloadUrl, "_blank", "noopener,noreferrer");
      onNotice(`已通过实时权限校验，正在从 MinIO S3 下载 ${dl.filename}`, Intent.SUCCESS);
    } catch (e) {
      onNotice(`下载被实时权限控制拦截：${e instanceof Error ? e.message : String(e)}`, Intent.DANGER);
    }
  }

  const matchedCount = items.filter((x) => x.properties.conclusion === "MATCHED").length;
  const exceptionCount = items.filter(
    (x) => x.properties.conclusion !== "MATCHED" && x.properties.conclusion !== "UNABLE_TO_RECONCILE",
  ).length;
  const unableCount = items.filter((x) => x.properties.conclusion === "UNABLE_TO_RECONCILE").length;
  const asstObj = (assistantResp?.assistant as Record<string, unknown>) || null;

  return (
    <div style={{ display: "flex", flexDirection: "column", flex: 1, minHeight: 0 }}>
      {/* Workspace Header Bar */}
      <div
        style={{
          background: "#fff",
          borderBottom: "1px solid #d5dce6",
          padding: "8px 14px",
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          gap: 10,
          flexWrap: "wrap",
        }}
      >
        <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
          <Button small minimal icon="arrow-left" onClick={onBack}>
            返回列表
          </Button>
          <strong>{task.properties.title}</strong>
          <span className="ea-mono ea-muted">{task.pk}</span>
          <TaskStatusTag status={task.properties.status} />
          <DataLevelTag level={task.properties.dataClassification} />
        </div>
        <div style={{ display: "flex", gap: 8, alignItems: "center", fontSize: 12 }}>
          <Tag minimal intent={Intent.SUCCESS}>一致 {matchedCount}</Tag>
          <Tag minimal intent={Intent.DANGER}>异常/漏填 {exceptionCount}</Tag>
          <Tag minimal intent={Intent.WARNING}>无法核对 {unableCount}</Tag>
          <span className="ea-muted">支持 ↑/↓ 快捷键切项</span>
        </div>
      </div>

      {/* Three-Pane Review Workspace (U08 / Q45) */}
      <div className="ea-review-3">
        {/* LEFT PANE: Filter + Batch Confirm + Item List */}
        <div className="ea-pane ea-pane-left">
          <div style={{ padding: 10, borderBottom: "1px solid #e1e8f0" }}>
            <div style={{ display: "flex", gap: 4, flexWrap: "wrap", marginBottom: 8 }}>
              {(
                [
                  ["ALL", `全部(${items.length})`],
                  ["EXCEPTION", `异常(${exceptionCount})`],
                  ["UNABLE", `无法核对(${unableCount})`],
                  ["MATCHED", `一致(${matchedCount})`],
                  ["RECHECK", "待复核"],
                ] as const
              ).map(([k, lbl]) => (
                <Button
                  key={k}
                  small
                  active={filter === k}
                  intent={filter === k ? Intent.PRIMARY : Intent.NONE}
                  onClick={() => setFilter(k)}
                >
                  {lbl}
                </Button>
              ))}
            </div>
            <div style={{ display: "flex", gap: 6 }}>
              <Button small icon="tick-circle" onClick={selectAllMatched}>
                全选一致项
              </Button>
              <Button small intent={Intent.SUCCESS} loading={busy} onClick={handleBatchConfirm}>
                R01 批量确认 ({selectedIds.length || "已选"})
              </Button>
            </div>
          </div>

          <div style={{ flex: 1, overflowY: "auto" }}>
            {filtered.map((it) => {
              const p = it.properties;
              const active = selected?.pk === it.pk;
              return (
                <div
                  key={it.pk}
                  className={`ea-list-row ${active ? "active" : ""}`}
                  onClick={() => setSelectedPk(it.pk)}
                >
                  <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                    <Checkbox
                      style={{ marginBottom: 0 }}
                      checked={Boolean(checkedPks[it.pk])}
                      onClick={(e) => e.stopPropagation()}
                      onChange={(e) => setCheckedPks((prev) => ({ ...prev, [it.pk]: e.currentTarget.checked }))}
                    />
                    <span className="ea-mono" style={{ fontWeight: 700 }}>
                      {p.batchNo}
                    </span>
                    <span className="ea-muted" style={{ fontSize: 11.5 }}>
                      {p.workshop} · {p.productCode}
                    </span>
                  </div>
                  <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", paddingLeft: 22 }}>
                    <ReconConclusionTag conclusion={p.conclusion} />
                    <ReviewStatusTag status={p.reviewStatus} />
                  </div>
                </div>
              );
            })}
          </div>
        </div>

        {/* CENTER PANE: Source Comparison + Diff Preservation + Human Review */}
        <div className="ea-pane ea-pane-center">
          {!selected ? (
            <Callout icon="info-sign">请选择左侧核对对象</Callout>
          ) : (
            <>
              <div className="ea-card">
                <div className="ea-card-title">
                  <div>
                    <span className="ea-mono" style={{ fontSize: 14 }}>
                      {selected.properties.period} / {selected.properties.workshop} / {selected.properties.productCode} / 批号{" "}
                      <strong>"{selected.properties.batchNo}"</strong>
                    </span>
                    <div className="ea-muted" style={{ fontSize: 11.5, marginTop: 2 }}>
                      核对对象 ID：{selected.pk} · 规则版本 v{selected.properties.ruleVersion}（前导零按文本严格保留）
                    </div>
                  </div>
                  <div style={{ display: "flex", gap: 6 }}>
                    <ReconConclusionTag conclusion={selected.properties.conclusion} />
                    <ReviewStatusTag status={selected.properties.reviewStatus} />
                  </div>
                </div>

                {/* Numeric Comparison Strip (T02 / T04 Blank vs 0) */}
                <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr 1fr", gap: 10, marginBottom: 12 }}>
                  <div style={{ background: "#f7f9fc", border: "1px solid #e1e8f0", borderRadius: 4, padding: 10 }}>
                    <div className="ea-kpi-label">入库合计 ({selected.properties.inboundLineCount ?? 0} 行)</div>
                    <div className="ea-kpi-val ea-mono" style={{ fontSize: 18 }}>
                      {selected.properties.inboundQty === null || selected.properties.inboundQty === undefined
                        ? "NULL（空白/缺失）"
                        : `${selected.properties.inboundQty} ${selected.properties.inboundUnit ?? ""}`}
                    </div>
                  </div>
                  <div style={{ background: "#f7f9fc", border: "1px solid #e1e8f0", borderRadius: 4, padding: 10 }}>
                    <div className="ea-kpi-label">耗用产出合计 ({selected.properties.consumptionLineCount ?? 0} 行)</div>
                    <div className="ea-kpi-val ea-mono" style={{ fontSize: 18 }}>
                      {selected.properties.consumptionQty === null || selected.properties.consumptionQty === undefined
                        ? "NULL（空白/未报）"
                        : `${selected.properties.consumptionQty} ${selected.properties.consumptionUnit ?? ""}`}
                    </div>
                  </div>
                  <div
                    style={{
                      background:
                        selected.properties.diffQty && selected.properties.diffQty !== 0 ? "#fff5f5" : "#f3faf6",
                      border: "1px solid #e1e8f0",
                      borderRadius: 4,
                      padding: 10,
                    }}
                  >
                    <div className="ea-kpi-label">原始差异额 (入库 − 耗用 · 确认不清零 T02)</div>
                    <div className="ea-kpi-val ea-mono" style={{ fontSize: 18 }}>
                      {selected.properties.diffQty === null || selected.properties.diffQty === undefined
                        ? "无法计算 (NULL)"
                        : `${selected.properties.diffQty > 0 ? "+" : ""}${selected.properties.diffQty}`}
                    </div>
                  </div>
                </div>

                <Callout
                  intent={
                    selected.properties.conclusion === "MATCHED"
                      ? Intent.SUCCESS
                      : selected.properties.conclusion === "UNABLE_TO_RECONCILE"
                        ? Intent.WARNING
                        : Intent.DANGER
                  }
                  style={{ marginBottom: 12 }}
                >
                  <strong>系统判定说明：</strong>
                  {selected.properties.reasonDetail}
                </Callout>

                {/* Bilateral Source Line Tracing (F07) */}
                <div style={{ fontWeight: 600, marginBottom: 6 }}>双侧源行追溯定位 (F07)</div>
                <HTMLTable compact bordered style={{ width: "100%", marginBottom: 12 }}>
                  <tbody>
                    <tr>
                      <th style={{ width: 130, background: "#f4f6f9" }}>入库明细源行</th>
                      <td className="ea-mono">{selected.properties.sourceTrace?.inboundDetail || "无对应源行"}</td>
                    </tr>
                    <tr>
                      <th style={{ background: "#f4f6f9" }}>耗用产出源行</th>
                      <td className="ea-mono">{selected.properties.sourceTrace?.consumptionDetail || "无对应源行"}</td>
                    </tr>
                    <tr>
                      <th style={{ background: "#f4f6f9" }}>计算公式与依据</th>
                      <td className="ea-mono">{selected.properties.sourceTrace?.calcFormula || "—"}</td>
                    </tr>
                  </tbody>
                </HTMLTable>

                {/* Review Form */}
                <FormGroup
                  label={`审核处置意见与签名留痕（当前审核人：${selected.properties.reviewerId || "未签"}）`}
                >
                  <TextArea
                    fill
                    rows={3}
                    placeholder="填写核实依据或退回补充说明（确认差异绝不清零原差额，仅将审核状态更新为已确认）..."
                    value={note}
                    onChange={(e) => setNote(e.target.value)}
                  />
                </FormGroup>
                <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
                  <Button
                    intent={Intent.SUCCESS}
                    icon="tick"
                    loading={busy}
                    onClick={() => handleReviewDecision("CONFIRMED")}
                  >
                    确认该项并留痕 (reviewReconciliationItem)
                  </Button>
                  <Button
                    intent={Intent.DANGER}
                    outlined
                    icon="undo"
                    loading={busy}
                    onClick={() => handleReviewDecision("RETURNED")}
                  >
                    退回补充资料
                  </Button>
                </div>
              </div>

              {/* Rule Change Local Impact Recheck (R03 / T05 / T07) */}
              <div className="ea-card">
                <div className="ea-card-title">
                  <span>切换受控核对规则并执行局部依赖重算 (R03 / T05 / T07)</span>
                </div>
                <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
                  <HTMLSelect value={targetRuleId} onChange={(e) => setTargetRuleId(e.target.value)}>
                    {rules.map((r) => (
                      <option key={r.pk} value={r.pk}>
                        {String(r.properties.ruleName)} (v{String(r.properties.versionNumber)})
                      </option>
                    ))}
                  </HTMLSelect>
                  <Button intent={Intent.PRIMARY} icon="refresh" loading={busy} onClick={handleRuleRecheck}>
                    切换规则并局部重检受影响项
                  </Button>
                </div>
                <div className="ea-muted" style={{ fontSize: 11.5, marginTop: 6 }}>
                  仅将受新规则影响的对象（如 P003 多行拆单或差异临界项）标为「待复核」，保留无关已审结果。
                </div>
              </div>
            </>
          )}
        </div>

        {/* RIGHT PANE: R07 Assistant + Real .xlsx Export to MinIO S3 */}
        <div className="ea-pane ea-pane-right">
          {/* R07 In-Task Assistant */}
          <div className="ea-card">
            <div className="ea-card-title">
              <span>任务内助手 (R07 / D01 / T18)</span>
              <Tag minimal intent={Intent.PRIMARY}>仅受控只读</Tag>
            </div>
            <InputGroup
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
              placeholder="输入问题：解释差异/起草说明..."
              style={{ marginBottom: 8 }}
            />
            <Button small fill intent={Intent.PRIMARY} icon="chat" loading={asking} onClick={handleAskAssistant}>
              基于已授权任务证据解释当前项
            </Button>

            {asstObj && (
              <div style={{ marginTop: 10 }}>
                {Boolean(asstObj.degradedNotice) && (
                  <Callout intent={Intent.WARNING} style={{ marginBottom: 8, fontSize: 12 }}>
                    <strong>T08/T18 自动降级生效：</strong>
                    {String(asstObj.degradedNotice)}
                  </Callout>
                )}
                <div style={{ fontSize: 12, lineHeight: 1.55, background: "#f7f9fc", padding: 9, borderRadius: 4, border: "1px solid #e1e8f0" }}>
                  <div style={{ marginBottom: 4 }}>
                    <Tag minimal>{String(asstObj.mode)}</Tag>{" "}
                    <Tag minimal>{String(asstObj.dataLevel)}</Tag>{" "}
                    <Tag minimal>上下文节点 {String(assistantResp?.contextNodes ?? 0)}</Tag>
                  </div>
                  <div style={{ whiteSpace: "pre-wrap" }}>{String(asstObj.summary)}</div>
                  {Boolean(asstObj.suggestedNote) && (
                    <div style={{ marginTop: 6, paddingTop: 6, borderTop: "1px dashed #d5dce6" }}>
                      <strong>建议审核说明（需人工采纳）：</strong>
                      <div>{String(asstObj.suggestedNote)}</div>
                      <Button
                        small
                        minimal
                        intent={Intent.PRIMARY}
                        style={{ marginTop: 4 }}
                        onClick={() => setNote(String(asstObj.suggestedNote))}
                      >
                        填入左侧审核意见框
                      </Button>
                    </div>
                  )}
                </div>
              </div>
            )}
          </div>

          <TaskAgentPanel
            persona={persona}
            taskId={task.pk}
            taskType="FINANCE_RECON"
            selectedItemLabel={selected ? `批号 ${selected.properties.batchNo} (${selected.pk})` : undefined}
            onApplySuggestedNote={(s) => setNote(s)}
            onDataMutated={async () => {
              await loadTaskData();
              await onRefreshParent();
            }}
            onNotice={onNotice}
          />

          {/* Delivery & Real .xlsx Export (F08 / R04-R06 / U14) */}
          <div className="ea-card">
            <div className="ea-card-title">
              <span>核对报告交付 (.xlsx · MinIO S3)</span>
              <Tag minimal>仅交付文件，不写勤哲</Tag>
            </div>
            <div style={{ fontSize: 12, color: "#4f5f75", marginBottom: 8 }}>
              草稿允许含未确认项且不锁版；正式交付要求授权审核人确认，若含缺口须勾选披露例外且报头绝不标注“全部通过”。
            </div>
            <Checkbox
              checked={allowGap}
              label="允许带已披露缺口出正式版 (F08)"
              onChange={(e) => setAllowGap(e.currentTarget.checked)}
            />
            {allowGap && (
              <InputGroup
                small
                placeholder="填写正式版缺口披露说明（如三车间耗用表待补）..."
                value={gapNote}
                onChange={(e) => setGapNote(e.target.value)}
                style={{ marginBottom: 8 }}
              />
            )}
            <div style={{ display: "flex", gap: 6, marginBottom: 10 }}>
              <Button small icon="document" loading={exporting} onClick={() => handleExport("DRAFT")}>
                生成草稿 .xlsx
              </Button>
              <Button
                small
                intent={Intent.SUCCESS}
                icon="lock"
                loading={exporting}
                onClick={() => handleExport("OFFICIAL")}
              >
                正式锁定交付 .xlsx
              </Button>
            </div>

            <div style={{ fontWeight: 600, fontSize: 12, marginBottom: 6 }}>
              交付版本历史 ({deliveries.length})
            </div>
            {deliveries.length === 0 ? (
              <div className="ea-muted" style={{ fontSize: 12 }}>尚未生成导出文件</div>
            ) : (
              deliveries.map((d) => (
                <div
                  key={d.pk}
                  style={{ border: "1px solid #e1e8f0", borderRadius: 4, padding: 8, marginBottom: 6, fontSize: 11.5 }}
                >
                  <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                    <strong>{d.properties.versionLabel}</strong>
                    <Tag minimal intent={d.properties.deliveryKind === "OFFICIAL" ? Intent.SUCCESS : Intent.NONE}>
                      {d.properties.deliveryKind}
                    </Tag>
                  </div>
                  <div className="ea-muted" style={{ marginTop: 3 }}>{d.properties.reportBanner}</div>
                  <div style={{ marginTop: 5, display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                    <span className="ea-mono">{d.properties.fileName}</span>
                    <Button small minimal intent={Intent.PRIMARY} icon="download" onClick={() => handleDownloadDelivery(d)}>
                      下载
                    </Button>
                  </div>
                </div>
              ))
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
