import { Suspense, lazy, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  eraseIAMUser,
  eraseOntologyObject,
  purgeCompassProject,
  type SessionConfig,
} from "../api";
import { Spinner } from "../design-system";
import type { CompiledOntology, OntologySummary } from "../types";
import {
  ConfirmDialog,
  CriticalConfirmPage,
  ModernButton,
  NoticeBanner,
  TextField,
  useModernToast,
} from "../primitives";

const IamConsoleView = lazy(() =>
  import("../modules/IamConsoleView").then((m) => ({ default: m.IamConsoleView })),
);
const ComplianceGovernanceView = lazy(() =>
  import("../modules/ComplianceGovernanceView").then((m) => ({ default: m.ComplianceGovernanceView })),
);
const PlatformMonitorView = lazy(() =>
  import("../modules/PlatformMonitorView").then((m) => ({ default: m.PlatformMonitorView })),
);

export interface GovernanceOpsWorkspaceProps {
  mode: "iam-console" | "compliance-governance" | "platform-monitor";
  session: SessionConfig;
  ontology: CompiledOntology | null;
  ontologies: OntologySummary[];
}

export function validateSiemWebhookUrl(rawUrl: string): string | null {
  try {
    const parsed = new URL(rawUrl);
    if (parsed.username || parsed.password) {
      return "Webhook 地址中不能包含用户名或密码，请通过密钥引用配置 Basic 鉴权。";
    }
    return null;
  } catch {
    return "请输入合法的 HTTPS/HTTP 地址。";
  }
}

export function GovernanceOpsWorkspace({
  mode,
  session,
  ontology,
  ontologies,
}: GovernanceOpsWorkspaceProps) {
  const { i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");
  const { pushToast } = useModernToast();

  // Standalone 720px CriticalConfirmPage states for erasure & tenant offboarding
  const [criticalFlow, setCriticalFlow] = useState<
    | null
    | { kind: "erase-user"; targetId: string }
    | { kind: "erase-object"; ontology: string; objectType: string; pk: string }
    | { kind: "offboard-tenant"; orgId: string }
  >(null);
  const [criticalInput, setCriticalInput] = useState("");
  const [criticalType, setCriticalType] = useState("");
  const [criticalBusy, setCriticalBusy] = useState(false);
  const [criticalErr, setCriticalErr] = useState("");

  // Compass Trash purge danger dialog
  const [trashPurgeOpen, setTrashPurgeOpen] = useState(false);
  const [trashProjectId, setTrashProjectId] = useState("");
  const [trashJust, setTrashJust] = useState("");
  const [trashBusy, setTrashBusy] = useState(false);

  const title =
    mode === "iam-console"
      ? isEn
        ? "Identity & Access"
        : "身份与权限"
      : mode === "compliance-governance"
        ? isEn
          ? "Compliance & Security"
          : "合规与安全"
        : isEn
          ? "Platform Monitor"
          : "平台监控";

  if (criticalFlow) {
    const expectedId =
      criticalFlow.kind === "erase-user"
        ? criticalFlow.targetId
        : criticalFlow.kind === "erase-object"
          ? criticalFlow.pk
          : criticalFlow.orgId;

    const isSelfErase =
      criticalFlow.kind === "erase-user" &&
      criticalFlow.targetId.trim().toLowerCase() === session.actor.trim().toLowerCase();

    return (
      <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="governance-critical-confirm-page">
        <CriticalConfirmPage
          title={
            criticalFlow.kind === "erase-user"
              ? isEn
                ? `Controlled User Erasure: ${expectedId}`
                : `用户数据受控擦除：${expectedId}`
              : criticalFlow.kind === "erase-object"
                ? isEn
                  ? `Controlled Object Erasure: ${criticalFlow.objectType}/${expectedId}`
                  : `对象数据受控擦除：${criticalFlow.objectType}/${expectedId}`
                : isEn
                  ? `Tenant Offboarding: ${expectedId}`
                  : `租户清退确认：${expectedId}`
          }
          impactSummary={
            <div className="flex flex-col gap-1.5">
              <div>
                {criticalFlow.kind === "offboard-tenant"
                  ? isEn
                    ? "Freezes the tenant and deletes organization snapshots, merge ledger, actions, approvals, boards, reports, media, memories, and traces (retaining legal audit receipts and shared ontologies)."
                    : "将先冻结租户并清理历史快照、合并账本、动作与审批、看板、活文档、文档集、领域记忆与追踪数据（依法保留合规审计回执与跨组织共享本体）。"
                  : isEn
                    ? "Permanently erases target records, merge-ledger attributes, bound domain memories, agent sessions/traces, writeback dead-letters, and quarantined rows."
                    : "将永久擦除目标记录、合并账本属性、绑定记忆、智能体会话与追踪、写回死信及隔离行，不可恢复。"}
              </div>
              {isSelfErase && (
                <NoticeBanner tone="danger" data-testid="self-erasure-blocked-banner">
                  {isEn ? "You cannot erase your own signed-in account." : "不能擦除当前登录的本人账号。"}
                </NoticeBanner>
              )}
              {criticalErr && <NoticeBanner tone="danger">{criticalErr}</NoticeBanner>}
            </div>
          }
          expectedTargetId={expectedId}
          minJustificationLength={12}
          justificationLabel={isEn ? "Compliance Justification (min 12 chars)" : "合规事由（至少 12 个字符）"}
          confirmLabel={
            criticalFlow.kind === "offboard-tenant"
              ? isEn
                ? "Confirm Tenant Offboarding"
                : "确认执行租户清退"
              : isEn
                ? "Confirm Controlled Erasure"
                : "确认执行受控擦除"
          }
          cancelLabel={isEn ? "Cancel" : "取消"}
          busy={criticalBusy || isSelfErase}
          onCancel={() => {
            setCriticalFlow(null);
            setCriticalErr("");
          }}
          onConfirm={async ({ justification }) => {
            if (isSelfErase) return;
            setCriticalBusy(true);
            setCriticalErr("");
            try {
              if (criticalFlow.kind === "erase-user") {
                await eraseIAMUser(session, criticalFlow.targetId, justification);
              } else if (criticalFlow.kind === "erase-object") {
                await eraseOntologyObject(
                  session,
                  criticalFlow.ontology,
                  criticalFlow.objectType,
                  criticalFlow.pk,
                  justification,
                );
              }
              pushToast(isEn ? "Controlled erasure receipt recorded" : "受控擦除已执行并生成回执", {
                tone: "success",
              });
              setCriticalFlow(null);
            } catch (e) {
              setCriticalErr((e as Error).message || "Operation failed");
            } finally {
              setCriticalBusy(false);
            }
          }}
        />
      </div>
    );
  }

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid={`governance-workspace-${mode}`}>
      <div
        className="h-14 px-5 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <h1 className="text-[20px] leading-[28px] font-semibold m-0">{title}</h1>

        {mode === "compliance-governance" && (
          <div className="flex items-center gap-2">
            <input
              type="text"
              value={criticalInput}
              onChange={(e) => setCriticalInput(e.target.value)}
              placeholder={isEn ? "User / Object / Org ID" : "输入用户 / 对象 / 租户编号"}
              data-testid="critical-target-id-input"
              className="h-8 px-2.5 rounded-[4px] border text-[12px] er-mono w-[180px]"
              style={{
                background: "var(--er-canvas)",
                borderColor: "var(--er-control)",
                color: "var(--er-text)",
              }}
            />
            <ModernButton
              size="sm"
              variant="danger"
              isDisabled={!criticalInput.trim()}
              onPress={() => setCriticalFlow({ kind: "erase-user", targetId: criticalInput.trim() })}
              data-testid="open-erase-user-page-btn"
            >
              {isEn ? "Erase User" : "擦除用户"}
            </ModernButton>
            <ModernButton
              size="sm"
              variant="danger"
              isDisabled={!criticalInput.trim()}
              onPress={() =>
                setCriticalFlow({
                  kind: "erase-object",
                  ontology: session.ontology,
                  objectType: criticalType || "SupplyOrder",
                  pk: criticalInput.trim(),
                })
              }
              data-testid="open-erase-object-page-btn"
            >
              {isEn ? "Erase Object" : "擦除对象"}
            </ModernButton>
            <ModernButton
              size="sm"
              variant="secondary"
              onPress={() => setTrashPurgeOpen(true)}
              data-testid="open-trash-purge-dialog-btn"
            >
              {isEn ? "Purge Trash" : "清除回收站"}
            </ModernButton>
          </div>
        )}
      </div>

      <div className="flex-1 min-h-0 overflow-y-auto">
        <Suspense
          fallback={
            <div className="flex-1 flex items-center justify-center p-8">
              <Spinner label={isEn ? "Loading governance module..." : "正在加载治理模块..."} />
            </div>
          }
        >
          {mode === "iam-console" && <IamConsoleView session={session} ontology={ontology} />}
          {mode === "compliance-governance" && (
            <ComplianceGovernanceView session={session} ontology={ontology} ontologies={ontologies} />
          )}
          {mode === "platform-monitor" && ontology && (
            <PlatformMonitorView ontology={ontology} session={session} />
          )}
        </Suspense>
      </div>

      <ConfirmDialog
        open={trashPurgeOpen}
        onClose={() => setTrashPurgeOpen(false)}
        tone="danger"
        busy={trashBusy}
        confirmDisabled={!trashProjectId.trim() || trashJust.trim().length < 6}
        title={isEn ? "Purge Project Folder Trash" : "清除回收站归类记录"}
        description={
          isEn
            ? "Purging trash removes deleted folder classifications permanently without deleting underlying resources."
            : "清除回收站只移除文件夹归类记录，不会删除底层本体或业务资源；清除后受该文件夹标记保护的资源将失去对应标记限制。"
        }
        confirmLabel={isEn ? "Confirm Purge" : "确认清除回收站"}
        cancelLabel={isEn ? "Cancel" : "取消"}
        onConfirm={async () => {
          setTrashBusy(true);
          try {
            await purgeCompassProject(session, trashProjectId.trim(), trashJust.trim());
            pushToast(isEn ? "Trash purged" : "已清除回收站记录", { tone: "success" });
            setTrashPurgeOpen(false);
            setTrashProjectId("");
            setTrashJust("");
            void setCriticalType;
          } catch (e) {
            pushToast((e as Error).message || "Purge failed", { tone: "error" });
          } finally {
            setTrashBusy(false);
          }
        }}
        data-testid="trash-purge-confirm-dialog"
      >
        <div className="flex flex-col gap-3">
          <TextField
            label={isEn ? "Project Folder ID" : "项目文件夹编号"}
            required
            value={trashProjectId}
            onChange={setTrashProjectId}
            data-testid="trash-project-id-input"
          />
          <TextField
            label={isEn ? "Justification (min 6 chars)" : "清除事由（至少 6 个字符）"}
            required
            value={trashJust}
            onChange={setTrashJust}
            data-testid="trash-justification-input"
          />
        </div>
      </ConfirmDialog>
    </div>
  );
}
