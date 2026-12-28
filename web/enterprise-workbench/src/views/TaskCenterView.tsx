import { useState } from "react";
import { Button, Callout, Drawer, HTMLTable, InputGroup, Intent, Tag } from "../components/LedgerPrimitives";
import { applyAction } from "../api";
import { DataLevelTag, TaskStatusTag } from "../components/StatusTags";
import type { ObjectView, Persona, WorkbenchTaskProps } from "../types";

interface Props {
  persona: Persona;
  tasks: ObjectView<WorkbenchTaskProps>[];
  runs: ObjectView<Record<string, unknown>>[];
  onOpenTask: (task: ObjectView<WorkbenchTaskProps>) => void;
  onRefresh: () => Promise<void>;
  onNotice: (msg: string, intent?: Intent) => void;
}

const STATUSES = ["ALL", "DRAFT", "QUEUED", "RUNNING", "NEEDS_INPUT", "PENDING_REVIEW", "COMPLETED", "FAILED", "CANCELLED"];

export function TaskCenterView({ persona, tasks, runs, onOpenTask, onRefresh, onNotice }: Props) {
  const [statusFilter, setStatusFilter] = useState("ALL");
  const [search, setSearch] = useState("");
  const [detailTask, setDetailTask] = useState<ObjectView<WorkbenchTaskProps> | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);

  const filtered = tasks.filter((t) => {
    const p = t.properties;
    if (statusFilter !== "ALL" && p.status !== statusFilter) return false;
    if (search.trim()) {
      const q = search.toLowerCase();
      return (
        p.title.toLowerCase().includes(q) ||
        p.taskId.toLowerCase().includes(q) ||
        (p.period ?? "").toLowerCase().includes(q)
      );
    }
    return true;
  });

  async function handleCopy(task: ObjectView<WorkbenchTaskProps>) {
    setBusyId(task.pk);
    try {
      const res = await applyAction(persona, "copyWorkbenchTask", {
        sourceTask: task.pk,
        newTitle: `${task.properties.title}（复制配置）`,
        newPeriod: "2026-12",
      });
      const created = ((res.edits as { created?: Array<{ type: string; pk: string }> })?.created ?? []).find(
        (c) => c.type === "WorkbenchTask",
      );
      await onRefresh();
      onNotice(
        `T09 复制配置成功：新任务 ${created?.pk ?? ""} 仅继承规则/模板/知识库配置，未复制源文件与旧签字。`,
        Intent.SUCCESS,
      );
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusyId(null);
    }
  }

  async function handleStateOp(task: ObjectView<WorkbenchTaskProps>, operation: string) {
    setBusyId(task.pk);
    try {
      await applyAction(persona, "transitionTaskState", {
        task: task.pk,
        operation,
        stepName: operation === "RETRY" ? "沿用原任务号重跑（保留运行记录与成本累计）" : "",
        failureReason: operation === "MARK_FAILED" ? "演练故障：上游表格解析超时" : "",
        recoveryHint: operation === "MARK_FAILED" ? "请检查工作表列头后点击重试，保留原任务号" : "",
      });
      await onRefresh();
      onNotice(`已对任务 ${task.pk} 执行 ${operation}`, Intent.PRIMARY);
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusyId(null);
    }
  }

  async function handleRetentionCleanup(task: ObjectView<WorkbenchTaskProps>) {
    setBusyId(task.pk);
    try {
      await applyAction(persona, "runRetentionCleanup", {
        task: task.pk,
        note: "D03/T20：保留期届满，已清理临时上传源文件引用并保留审计记录与任务成本",
      });
      await onRefresh();
      onNotice(`T20 已执行保留期清理：${task.pk} 临时源文件引用已清除，审计轨迹完整保留`, Intent.WARNING);
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusyId(null);
    }
  }

  const detailRuns = detailTask
    ? runs.filter((r) => String(r.properties.taskId) === detailTask.pk)
    : [];

  return (
    <div className="ea-scroll">
      <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 10, marginBottom: 10 }}>
        <div>
          <h3 style={{ margin: 0, fontSize: 16 }}>任务中心 (U12 / U13 / T09 / T20)</h3>
          <div className="ea-muted" style={{ fontSize: 12 }}>
            8 态统一任务生命周期管理；重试保留原任务号，复制仅继承配置，取消不被迟到回写覆盖。
          </div>
        </div>
        <InputGroup
          leftIcon="search"
          placeholder="搜索任务号 / 标题 / 期间..."
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          style={{ width: 240 }}
        />
      </div>

      <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginBottom: 10 }}>
        {STATUSES.map((st) => (
          <Button
            key={st}
            small
            active={statusFilter === st}
            intent={statusFilter === st ? Intent.PRIMARY : Intent.NONE}
            onClick={() => setStatusFilter(st)}
          >
            {st === "ALL" ? `全部 (${tasks.length})` : st}
          </Button>
        ))}
      </div>

      {filtered.length === 0 ? (
        <Callout intent={Intent.NONE} icon="info-sign">
          当前筛选条件与账号权限下无可见任务。（{persona.displayName}：{persona.summary}）
        </Callout>
      ) : (
        <div className="ea-table-wrap">
          <HTMLTable compact striped>
            <thead>
              <tr>
                <th>任务编号 / 标题</th>
                <th>应用类型</th>
                <th>状态</th>
                <th>密级 / 主体 / 期间</th>
                <th>归属 / 审核人</th>
                <th>运行与成本 (A13)</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((t) => {
                const p = t.properties;
                return (
                  <tr key={t.pk}>
                    <td>
                      <div style={{ fontWeight: 600 }}>{p.title}</div>
                      <div className="ea-mono ea-muted">
                        {p.taskId} · 版本 rev.{p.revisionNumber ?? 1}
                        {p.attachmentExpired && (
                          <>
                            {" "}
                            <Tag minimal intent={Intent.WARNING}>
                              源文件已按保留期清理 (T20)
                            </Tag>
                          </>
                        )}
                      </div>
                      <div style={{ fontSize: 11.5, color: "#4f5f75", marginTop: 2 }}>{p.currentStep}</div>
                    </td>
                    <td>
                      <Tag minimal intent={p.taskType === "FINANCE_RECON" ? Intent.PRIMARY : Intent.SUCCESS}>
                        {p.taskType === "FINANCE_RECON" ? "财务核对" : "客户问卷"}
                      </Tag>
                    </td>
                    <td>
                      <TaskStatusTag status={p.status} />
                    </td>
                    <td>
                      <DataLevelTag level={p.dataClassification} />
                      <div className="ea-mono ea-muted" style={{ marginTop: 2 }}>
                        {p.entityCode || "—"} / {p.period || "—"}
                      </div>
                    </td>
                    <td className="ea-mono">
                      <div>经办：{p.ownerId}</div>
                      <div>审核：{p.reviewerId || "—"}</div>
                    </td>
                    <td className="ea-mono">
                      <div>运行 {p.costSummary?.runCount ?? 1} 次（重试 {p.costSummary?.retryCount ?? 0}）</div>
                      <div>¥{Number(p.costSummary?.totalCostCny ?? 0).toFixed(2)}</div>
                    </td>
                    <td>
                      <div style={{ display: "flex", gap: 4, flexWrap: "wrap" }}>
                        <Button small intent={Intent.PRIMARY} onClick={() => onOpenTask(t)}>
                          打开工作区
                        </Button>
                        <Button small minimal icon="history" onClick={() => setDetailTask(t)}>
                          详情/日志
                        </Button>
                        <Button small minimal loading={busyId === t.pk} onClick={() => handleCopy(t)}>
                          复制配置
                        </Button>
                        {p.status !== "COMPLETED" && p.status !== "CANCELLED" && (
                          <Button small minimal loading={busyId === t.pk} onClick={() => handleStateOp(t, "RETRY")}>
                            重试
                          </Button>
                        )}
                        {p.taskId === "TASK-FIN-EXPIRED" && !p.attachmentExpired && (
                          <Button
                            small
                            intent={Intent.WARNING}
                            loading={busyId === t.pk}
                            onClick={() => handleRetentionCleanup(t)}
                          >
                            保留期清理
                          </Button>
                        )}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </HTMLTable>
        </div>
      )}

      <Drawer
        isOpen={Boolean(detailTask)}
        onClose={() => setDetailTask(null)}
        title={detailTask ? `${detailTask.properties.taskId} · 任务详情、运行历史与透明日志 (U13 / D02)` : ""}
        size="540px"
      >
        {detailTask && (
          <div style={{ padding: 16, overflowY: "auto" }}>
            <div style={{ marginBottom: 10, display: "flex", gap: 6, flexWrap: "wrap" }}>
              <TaskStatusTag status={detailTask.properties.status} />
              <DataLevelTag level={detailTask.properties.dataClassification} />
              <Tag minimal>规则/模板版本：v{detailTask.properties.ruleVersion || detailTask.properties.templateVersion || 1}</Tag>
              {detailTask.properties.lockedBy && (
                <Tag intent={Intent.SUCCESS}>已锁定 · 确认人 {detailTask.properties.lockedBy}</Tag>
              )}
            </div>
            <div className="ea-card">
              <div className="ea-card-title">任务范围与环境声明 (D02)</div>
              <div style={{ fontSize: 12, lineHeight: 1.6 }}>
                <div>覆盖范围：{detailTask.properties.scopeSummary?.workshops || "—"}</div>
                <div>缺失文件：{detailTask.properties.scopeSummary?.missingFiles || "无"}</div>
                <div>推理环境：{detailTask.properties.scopeSummary?.environmentNote || "企业内网隔离环境"}</div>
                <div>是否发生外部调用：{detailTask.properties.scopeSummary?.externalCallUsed ? "是（已批准）" : "否（纯内网）"}</div>
                <div>保留到期日：{detailTask.properties.retentionExpiresAt || "—"}</div>
                {detailTask.properties.attachmentExpired && (
                  <Callout intent={Intent.WARNING} style={{ marginTop: 6 }}>
                    D03 溯源提示：该任务临时上传源文件已超过保留期并完成清理，当前仅保留审计记录、交付版本与历史成本。
                  </Callout>
                )}
              </div>
            </div>

            <div className="ea-card">
              <div className="ea-card-title">
                <span>运行批次与任务级透明记录 ({detailRuns.length})</span>
                <div style={{ display: "flex", gap: 6 }}>
                  {detailTask.properties.status !== "CANCELLED" && detailTask.properties.status !== "COMPLETED" && (
                    <Button small intent={Intent.DANGER} minimal onClick={() => handleStateOp(detailTask, "CANCEL")}>
                      取消任务
                    </Button>
                  )}
                </div>
              </div>
              {detailRuns.length === 0 ? (
                <div className="ea-muted">暂无运行批次记录</div>
              ) : (
                detailRuns.map((r) => {
                  const rp = r.properties;
                  const tl = (rp.transparencyLog as Record<string, string>) || {};
                  return (
                    <div
                      key={r.pk}
                      style={{ border: "1px solid #e1e8f0", borderRadius: 4, padding: 9, marginBottom: 8, fontSize: 12 }}
                    >
                      <div style={{ display: "flex", justifyContent: "space-between", fontWeight: 600 }}>
                        <span className="ea-mono">
                          #{String(rp.runNumber)} · {String(rp.runId)} ({String(rp.triggerKind)})
                        </span>
                        <Tag minimal intent={rp.status === "SUCCEEDED" ? Intent.SUCCESS : Intent.DANGER}>
                          {String(rp.status)} · ¥{Number(rp.costCny ?? 0).toFixed(2)}
                        </Tag>
                      </div>
                      <div style={{ marginTop: 4, color: "#4f5f75" }}>
                        <div>读取文件：{tl.filesRead || "—"}</div>
                        <div>检索范围：{tl.searchScope || "—"}</div>
                        <div>引用条目：{tl.citedEntries || "—"}</div>
                        <div>外发字段与环境：{tl.modelFields || "无"} / {tl.serviceEnv || "企业内网"}</div>
                      </div>
                    </div>
                  );
                })
              )}
            </div>
          </div>
        )}
      </Drawer>
    </div>
  );
}
