import { Suspense, lazy, useState } from "react";
import { useTranslation } from "react-i18next";
import { mergeBranch, type SessionConfig } from "../api";
import { Spinner } from "../design-system";
import type { CompiledOntology } from "../types";
import {
  ChecklistPanel,
  CriticalConfirmPage,
  ModernButton,
  NoticeBanner,
  useModernToast,
} from "../primitives";

const ModelStudioView = lazy(() =>
  import("../modules/ModelStudioView").then((m) => ({ default: m.ModelStudioView })),
);

export interface BranchGovernanceWorkspaceProps {
  session: SessionConfig;
  ontology: CompiledOntology;
  onOntologyUpdated: () => void;
  onSwitchGlobalBranch: (branch: string) => void;
}

export function BranchGovernanceWorkspace({
  session,
  ontology,
  onOntologyUpdated,
  onSwitchGlobalBranch,
}: BranchGovernanceWorkspaceProps) {
  const { i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");
  const { pushToast } = useModernToast();

  const [destructiveConfirmOpen, setDestructiveConfirmOpen] = useState(false);
  const [merging, setMerging] = useState(false);
  const [mergeError, setMergeError] = useState("");

  const activeBranch = session.branch || "main";
  const isMain = activeBranch === "main";

  if (destructiveConfirmOpen && !isMain) {
    return (
      <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="destructive-merge-confirm-page">
        <CriticalConfirmPage
          title={
            isEn
              ? `Confirm Destructive Merge: ${activeBranch} → main`
              : `确认破坏性合并：${activeBranch} → main`
          }
          impactSummary={
            <div className="flex flex-col gap-2">
              <div>
                {isEn
                  ? "This merge will apply breaking schema changes directly onto production main and invalidate incompatible sandboxes."
                  : "本次合并将把破坏性结构变更直接发布到生产主干，可能导致现有下游查询或沙箱失效。"}
              </div>
              <ChecklistPanel
                items={[
                  { id: "compile", label: isEn ? "Schema compilation & validation" : "编译校验", status: "pass" },
                  { id: "breaking", label: isEn ? "Breaking schema impact" : "破坏性影响面确认", status: "confirm" },
                ]}
              />
              {mergeError && <NoticeBanner tone="danger">{mergeError}</NoticeBanner>}
            </div>
          }
          expectedTargetId={activeBranch}
          targetIdLabel={isEn ? `Type branch name "${activeBranch}" to confirm` : `输入分支名称 ${activeBranch} 以确认`}
          minJustificationLength={8}
          justificationLabel={isEn ? "Merge Justification (min 8 chars)" : "破坏性合并事由（至少 8 个字符）"}
          confirmLabel={isEn ? "Confirm Destructive Merge" : "确认执行破坏性合并"}
          cancelLabel={isEn ? "Cancel" : "取消"}
          busy={merging}
          onCancel={() => {
            setDestructiveConfirmOpen(false);
            setMergeError("");
          }}
          onConfirm={async () => {
            setMerging(true);
            setMergeError("");
            try {
              await mergeBranch(session, activeBranch);
              pushToast(isEn ? "Branch merged to main" : "分支已合并到主干", { tone: "success" });
              setDestructiveConfirmOpen(false);
              onSwitchGlobalBranch("main");
              onOntologyUpdated();
            } catch (e) {
              setMergeError((e as Error).message || "Merge failed");
            } finally {
              setMerging(false);
            }
          }}
        />
      </div>
    );
  }

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="branch-governance-workspace">
      <div
        className="h-14 px-5 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <div className="flex items-center gap-3 min-w-0">
          <h1 className="text-[20px] leading-[28px] font-semibold m-0 truncate">
            {isEn ? "Branches & Proposals" : "分支与提案"}
          </h1>
          <span className="text-[12px] er-mono" style={{ color: "var(--er-text-3)" }}>
            {activeBranch}
          </span>
        </div>
        {!isMain && (
          <ModernButton
            size="sm"
            variant="danger"
            onPress={() => setDestructiveConfirmOpen(true)}
            data-testid="open-destructive-merge-btn"
          >
            {isEn ? "Destructive Merge Review" : "破坏性合并确认"}
          </ModernButton>
        )}
      </div>

      {isMain && (
        <div className="px-5 pt-3 shrink-0">
          <NoticeBanner tone="neutral" data-testid="main-branch-readonly-notice">
            {isEn
              ? "Production main is read-only for schema edits. Create or switch to a working branch to edit and submit a proposal."
              : "生产主干模型只读。所有建模改动需在工作分支上保存，并通过变更提案审核后合并生效。"}
          </NoticeBanner>
        </div>
      )}

      <div className="flex-1 min-h-0 overflow-y-auto p-5">
        <Suspense
          fallback={
            <div className="flex-1 flex items-center justify-center p-8">
              <Spinner label={isEn ? "Loading studio..." : "正在加载分支与提案工作台..."} />
            </div>
          }
        >
          <ModelStudioView
            ontology={ontology}
            session={session}
            onOntologyUpdated={onOntologyUpdated}
            onSwitchGlobalBranch={onSwitchGlobalBranch}
          />
        </Suspense>
      </div>
    </div>
  );
}
