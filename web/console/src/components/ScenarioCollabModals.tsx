import { AlertTriangle, GitMerge, Trash2, UserPlus, Users } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  deleteScenarioShare,
  listScenarioShares,
  rebaseScenario,
  upsertScenarioShare,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  FieldLabel,
  Input,
  Modal,
  Select,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  RebaseConflict,
  RebaseResolution,
  ScenarioDetail,
  ScenarioShare,
  ScenarioShareRole,
  ScenarioVisibility,
} from "../types";

function formatConflictVal(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "object") return JSON.stringify(v);
  return String(v);
}

export function ScenarioShareModal({
  open,
  onClose,
  session,
  scenarioId,
  initialVisibility,
  onUpdated,
}: {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  scenarioId: string;
  initialVisibility?: string;
  onUpdated: () => void;
}) {
  const { t } = useTranslation();
  const { toast } = useToast();
  const [visibility, setVisibility] = useState<ScenarioVisibility>((initialVisibility as ScenarioVisibility) || "PRIVATE");
  const [shares, setShares] = useState<ScenarioShare[]>([]);
  const [subjectType, setSubjectType] = useState<"USER" | "GROUP">("USER");
  const [subjectId, setSubjectId] = useState("");
  const [role, setRole] = useState<ScenarioShareRole>("CONTRIBUTOR");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  useEffect(() => {
    if (!open || !scenarioId) return;
    let cancelled = false;
    setErr("");
    void listScenarioShares(session, scenarioId)
      .then((res) => {
        if (cancelled) return;
        setVisibility(res.visibility || "PRIVATE");
        setShares(res.shares ?? []);
      })
      .catch((e) => {
        if (!cancelled) setErr(translateApiError(e, t));
      });
    return () => {
      cancelled = true;
    };
  }, [open, scenarioId, session, t]);

  const handleVisibilityChange = async (nextVis: ScenarioVisibility) => {
    setVisibility(nextVis);
    setBusy(true);
    setErr("");
    try {
      const res = await upsertScenarioShare(session, scenarioId, { visibility: nextVis });
      setVisibility(res.visibility);
      setShares(res.shares ?? []);
      toast(t("scenarioCollab.toastVisibilitySaved"), { tone: "success" });
      onUpdated();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setBusy(false);
    }
  };

  const handleAddShare = async () => {
    const cleanId = subjectId.trim();
    if (!cleanId) return;
    setBusy(true);
    setErr("");
    try {
      const res = await upsertScenarioShare(session, scenarioId, {
        subjectType,
        subjectId: cleanId,
        role,
      });
      setVisibility(res.visibility);
      setShares(res.shares ?? []);
      setSubjectId("");
      toast(t("scenarioCollab.toastShareSaved"), { tone: "success" });
      onUpdated();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setBusy(false);
    }
  };

  const handleRemove = async (shareId: string) => {
    setBusy(true);
    setErr("");
    try {
      await deleteScenarioShare(session, scenarioId, shareId);
      setShares((prev) => prev.filter((s) => s.id !== shareId));
      toast(t("scenarioCollab.toastShareRemoved"), { tone: "warning" });
      onUpdated();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setBusy(false);
    }
  };

  const roleLabel = (r: string) => {
    if (r === "OWNER") return t("scenarioCollab.roleOwner");
    if (r === "CONTRIBUTOR") return t("scenarioCollab.roleContributor");
    return t("scenarioCollab.roleViewer");
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t("scenarioCollab.shareModalTitle")}
      width={560}
      footer={
        <Button variant="primary" onClick={onClose}>
          {t("common.close")}
        </Button>
      }
    >
      <div className="flex flex-col gap-4" data-testid="scenario-share-modal">
        <div>
          <FieldLabel>{t("scenarioCollab.visibilityLabel")}</FieldLabel>
          <Select
            className="w-full"
            value={visibility}
            disabled={busy}
            onChange={(e) => void handleVisibilityChange(e.target.value as ScenarioVisibility)}
          >
            <option value="PRIVATE">{t("scenarioCollab.visPrivate")}</option>
            <option value="SHARED">{t("scenarioCollab.visShared")}</option>
            <option value="ORG">{t("scenarioCollab.visOrg")}</option>
          </Select>
        </div>

        <div className="grid grid-cols-1 md:grid-cols-3 gap-2">
          <div>
            <FieldLabel>{t("scenarioCollab.subjectTypeLabel")}</FieldLabel>
            <Select
              className="w-full"
              value={subjectType}
              onChange={(e) => setSubjectType(e.target.value as "USER" | "GROUP")}
            >
              <option value="USER">{t("scenarioCollab.subjectUser")}</option>
              <option value="GROUP">{t("scenarioCollab.subjectGroup")}</option>
            </Select>
          </div>
          <div>
            <FieldLabel>{t("scenarioCollab.subjectIdLabel")}</FieldLabel>
            <Input
              className="w-full"
              value={subjectId}
              onChange={(e) => setSubjectId(e.target.value)}
              placeholder={t("scenarioCollab.subjectIdPlaceholder")}
            />
          </div>
          <div>
            <FieldLabel>{t("scenarioCollab.roleLabel")}</FieldLabel>
            <Select
              className="w-full"
              value={role}
              onChange={(e) => setRole(e.target.value as ScenarioShareRole)}
            >
              <option value="VIEWER">{t("scenarioCollab.roleViewer")}</option>
              <option value="CONTRIBUTOR">{t("scenarioCollab.roleContributor")}</option>
              <option value="OWNER">{t("scenarioCollab.roleOwner")}</option>
            </Select>
          </div>
        </div>

        <div className="flex justify-end">
          <Button
            size="sm"
            variant="primary"
            icon={<UserPlus size={13} />}
            disabled={busy || !subjectId.trim()}
            onClick={() => void handleAddShare()}
          >
            {t("scenarioCollab.addShareBtn")}
          </Button>
        </div>

        {err && <Callout tone="danger">{err}</Callout>}

        <div className="flex flex-col gap-1.5">
          {shares.length === 0 ? (
            <div className="text-[12px] py-3 text-center" style={{ color: "var(--text-muted)" }}>
              {t("scenarioCollab.noShares")}
            </div>
          ) : (
            shares.map((sh) => (
              <div
                key={sh.id}
                className="flex items-center justify-between gap-2 rounded-lg border px-3 py-2 text-[12px]"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
              >
                <div className="flex items-center gap-2 min-w-0">
                  <Users size={13} style={{ color: "var(--text-muted)" }} />
                  <Badge tone="neutral">{sh.subjectType === "GROUP" ? t("scenarioCollab.subjectGroup") : t("scenarioCollab.subjectUser")}</Badge>
                  <span className="font-mono-num font-medium truncate">{sh.subjectId}</span>
                  <Badge tone={sh.role === "OWNER" ? "blue" : sh.role === "CONTRIBUTOR" ? "amber" : "neutral"}>
                    {roleLabel(sh.role)}
                  </Badge>
                </div>
                <Button
                  size="xs"
                  variant="danger"
                  icon={<Trash2 size={11} />}
                  disabled={busy}
                  onClick={() => void handleRemove(sh.id)}
                >
                  {t("scenarioCollab.removeShareBtn")}
                </Button>
              </div>
            ))
          )}
        </div>
      </div>
    </Modal>
  );
}

export function ScenarioRebaseModal({
  open,
  onClose,
  session,
  scenarioId,
  onRebased,
}: {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  scenarioId: string;
  onRebased: (detail: ScenarioDetail) => void;
}) {
  const { t } = useTranslation();
  const { toast } = useToast();
  const [busy, setBusy] = useState(false);
  const [conflicts, setConflicts] = useState<RebaseConflict[]>([]);
  const [strategies, setStrategies] = useState<Record<string, "KEEP_SCENARIO" | "TAKE_BASELINE" | "SET_VALUE">>({});
  const [customValues, setCustomValues] = useState<Record<string, string>>({});
  const [criteriaErr, setCriteriaErr] = useState<{ step: number; action: string; reason: string } | null>(null);
  const [generalErr, setGeneralErr] = useState("");

  useEffect(() => {
    if (!open) {
      setConflicts([]);
      setStrategies({});
      setCustomValues({});
      setCriteriaErr(null);
      setGeneralErr("");
    }
  }, [open]);

  const conflictKey = (c: RebaseConflict) => `${c.objectType}:${c.objectPk}:${c.property}`;

  const runRebase = async (withResolutions: boolean) => {
    setBusy(true);
    setCriteriaErr(null);
    setGeneralErr("");
    try {
      const resolutions: RebaseResolution[] = withResolutions
        ? conflicts.map((c) => {
            const key = conflictKey(c);
            const strategy = strategies[key] || "KEEP_SCENARIO";
            return {
              objectType: c.objectType,
              objectPk: c.objectPk,
              property: c.property,
              strategy,
              ...(strategy === "SET_VALUE" ? { value: customValues[key] ?? "" } : {}),
            };
          })
        : [];
      const res = await rebaseScenario(session, scenarioId, resolutions);
      toast(
        t("scenarioCollab.rebaseSuccess", {
          objects: res.rebasedObjects,
          props: res.fastForwardedProperties,
          resolved: res.resolvedConflicts,
        }),
        { tone: "success" },
      );
      onRebased(res.scenario);
      onClose();
    } catch (e) {
      if (e instanceof ApiError && e.errorCode === "REBASE_CONFLICT" && Array.isArray(e.details?.conflicts)) {
        const list = e.details.conflicts as RebaseConflict[];
        setConflicts(list);
        const initStrat: Record<string, "KEEP_SCENARIO" | "TAKE_BASELINE" | "SET_VALUE"> = {};
        for (const c of list) {
          initStrat[conflictKey(c)] = "KEEP_SCENARIO";
        }
        setStrategies(initStrat);
      } else if (e instanceof ApiError && e.errorCode === "REBASE_CRITERIA_VIOLATED") {
        setCriteriaErr({
          step: Number(e.details?.stepSeq ?? 0),
          action: String(e.details?.actionType ?? ""),
          reason: String(e.details?.reason ?? e.message),
        });
      } else {
        setGeneralErr(translateApiError(e, t));
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t("scenarioCollab.rebaseModalTitle")}
      width={780}
      footer={
        <>
          <Button onClick={onClose}>{t("common.cancel")}</Button>
          {conflicts.length > 0 ? (
            <Button
              variant="primary"
              icon={<GitMerge size={13} />}
              disabled={busy}
              onClick={() => void runRebase(true)}
              data-testid="rebase-apply-resolutions-btn"
            >
              {t("scenarioCollab.rebaseResolveBtn")}
            </Button>
          ) : (
            <Button
              variant="primary"
              icon={<GitMerge size={13} />}
              disabled={busy}
              onClick={() => void runRebase(false)}
              data-testid="rebase-run-btn"
            >
              {t("scenarioCollab.rebaseRunBtn")}
            </Button>
          )}
        </>
      }
    >
      <div className="flex flex-col gap-3" data-testid="scenario-rebase-modal">
        <p className="text-[12.5px]" style={{ color: "var(--text-secondary)" }}>
          {t("scenarioCollab.rebaseIntro")}
        </p>

        {criteriaErr && (
          <Callout tone="danger">
            <div className="flex flex-col gap-1">
              <strong className="inline-flex items-center gap-1.5">
                <AlertTriangle size={13} />
                {t("scenarioCollab.criteriaViolatedTitle", { step: criteriaErr.step, action: criteriaErr.action })}
              </strong>
              <span className="text-[12px]">{criteriaErr.reason}</span>
            </div>
          </Callout>
        )}

        {generalErr && <Callout tone="danger">{generalErr}</Callout>}

        {conflicts.length > 0 && (
          <div className="flex flex-col gap-2">
            <Callout tone="warning">
              {t("scenarioCollab.conflictHeading", { count: conflicts.length })}
            </Callout>
            <div className="overflow-x-auto rounded-lg border" style={{ borderColor: "var(--border-subtle)" }}>
              <table className="w-full text-left text-[12px] border-collapse">
                <thead>
                  <tr className="border-b" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                    <th className="p-2 font-medium">{t("scenarioCollab.colObject")}</th>
                    <th className="p-2 font-medium">{t("scenarioCollab.colBase")}</th>
                    <th className="p-2 font-medium">{t("scenarioCollab.colLive")}</th>
                    <th className="p-2 font-medium">{t("scenarioCollab.colScenario")}</th>
                    <th className="p-2 font-medium">{t("scenarioCollab.colResolution")}</th>
                  </tr>
                </thead>
                <tbody>
                  {conflicts.map((c) => {
                    const key = conflictKey(c);
                    const strat = strategies[key] || "KEEP_SCENARIO";
                    return (
                      <tr key={key} className="border-b last:border-b-0" style={{ borderColor: "var(--border-subtle)" }}>
                        <td className="p-2 font-mono-num">
                          <div className="font-semibold">{c.objectType}/{c.objectPk}</div>
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>.{c.property}</div>
                        </td>
                        <td className="p-2 font-mono-num text-[11.5px]">{formatConflictVal(c.baseValue)}</td>
                        <td className="p-2 font-mono-num text-[11.5px]">{formatConflictVal(c.baselineValue)}</td>
                        <td className="p-2 font-mono-num text-[11.5px]">{formatConflictVal(c.scenarioValue)}</td>
                        <td className="p-2 min-w-[180px]">
                          <div className="flex flex-col gap-1.5">
                            <Select
                              className="w-full"
                              value={strat}
                              onChange={(e) =>
                                setStrategies((prev) => ({
                                  ...prev,
                                  [key]: e.target.value as "KEEP_SCENARIO" | "TAKE_BASELINE" | "SET_VALUE",
                                }))
                              }
                            >
                              <option value="KEEP_SCENARIO">{t("scenarioCollab.strategyKeepScenario")}</option>
                              <option value="TAKE_BASELINE">{t("scenarioCollab.strategyTakeBaseline")}</option>
                              <option value="SET_VALUE">{t("scenarioCollab.strategySetValue")}</option>
                            </Select>
                            {strat === "SET_VALUE" && (
                              <Input
                                className="w-full"
                                value={customValues[key] ?? ""}
                                onChange={(e) => setCustomValues((prev) => ({ ...prev, [key]: e.target.value }))}
                                placeholder={t("scenarioCollab.customValuePlaceholder")}
                              />
                            )}
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          </div>
        )}
      </div>
    </Modal>
  );
}
