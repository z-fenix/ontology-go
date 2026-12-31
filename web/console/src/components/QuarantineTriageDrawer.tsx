import { AlertTriangle, CheckCircle2, Lock, Play, RefreshCw, ShieldAlert, Trash2 } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  discardOntologyQuarantine,
  listOntologyQuarantine,
  replayOntologyQuarantine,
  replayOntologyQuarantineBatch,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  FieldLabel,
  Input,
  SegmentedControl,
  Spinner,
  Textarea,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { QuarantineTriageItem } from "../types";

export interface QuarantineTriageDrawerProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
}

const REDACTED_TOKEN = "[REDACTED]";
const MIN_DISCARD_REASON_LEN = 8;

function statusTone(status: string): BadgeTone {
  switch (status) {
    case "QUARANTINED":
      return "amber";
    case "REPLAYED":
      return "green";
    case "DISCARDED":
      return "neutral";
    default:
      return "red";
  }
}

export function QuarantineTriageDrawer({ open, onClose, session }: QuarantineTriageDrawerProps) {
  const { t } = useTranslation();

  const [sourceFilter, setSourceFilter] = useState<"all" | "indexer" | "pipeline">("all");
  const [statusFilter, setStatusFilter] = useState<"QUARANTINED" | "REPLAYED" | "DISCARDED" | "">("QUARANTINED");
  const [items, setItems] = useState<QuarantineTriageItem[]>([]);
  const [hiddenByAuth, setHiddenByAuth] = useState(0);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");
  const [notice, setNotice] = useState("");

  const [selectedIds, setSelectedIds] = useState<Record<string, boolean>>({});
  const [activeItem, setActiveItem] = useState<QuarantineTriageItem | null>(null);
  const [patchText, setPatchText] = useState("{}");
  const [replayReason, setReplayReason] = useState("");
  const [discardTarget, setDiscardTarget] = useState<QuarantineTriageItem | null>(null);
  const [discardReason, setDiscardReason] = useState("");
  const [submitting, setSubmitting] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      const res = await listOntologyQuarantine(session, {
        source: sourceFilter,
        status: statusFilter || undefined,
        limit: 100,
      });
      setItems(res.items ?? []);
      setHiddenByAuth(res.hiddenByAuth ?? 0);
      setSelectedIds({});
      setActiveItem((prev) => {
        if (!prev) return null;
        return (res.items ?? []).find((it) => it.id === prev.id) ?? null;
      });
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, sourceFilter, statusFilter, t]);

  useEffect(() => {
    if (open) {
      setNotice("");
      setDiscardTarget(null);
      setDiscardReason("");
      void load();
    }
  }, [open, load]);

  const openEditor = (item: QuarantineTriageItem) => {
    setActiveItem(item);
    setDiscardTarget(null);
    setPatchText(JSON.stringify(item.rowPayload ?? {}, null, 2));
    setReplayReason("");
    setErr("");
    setNotice("");
  };

  const selectedQuarantined = useMemo(
    () => items.filter((it) => it.status === "QUARANTINED" && selectedIds[it.id]),
    [items, selectedIds],
  );

  const handleSingleReplay = async () => {
    if (!activeItem) return;
    setErr("");
    setNotice("");
    let parsed: Record<string, unknown>;
    try {
      const v = JSON.parse(patchText);
      if (!v || typeof v !== "object" || Array.isArray(v)) {
        throw new Error("not an object");
      }
      parsed = v as Record<string, unknown>;
    } catch {
      setErr(t("quarantineTriage.invalidJson"));
      return;
    }

    // Strip untouched "[REDACTED]" fields so the steward only submits editable property diffs.
    const redactedSet = new Set(activeItem.redactedFields ?? []);
    const patch: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(parsed)) {
      if (redactedSet.has(k) && v === REDACTED_TOKEN) {
        continue;
      }
      patch[k] = v;
    }

    setSubmitting(true);
    try {
      const res = await replayOntologyQuarantine(session, activeItem.id, {
        source: activeItem.source,
        patch,
        reason: replayReason.trim() || undefined,
      });
      setNotice(
        t("quarantineTriage.replaySuccess", {
          id: res.item.id,
          objectType: res.item.objectType,
          pk: res.item.rowPk,
        }),
      );
      setActiveItem(null);
      await load();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setSubmitting(false);
    }
  };

  const handleBatchReplay = async () => {
    if (selectedQuarantined.length === 0) return;
    setSubmitting(true);
    setErr("");
    setNotice("");
    try {
      const res = await replayOntologyQuarantineBatch(session, {
        items: selectedQuarantined.map((it) => ({ id: it.id, source: it.source })),
        reason: replayReason.trim() || undefined,
      });
      setNotice(
        t("quarantineTriage.batchSummary", {
          replayed: res.replayed,
          rejected: res.rejected,
        }),
      );
      await load();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setSubmitting(false);
    }
  };

  const handleDiscard = async () => {
    if (!discardTarget) return;
    const trimmed = discardReason.trim();
    if ([...trimmed].length < MIN_DISCARD_REASON_LEN) {
      setErr(t("quarantineTriage.discardReasonTooShort", { min: MIN_DISCARD_REASON_LEN }));
      return;
    }
    setSubmitting(true);
    setErr("");
    setNotice("");
    try {
      const res = await discardOntologyQuarantine(session, discardTarget.id, {
        source: discardTarget.source,
        reason: trimmed,
      });
      setNotice(
        t("quarantineTriage.discardSuccess", {
          id: res.item.id,
          pk: res.item.rowPk,
        }),
      );
      setDiscardTarget(null);
      setDiscardReason("");
      if (activeItem?.id === discardTarget.id) {
        setActiveItem(null);
      }
      await load();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setSubmitting(false);
    }
  };

  const toggleSelect = (id: string) => {
    setSelectedIds((prev) => ({ ...prev, [id]: !prev[id] }));
  };

  return (
    <Drawer
      open={open}
      onClose={onClose}
      title={t("quarantineTriage.title")}
      subtitle={t("quarantineTriage.subtitle", { ontology: session.ontology })}
      width={780}
    >
      <div className="flex flex-col gap-3.5" data-testid="quarantine-triage-drawer">
        {/* Controls bar */}
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <SegmentedControl
              value={sourceFilter}
              onChange={(v) => setSourceFilter(v as "all" | "indexer" | "pipeline")}
              options={[
                { value: "all", label: t("quarantineTriage.sourceAll") },
                { value: "indexer", label: t("quarantineTriage.sourceIndexer") },
                { value: "pipeline", label: t("quarantineTriage.sourcePipeline") },
              ]}
            />
            <SegmentedControl
              value={statusFilter}
              onChange={(v) => setStatusFilter(v as "QUARANTINED" | "REPLAYED" | "DISCARDED" | "")}
              options={[
                { value: "QUARANTINED", label: t("quarantineTriage.statusQuarantined") },
                { value: "REPLAYED", label: t("quarantineTriage.statusReplayed") },
                { value: "DISCARDED", label: t("quarantineTriage.statusDiscarded") },
                { value: "", label: t("quarantineTriage.statusAll") },
              ]}
            />
          </div>
          <div className="flex items-center gap-2">
            {selectedQuarantined.length > 0 && (
              <Button
                variant="primary"
                size="sm"
                icon={<Play size={12} />}
                loading={submitting}
                onClick={() => void handleBatchReplay()}
                data-testid="quarantine-batch-replay-btn"
              >
                {t("quarantineTriage.btnBatchReplay", { count: selectedQuarantined.length })}
              </Button>
            )}
            <Button
              size="sm"
              icon={<RefreshCw size={12} className={loading ? "animate-spin" : ""} />}
              loading={loading}
              onClick={() => void load()}
              data-testid="quarantine-refresh-btn"
            >
              {t("common.refresh")}
            </Button>
          </div>
        </div>

        {/* Security & audit notice */}
        <Callout tone="info" title={t("quarantineTriage.auditBannerTitle")}>
          <span>{t("quarantineTriage.auditBannerBody")}</span>
          {hiddenByAuth > 0 && (
            <span className="ml-1.5 font-semibold" data-testid="quarantine-hidden-count">
              {t("quarantineTriage.hiddenByAuthNote", { count: hiddenByAuth })}
            </span>
          )}
        </Callout>

        {err && (
          <Callout tone="danger" title={t("quarantineTriage.errTitle")}>
            <span data-testid="quarantine-error-message">{err}</span>
          </Callout>
        )}
        {notice && (
          <Callout tone="success" title={t("quarantineTriage.noticeTitle")}>
            <span data-testid="quarantine-notice-message">{notice}</span>
          </Callout>
        )}

        {/* Queue list */}
        <Card className="overflow-hidden">
          <CardHeader
            title={
              <>
                <ShieldAlert size={14} style={{ color: "var(--warning-text)" }} />
                {t("quarantineTriage.queueHeading", { count: items.length })}
              </>
            }
          />
          {loading && items.length === 0 ? (
            <CardBody className="flex items-center gap-2 text-[12.5px]" style={{ color: "var(--text-muted)" }}>
              <Spinner /> {t("common.loading")}
            </CardBody>
          ) : items.length === 0 ? (
            <CardBody>
              <EmptyState
                icon={<CheckCircle2 size={24} style={{ color: "var(--success-text)" }} />}
                title={t("quarantineTriage.emptyTitle")}
                description={t("quarantineTriage.emptyDesc")}
              />
            </CardBody>
          ) : (
            <div className="overflow-x-auto">
              <table className="console-table compact" data-testid="quarantine-triage-table">
                <thead>
                  <tr>
                    <th style={{ width: 28 }} />
                    <th>{t("quarantineTriage.colSource")}</th>
                    <th>{t("quarantineTriage.colObject")}</th>
                    <th>{t("quarantineTriage.colReason")}</th>
                    <th>{t("quarantineTriage.colRedacted")}</th>
                    <th>{t("common.status")}</th>
                    <th>{t("quarantineTriage.colActions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {items.map((it) => {
                    const isOpen = it.status === "QUARANTINED";
                    const redactedCount = it.redactedFields?.length ?? 0;
                    return (
                      <tr key={`${it.source}-${it.id}`} data-testid={`quarantine-row-${it.id}`}>
                        <td>
                          {isOpen && (
                            <input
                              type="checkbox"
                              checked={Boolean(selectedIds[it.id])}
                              onChange={() => toggleSelect(it.id)}
                              aria-label={`Select ${it.id}`}
                              data-testid={`quarantine-select-${it.id}`}
                            />
                          )}
                        </td>
                        <td>
                          <Badge tone={it.source === "indexer" ? "blue" : "amber"} mono>
                            {it.source}
                          </Badge>
                        </td>
                        <td className="font-mono-num text-[11.5px]">
                          <div className="font-semibold" style={{ color: "var(--text-primary)" }}>
                            {it.objectType}
                          </div>
                          <div style={{ color: "var(--text-muted)" }}>{it.rowPk || it.id}</div>
                        </td>
                        <td className="text-[11.5px]" style={{ maxWidth: 150 }}>
                          <div className="truncate" title={it.failureReason} style={{ color: "var(--text-secondary)" }}>
                            {it.failureReason}
                          </div>
                          {it.fromState && it.toState && (
                            <div className="font-mono-num text-[10.5px]" style={{ color: "var(--warning-text)" }}>
                              {it.fromState} → {it.toState}
                            </div>
                          )}
                        </td>
                        <td>
                          {redactedCount > 0 ? (
                            <Badge
                              tone="amber"
                              data-testid={`quarantine-redacted-badge-${it.id}`}
                              title={(it.redactedFields ?? []).join(", ")}
                            >
                              <Lock size={10} className="inline mr-1" />
                              {t("quarantineTriage.redactedBadge", { count: redactedCount })}
                            </Badge>
                          ) : (
                            <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>—</span>
                          )}
                        </td>
                        <td>
                          <Badge tone={statusTone(it.status)}>{it.status}</Badge>
                        </td>
                        <td>
                          {isOpen ? (
                            <div className="flex items-center gap-1.5">
                              <Button
                                size="xs"
                                variant="primary"
                                onClick={() => openEditor(it)}
                                data-testid={`quarantine-edit-btn-${it.id}`}
                              >
                                {t("quarantineTriage.btnPatchReplay")}
                              </Button>
                              <Button
                                size="xs"
                                variant="danger"
                                icon={<Trash2 size={11} />}
                                onClick={() => {
                                  setDiscardTarget(it);
                                  setDiscardReason("");
                                  setErr("");
                                }}
                                data-testid={`quarantine-discard-open-btn-${it.id}`}
                              >
                                {t("quarantineTriage.btnDiscard")}
                              </Button>
                            </div>
                          ) : (
                            <span className="text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                              {it.resolvedBy || "—"}
                            </span>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </Card>

        {/* Patch & Replay Editor */}
        {activeItem && (
          <Card data-testid="quarantine-patch-editor">
            <CardHeader
              title={
                <>
                  <Play size={14} style={{ color: "var(--accent)" }} />
                  {t("quarantineTriage.editorTitle", {
                    objectType: activeItem.objectType,
                    pk: activeItem.rowPk || activeItem.id,
                  })}
                </>
              }
              action={
                <Button size="xs" onClick={() => setActiveItem(null)}>
                  {t("common.cancel")}
                </Button>
              }
            />
            <CardBody className="flex flex-col gap-3">
              {(activeItem.redactedFields?.length ?? 0) > 0 && (
                <div
                  className="rounded px-3 py-2 text-[11.5px] flex items-center gap-2"
                  style={{
                    background: "var(--warning-bg)",
                    border: "1px solid var(--warning-border)",
                    color: "var(--warning-text)",
                  }}
                  data-testid="quarantine-redacted-lock-notice"
                >
                  <Lock size={13} />
                  <span>
                    {t("quarantineTriage.redactedEditorNotice", {
                      fields: (activeItem.redactedFields ?? []).join(", "),
                    })}
                  </span>
                </div>
              )}
              <div>
                <FieldLabel>{t("quarantineTriage.fieldPatchJson")}</FieldLabel>
                <Textarea
                  rows={8}
                  value={patchText}
                  onChange={(e) => setPatchText(e.target.value)}
                  className="w-full font-mono-num text-[12px]"
                  style={{ width: "100%" }}
                  data-testid="quarantine-patch-textarea"
                />
              </div>
              <div>
                <FieldLabel>{t("quarantineTriage.fieldReplayReason")}</FieldLabel>
                <Input
                  value={replayReason}
                  onChange={(e) => setReplayReason(e.target.value)}
                  placeholder={t("quarantineTriage.placeholderReplayReason")}
                  className="w-full"
                  style={{ width: "100%" }}
                  data-testid="quarantine-replay-reason-input"
                />
              </div>
              <div className="flex justify-end gap-2">
                <Button size="sm" onClick={() => setActiveItem(null)}>
                  {t("common.cancel")}
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  icon={<Play size={12} />}
                  loading={submitting}
                  onClick={() => void handleSingleReplay()}
                  data-testid="quarantine-submit-replay-btn"
                >
                  {t("quarantineTriage.btnSubmitReplay")}
                </Button>
              </div>
            </CardBody>
          </Card>
        )}

        {/* Discard Confirmation with mandatory >= 8 char reason */}
        {discardTarget && (
          <Card data-testid="quarantine-discard-panel">
            <CardHeader
              title={
                <>
                  <AlertTriangle size={14} style={{ color: "var(--danger-text)" }} />
                  {t("quarantineTriage.discardTitle", {
                    objectType: discardTarget.objectType,
                    pk: discardTarget.rowPk || discardTarget.id,
                  })}
                </>
              }
              action={
                <Button size="xs" onClick={() => setDiscardTarget(null)}>
                  {t("common.cancel")}
                </Button>
              }
            />
            <CardBody className="flex flex-col gap-3">
              <div>
                <FieldLabel>
                  {t("quarantineTriage.fieldDiscardReason", { min: MIN_DISCARD_REASON_LEN })}
                </FieldLabel>
                <Textarea
                  rows={3}
                  value={discardReason}
                  onChange={(e) => setDiscardReason(e.target.value)}
                  placeholder={t("quarantineTriage.placeholderDiscardReason")}
                  className="w-full"
                  style={{ width: "100%" }}
                  data-testid="quarantine-discard-reason-input"
                />
                <div className="text-[11px] mt-1 font-mono-num" style={{ color: "var(--text-muted)" }}>
                  {[...discardReason.trim()].length} / {MIN_DISCARD_REASON_LEN}
                </div>
              </div>
              <div className="flex justify-end gap-2">
                <Button size="sm" onClick={() => setDiscardTarget(null)}>
                  {t("common.cancel")}
                </Button>
                <Button
                  size="sm"
                  variant="danger"
                  icon={<Trash2 size={12} />}
                  loading={submitting}
                  onClick={() => void handleDiscard()}
                  data-testid="quarantine-confirm-discard-btn"
                >
                  {t("quarantineTriage.btnConfirmDiscard")}
                </Button>
              </div>
            </CardBody>
          </Card>
        )}
      </div>
    </Drawer>
  );
}
