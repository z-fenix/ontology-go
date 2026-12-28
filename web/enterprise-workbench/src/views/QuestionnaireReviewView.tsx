import { useEffect, useMemo, useState } from "react";
import {
  AnswerComparisonGrid,
  Button,
  Callout,
  CellCoordinateBadge,
  Checkbox,
  FormGroup,
  HTMLSelect,
  InputGroup,
  Intent,
  Tag,
  TextArea,
} from "../components/LedgerPrimitives";
import {
  applyAction,
  askInTaskAssistant,
  exportQuestionnaire,
  downloadAuthorizedAttachment,
  searchObjects,
} from "../api";
import {
  DataLevelTag,
  MatchStatusTag,
  ReviewStatusTag,
  TaskStatusTag,
} from "../components/StatusTags";
import { TaskAgentPanel } from "../components/TaskAgentPanel";
import type { DeliveryProps, ObjectView, Persona, QuestionItemProps, WorkbenchTaskProps } from "../types";

interface Props {
  persona: Persona;
  task: ObjectView<WorkbenchTaskProps>;
  onBack: () => void;
  onRefreshParent: () => Promise<void>;
  onNotice: (msg: string, intent?: Intent) => void;
}

export function QuestionnaireReviewView({ persona, task, onBack, onRefreshParent, onNotice }: Props) {
  const [items, setItems] = useState<ObjectView<QuestionItemProps>[]>([]);
  const [deliveries, setDeliveries] = useState<ObjectView<DeliveryProps>[]>([]);
  const [sheetFilter, setSheetFilter] = useState("ALL");
  const [selectedPk, setSelectedPk] = useState("");
  const [checkedPks, setCheckedPks] = useState<Record<string, boolean>>({});
  const [answerDraft, setAnswerDraft] = useState("");
  const [editReason, setEditReason] = useState("");
  const [proposeKB, setProposeKB] = useState(false);
  const [busy, setBusy] = useState(false);

  // C01 Single-Question Collaboration Assignment
  const [assigneeId, setAssigneeId] = useState("collab_wang");
  const [assigneeDept, setAssigneeDept] = useState("质量管理部");
  const [sharedPreview, setSharedPreview] = useState("");

  // R07 Assistant
  const [prompt, setPrompt] = useState("核实该题来源引用、主体适用性与单元格回填风险");
  const [assistantResp, setAssistantResp] = useState<Record<string, unknown> | null>(null);
  const [asking, setAsking] = useState(false);

  // Export (W05 / T13 / T19)
  const [allowGap, setAllowGap] = useState(false);
  const [gapNote, setGapNote] = useState("");
  const [exporting, setExporting] = useState(false);

  async function loadTaskData() {
    try {
      const [its, dels] = await Promise.all([
        searchObjects<QuestionItemProps>(persona, "QuestionItem", {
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

  const sheets = useMemo(() => {
    const s = new Set<string>();
    items.forEach((x) => s.add(x.properties.sheetName));
    return ["ALL", ...Array.from(s)];
  }, [items]);

  const filtered = useMemo(
    () => items.filter((x) => sheetFilter === "ALL" || x.properties.sheetName === sheetFilter),
    [items, sheetFilter],
  );
  const selected = items.find((x) => x.pk === selectedPk) ?? filtered[0] ?? null;

  useEffect(() => {
    if (selected) {
      setAnswerDraft(selected.properties.currentAnswer || selected.properties.prefillAnswer || "");
      setEditReason(selected.properties.editReason || "");
      setProposeKB(false);
      setSharedPreview(
        `仅共享单题 [${selected.properties.questionNo}]（主体：${selected.properties.entityCode}，目标语种：${selected.properties.targetLang}）：${selected.properties.questionText}。严禁提供整份问卷及其他题目。`,
      );
    }
  }, [selected?.pk]);

  const selectedIds = Object.entries(checkedPks)
    .filter(([, v]) => v)
    .map(([k]) => k);

  async function handleBatchConfirm() {
    const ids =
      selectedIds.length > 0
        ? selectedIds
        : items.filter((x) => x.properties.matchStatus === "AUTO_FILLED").map((x) => x.pk);
    if (ids.length === 0) {
      onNotice("当前无满足 AUTO_FILLED 条件的标准题可批量确认", Intent.WARNING);
      return;
    }
    setBusy(true);
    try {
      await applyAction(persona, "batchConfirmItems", {
        task: task.pk,
        itemIds: ids.join(","),
        note: "R01 批量确认符合主体与有效期的标准答案（自动排除公式/合并/冲突/过期/缺译文题）",
      });
      setCheckedPks({});
      await loadTaskData();
      await onRefreshParent();
      onNotice(`R01 批量确认完成（仅合规 AUTO_FILLED 题通过，阻断/冲突/过期项已排除）`, Intent.SUCCESS);
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusy(false);
    }
  }

  async function handleReview(decision: "CONFIRMED" | "MODIFIED" | "RETURNED") {
    if (!selected) return;
    setBusy(true);
    try {
      await applyAction(persona, "reviewQuestionItem", {
        item: selected.pk,
        decision,
        newAnswer: answerDraft,
        editReason: editReason.trim() || (decision === "CONFIRMED" ? "核对标准来源确认无误" : "人工修订补充对外口径"),
        submitKnowledgeRequest: proposeKB,
      });
      await loadTaskData();
      await onRefreshParent();
      onNotice(
        proposeKB
          ? `已保存 ${selected.properties.questionNo} 并提报知识改善建议（不自动改写已发布库，待业务审核人审批 K02）`
          : `已更新 ${selected.properties.questionNo} 状态为 ${decision}`,
        Intent.SUCCESS,
      );
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusy(false);
    }
  }

  async function handleAssignCollab() {
    if (!selected) return;
    setBusy(true);
    try {
      await applyAction(persona, "assignQuestionCollaboration", {
        item: selected.pk,
        assigneeId,
        assigneeDept,
        sharedPreview,
      });
      await loadTaskData();
      await onRefreshParent();
      onNotice(
        `C01/T14 单题分派成功：已将 ${selected.properties.questionNo} 分派给 ${assigneeId}（仅开放本题最小权限）`,
        Intent.PRIMARY,
      );
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusy(false);
    }
  }

  async function handleKnowledgeImpactRecheck() {
    setBusy(true);
    try {
      await applyAction(persona, "impactRecheckTask", {
        task: task.pk,
        triggerKind: "KNOWLEDGE_UPDATED",
        changedEntryId: selected?.properties.matchedEntryId || "KE-001",
        forceExpandAll: false,
      });
      await loadTaskData();
      await onRefreshParent();
      onNotice(
        `R03/T16 知识变更局部重检完成：仅引用 ${selected?.properties.matchedEntryId || "KE-001"} 的题目已标记 NEEDS_RECHECK，其他已审题完整保留。`,
        Intent.PRIMARY,
      );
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
      const res = await exportQuestionnaire(persona, task.pk, kind, allowGap, gapNote);
      await loadTaskData();
      await onRefreshParent();
      onNotice(
        `W05/T13 已生成 ${kind === "DRAFT" ? "草稿" : "正式锁定"}工作簿 ${res.fileName}（直写安全格 ${res.directWritten} 题，公式/合并/已有值自动降级至「问答对照表」${res.fallbackCount} 题）`,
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
      const dl = await downloadAuthorizedAttachment(persona, d.properties.fileAttachmentId, d.properties.fileName);
      onNotice(`已通过实时权限校验，正在从 MinIO S3 下载 ${dl.filename}（${dl.sizeBytes} bytes）`, Intent.SUCCESS);
    } catch (e) {
      onNotice(`下载失败或被权限拦截：${e instanceof Error ? e.message : String(e)}`, Intent.DANGER);
    }
  }

  const asstObj = (assistantResp?.assistant as Record<string, unknown>) || null;

  return (
    <div style={{ display: "flex", flexDirection: "column", flex: 1, minHeight: 0 }}>
      <div
        style={{
          background: "var(--wb-canvas)",
          border: "1px solid var(--wb-line)",
          borderRadius: "var(--wb-radius-lg)",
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
          <Tag minimal>主体：{task.properties.entityCode}</Tag>
          <Tag minimal>语种：{task.properties.targetLang}</Tag>
        </div>
        <div style={{ fontSize: 12 }} className="ea-muted">
          平台仅交付回填后的工作簿副本，严禁替用户对外发送 (W05)
        </div>
      </div>

      <div className="ea-review-3">
        {/* LEFT PANE */}
        <div className="ea-pane ea-pane-left">
          <div style={{ padding: 10, borderBottom: "1px solid #e1e8f0" }}>
            <div style={{ display: "flex", gap: 4, flexWrap: "wrap", marginBottom: 8 }}>
              {sheets.map((sh) => (
                <Button
                  key={sh}
                  small
                  active={sheetFilter === sh}
                  intent={sheetFilter === sh ? Intent.PRIMARY : Intent.NONE}
                  onClick={() => setSheetFilter(sh)}
                >
                  {sh === "ALL" ? `全部(${items.length})` : sh}
                </Button>
              ))}
            </div>
            <Button small fill intent={Intent.SUCCESS} loading={busy} onClick={handleBatchConfirm}>
              R01 批量确认标准一致题 (T12)
            </Button>
          </div>
          <div style={{ flex: 1, overflowY: "auto" }}>
            {filtered.map((it) => {
              const p = it.properties;
              return (
                <div
                  key={it.pk}
                  className={`ea-list-row ${selected?.pk === it.pk ? "active" : ""}`}
                  onClick={() => setSelectedPk(it.pk)}
                >
                  <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                    <Checkbox
                      style={{ marginBottom: 0 }}
                      checked={Boolean(checkedPks[it.pk])}
                      onClick={(e) => e.stopPropagation()}
                      onChange={(e) => setCheckedPks((prev) => ({ ...prev, [it.pk]: e.currentTarget.checked }))}
                    />
                    <span className="ea-mono" style={{ fontWeight: 700 }}>{p.questionNo}</span>
                    <span className="ea-mono ea-muted">{p.sheetName}!{p.answerCell}</span>
                  </div>
                  <div style={{ paddingLeft: 22, fontSize: 12, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                    {p.questionText}
                  </div>
                  <div style={{ paddingLeft: 22, display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                    <MatchStatusTag status={p.matchStatus} />
                    <ReviewStatusTag status={p.reviewStatus} />
                  </div>
                </div>
              );
            })}
          </div>
        </div>

        {/* CENTER PANE */}
        <div className="ea-pane ea-pane-center">
          {!selected ? (
            <Callout icon="info-sign">请选择左侧问卷题目</Callout>
          ) : (
            <>
              <div className="ea-card">
                <div className="ea-card-title">
                  <div>
                    <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                      <span className="ea-mono" style={{ fontSize: 14 }}>
                        {selected.properties.questionNo} · {selected.properties.sheetName}!{selected.properties.questionCell} →{" "}
                        {selected.properties.answerCell}
                      </span>
                      <CellCoordinateBadge
                        fileName={task.properties.title}
                        sheetName={selected.properties.sheetName}
                        cellRef={selected.properties.answerCell}
                        expired={Boolean(task.properties.attachmentExpired)}
                        onLocate={() =>
                          onNotice(
                            `已定位原表单元格：${selected.properties.sheetName}!${selected.properties.answerCell}`,
                            Intent.PRIMARY,
                          )
                        }
                      />
                    </div>
                    <div style={{ marginTop: 4, display: "flex", gap: 5, flexWrap: "wrap" }}>
                      <MatchStatusTag status={selected.properties.matchStatus} />
                      <ReviewStatusTag status={selected.properties.reviewStatus} />
                      <Tag minimal>{selected.properties.writebackMode}</Tag>
                      {selected.properties.hasFormula && <Tag intent={Intent.WARNING}>含公式格 · 禁覆盖 (T13)</Tag>}
                      {selected.properties.isMerged && <Tag intent={Intent.WARNING}>合并格 · 降级对照表 (T13)</Tag>}
                      {selected.properties.isProtected && <Tag intent={Intent.WARNING}>受保护格</Tag>}
                      {selected.properties.existingCellValue && (
                        <Tag intent={Intent.PRIMARY}>已有原值：{selected.properties.existingCellValue}</Tag>
                      )}
                    </div>
                  </div>
                </div>

                <div style={{ fontSize: 14, fontWeight: 600, marginBottom: 8 }}>{selected.properties.questionText}</div>
                <Callout intent={selected.properties.matchStatus === "AUTO_FILLED" ? Intent.SUCCESS : Intent.WARNING} style={{ marginBottom: 10 }}>
                  <strong>知识匹配与边界说明：</strong>
                  {selected.properties.matchReason}
                </Callout>

                {selected.properties.collaboratorReply && (
                  <Callout intent={Intent.PRIMARY} title={`跨部门协作答复 (${selected.properties.assignedCollaboratorId})`} style={{ marginBottom: 10 }}>
                    <div>{selected.properties.collaboratorReply}</div>
                    <div className="ea-muted" style={{ fontSize: 11.5, marginTop: 3 }}>
                      依据：{selected.properties.collaboratorEvidence}（答复先回到草稿，待业务审核确认）
                    </div>
                  </Callout>
                )}

                {(selected.properties.collaboratorReply ||
                  selected.properties.reviewStatus === "NEEDS_RECHECK" ||
                  (selected.properties.prefillAnswer && selected.properties.prefillAnswer !== answerDraft)) && (
                  <div style={{ marginBottom: 10 }}>
                    <AnswerComparisonGrid
                      leftTitle="当前审核草稿 / 历史保留"
                      leftValue={answerDraft || selected.properties.currentAnswer || "（留空）"}
                      rightTitle={
                        selected.properties.collaboratorReply
                          ? `跨部门协作答复 (${selected.properties.assignedCollaboratorId})`
                          : "标准库预填 / 重检新答案"
                      }
                      rightValue={selected.properties.collaboratorReply || selected.properties.prefillAnswer || ""}
                      onAdoptRight={() => {
                        const nextVal = selected.properties.collaboratorReply || selected.properties.prefillAnswer || "";
                        setAnswerDraft(nextVal);
                        onNotice("已采纳新答案至下方对外答复编辑框", Intent.PRIMARY);
                      }}
                    />
                  </div>
                )}

                <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 10, marginBottom: 10 }}>
                  <div style={{ background: "var(--wb-subtle)", padding: 9, borderRadius: 4, border: "1px solid var(--wb-line)" }}>
                    <div className="ea-kpi-label">首次系统预填值（历史保留）</div>
                    <div style={{ marginTop: 4, fontSize: 12.5 }}>{selected.properties.prefillAnswer || "（留空未预填）"}</div>
                  </div>
                  <div style={{ background: "var(--wb-subtle)", padding: 9, borderRadius: 4, border: "1px solid var(--wb-line)" }}>
                    <div className="ea-kpi-label">来源引用与版本 (答案与原件分离)</div>
                    <div style={{ marginTop: 4, fontSize: 12.5 }}>
                      {selected.properties.sourceCitation || "无已发布引用"}
                      {selected.properties.matchedEntryId && (
                        <div className="ea-mono ea-muted" style={{ marginTop: 2 }}>
                          {selected.properties.matchedEntryId} v{selected.properties.matchedEntryVersion}
                        </div>
                      )}
                    </div>
                  </div>
                </div>

                <FormGroup label="当前对外答复内容（可人工修订，支持保留首次预填值）">
                  <TextArea
                    fill
                    rows={3}
                    value={answerDraft}
                    onChange={(e) => setAnswerDraft(e.target.value)}
                    placeholder="填写对外答复口径..."
                  />
                </FormGroup>
                <FormGroup label="审核/修订说明">
                  <InputGroup
                    value={editReason}
                    onChange={(e) => setEditReason(e.target.value)}
                    placeholder="记录修订原因或核对依据..."
                  />
                </FormGroup>
                <Checkbox
                  checked={proposeKB}
                  label="同步提交知识改善建议 (K02：不自动改写企业标准库，须由业务审核人独立审批)"
                  onChange={(e) => setProposeKB(e.currentTarget.checked)}
                />
                <div style={{ display: "flex", gap: 8, flexWrap: "wrap", marginTop: 8 }}>
                  <Button intent={Intent.SUCCESS} icon="tick" loading={busy} onClick={() => handleReview("CONFIRMED")}>
                    确认本题
                  </Button>
                  <Button intent={Intent.PRIMARY} icon="edit" loading={busy} onClick={() => handleReview("MODIFIED")}>
                    保存人工修订
                  </Button>
                  <Button intent={Intent.DANGER} outlined icon="undo" loading={busy} onClick={() => handleReview("RETURNED")}>
                    退回补充
                  </Button>
                </div>
              </div>

              {/* C01 Single-Question Collaboration Assignment */}
              <div className="ea-card">
                <div className="ea-card-title">
                  <span>单题跨部门协作分派 (C01 / T14 严格隔离预览)</span>
                  {selected.properties.assignedCollaboratorId && (
                    <Tag intent={Intent.WARNING} minimal>已分派：{selected.properties.assignedCollaboratorId}</Tag>
                  )}
                </div>
                <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 10 }}>
                  <FormGroup label="指定协作接收人">
                    <HTMLSelect fill value={assigneeId} onChange={(e) => setAssigneeId(e.target.value)}>
                      <option value="collab_wang">王磊 (collab_wang · 质量管理部)</option>
                      <option value="kb_admin_zhao">赵明 (kb_admin_zhao · 质量中心)</option>
                    </HTMLSelect>
                  </FormGroup>
                  <FormGroup label="协作部门">
                    <InputGroup value={assigneeDept} onChange={(e) => setAssigneeDept(e.target.value)} />
                  </FormGroup>
                </div>
                <FormGroup label="协作接收人可见范围预览（仅共享本题摘要与必要上下文，绝不共享整份问卷）">
                  <TextArea fill rows={2} value={sharedPreview} onChange={(e) => setSharedPreview(e.target.value)} />
                </FormGroup>
                <Button small intent={Intent.PRIMARY} icon="share" loading={busy} onClick={handleAssignCollab}>
                  仅分派本题给 {assigneeId}
                </Button>
              </div>
            </>
          )}
        </div>

        {/* RIGHT PANE */}
        <div className="ea-pane ea-pane-right">
          {/* R03/T16 Local Impact Recheck */}
          <div className="ea-card">
            <div className="ea-card-title">
              <span>知识变更局部重跑 (R03 / T16)</span>
            </div>
            <div style={{ fontSize: 12, color: "#4f5f75", marginBottom: 8 }}>
              模拟标准知识条目（如 {selected?.properties.matchedEntryId || "KE-001"}）更新发布：仅将引用该条目的题目置为「待复核」，不破坏其他无关已审题目。
            </div>
            <Button small fill intent={Intent.PRIMARY} icon="refresh" loading={busy} onClick={handleKnowledgeImpactRecheck}>
              按 {selected?.properties.matchedEntryId || "KE-001"} 执行局部影响重检
            </Button>
          </div>

          {/* R07 In-Task Assistant */}
          <div className="ea-card">
            <div className="ea-card-title">
              <span>任务内助手 (R07 / D01 / T18)</span>
            </div>
            <InputGroup
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
              style={{ marginBottom: 8 }}
            />
            <Button small fill intent={Intent.PRIMARY} icon="chat" loading={asking} onClick={handleAskAssistant}>
              解释本题依据与合规边界
            </Button>
            {asstObj && (
              <div style={{ marginTop: 8 }}>
                {Boolean(asstObj.degradedNotice) && (
                  <Callout intent={Intent.WARNING} style={{ marginBottom: 6, fontSize: 12 }}>
                    {String(asstObj.degradedNotice)}
                  </Callout>
                )}
                <div style={{ fontSize: 12, background: "#f7f9fc", padding: 9, borderRadius: 4, border: "1px solid #e1e8f0", whiteSpace: "pre-wrap" }}>
                  {String(asstObj.summary)}
                </div>
              </div>
            )}
          </div>

          <TaskAgentPanel
            persona={persona}
            taskId={task.pk}
            taskType="QUESTIONNAIRE"
            selectedItemLabel={selected ? `${selected.properties.questionNo} (${selected.pk})` : undefined}
            onApplySuggestedNote={(s) => setEditReason(s)}
            onDataMutated={async () => {
              await loadTaskData();
              await onRefreshParent();
            }}
            onNotice={onNotice}
          />

          {/* W05 Lossless Workbook Copy Export */}
          <div className="ea-card">
            <div className="ea-card-title">
              <span>无损回填工作簿交付 (W05 / T13 / T19)</span>
            </div>
            <div style={{ fontSize: 12, color: "#4f5f75", marginBottom: 8 }}>
              直接回填普通空白格，公式/合并/已有值单元格原样保留并写入新增「问答对照表」工作表，同时附「回答依据与审核留痕」表。
            </div>
            <Checkbox
              checked={allowGap}
              label="允许带已披露未答项出正式锁定版"
              onChange={(e) => setAllowGap(e.currentTarget.checked)}
            />
            {allowGap && (
              <InputGroup
                small
                placeholder="填写缺口披露说明..."
                value={gapNote}
                onChange={(e) => setGapNote(e.target.value)}
                style={{ marginBottom: 8 }}
              />
            )}
            <div style={{ display: "flex", gap: 6, marginBottom: 10 }}>
              <Button small icon="document" loading={exporting} onClick={() => handleExport("DRAFT")}>
                导出草稿副本 .xlsx
              </Button>
              <Button small intent={Intent.SUCCESS} icon="lock" loading={exporting} onClick={() => handleExport("OFFICIAL")}>
                正式锁定交付 .xlsx
              </Button>
            </div>
            <div style={{ fontWeight: 600, fontSize: 12, marginBottom: 6 }}>交付版本 ({deliveries.length})</div>
            {deliveries.map((d) => (
              <div
                key={d.pk}
                style={{ border: "1px solid #e1e8f0", borderRadius: 4, padding: 8, marginBottom: 6, fontSize: 11.5 }}
              >
                <div style={{ display: "flex", justifyContent: "space-between" }}>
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
            ))}
          </div>
        </div>
      </div>
    </div>
  );
}
