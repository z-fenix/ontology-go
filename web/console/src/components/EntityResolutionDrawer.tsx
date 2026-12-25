import { GitMerge, Lock, RefreshCw, RotateCcw, Search } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  findDuplicateObjects,
  listEntityMerges,
  mergeObjects,
  unmergeObjects,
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
  Modal,
  SegmentedControl,
  Spinner,
  useToast,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveLabel, translateApiError } from "../i18n/ontology";
import type {
  DuplicateCandidate,
  DuplicateSearchResult,
  MergeLedgerRecord,
  ObjectType,
} from "../types";

interface EntityResolutionDrawerProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  objectType: ObjectType;
  onChanged: () => void;
}

function formatArbitrationValue(v: unknown): string {
  if (v === null || v === undefined || v === "") return "—";
  if (typeof v === "object") {
    try {
      return JSON.stringify(v);
    } catch {
      return String(v);
    }
  }
  return String(v);
}

export function EntityResolutionDrawer({
  open,
  onClose,
  session,
  objectType,
  onChanged,
}: EntityResolutionDrawerProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const [tab, setTab] = useState<"candidates" | "ledger">("candidates");
  const [minScore, setMinScore] = useState<string>(
    String(objectType.entityResolution?.threshold ?? 0.65),
  );
  const [scanResult, setScanResult] = useState<DuplicateSearchResult | null>(null);
  const [scanning, setScanning] = useState(false);
  const [selectedPairIdx, setSelectedPairIdx] = useState<number>(0);
  const [targetSide, setTargetSide] = useState<"left" | "right">("left");
  const [fieldChoices, setFieldChoices] = useState<Record<string, "left" | "right">>({});
  const [mergeReason, setMergeReason] = useState("");
  const [merging, setMerging] = useState(false);

  const [merges, setMerges] = useState<MergeLedgerRecord[]>([]);
  const [loadingLedger, setLoadingLedger] = useState(false);
  const [unmergingId, setUnmergingId] = useState<string | null>(null);
  const [conflictModal, setConflictModal] = useState<{
    mergeId: string;
    targetPk: string;
    expectedVersion: number;
    currentVersion: number;
  } | null>(null);
  const [forceReason, setForceReason] = useState("");
  const [err, setErr] = useState("");

  useEffect(() => {
    setMinScore(String(objectType.entityResolution?.threshold ?? 0.65));
    setScanResult(null);
    setSelectedPairIdx(0);
    setFieldChoices({});
    setMergeReason("");
    setErr("");
  }, [objectType.apiName, objectType.entityResolution?.threshold]);

  const runScan = useCallback(async () => {
    setScanning(true);
    setErr("");
    try {
      const parsed = parseFloat(minScore);
      const res = await findDuplicateObjects(session, objectType.apiName, {
        minScore: Number.isFinite(parsed) && parsed > 0 && parsed <= 1 ? parsed : undefined,
        limit: 50,
      });
      setScanResult(res);
      setSelectedPairIdx(0);
      setTargetSide("left");
      setFieldChoices({});
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setScanning(false);
    }
  }, [minScore, objectType.apiName, session, t]);

  const loadLedger = useCallback(async () => {
    setLoadingLedger(true);
    setErr("");
    try {
      const list = await listEntityMerges(session, { objectType: objectType.apiName, limit: 50 });
      setMerges(list);
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setLoadingLedger(false);
    }
  }, [objectType.apiName, session, t]);

  useEffect(() => {
    if (!open) return;
    if (tab === "candidates") {
      void runScan();
    } else {
      void loadLedger();
    }
  }, [open, tab, runScan, loadLedger]);

  const selectedPair: DuplicateCandidate | null = useMemo(() => {
    if (!scanResult || scanResult.candidates.length === 0) return null;
    return scanResult.candidates[selectedPairIdx] ?? scanResult.candidates[0] ?? null;
  }, [scanResult, selectedPairIdx]);

  const editableProperties = useMemo(() => {
    return (objectType.propertyOrder ?? Object.keys(objectType.properties ?? {})).filter((propName) => {
      if (propName === objectType.primaryKey) return false;
      const p = objectType.properties?.[propName];
      return p && !p.derived && p.type?.base !== "vector" && p.type?.base !== "timeseries";
    });
  }, [objectType]);

  // A field that is hidden on either object comes as null and cannot be resolved: the object to keep retains its value.
  const hiddenProperties = useMemo(
    () => new Set([...(selectedPair?.left.__redacted ?? []), ...(selectedPair?.right.__redacted ?? [])]),
    [selectedPair],
  );
  const chosenSide = (propName: string) => (hiddenProperties.has(propName) ? targetSide : fieldChoices[propName] ?? targetSide);

  const handleMerge = async () => {
    if (!selectedPair) return;
    const trimmedReason = mergeReason.trim();
    if (trimmedReason.length < 4) return;
    setMerging(true);
    setErr("");
    try {
      const target = targetSide === "left" ? selectedPair.left : selectedPair.right;
      const source = targetSide === "left" ? selectedPair.right : selectedPair.left;
      const fieldResolutions: Record<string, unknown> = {};
      for (const propName of editableProperties) {
        const chosen = chosenSide(propName);
        if (chosen !== targetSide) {
          const val = (chosen === "left" ? selectedPair.left : selectedPair.right).properties[propName];
          if (val !== undefined) {
            fieldResolutions[propName] = val;
          }
        }
      }
      const rec = await mergeObjects(session, objectType.apiName, {
        targetPk: target.pk,
        sourcePks: [source.pk],
        fieldResolutions,
        reason: trimmedReason,
      });
      toast(
        t("entityResolution.toastMerged", {
          sources: rec.sourcePks.join(", "),
          target: rec.targetPk,
          links: rec.migratedLinks?.length ?? 0,
        }),
        { tone: "success" },
      );
      setMergeReason("");
      onChanged();
      await runScan();
      await loadLedger();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setMerging(false);
    }
  };

  const handleUnmerge = async (mergeId: string, force = false, reason = "") => {
    setUnmergingId(mergeId);
    setErr("");
    try {
      const rec = await unmergeObjects(session, mergeId, { force, reason });
      toast(t("entityResolution.toastUnmerged", { id: rec.id }), { tone: "success" });
      setConflictModal(null);
      setForceReason("");
      onChanged();
      await loadLedger();
    } catch (e) {
      if (e instanceof ApiError && e.errorCode === "UNMERGE_CONFLICT" && !force) {
        const d = e.details ?? {};
        setConflictModal({
          mergeId,
          targetPk: String(d.targetPk ?? ""),
          expectedVersion: Number(d.expectedVersion ?? 0),
          currentVersion: Number(d.currentVersion ?? 0),
        });
      } else {
        setErr(translateApiError(e, t));
      }
    } finally {
      setUnmergingId(null);
    }
  };

  const typeLabel = resolveLabel(objectType, locale, objectType.apiName);

  return (
    <>
      <Drawer
        open={open}
        onClose={onClose}
        title={`${t("entityResolution.drawerTitle")} · ${typeLabel}`}
        subtitle={t("entityResolution.drawerSubtitle")}
        width={820}
      >
        <div className="space-y-4">
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <SegmentedControl
              value={tab}
              onChange={(v) => setTab(v as "candidates" | "ledger")}
              options={[
                { value: "candidates", label: t("entityResolution.tabCandidates"), icon: <Search size={13} />, testId: "entity-resolution-tab-candidates" },
                { value: "ledger", label: t("entityResolution.tabLedger"), icon: <GitMerge size={13} />, testId: "entity-resolution-tab-ledger" },
              ]}
            />
            {tab === "candidates" ? (
              <div className="flex items-center gap-2">
                <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                  {t("entityResolution.minScoreLabel")}
                </span>
                <Input
                  value={minScore}
                  onChange={(e) => setMinScore(e.target.value)}
                  className="w-20 font-mono-num"
                  aria-label={t("entityResolution.minScoreLabel")}
                />
                <Button
                  size="sm"
                  variant="primary"
                  icon={<RefreshCw size={13} />}
                  onClick={() => void runScan()}
                  disabled={scanning}
                  data-testid="entity-resolution-scan-btn"
                >
                  {scanning ? t("entityResolution.scanning") : t("entityResolution.scanBtn")}
                </Button>
              </div>
            ) : (
              <Button
                size="sm"
                icon={<RefreshCw size={13} />}
                onClick={() => void loadLedger()}
                disabled={loadingLedger}
                data-testid="entity-resolution-refresh-ledger-btn"
              >
                {t("entityResolution.refreshLedgerBtn")}
              </Button>
            )}
          </div>

          {err && (
            <Callout tone="danger" title={err}>
              <span />
            </Callout>
          )}

          {tab === "candidates" && (
            <div className="space-y-4">
              {scanning ? (
                <div className="py-10 flex items-center justify-center">
                  <Spinner />
                </div>
              ) : !scanResult || scanResult.candidates.length === 0 ? (
                <EmptyState
                  title={t("entityResolution.emptyCandidatesTitle")}
                  description={t("entityResolution.emptyCandidatesDesc")}
                />
              ) : (
                <>
                  <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                    {t("entityResolution.scannedSummary", {
                      scanned: scanResult.scannedObjects,
                      count: scanResult.candidates.length,
                      threshold: Math.round(scanResult.threshold * 100),
                    })}
                  </div>

                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
                    {scanResult.candidates.map((cand, idx) => {
                      const active = idx === selectedPairIdx;
                      return (
                        <button
                          key={`${cand.left.pk}-${cand.right.pk}`}
                          type="button"
                          onClick={() => {
                            setSelectedPairIdx(idx);
                            setTargetSide("left");
                            setFieldChoices({});
                          }}
                          className="text-left rounded-lg border px-3 py-2.5 transition-colors"
                          style={{
                            borderColor: active ? "var(--accent-primary)" : "var(--border-subtle)",
                            background: active ? "var(--surface-selected)" : "var(--surface-1)",
                          }}
                          data-testid={`duplicate-pair-${idx}`}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="font-mono-num text-[12px] font-semibold truncate">
                              {cand.left.pk} ↔ {cand.right.pk}
                            </span>
                            <Badge tone={cand.score >= 0.85 ? "red" : "amber"}>
                              {t("entityResolution.scoreBadge", { pct: Math.round(cand.score * 100) })}
                            </Badge>
                          </div>
                          <div className="mt-1 flex flex-wrap gap-1">
                            {cand.fieldScores.map((fs) => {
                              const propMeta = objectType.properties?.[fs.property];
                              const propLabel = propMeta ? resolveLabel(propMeta, locale, fs.property) : fs.property;
                              return (
                                <span
                                  key={fs.property}
                                  className="text-[10.5px] font-mono-num px-1.5 py-0.5 rounded"
                                  style={{ background: "var(--surface-2)", color: "var(--text-secondary)" }}
                                >
                                  {propLabel}: {Math.round(fs.score * 100)}%
                                </span>
                              );
                            })}
                          </div>
                        </button>
                      );
                    })}
                  </div>

                  {selectedPair && (
                    <Card>
                      <CardHeader
                        title={t("entityResolution.fieldArbitrationTitle")}
                        action={
                          <div className="flex items-center gap-2 flex-wrap">
                            <Button
                              size="sm"
                              variant={targetSide === "left" ? "primary" : "default"}
                              onClick={() => setTargetSide("left")}
                              data-testid="merge-target-left-btn"
                            >
                              {selectedPair.left.pk} · {targetSide === "left" ? t("entityResolution.targetBadge") : t("entityResolution.duplicateBadge")}
                            </Button>
                            <Button
                              size="sm"
                              variant={targetSide === "right" ? "primary" : "default"}
                              onClick={() => setTargetSide("right")}
                              data-testid="merge-target-right-btn"
                            >
                              {selectedPair.right.pk} · {targetSide === "right" ? t("entityResolution.targetBadge") : t("entityResolution.duplicateBadge")}
                            </Button>
                          </div>
                        }
                      />
                      <CardBody className="space-y-3">
                        <div className="overflow-x-auto">
                          <table className="w-full text-[12px] border-collapse">
                            <thead>
                              <tr style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                                <th className="py-1.5 px-2 text-left whitespace-nowrap">{t("entityResolution.colProperty")}</th>
                                <th className="py-1.5 px-2 text-left whitespace-nowrap">
                                  {t("entityResolution.colLeftValue")} ({selectedPair.left.pk})
                                </th>
                                <th className="py-1.5 px-2 text-left whitespace-nowrap">
                                  {t("entityResolution.colRightValue")} ({selectedPair.right.pk})
                                </th>
                              </tr>
                            </thead>
                            <tbody>
                              {editableProperties.map((propName) => {
                                const hidden = hiddenProperties.has(propName);
                                const chosen = chosenSide(propName);
                                const propMeta = objectType.properties?.[propName];
                                const propLabel = propMeta ? resolveLabel(propMeta, locale, propName) : propName;
                                return (
                                  <tr key={propName} style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                                    <td className="py-1.5 px-2 font-medium whitespace-nowrap">
                                      {propLabel}
                                      {hidden && (
                                        <div className="text-[11px] font-normal" style={{ color: "var(--text-muted)" }}>
                                          {t("entityResolution.hiddenKeepsValue", { pk: selectedPair[targetSide].pk })}
                                        </div>
                                      )}
                                    </td>
                                    {(["left", "right"] as const).map((side) => (
                                      <td key={side} className="py-1.5 px-2">
                                        <label className={`inline-flex items-center gap-1.5 ${hidden ? "cursor-not-allowed" : "cursor-pointer"}`}>
                                          <input
                                            type="radio"
                                            name={`merge-field-${propName}`}
                                            checked={chosen === side}
                                            disabled={hidden}
                                            onChange={() => setFieldChoices((prev) => ({ ...prev, [propName]: side }))}
                                          />
                                          {selectedPair[side].__redacted?.includes(propName) ? (
                                            <span className="inline-flex items-center gap-1" style={{ color: "var(--text-muted)" }}>
                                              <Lock size={11} /> {t("explorer.redactedLabel")}
                                            </span>
                                          ) : (
                                            <span className="font-mono-num break-all">
                                              {formatArbitrationValue(selectedPair[side].properties[propName])}
                                            </span>
                                          )}
                                        </label>
                                      </td>
                                    ))}
                                  </tr>
                                );
                              })}
                            </tbody>
                          </table>
                        </div>

                        <div className="space-y-1.5">
                          <FieldLabel>{t("entityResolution.reasonLabel")}</FieldLabel>
                          <Input
                            className="w-full"
                            value={mergeReason}
                            onChange={(e) => setMergeReason(e.target.value)}
                            placeholder={t("entityResolution.reasonPlaceholder")}
                            data-testid="entity-merge-reason-input"
                          />
                        </div>
                        <div className="flex justify-end">
                          <Button
                            variant="primary"
                            icon={<GitMerge size={14} />}
                            onClick={() => void handleMerge()}
                            disabled={merging || mergeReason.trim().length < 4}
                            data-testid="entity-merge-submit-btn"
                          >
                            {merging ? t("entityResolution.merging") : t("entityResolution.mergeBtn")}
                          </Button>
                        </div>
                      </CardBody>
                    </Card>
                  )}
                </>
              )}
            </div>
          )}

          {tab === "ledger" && (
            <div className="space-y-3">
              {loadingLedger ? (
                <div className="py-10 flex items-center justify-center">
                  <Spinner />
                </div>
              ) : merges.length === 0 ? (
                <EmptyState
                  title={t("entityResolution.emptyLedgerTitle")}
                  description={t("entityResolution.emptyLedgerDesc")}
                />
              ) : (
                merges.map((rec) => (
                  <Card key={rec.id}>
                    <CardBody className="flex items-start justify-between gap-3 flex-wrap">
                      <div className="space-y-1 min-w-0">
                        <div className="flex items-center gap-2 flex-wrap">
                          <span className="font-mono-num text-[12.5px] font-semibold">
                            {rec.sourcePks.join(", ")} → {rec.targetPk}
                          </span>
                          <Badge tone={rec.status === "ACTIVE" ? "green" : "neutral"}>
                            {rec.status === "ACTIVE"
                              ? t("entityResolution.statusActive")
                              : t("entityResolution.statusUnmerged")}
                          </Badge>
                          <Badge tone="blue">
                            {t("entityResolution.migratedLinksBadge", { count: rec.migratedLinks?.length ?? 0 })}
                          </Badge>
                        </div>
                        <div className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
                          {rec.reason}
                        </div>
                        <div className="text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                          {rec.id} · {rec.actor} · {new Date(rec.mergedAt).toLocaleString()}
                        </div>
                      </div>
                      {rec.status === "ACTIVE" && (
                        <Button
                          size="sm"
                          variant="default"
                          icon={<RotateCcw size={13} />}
                          disabled={unmergingId === rec.id}
                          onClick={() => void handleUnmerge(rec.id, false)}
                          data-testid={`entity-unmerge-btn-${rec.id}`}
                        >
                          {t("entityResolution.unmergeBtn")}
                        </Button>
                      )}
                    </CardBody>
                  </Card>
                ))
              )}
            </div>
          )}
        </div>
      </Drawer>

      <Modal
        open={Boolean(conflictModal)}
        onClose={() => setConflictModal(null)}
        title={t("entityResolution.forceUnmergeTitle")}
      >
        {conflictModal && (
          <div className="space-y-3">
            <Callout tone="warning" title={t("entityResolution.forceUnmergeTitle")}>
              {t("entityResolution.forceUnmergeDesc", {
                pk: conflictModal.targetPk,
                current: conflictModal.currentVersion,
                expected: conflictModal.expectedVersion,
              })}
            </Callout>
            <Input
              className="w-full"
              value={forceReason}
              onChange={(e) => setForceReason(e.target.value)}
              placeholder={t("entityResolution.forceUnmergeReasonPlaceholder")}
              data-testid="force-unmerge-reason-input"
            />
            <div className="flex justify-end gap-2">
              <Button onClick={() => setConflictModal(null)}>{t("common.cancel")}</Button>
              <Button
                variant="danger"
                onClick={() => void handleUnmerge(conflictModal.mergeId, true, forceReason.trim())}
                disabled={unmergingId === conflictModal.mergeId}
                data-testid="force-unmerge-confirm-btn"
              >
                {t("entityResolution.forceUnmergeConfirmBtn")}
              </Button>
            </div>
          </div>
        )}
      </Modal>
    </>
  );
}
