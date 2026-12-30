import { CheckCircle2, Database, ShieldAlert, Trash2 } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { reclaimSoftDeletedColumns, type SessionConfig } from "../api";
import {
  Badge,
  Button,
  Callout,
  EmptyState,
  FieldLabel,
  Input,
  Modal,
  Spinner,
  useToast,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { StorageReclaimColumnCandidate, StorageReclaimResponse } from "../types";

export interface StorageReclaimModalProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  defaultObjectType?: string;
}

function candidateTone(status: string): BadgeTone {
  switch (status) {
    case "RECLAIMED":
      return "green";
    case "ELIGIBLE":
      return "blue";
    default:
      return "amber";
  }
}

export function StorageReclaimModal({
  open,
  onClose,
  session,
  defaultObjectType,
}: StorageReclaimModalProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [retainVersions, setRetainVersions] = useState("5");
  const [lockTimeoutMs, setLockTimeoutMs] = useState("2000");
  const [justification, setJustification] = useState("");
  const [loading, setLoading] = useState(false);
  const [executing, setExecuting] = useState(false);
  const [report, setReport] = useState<StorageReclaimResponse | null>(null);
  const [err, setErr] = useState("");

  const runPreview = async () => {
    setLoading(true);
    setErr("");
    try {
      const rv = Number.parseInt(retainVersions, 10);
      const lt = Number.parseInt(lockTimeoutMs, 10);
      const res = await reclaimSoftDeletedColumns(session, {
        dryRun: true,
        objectType: defaultObjectType || undefined,
        retainVersions: Number.isFinite(rv) && rv >= 0 ? rv : 5,
        lockTimeoutMs: Number.isFinite(lt) && lt > 0 ? lt : 2000,
      });
      setReport(res);
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    if (open) {
      setErr("");
      setJustification("");
      void runPreview();
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, session.ontology, defaultObjectType]);

  const reclaimableCandidates: StorageReclaimColumnCandidate[] = (report?.candidates ?? []).filter(
    (c) => c.status === "ELIGIBLE",
  );

  const handleExecute = async () => {
    setExecuting(true);
    setErr("");
    try {
      const rv = Number.parseInt(retainVersions, 10);
      const lt = Number.parseInt(lockTimeoutMs, 10);
      const res = await reclaimSoftDeletedColumns(session, {
        dryRun: false,
        objectType: defaultObjectType || undefined,
        retainVersions: Number.isFinite(rv) && rv >= 0 ? rv : 5,
        lockTimeoutMs: Number.isFinite(lt) && lt > 0 ? lt : 2000,
        justification: justification.trim() || undefined,
      });
      setReport(res);
      toast(t("lakehouseDagDriftBacktest.reclaimSuccessToast", { count: res.reclaimedCount }), {
        tone: "success",
      });
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setExecuting(false);
    }
  };

  const statusLabel = (s: string) => {
    if (s === "RECLAIMED") return t("lakehouseDagDriftBacktest.reclaimStatusReclaimed");
    if (s === "ELIGIBLE") return t("lakehouseDagDriftBacktest.reclaimStatusReclaimable");
    return t("lakehouseDagDriftBacktest.reclaimStatusBlocked");
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t("lakehouseDagDriftBacktest.storageReclaimTitle")}
      width={860}
      footer={
        <div className="flex items-center justify-between gap-2 w-full">
          <Button variant="ghost" onClick={onClose}>
            {t("common.close")}
          </Button>
          <div className="flex items-center gap-2">
            <Button
              variant="default"
              icon={<Database size={13} />}
              loading={loading}
              onClick={() => void runPreview()}
              data-testid="storage-reclaim-dryrun-btn"
            >
              {t("lakehouseDagDriftBacktest.previewDryRunBtn")}
            </Button>
            <Button
              variant="danger"
              icon={<Trash2 size={13} />}
              loading={executing}
              disabled={reclaimableCandidates.length === 0 || loading}
              onClick={() => void handleExecute()}
              data-testid="storage-reclaim-execute-btn"
            >
              {t("lakehouseDagDriftBacktest.executeReclaimBtn")}
            </Button>
          </div>
        </div>
      }
    >
      <div className="flex flex-col gap-4" data-testid="storage-reclaim-modal">
        <p className="m-0 text-[12.5px]" style={{ color: "var(--text-secondary)" }}>
          {t("lakehouseDagDriftBacktest.storageReclaimSubtitle")}
        </p>

        <div
          className="grid grid-cols-12 gap-3 rounded-lg border p-3"
          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
        >
          <div className="col-span-6 md:col-span-3">
            <FieldLabel>{t("lakehouseDagDriftBacktest.retainVersionsLabel")}</FieldLabel>
            <Input
              type="number"
              min={0}
              max={100}
              className="w-full font-mono-num"
              value={retainVersions}
              onChange={(e) => setRetainVersions(e.target.value)}
              data-testid="storage-reclaim-retain-input"
            />
          </div>
          <div className="col-span-6 md:col-span-3">
            <FieldLabel>{t("lakehouseDagDriftBacktest.lockTimeoutLabel")}</FieldLabel>
            <Input
              type="number"
              min={100}
              max={30000}
              className="w-full font-mono-num"
              value={lockTimeoutMs}
              onChange={(e) => setLockTimeoutMs(e.target.value)}
              data-testid="storage-reclaim-timeout-input"
            />
          </div>
          <div className="col-span-12 md:col-span-6">
            <FieldLabel>{t("lakehouseDagDriftBacktest.justificationLabel")}</FieldLabel>
            <Input
              className="w-full"
              value={justification}
              onChange={(e) => setJustification(e.target.value)}
              placeholder={t("lakehouseDagDriftBacktest.justificationPlaceholder")}
              data-testid="storage-reclaim-justification-input"
            />
          </div>
        </div>

        <Callout tone="info">{t("lakehouseDagDriftBacktest.justificationRequiredHint")}</Callout>

        {err && <Callout tone="danger" title={err} />}

        {report && (
          <div className="flex items-center justify-between flex-wrap gap-2">
            <span className="text-[12px] font-medium" style={{ color: "var(--text-primary)" }}>
              {t("lakehouseDagDriftBacktest.reclaimSummaryLine", {
                total: report.candidates.length,
                reclaimed: report.dryRun ? reclaimableCandidates.length : report.reclaimedCount,
                blocked: report.blockedCount,
              })}
            </span>
            {report.checkpointId && (
              <Badge tone="green" mono data-testid="storage-reclaim-checkpoint-badge">
                <CheckCircle2 size={11} />
                {t("lakehouseDagDriftBacktest.reclaimCheckpointBadge", { id: report.checkpointId })}
              </Badge>
            )}
          </div>
        )}

        {loading && !report ? (
          <div className="py-8 text-center">
            <Spinner />
          </div>
        ) : !report || report.candidates.length === 0 ? (
          <EmptyState title={t("lakehouseDagDriftBacktest.reclaimEmpty")} />
        ) : (
          <div
            className="overflow-x-auto rounded-lg border max-h-[300px]"
            style={{ borderColor: "var(--border-subtle)" }}
          >
            <table className="console-table compact">
              <thead>
                <tr>
                  <th>{t("lakehouseDagDriftBacktest.reclaimColObjectType")}</th>
                  <th>{t("lakehouseDagDriftBacktest.reclaimColProperty")}</th>
                  <th>{t("lakehouseDagDriftBacktest.reclaimColVersion")}</th>
                  <th>{t("lakehouseDagDriftBacktest.reclaimColStatus")}</th>
                  <th>{t("lakehouseDagDriftBacktest.reclaimColReasons")}</th>
                </tr>
              </thead>
              <tbody>
                {report.candidates.map((c) => (
                  <tr key={`${c.tableName}.${c.columnName}`} data-testid={`storage-reclaim-row-${c.columnName}`}>
                    <td className="font-mono-num font-semibold text-[12px]">{c.objectType}</td>
                    <td className="font-mono-num text-[12px]">
                      <div>{c.columnName}</div>
                      <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                        {c.tableName} ({c.dataType})
                      </div>
                    </td>
                    <td className="font-mono-num text-[12px]">
                      {c.droppedAtVersion ? `v${c.droppedAtVersion}` : "—"} / v{report.activeVersion}
                    </td>
                    <td>
                      <Badge tone={candidateTone(c.status)}>{statusLabel(c.status)}</Badge>
                    </td>
                    <td className="text-[11.5px] font-mono-num">
                      {c.reason ? (
                        <Badge tone={c.status === "BLOCKED" ? "amber" : "neutral"} mono>
                          {c.status === "BLOCKED" && <ShieldAlert size={10} />}
                          {c.reason}
                        </Badge>
                      ) : (
                        <span style={{ color: "var(--text-secondary)" }}>
                          ALTER TABLE {c.tableName.includes(".") ? c.tableName : `obj.${c.tableName}`} DROP COLUMN IF EXISTS {c.columnName}
                        </span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </Modal>
  );
}
