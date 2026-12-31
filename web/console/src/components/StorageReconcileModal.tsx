import { CheckCircle2, Database, Play, Search, Wrench } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { reconcileOntologyStorageSchema, type SessionConfig } from "../api";
import { Badge, Button, Callout, FieldLabel, Modal, Select, useToast } from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { CompiledOntology, StorageReconcileResponse } from "../types";

export interface StorageReconcileModalProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  ontology: CompiledOntology;
  defaultObjectType?: string;
}

export function StorageReconcileModal({
  open,
  onClose,
  session,
  ontology,
  defaultObjectType = "",
}: StorageReconcileModalProps) {
  const { t } = useTranslation();
  const { toast } = useToast();
  const [objectType, setObjectType] = useState(defaultObjectType);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<StorageReconcileResponse | null>(null);

  const objectTypeNames = Object.keys(ontology.objectTypes ?? {}).sort();

  const runReconcile = async (dryRun: boolean) => {
    setBusy(true);
    setError("");
    try {
      const res = await reconcileOntologyStorageSchema(session, {
        objectType: objectType || undefined,
        dryRun,
      });
      setResult(res);
      if (dryRun) {
        toast(
          t("storageReconcile.toastPreviewDone", {
            cols: res.missingColumns,
            indexes: res.missingIndexes,
          }),
          { tone: "info" },
        );
      } else {
        toast(t("storageReconcile.toastApplied", { count: res.appliedCount }), { tone: "success" });
      }
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t("storageReconcile.modalTitle")}
      width={780}
    >
      <div className="flex flex-col gap-4" data-testid="storage-reconcile-panel">
        <p className="text-[12.5px] m-0" style={{ color: "var(--text-muted)" }}>
          {t("storageReconcile.modalSubtitle")}
        </p>

        <div className="flex items-end gap-3 flex-wrap">
          <div className="flex-1 min-w-[220px]">
            <FieldLabel>{t("storageReconcile.objectTypeFilterLabel")}</FieldLabel>
            <Select
              value={objectType}
              onChange={(e) => setObjectType(e.target.value)}
              className="w-full"
              data-testid="storage-reconcile-ot-select"
            >
              <option value="">{t("storageReconcile.allObjectTypes")}</option>
              {objectTypeNames.map((name) => (
                <option key={name} value={name}>
                  {name}
                </option>
              ))}
            </Select>
          </div>
          <Button
            icon={<Search size={13} />}
            loading={busy}
            onClick={() => void runReconcile(true)}
            data-testid="storage-reconcile-preview-btn"
          >
            {t("storageReconcile.previewBtn")}
          </Button>
          <Button
            variant="primary"
            icon={<Play size={13} />}
            loading={busy}
            onClick={() => void runReconcile(false)}
            data-testid="storage-reconcile-apply-btn"
          >
            {t("storageReconcile.applyBtn")}
          </Button>
        </div>

        {error && (
          <Callout tone="danger" data-testid="storage-reconcile-error">
            {error}
          </Callout>
        )}

        {result && (
          <div className="flex flex-col gap-3">
            <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5">
              <div
                className="rounded-lg border p-2.5"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
              >
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                  {t("storageReconcile.checkedTables")}
                </div>
                <div className="text-[16px] font-bold font-mono-num mt-0.5 flex items-center gap-1.5">
                  <Database size={14} style={{ color: "var(--accent)" }} />
                  {result.checkedTables}
                </div>
              </div>
              <div
                className="rounded-lg border p-2.5"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
              >
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                  {t("storageReconcile.missingColumns")}
                </div>
                <div className="text-[16px] font-bold font-mono-num mt-0.5">{result.missingColumns}</div>
              </div>
              <div
                className="rounded-lg border p-2.5"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
              >
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                  {t("storageReconcile.missingIndexes")}
                </div>
                <div className="text-[16px] font-bold font-mono-num mt-0.5">{result.missingIndexes}</div>
              </div>
              <div
                className="rounded-lg border p-2.5"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
              >
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                  {t("storageReconcile.appliedActions")}
                </div>
                <div className="text-[16px] font-bold font-mono-num mt-0.5 flex items-center gap-1.5">
                  <Wrench size={14} style={{ color: "var(--success, #22c55e)" }} />
                  {result.appliedCount}
                </div>
              </div>
            </div>

            {result.actions.length === 0 ? (
              <Callout tone="success" data-testid="storage-reconcile-clean">
                <span className="inline-flex items-center gap-1.5">
                  <CheckCircle2 size={14} />
                  {t("storageReconcile.noDrift")}
                </span>
              </Callout>
            ) : (
              <div
                className="overflow-x-auto rounded-lg border"
                style={{ borderColor: "var(--border-subtle)" }}
              >
                <table className="console-table" data-testid="storage-reconcile-actions-table">
                  <thead>
                    <tr>
                      <th>{t("storageReconcile.colKind")}</th>
                      <th>{t("storageReconcile.colTable")}</th>
                      <th>{t("storageReconcile.colTarget")}</th>
                      <th>{t("storageReconcile.colType")}</th>
                      <th>{t("storageReconcile.colStatus")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {result.actions.map((a, idx) => (
                      <tr key={`${a.kind}-${a.tableName}-${a.columnName || a.indexName || idx}`}>
                        <td>
                          <Badge tone={a.kind === "CREATE_TABLE" ? "amber" : "blue"} mono>
                            {a.kind}
                          </Badge>
                        </td>
                        <td className="font-mono-num text-[12px]">{a.tableName}</td>
                        <td className="font-mono-num text-[12px]">
                          {a.columnName || a.indexName || "—"}
                        </td>
                        <td className="font-mono-num text-[12px]">{a.expectedType || "—"}</td>
                        <td>
                          <Badge tone={a.status === "APPLIED" ? "green" : "amber"} mono>
                            {a.status}
                          </Badge>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        )}
      </div>
    </Modal>
  );
}
