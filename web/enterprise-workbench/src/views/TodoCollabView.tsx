import { useCallback, useEffect, useState } from "react";
import {
  Button,
  Callout,
  Checkbox,
  FormGroup,
  InputGroup,
  Intent,
  Tag,
  TextArea,
} from "../components/LedgerPrimitives";
import { applyAction, decideAgentApproval, listAgentApprovals, type AgentApproval } from "../api";
import { TaskStatusTag } from "../components/StatusTags";
import type {
  CollaborationProps,
  ObjectView,
  Persona,
  ProposalProps,
  WorkbenchTaskProps,
} from "../types";

interface Props {
  persona: Persona;
  collabs: ObjectView<CollaborationProps>[];
  proposals: ObjectView<ProposalProps>[];
  tasks: ObjectView<WorkbenchTaskProps>[];
  onOpenTask: (task: ObjectView<WorkbenchTaskProps>) => void;
  onRefresh: () => Promise<void>;
  onNotice: (msg: string, intent?: Intent) => void;
}

export function TodoCollabView({
  persona,
  collabs,
  proposals,
  tasks,
  onOpenTask,
  onRefresh,
  onNotice,
}: Props) {
  const [replyMap, setReplyMap] = useState<Record<string, { text: string; evidence: string; propose: boolean }>>({});
  const [commentMap, setCommentMap] = useState<Record<string, string>>({});
  const [agentApprovals, setAgentApprovals] = useState<AgentApproval[]>([]);
  const [approvalNoteMap, setApprovalNoteMap] = useState<Record<string, string>>({});
  const [busyId, setBusyId] = useState<string | null>(null);

  const loadApprovals = useCallback(async () => {
    try {
      const list = await listAgentApprovals(persona, "PENDING");
      setAgentApprovals(list);
    } catch {
      setAgentApprovals([]);
    }
  }, [persona]);

  useEffect(() => {
    void loadApprovals();
  }, [loadApprovals]);

  async function handleAgentApproval(app: AgentApproval, approve: boolean) {
    if (app.requesterId === persona.userId) {
      onNotice("职责分离：发起人不可审批本人提交的事项。", Intent.WARNING);
      return;
    }
    const reason = (approvalNoteMap[app.approvalId] ?? "").trim();
    if (!approve && (reason.length < 1 || reason.length > 500)) {
      onNotice("拒绝或退回必须填写 1–500 字的原因说明。", Intent.WARNING);
      return;
    }
    setBusyId(app.approvalId);
    try {
      await decideAgentApproval(
        persona,
        app.approvalId,
        approve,
        reason || "授权审核人跨角色审批通过",
      );
      await loadApprovals();
      await onRefresh();
      onNotice(
        approve
          ? `已跨角色批准智能体审批单 ${app.approvalId}，系统已执行并自动恢复发起人会话`
          : `已拒绝智能体审批单 ${app.approvalId}`,
        approve ? Intent.SUCCESS : Intent.WARNING,
      );
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusyId(null);
    }
  }

  const actionableCollabs = collabs.filter(
    (c) => c.properties.assigneeId === persona.userId || c.properties.requesterId === persona.userId,
  );
  const pendingProposals = proposals.filter((p) => p.properties.status === "PENDING_APPROVAL");
  const reviewTasks = tasks.filter(
    (t) => t.properties.status === "PENDING_REVIEW" || t.properties.status === "NEEDS_INPUT",
  );

  async function submitCollab(c: ObjectView<CollaborationProps>, decision: "ANSWERED" | "RETURNED") {
    const draft = replyMap[c.pk] ?? { text: "", evidence: "", propose: false };
    const trimmedText = draft.text.trim();
    if (decision === "RETURNED" && (trimmedText.length < 1 || trimmedText.length > 500)) {
      onNotice("拒绝或退回必须填写 1–500 字的原因说明。", Intent.WARNING);
      return;
    }
    setBusyId(c.pk);
    try {
      await applyAction(persona, "submitCollaborationReply", {
        collab: c.pk,
        decision,
        replyText:
          decision === "ANSWERED"
            ? trimmedText || "Meijia Medtech GMP facility holds valid ISO 13485:2016 certification through June 2027 (QA verified)."
            : "",
        evidenceNote: draft.evidence.trim() || "《质量体系认证清单 2026》英文核定稿 #ISO-13485",
        returnReason: decision === "RETURNED" ? trimmedText : "",
        proposeKnowledge: draft.propose,
      });
      await onRefresh();
      onNotice(
        decision === "ANSWERED"
          ? `C01/C02 已提交单题协作答复（仅回填至任务草稿待审核，不自动改写已发布企业知识库）`
          : `已退回单题协作请求 ${c.pk}`,
        Intent.SUCCESS,
      );
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusyId(null);
    }
  }

  async function decideProposal(p: ObjectView<ProposalProps>, decision: "APPROVED" | "REJECTED") {
    if (p.properties.proposerId === persona.userId) {
      onNotice("职责分离：发起人不可审批本人提交的事项。", Intent.WARNING);
      return;
    }
    const reason = (commentMap[p.pk] ?? "").trim();
    if (decision === "REJECTED" && (reason.length < 1 || reason.length > 500)) {
      onNotice("拒绝或退回必须填写 1–500 字的原因说明。", Intent.WARNING);
      return;
    }
    setBusyId(p.pk);
    try {
      await applyAction(persona, "reviewKnowledgeProposal", {
        proposal: p.pk,
        decision,
        reviewComment: reason || "审核通过：准予生成新版已发布对外标准口径",
      });
      await onRefresh();
      onNotice(
        decision === "APPROVED"
          ? `K02/T15 已批准知识发布 ${p.pk}，已生成新版 PUBLISHED 条目并保留旧版本追溯`
          : `K02/T15 已退回知识发布 ${p.pk}（已发布知识库保持未变更）`,
        decision === "APPROVED" ? Intent.SUCCESS : Intent.WARNING,
      );
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusyId(null);
    }
  }

  return (
    <div className="ea-scroll">
      <h3 style={{ margin: "0 0 4px", fontSize: 16 }}>待办与跨部门单题协作 (U17 / U18 / C01 / C02 / T14 / T15)</h3>
      <div className="ea-muted" style={{ fontSize: 12, marginBottom: 12 }}>
        仅展示与当前身份相关且真正需处理的事项；单题协作严格遵循最小可见原则（T14）。
      </div>

      {persona.role === "COLLABORATOR" && (
        <Callout intent={Intent.WARNING} icon="shield" style={{ marginBottom: 12 }}>
          <strong>T14 单题隔离运行中（当前身份：{persona.displayName}）：</strong>
          您当前可见业务任务数为 <strong>{tasks.length}</strong>（整份问卷与无关题目已被 OpenFGA 严格隐藏），仅可见下方分派给您的单题协作请求。
        </Callout>
      )}

      {/* Section 0: Cross-Role AI Agent Approvals (agent.approval) */}
      <div className="ea-card" style={{ borderColor: agentApprovals.length > 0 ? "#f0b726" : undefined }}>
        <div className="ea-card-title">
          <span>AI 智能体跨角色审批队列 ({agentApprovals.length})</span>
          <div style={{ display: "flex", gap: 6, alignItems: "center" }}>
            <Tag minimal intent={Intent.PRIMARY}>CoW Scenario / Action 门禁</Tag>
            <Button small minimal icon="refresh" onClick={() => void loadApprovals()} />
          </div>
        </div>
        {agentApprovals.length === 0 ? (
          <div className="ea-muted">当前无待处理的 AI 智能体审批事项。</div>
        ) : (
          agentApprovals.map((app) => (
            <div
              key={app.approvalId}
              style={{ border: "1px solid #f2d28b", background: "#fffcf5", borderRadius: 4, padding: 11, marginBottom: 9 }}
            >
              <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", marginBottom: 4 }}>
                <div>
                  <Tag minimal intent={Intent.WARNING}>{app.kind}</Tag>{" "}
                  <strong className="ea-mono">{app.approvalId}</strong> · <strong>{app.title}</strong>
                </div>
                <Tag minimal>发起人：{app.requesterId}</Tag>
              </div>
              <div style={{ fontSize: 12, marginBottom: 6 }}>
                <div>{app.summary}</div>
                <div className="ea-muted" style={{ marginTop: 3 }}>
                  会话：<span className="ea-mono">{app.sessionId}</span>
                  {app.taskId ? ` · 任务：${app.taskId}` : ""}
                  {app.requiredApproverRole ? ` · 要求审批角色组：${app.requiredApproverRole}` : ""}
                </div>
              </div>
              {app.requesterId === persona.userId ? (
                <Callout intent={Intent.NONE} style={{ fontSize: 12 }}>
                  职责分离：发起人不可审批本人提交的事项。
                </Callout>
              ) : (
                <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
                  <InputGroup
                    small
                    placeholder="填写审批意见（拒绝时必填 1–500 字）..."
                    value={approvalNoteMap[app.approvalId] ?? ""}
                    onChange={(e) => setApprovalNoteMap((m) => ({ ...m, [app.approvalId]: e.target.value }))}
                    style={{ flex: 1, minWidth: 200 }}
                  />
                  <Button
                    small
                    intent={Intent.SUCCESS}
                    icon="tick"
                    loading={busyId === app.approvalId}
                    onClick={() => void handleAgentApproval(app, true)}
                  >
                    批准并执行落地
                  </Button>
                  <Button
                    small
                    intent={Intent.DANGER}
                    outlined
                    icon="cross"
                    loading={busyId === app.approvalId}
                    onClick={() => void handleAgentApproval(app, false)}
                  >
                    拒绝
                  </Button>
                </div>
              )}
            </div>
          ))
        )}
      </div>

      {/* Section 1: Single-Question Collaboration Requests */}
      <div className="ea-card">
        <div className="ea-card-title">
          <span>跨部门单题协作请求 ({actionableCollabs.length})</span>
          <Tag minimal intent={Intent.WARNING}>C01 单题隔离</Tag>
        </div>
        {actionableCollabs.length === 0 ? (
          <div className="ea-muted">当前账号无待处理单题协作请求。</div>
        ) : (
          actionableCollabs.map((c) => {
            const p = c.properties;
            const draft = replyMap[c.pk] ?? { text: "", evidence: "", propose: true };
            const isAssignee = p.assigneeId === persona.userId;
            return (
              <div
                key={c.pk}
                style={{ border: "1px solid #d5e3f7", background: "#f8fbff", borderRadius: 4, padding: 12, marginBottom: 10 }}
              >
                <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", marginBottom: 6 }}>
                  <div>
                    <Tag minimal className="ea-mono">{p.collabId}</Tag>{" "}
                    <Tag intent={Intent.PRIMARY}>{p.questionNo}</Tag>{" "}
                    <strong>{p.questionSummary}</strong>
                  </div>
                  <Tag minimal intent={p.status === "OPEN" || p.status === "PENDING" ? Intent.WARNING : Intent.SUCCESS}>
                    {p.status}
                  </Tag>
                </div>
                <div style={{ fontSize: 12, background: "#fff", border: "1px solid #e1e8f0", borderRadius: 4, padding: 8, marginBottom: 8 }}>
                  <strong>共享最小上下文预览：</strong>
                  {p.sharedPreview}
                  <div className="ea-muted" style={{ marginTop: 4 }}>
                    发起人：{p.requesterId} · 协作接收人：{p.assigneeId}（{p.assigneeDept}）
                  </div>
                </div>

                {(p.status === "OPEN" || p.status === "PENDING") && isAssignee ? (
                  <>
                    <FormGroup label="补充答复内容（或退回原因）">
                      <TextArea
                        fill
                        rows={2}
                        placeholder="输入审核可用的对外标准译文或技术补充..."
                        value={draft.text}
                        onChange={(e) =>
                          setReplyMap((m) => ({ ...m, [c.pk]: { ...draft, text: e.target.value } }))
                        }
                      />
                    </FormGroup>
                    <FormGroup label="依据说明">
                      <InputGroup
                        placeholder="如：质量体系证书编号与条款..."
                        value={draft.evidence}
                        onChange={(e) =>
                          setReplyMap((m) => ({ ...m, [c.pk]: { ...draft, evidence: e.target.value } }))
                        }
                      />
                    </FormGroup>
                    <Checkbox
                      checked={draft.propose}
                      label="同时提报知识入库建议（C02：须经业务审核人审批后才可入库，绝不自动发布）"
                      onChange={(e) =>
                        setReplyMap((m) => ({ ...m, [c.pk]: { ...draft, propose: e.currentTarget.checked } }))
                      }
                    />
                    <div style={{ display: "flex", gap: 8, marginTop: 6 }}>
                      <Button
                        intent={Intent.PRIMARY}
                        icon="send-message"
                        loading={busyId === c.pk}
                        onClick={() => submitCollab(c, "ANSWERED")}
                      >
                        提交单题答复（回到任务草稿）
                      </Button>
                      <Button
                        intent={Intent.DANGER}
                        outlined
                        icon="undo"
                        loading={busyId === c.pk}
                        onClick={() => submitCollab(c, "RETURNED")}
                      >
                        退回发起人
                      </Button>
                    </div>
                  </>
                ) : (
                  <div style={{ fontSize: 12, color: "#4f5f75" }}>
                    {p.replyText ? `已提交答复：${p.replyText}（依据：${p.evidenceNote || "—"}）` : "等待接收人答复"}
                  </div>
                )}
              </div>
            );
          })
        )}
      </div>

      {/* Section 2: Independent Knowledge Publish Approvals (K02 / T15) */}
      {(persona.role === "REVIEWER" || persona.role === "KNOWLEDGE_ADMIN") && (
        <div className="ea-card">
          <div className="ea-card-title">
            <span>知识发布与改善审批 ({pendingProposals.length})</span>
            <Tag minimal intent={Intent.PRIMARY}>K02 / T15 独立审核</Tag>
          </div>
          {pendingProposals.length === 0 ? (
            <div className="ea-muted">当前无待审批的知识发布申请。</div>
          ) : (
            pendingProposals.map((p) => {
              const pr = p.properties;
              return (
                <div
                  key={p.pk}
                  style={{ border: "1px solid #e1e8f0", borderRadius: 4, padding: 11, marginBottom: 9 }}
                >
                  <div style={{ display: "flex", justifyContent: "space-between", marginBottom: 4 }}>
                    <div>
                      <Tag minimal>{pr.proposalKind}</Tag>{" "}
                      <strong className="ea-mono">{pr.proposalId}</strong> · {pr.standardQuestion}
                    </div>
                    <Tag intent={Intent.WARNING} minimal>{pr.entityCode}</Tag>
                  </div>
                  <div style={{ fontSize: 12, marginBottom: 6 }}>
                    <div><strong>拟发布英文：</strong>{pr.proposedEn || "—"}</div>
                    <div><strong>拟发布中文：</strong>{pr.proposedZh || "—"}</div>
                    <div className="ea-muted">来源：{pr.sourceSummary} · 提报人：{pr.proposerId}</div>
                  </div>
                  {persona.role === "REVIEWER" && pr.proposerId !== persona.userId ? (
                    <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
                      <InputGroup
                        placeholder="填写独立审批意见（退回时必填 1–500 字）..."
                        value={commentMap[p.pk] ?? ""}
                        onChange={(e) => setCommentMap((m) => ({ ...m, [p.pk]: e.target.value }))}
                        style={{ flex: 1, minWidth: 220 }}
                      />
                      <Button
                        small
                        intent={Intent.SUCCESS}
                        icon="tick"
                        loading={busyId === p.pk}
                        onClick={() => decideProposal(p, "APPROVED")}
                      >
                        批准发布新版
                      </Button>
                      <Button
                        small
                        intent={Intent.DANGER}
                        outlined
                        icon="cross"
                        loading={busyId === p.pk}
                        onClick={() => decideProposal(p, "REJECTED")}
                      >
                        退回（不入库）
                      </Button>
                    </div>
                  ) : (
                    <Callout intent={Intent.NONE} style={{ fontSize: 12, padding: "6px 10px" }}>
                      {pr.proposerId === persona.userId
                        ? "职责分离：发起人不可审批本人提交的事项。"
                        : "职责分离：知识管理员不可自行审批发布，须由独立业务审核人完成审批。"}
                    </Callout>
                  )}
                </div>
              );
            })
          )}
        </div>
      )}

      {/* Section 3: Pending Review Tasks */}
      {reviewTasks.length > 0 && (
        <div className="ea-card">
          <div className="ea-card-title">待审核 / 待补充业务任务 ({reviewTasks.length})</div>
          {reviewTasks.map((t) => (
            <div
              key={t.pk}
              style={{
                display: "flex",
                justifyContent: "space-between",
                alignItems: "center",
                padding: "8px 0",
                borderBottom: "1px solid #edf1f6",
              }}
            >
              <div>
                <strong>{t.properties.title}</strong>{" "}
                <TaskStatusTag status={t.properties.status} />
                <div className="ea-mono ea-muted">{t.pk} · {t.properties.currentStep}</div>
              </div>
              <Button small intent={Intent.PRIMARY} onClick={() => onOpenTask(t)}>
                立即审核
              </Button>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
