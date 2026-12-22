import { AlertTriangle, CheckCircle2, GitMerge } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { getBranchFiles, resolveBranchConflicts, type SessionConfig } from "../api";
import { Badge, Button, Callout, Modal, Spinner, Textarea, useToast } from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { MergeConflict, SourceFile } from "../types";

export interface ConflictResolverModalProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  branch: string;
  mainVersion: number;
  conflicts: MergeConflict[];
  onResolved: () => void;
}

export function ConflictResolverModal({
  open,
  onClose,
  session,
  branch,
  mainVersion,
  conflicts,
  onResolved,
}: ConflictResolverModalProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [selectedPath, setSelectedPath] = useState<string>("");
  const [branchFiles, setBranchFiles] = useState<SourceFile[]>([]);
  const [resolvedMap, setResolvedMap] = useState<Record<string, string>>({});
  const [touchedMap, setTouchedMap] = useState<Record<string, boolean>>({});
  const [loadingFiles, setLoadingFiles] = useState(false);
  const [submitting, setSubmitting] = useState(false);

  useEffect(() => {
    if (!open || !branch || conflicts.length === 0) return;
    setSelectedPath(conflicts[0]?.path ?? "");
    const initial: Record<string, string> = {};
    const touched: Record<string, boolean> = {};
    for (const c of conflicts) {
      initial[c.path] = c.theirs ?? c.ours ?? c.base ?? "";
      touched[c.path] = false;
    }
    setResolvedMap(initial);
    setTouchedMap(touched);

    setLoadingFiles(true);
    void getBranchFiles(session, branch)
      .then((res) => setBranchFiles(res.files ?? []))
      .catch(() => setBranchFiles([]))
      .finally(() => setLoadingFiles(false));
  }, [open, branch, conflicts, session]);

  const activeConflict = useMemo(
    () => conflicts.find((c) => c.path === selectedPath) ?? conflicts[0] ?? null,
    [conflicts, selectedPath],
  );

  const resolvedCount = useMemo(
    () => conflicts.filter((c) => touchedMap[c.path]).length,
    [conflicts, touchedMap],
  );

  const setResolvedContent = (path: string, content: string) => {
    setResolvedMap((prev) => ({ ...prev, [path]: content }));
    setTouchedMap((prev) => ({ ...prev, [path]: true }));
  };

  const handleSubmit = async () => {
    setSubmitting(true);
    try {
      const mergedByPath = new Map<string, string>();
      for (const f of branchFiles) {
        mergedByPath.set(f.path, f.content);
      }
      for (const c of conflicts) {
        const content = resolvedMap[c.path] ?? "";
        if (content.trim() === "" && (c.ours === undefined || c.theirs === undefined)) {
          mergedByPath.delete(c.path);
        } else {
          mergedByPath.set(c.path, content);
        }
      }
      const nextFiles: SourceFile[] = Array.from(mergedByPath.entries())
        .map(([path, content]) => ({ path, content }))
        .sort((a, b) => a.path.localeCompare(b.path));

      const res = await resolveBranchConflicts(session, branch, mainVersion, nextFiles);
      toast(t("governance.conflictResolvedToast", { version: res.mainVersion || mainVersion }), { tone: "success" });
      onResolved();
      onClose();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t("governance.conflictModalTitle", { branch })}
      width={1080}
      footer={
        <>
          <Button onClick={onClose}>{t("common.cancel")}</Button>
          <Button
            variant="primary"
            icon={<GitMerge size={13} />}
            loading={submitting}
            disabled={loadingFiles || conflicts.length === 0}
            onClick={() => void handleSubmit()}
            data-testid="conflict-resolver-commit-btn"
          >
            {t("governance.conflictConfirmBtn")}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-3" data-testid="conflict-resolver-modal">
        <Callout tone="warning">
          {t("governance.conflictModalSubtitle", { mainVersion })}
        </Callout>

        {loadingFiles ? (
          <div className="py-8 text-center">
            <Spinner />
          </div>
        ) : (
          <div className="grid grid-cols-12 gap-3">
            {/* Conflict file list */}
            <div className="col-span-12 md:col-span-3 flex flex-col gap-1.5">
              <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-muted)" }}>
                {t("governance.conflictFilesHeader", { resolved: resolvedCount, total: conflicts.length })}
              </div>
              <div className="flex flex-col gap-1 max-h-[420px] overflow-y-auto">
                {conflicts.map((c) => {
                  const active = activeConflict?.path === c.path;
                  const done = touchedMap[c.path];
                  return (
                    <button
                      key={c.path}
                      type="button"
                      onClick={() => setSelectedPath(c.path)}
                      data-testid={`conflict-file-${c.path}`}
                      className="w-full text-left rounded-lg border px-2.5 py-2 text-[12px] font-mono-num flex items-center justify-between gap-2 cursor-pointer"
                      style={{
                        borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                        background: active ? "var(--accent-soft)" : "var(--bg-surface)",
                      }}
                    >
                      <span className="truncate">{c.path}</span>
                      {done ? (
                        <CheckCircle2 size={13} className="shrink-0" style={{ color: "var(--success-text)" }} />
                      ) : (
                        <AlertTriangle size={13} className="shrink-0" style={{ color: "var(--warning-text)" }} />
                      )}
                    </button>
                  );
                })}
              </div>
            </div>

            {/* 3-pane viewer + resolved editor */}
            {activeConflict && (
              <div className="col-span-12 md:col-span-9 flex flex-col gap-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="font-mono-num text-[12.5px] font-semibold">{activeConflict.path}</span>
                    {touchedMap[activeConflict.path] && (
                      <Badge tone="green">{t("governance.proposalCommentResolved")}</Badge>
                    )}
                  </div>
                  <div className="flex items-center gap-1.5">
                    <Button
                      size="xs"
                      data-testid="conflict-use-main-btn"
                      onClick={() => setResolvedContent(activeConflict.path, activeConflict.ours ?? "")}
                    >
                      {t("governance.conflictUseMain")}
                    </Button>
                    <Button
                      size="xs"
                      data-testid="conflict-use-branch-btn"
                      onClick={() => setResolvedContent(activeConflict.path, activeConflict.theirs ?? "")}
                    >
                      {t("governance.conflictUseBranch")}
                    </Button>
                  </div>
                </div>

                {/* 3 read-only comparison panes */}
                <div className="grid grid-cols-1 lg:grid-cols-3 gap-2">
                  {[
                    { label: t("governance.conflictPaneBase"), content: activeConflict.base },
                    { label: t("governance.conflictPaneMain"), content: activeConflict.ours },
                    { label: t("governance.conflictPaneBranch"), content: activeConflict.theirs },
                  ].map((pane) => (
                    <div
                      key={pane.label}
                      className="rounded-lg border overflow-hidden flex flex-col"
                      style={{ borderColor: "var(--border-subtle)" }}
                    >
                      <div
                        className="px-2.5 py-1.5 text-[11px] font-semibold"
                        style={{
                          background: "var(--bg-surface-muted)",
                          borderBottom: "1px solid var(--border-subtle)",
                          color: "var(--text-secondary)",
                        }}
                      >
                        {pane.label}
                      </div>
                      <pre
                        className="m-0 p-2 font-mono-num text-[11px] overflow-auto max-h-[160px] whitespace-pre"
                        style={{ color: pane.content === undefined ? "var(--text-muted)" : "var(--text-primary)" }}
                      >
                        {pane.content ?? t("governance.conflictEmptySide")}
                      </pre>
                    </div>
                  ))}
                </div>

                {/* Editable resolved content */}
                <div className="flex flex-col gap-1">
                  <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                    {t("governance.conflictPaneResolved")}
                  </div>
                  <Textarea
                    value={resolvedMap[activeConflict.path] ?? ""}
                    onChange={(e) => setResolvedContent(activeConflict.path, e.target.value)}
                    className="font-mono-num text-[12px] min-h-[190px]"
                    spellCheck={false}
                    data-testid="conflict-resolved-textarea"
                  />
                </div>
              </div>
            )}
          </div>
        )}
      </div>
    </Modal>
  );
}
