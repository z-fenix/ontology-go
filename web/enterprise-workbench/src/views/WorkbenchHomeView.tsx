import { Button, Callout, HTMLTable, Intent, Tag } from "../components/LedgerPrimitives";
import { DataLevelTag, RoleBadge, TaskStatusTag } from "../components/StatusTags";
import type {
  CollaborationProps,
  ObjectView,
  Persona,
  ProposalProps,
  WorkbenchAppProps,
  WorkbenchTaskProps,
} from "../types";

interface Props {
  persona: Persona;
  apps: ObjectView<WorkbenchAppProps>[];
  tasks: ObjectView<WorkbenchTaskProps>[];
  collabs: ObjectView<CollaborationProps>[];
  proposals: ObjectView<ProposalProps>[];
  onNavigate: (tab: string) => void;
  onOpenTask: (task: ObjectView<WorkbenchTaskProps>) => void;
  onStartApp: (appId: string) => void;
}

export function WorkbenchHomeView({
  persona,
  apps,
  tasks,
  collabs,
  proposals,
  onNavigate,
  onOpenTask,
  onStartApp,
}: Props) {
  const pendingReviewTasks = tasks.filter(
    (t) => t.properties.status === "PENDING_REVIEW" || t.properties.status === "NEEDS_INPUT",
  );
  const myPendingCollabs = collabs.filter(
    (c) => c.properties.assigneeId === persona.userId && (c.properties.status === "OPEN" || c.properties.status === "PENDING"),
  );
  const pendingProposals = proposals.filter((p) => p.properties.status === "PENDING_APPROVAL");

  return (
    <div className="ea-scroll">
      <Callout intent={Intent.PRIMARY} icon="shield" style={{ marginBottom: 12 }}>
        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", flexWrap: "wrap", gap: 8 }}>
          <div>
            <strong>{persona.displayName}</strong>（{persona.department}）{" "}
            <RoleBadge role={persona.role} />
            <div style={{ marginTop: 4, fontSize: 12 }}>{persona.summary}</div>
          </div>
          <div style={{ display: "flex", gap: 6 }}>
            <Button small icon="applications" intent={Intent.PRIMARY} onClick={() => onNavigate("apps")}>
              前往应用中心
            </Button>
            <Button small icon="inbox" onClick={() => onNavigate("todo")}>
              查看待办与协作
            </Button>
          </div>
        </div>
      </Callout>

      <div className="ea-kpi-grid">
        <div className="ea-kpi">
          <div className="ea-kpi-label">当前账号可见任务</div>
          <div className="ea-kpi-val">{tasks.length}</div>
          <div className="ea-kpi-sub">OpenFGA 实时行级隔离</div>
        </div>
        <div className="ea-kpi">
          <div className="ea-kpi-label">待审核 / 待补充任务</div>
          <div className="ea-kpi-val" style={{ color: pendingReviewTasks.length > 0 ? "#bf7326" : "#238551" }}>
            {pendingReviewTasks.length}
          </div>
          <div className="ea-kpi-sub">含差异待确认与待补答复</div>
        </div>
        <div className="ea-kpi">
          <div className="ea-kpi-label">指派给我的单题协作</div>
          <div className="ea-kpi-val" style={{ color: myPendingCollabs.length > 0 ? "#1d5bbf" : "#5c687a" }}>
            {myPendingCollabs.length}
          </div>
          <div className="ea-kpi-sub">C01 单题隔离最小可见</div>
        </div>
        <div className="ea-kpi">
          <div className="ea-kpi-label">待审批知识建议</div>
          <div className="ea-kpi-val">{persona.role === "REVIEWER" ? pendingProposals.length : "—"}</div>
          <div className="ea-kpi-sub">K02 独立业务审核人审批</div>
        </div>
      </div>

      <div style={{ display: "grid", gridTemplateColumns: "minmax(0, 1.1fr) minmax(0, 1fr)", gap: 12 }}>
        <div className="ea-card">
          <div className="ea-card-title">
            <span>常用岗位应用与快速发起 (U02 / U03)</span>
            <Button minimal small rightIcon="arrow-right" onClick={() => onNavigate("apps")}>
              全部应用
            </Button>
          </div>
          {apps.map((app) => {
            const p = app.properties;
            const paused = p.status !== "ACTIVE";
            return (
              <div
                key={app.pk}
                style={{
                  border: "1px solid #e1e8f0",
                  borderRadius: 4,
                  padding: 11,
                  marginBottom: 9,
                  background: paused ? "#fafbfc" : "#ffffff",
                }}
              >
                <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8 }}>
                  <div>
                    <strong style={{ fontSize: 13.5 }}>{p.appName}</strong>{" "}
                    <Tag minimal>{p.versionLabel}</Tag>{" "}
                    <DataLevelTag level={p.dataClassification} />{" "}
                    <Tag minimal intent={paused ? Intent.WARNING : Intent.SUCCESS}>
                      {p.status === "ACTIVE" ? "运行中" : "已暂停"}
                    </Tag>
                  </div>
                  <Button
                    small
                    intent={Intent.PRIMARY}
                    disabled={paused || persona.role === "COLLABORATOR"}
                    onClick={() => onStartApp(p.appId)}
                  >
                    发起任务
                  </Button>
                </div>
                <div className="ea-muted" style={{ marginTop: 6, lineHeight: 1.5 }}>
                  {p.description}
                </div>
                <div style={{ marginTop: 6, fontSize: 11.5, color: "#4f5f75" }}>
                  责任部门：{p.ownerDept} · 负责人：{p.ownerName} · 数据策略：{p.dataPolicySummary}
                </div>
              </div>
            );
          })}
          <div style={{ display: "flex", gap: 8, flexWrap: "wrap", marginTop: 6 }}>
            <a className="wb-btn small minimal" style={{ textDecoration: "none" }} href="/wb/api/workbench/samples/inbound.xlsx" download>
              下载真实入库样例 (.xlsx)
            </a>
            <a className="wb-btn small minimal" style={{ textDecoration: "none" }} href="/wb/api/workbench/samples/consumption.xlsx" download>
              下载真实耗用样例 (.xlsx)
            </a>
            <a className="wb-btn small minimal" style={{ textDecoration: "none" }} href="/wb/api/workbench/samples/questionnaire.xlsx" download>
              下载双语问卷样例 (.xlsx)
            </a>
          </div>
        </div>

        <div className="ea-card">
          <div className="ea-card-title">
            <span>最近可访问任务 (U12)</span>
            <Button minimal small rightIcon="arrow-right" onClick={() => onNavigate("tasks")}>
              任务中心
            </Button>
          </div>
          {tasks.length === 0 ? (
            <Callout intent={Intent.NONE} icon="lock">
              <strong>当前身份无可见业务任务</strong>
              <div style={{ marginTop: 4, fontSize: 12 }}>
                {persona.role === "COLLABORATOR"
                  ? "T14 单题隔离生效：协作接收人无法浏览整份问卷或历史任务，请前往「待办与协作」仅处理分派给您的单题。"
                  : persona.role === "SYS_ADMIN"
                    ? "P01 权限隔离生效：系统管理员默认不可查看业务任务正文，请切换右上角「管理后台」执行治理与实时权限检查。"
                    : "当前尚未创建或获授权业务任务，可从左侧应用中心发起。"}
              </div>
            </Callout>
          ) : (
            <HTMLTable compact striped interactive style={{ width: "100%" }}>
              <thead>
                <tr>
                  <th>任务</th>
                  <th>状态</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {tasks.slice(0, 6).map((t) => (
                  <tr key={t.pk}>
                    <td>
                      <div style={{ fontWeight: 600 }}>{t.properties.title}</div>
                      <div className="ea-mono ea-muted">
                        {t.properties.taskId} · {t.properties.period || "—"} · {t.properties.ownerId}
                      </div>
                    </td>
                    <td>
                      <TaskStatusTag status={t.properties.status} />
                    </td>
                    <td>
                      <Button small intent={Intent.PRIMARY} minimal onClick={() => onOpenTask(t)}>
                        进入三栏工作区
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </HTMLTable>
          )}

          {myPendingCollabs.length > 0 && (
            <div style={{ marginTop: 12 }}>
              <div style={{ fontWeight: 600, marginBottom: 6 }}>待我处理的跨部门单题协作 (C01)</div>
              {myPendingCollabs.map((c) => (
                <div
                  key={c.pk}
                  style={{
                    border: "1px solid #d5e3f7",
                    background: "#f4f8ff",
                    borderRadius: 4,
                    padding: 9,
                    display: "flex",
                    justifyContent: "space-between",
                    alignItems: "center",
                  }}
                >
                  <div>
                    <Tag intent={Intent.WARNING} minimal>
                      {c.properties.questionNo}
                    </Tag>{" "}
                    <strong>{c.properties.questionSummary}</strong>
                    <div className="ea-muted" style={{ fontSize: 11.5, marginTop: 3 }}>
                      发起人：{c.properties.requesterId} · 仅共享单题必要上下文
                    </div>
                  </div>
                  <Button small intent={Intent.PRIMARY} onClick={() => onNavigate("todo")}>
                    前往答复
                  </Button>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
