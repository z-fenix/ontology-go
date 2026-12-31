import { AlertTriangle, CheckCircle2, Clock, FlaskConical, RefreshCw, RotateCcw, Slash } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { getObjectWritebackStatus, type SessionConfig } from "../api";
import { Badge, type BadgeTone } from "../design-system";
import type { CompiledOntology, ObjectWritebackStatus } from "../types";

export function writebackBadgeTone(status?: string): BadgeTone {
  switch ((status || "").toUpperCase()) {
    case "SYNCED":
      return "green";
    case "PENDING":
    case "RETRYING":
    case "COMPENSATED":
      return "amber";
    case "FAILED":
    case "FAILED_DLQ":
      return "red";
    case "STAGED_IN_SCENARIO":
      return "ai";
    case "DISCARDED":
    default:
      return "neutral";
  }
}

export function writebackBadgeLabel(status: string, t: (k: string) => string): string {
  switch (status.toUpperCase()) {
    case "PENDING":
      return t("writebackStatus.statusPending");
    case "SYNCED":
      return t("writebackStatus.statusSynced");
    case "RETRYING":
      return t("writebackStatus.statusRetrying");
    case "FAILED":
      return t("writebackStatus.statusFailed");
    case "FAILED_DLQ":
      return t("writebackStatus.statusFailedDlq");
    case "COMPENSATED":
      return t("writebackStatus.statusCompensated");
    case "DISCARDED":
      return t("writebackStatus.statusDiscarded");
    case "STAGED_IN_SCENARIO":
      return t("writebackStatus.statusStagedInScenario");
    default:
      return status;
  }
}

function writebackIcon(status?: string) {
  switch ((status || "").toUpperCase()) {
    case "SYNCED":
      return <CheckCircle2 size={10} />;
    case "PENDING":
      return <Clock size={10} />;
    case "RETRYING":
      return <RefreshCw size={10} />;
    case "FAILED":
    case "FAILED_DLQ":
      return <AlertTriangle size={10} />;
    case "COMPENSATED":
      return <RotateCcw size={10} />;
    case "STAGED_IN_SCENARIO":
      return <FlaskConical size={10} />;
    case "DISCARDED":
      return <Slash size={10} />;
    default:
      return null;
  }
}

export interface WritebackStatusBadgeProps {
  status?: ObjectWritebackStatus | null;
  compact?: boolean;
}

export function WritebackStatusBadge({ status, compact }: WritebackStatusBadgeProps) {
  const { t } = useTranslation();
  const overall = status?.overallStatus || (status?.stagedInScenario ? "STAGED_IN_SCENARIO" : "");
  if (!overall) {
    return compact ? (
      <span className="text-[11px]" style={{ color: "var(--text-faint)" }}>
        —
      </span>
    ) : null;
  }

  const tooltipLines = (status?.sinks ?? []).map((s) => {
    const parts = [`${s.sinkName}: ${writebackBadgeLabel(s.status, t)}`];
    if (s.attempts > 0) parts.push(t("writebackStatus.attemptsLabel", { count: s.attempts }));
    if (s.lastDeliveredAt) parts.push(t("writebackStatus.lastDeliveredLabel", { time: s.lastDeliveredAt }));
    if (s.lastError) parts.push(t("writebackStatus.lastErrorLabel", { error: s.lastError }));
    return parts.join(" · ");
  });
  const titleText = tooltipLines.length > 0 ? tooltipLines.join("\n") : writebackBadgeLabel(overall, t);

  return (
    <span title={titleText} data-testid={`writeback-status-badge-${overall}`}>
      <Badge tone={writebackBadgeTone(overall)} className="text-[10.5px] inline-flex items-center gap-1">
        {writebackIcon(overall)}
        <span>{compact ? writebackBadgeLabel(overall, t) : `${t("writebackStatus.headerLabel")}: ${writebackBadgeLabel(overall, t)}`}</span>
      </Badge>
    </span>
  );
}

export interface ObjectWritebackStatusHeaderBadgeProps {
  session: SessionConfig;
  ontology?: CompiledOntology | null;
  objectType: string;
  pk: string;
}

export function ObjectWritebackStatusHeaderBadge({
  session,
  ontology,
  objectType,
  pk,
}: ObjectWritebackStatusHeaderBadgeProps) {
  const [status, setStatus] = useState<ObjectWritebackStatus | null>(null);

  const hasDeclaredSinks = useMemo(() => {
    const sinks = Object.values(ontology?.writebackSinks ?? {});
    return sinks.some((s) => s && s.enabled !== false && s.objectType === objectType);
  }, [ontology?.writebackSinks, objectType]);

  useEffect(() => {
    if (!objectType || !pk || (!hasDeclaredSinks && !session.scenarioId)) {
      setStatus(null);
      return;
    }
    let active = true;
    getObjectWritebackStatus(session, objectType, pk)
      .then((res) => {
        if (active) setStatus(res);
      })
      .catch(() => {
        if (active) setStatus(null);
      });
    return () => {
      active = false;
    };
  }, [
    session.ontology,
    session.token,
    session.actor,
    session.scenarioId,
    session.branch,
    objectType,
    pk,
    hasDeclaredSinks,
  ]);

  if (!status?.overallStatus && !status?.stagedInScenario) return null;
  return <WritebackStatusBadge status={status} />;
}
