import { useCallback, useEffect, useState } from "react";
import { Pause, Play, RefreshCw, ShieldCheck, Square } from "lucide-react";
import { useTranslation } from "react-i18next";
import {
  listMigrationBackfills,
  listVectorBackfills,
  resumeMigrationBackfill,
  startVectorBackfill,
  transitionVectorBackfill,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Input, Select, type BadgeTone } from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { MigrationBackfillJob, VectorBackfillJob } from "../types";

export interface MigrationBackfillJobsCardProps {
  session: SessionConfig;
  initialJobs?: MigrationBackfillJob[];
  initialVectorJobs?: VectorBackfillJob[];
  onCountChange?: (count: number) => void;
}

function statusTone(status: string): BadgeTone {
  switch (status) {
    case "SUCCEEDED":
      return "green";
    case "RUNNING":
      return "blue";
    case "FAILED":
      return "red";
    default:
      return "amber";
  }
}

export function MigrationBackfillJobsCard({
  session,
  initialJobs,
  initialVectorJobs,
  onCountChange,
}: MigrationBackfillJobsCardProps) {
  const { t } = useTranslation();
  const [jobs, setJobs] = useState<MigrationBackfillJob[]>(initialJobs ?? []);
  const [loading, setLoading] = useState(initialJobs === undefined);
  const [err, setErr] = useState("");
  const [resumingId, setResumingId] = useState<string | null>(null);

  // Resumable vector re-embedding backfill state.
  const [vecJobs, setVecJobs] = useState<VectorBackfillJob[]>(initialVectorJobs ?? []);
  const [vecLoading, setVecLoading] = useState(false);
  const [vecErr, setVecErr] = useState("");
  const [vecType, setVecType] = useState("");
  const [vecProp, setVecProp] = useState("_default");
  const [vecMode, setVecMode] = useState<"live" | "deterministic" | "text">("live");
  const [vecStarting, setVecStarting] = useState(false);
  const [vecBusyId, setVecBusyId] = useState<string | null>(null);

  const loadVectorJobs = useCallback(async () => {
    setVecLoading(true);
    setVecErr("");
    try {
      const list = await listVectorBackfills(session);
      setVecJobs(list);
    } catch (e) {
      setVecErr(translateApiError(e, t));
    } finally {
      setVecLoading(false);
    }
  }, [session.ontology, session.token, session.actor, session.groups, t]);

  useEffect(() => {
    if (initialVectorJobs !== undefined) {
      setVecJobs(initialVectorJobs);
      return;
    }
    void loadVectorJobs();
  }, [initialVectorJobs, loadVectorJobs]);

  const handleStartVectorBackfill = async () => {
    if (!vecType.trim()) return;
    setVecStarting(true);
    setVecErr("");
    try {
      const created = await startVectorBackfill(session, {
        objectType: vecType.trim(),
        property: vecProp.trim() || "_default",
        embeddingMode: vecMode,
        batchSize: 200,
        rateLimitRps: 50,
      });
      setVecJobs((prev) => [created, ...prev]);
      setVecType("");
    } catch (e) {
      setVecErr(translateApiError(e, t));
    } finally {
      setVecStarting(false);
    }
  };

  const handleVectorAction = async (jobId: string, action: "pause" | "resume" | "cancel") => {
    setVecBusyId(jobId);
    setVecErr("");
    try {
      const updated = await transitionVectorBackfill(session, jobId, action);
      setVecJobs((prev) => prev.map((j) => (j.id === jobId ? updated : j)));
    } catch (e) {
      setVecErr(translateApiError(e, t));
    } finally {
      setVecBusyId(null);
    }
  };

  const load = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      const list = await listMigrationBackfills(session);
      setJobs(list);
      onCountChange?.(list.length);
    } catch (e) {
      setErr(`${t("ontology.backfillLoadFailed")}: ${translateApiError(e, t)}`);
    } finally {
      setLoading(false);
    }
  }, [session.ontology, session.token, session.actor, session.groups, t, onCountChange]);

  useEffect(() => {
    if (initialJobs !== undefined) {
      setJobs(initialJobs);
      onCountChange?.(initialJobs.length);
      return;
    }
    void load();
  }, [initialJobs, load, onCountChange]);

  const handleResume = async (jobId: string) => {
    setResumingId(jobId);
    setErr("");
    try {
      const updated = await resumeMigrationBackfill(session, jobId);
      setJobs((prev) => prev.map((j) => (j.id === jobId ? updated : j)));
    } catch (e) {
      setErr(`${t("ontology.backfillResumeFailed")}: ${translateApiError(e, t)}`);
    } finally {
      setResumingId(null);
    }
  };

  const statusLabel = (status: string): string => {
    switch (status) {
      case "PENDING":
        return t("ontology.backfillStatusPending");
      case "RUNNING":
        return t("ontology.backfillStatusRunning");
      case "SUCCEEDED":
        return t("ontology.backfillStatusSucceeded");
      case "FAILED":
        return t("ontology.backfillStatusFailed");
      default:
        return status;
    }
  };

  const modeLabel = (mode: string): string =>
    mode === "TRANSFORM_EXPR" ? t("ontology.backfillModeTransform") : t("ontology.backfillModeDefault");

  return (
    <div
      className="rounded-lg border p-3.5 flex flex-col gap-3"
      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
      data-testid="migration-backfill-jobs-card"
    >
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="text-[12.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
            {t("ontology.backfillTitle")}
          </div>
          <div className="text-[11px] mt-0.5" style={{ color: "var(--text-muted)" }}>
            {t("ontology.backfillSubtitle")}
          </div>
        </div>
        <Button
          size="xs"
          variant="default"
          icon={<RefreshCw size={11} className={loading ? "animate-spin" : undefined} />}
          onClick={() => void load()}
          disabled={loading}
          data-testid="refresh-migration-backfills"
        >
          {t("ontology.backfillRefresh")}
        </Button>
      </div>

      {err && <Callout tone="danger">{err}</Callout>}

      {jobs.length === 0 && !loading ? (
        <div
          className="rounded-md border px-3 py-3 text-[11.5px] text-center"
          style={{
            borderColor: "var(--border-subtle)",
            background: "var(--bg-surface)",
            color: "var(--text-muted)",
          }}
          data-testid="migration-backfills-empty"
        >
          {t("ontology.backfillEmpty")}
        </div>
      ) : (
        <div className="flex flex-col gap-2.5">
          {jobs.map((job) => {
            const done = job.processedRows + job.skippedEditedRows;
            const total = Math.max(job.totalEstimated, done, 1);
            const pct = job.status === "SUCCEEDED" ? 100 : Math.min(100, Math.round((done / total) * 100));
            return (
              <div
                key={job.id}
                className="rounded-md border p-3 flex flex-col gap-2 text-[12px]"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                data-testid={`migration-backfill-job-${job.id}`}
              >
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-2 min-w-0 flex-wrap">
                    <strong className="font-mono-num" style={{ color: "var(--text-primary)" }}>
                      {job.objectType}.{job.property}
                    </strong>
                    <Badge tone="neutral">{modeLabel(job.mode)}</Badge>
                    <Badge tone={statusTone(job.status)}>{statusLabel(job.status)}</Badge>
                  </div>
                  {job.status === "FAILED" && (
                    <Button
                      size="xs"
                      variant="primary"
                      icon={<Play size={11} />}
                      loading={resumingId === job.id}
                      onClick={() => void handleResume(job.id)}
                      data-testid={`resume-backfill-${job.id}`}
                    >
                      {resumingId === job.id ? t("ontology.backfillResuming") : t("ontology.backfillResume")}
                    </Button>
                  )}
                </div>

                {job.expr && (
                  <div
                    className="rounded px-2 py-1 font-mono-num text-[11px] overflow-x-auto"
                    style={{ background: "var(--bg-surface-muted)", color: "var(--text-secondary)" }}
                  >
                    {job.expr}
                  </div>
                )}

                <div className="flex flex-col gap-1">
                  <div className="flex items-center justify-between gap-2 text-[11px] font-mono-num" style={{ color: "var(--text-secondary)" }}>
                    <span>
                      {t("ontology.backfillProgress", {
                        processed: job.processedRows.toLocaleString(),
                        total: job.totalEstimated.toLocaleString(),
                      })}
                    </span>
                    <span>{pct}%</span>
                  </div>
                  <div
                    className="h-1.5 w-full rounded-full overflow-hidden"
                    style={{ background: "var(--bg-surface-muted)" }}
                  >
                    <div
                      className="h-full rounded-full transition-all"
                      style={{
                        width: `${pct}%`,
                        background:
                          job.status === "FAILED"
                            ? "var(--danger-text)"
                            : job.status === "SUCCEEDED"
                              ? "var(--success-text)"
                              : "var(--accent-primary)",
                      }}
                    />
                  </div>
                </div>

                <div className="flex items-center justify-between gap-2 flex-wrap text-[11px]" style={{ color: "var(--text-muted)" }}>
                  <span className="inline-flex items-center gap-1" data-testid={`backfill-skipped-${job.id}`}>
                    <ShieldCheck size={12} style={{ color: "var(--success-text)" }} />
                    {t("ontology.backfillSkippedEdited", { count: job.skippedEditedRows.toLocaleString() })}
                  </span>
                  <span className="font-mono-num">
                    v{job.ontologyVersion}
                    {job.lastPk ? ` · ${t("ontology.backfillCursor")}: ${job.lastPk}` : ""}
                  </span>
                </div>

                {job.status === "FAILED" && job.lastError && (
                  <Callout tone="danger">{job.lastError}</Callout>
                )}
              </div>
            );
          })}
        </div>
      )}

      {/* Resumable Vector Re-embedding Backfill Panel */}
      <div
        className="mt-1 pt-3 border-t flex flex-col gap-2.5"
        style={{ borderColor: "var(--border-subtle)" }}
        data-testid="vector-backfill-jobs-panel"
      >
        <div className="flex items-start justify-between gap-2">
          <div>
            <div className="text-[12.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
              {t("timeseriesSpatialSuggestExports.vectorBackfillTitle")}
            </div>
            <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
              {t("timeseriesSpatialSuggestExports.vectorBackfillSubtitle")}
            </div>
          </div>
          <Button
            size="xs"
            icon={<RefreshCw size={11} className={vecLoading ? "animate-spin" : undefined} />}
            onClick={() => void loadVectorJobs()}
            disabled={vecLoading}
          >
            {t("ontology.backfillRefresh")}
          </Button>
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-4 gap-2">
          <Input
            value={vecType}
            onChange={(e) => setVecType(e.target.value)}
            placeholder={t("timeseriesSpatialSuggestExports.vectorBackfillTypePlaceholder")}
            className="h-7 text-[11.5px] font-mono"
            data-testid="vector-backfill-type-input"
          />
          <Input
            value={vecProp}
            onChange={(e) => setVecProp(e.target.value)}
            placeholder={t("timeseriesSpatialSuggestExports.vectorBackfillPropPlaceholder")}
            className="h-7 text-[11.5px] font-mono"
          />
          <Select
            value={vecMode}
            onChange={(e) => setVecMode(e.target.value as "live" | "deterministic" | "text")}
            className="h-7 text-[11.5px]"
            data-testid="vector-backfill-mode-select"
          >
            <option value="live">{t("timeseriesSpatialSuggestExports.vectorBackfillModeLive")}</option>
            <option value="deterministic">{t("timeseriesSpatialSuggestExports.vectorBackfillModeDeterministic")}</option>
            <option value="text">{t("timeseriesSpatialSuggestExports.vectorBackfillModeText")}</option>
          </Select>
          <Button
            size="xs"
            variant="primary"
            loading={vecStarting}
            disabled={!vecType.trim()}
            onClick={() => void handleStartVectorBackfill()}
            data-testid="vector-backfill-start-btn"
          >
            {t("timeseriesSpatialSuggestExports.vectorBackfillStartBtn")}
          </Button>
        </div>

        {vecErr && <Callout tone="danger">{vecErr}</Callout>}

        {vecJobs.length === 0 ? (
          <div
            className="rounded-md border px-3 py-2.5 text-[11.5px] text-center"
            style={{
              borderColor: "var(--border-subtle)",
              background: "var(--bg-surface)",
              color: "var(--text-muted)",
            }}
          >
            {t("timeseriesSpatialSuggestExports.vectorBackfillEmpty")}
          </div>
        ) : (
          <div className="flex flex-col gap-2">
            {vecJobs.map((vj) => (
              <div
                key={vj.id}
                className="rounded-md border p-2.5 flex flex-col gap-1.5 text-[11.5px]"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                data-testid={`vector-backfill-job-${vj.id}`}
              >
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-1.5 flex-wrap">
                    <strong className="font-mono" style={{ color: "var(--text-primary)" }}>
                      {vj.objectType}.{vj.property}
                    </strong>
                    <Badge tone="neutral" mono>{vj.embeddingMode}</Badge>
                    <Badge tone={statusTone(vj.status)} mono>
                      {vj.status === "PAUSED"
                        ? t("timeseriesSpatialSuggestExports.vectorBackfillStatusPaused")
                        : vj.status === "CANCELLED"
                          ? t("timeseriesSpatialSuggestExports.vectorBackfillStatusCancelled")
                          : vj.status}
                    </Badge>
                  </div>
                  <div className="flex items-center gap-1">
                    {(vj.status === "PENDING" || vj.status === "RUNNING") && (
                      <Button
                        size="xs"
                        icon={<Pause size={10} />}
                        loading={vecBusyId === vj.id}
                        onClick={() => void handleVectorAction(vj.id, "pause")}
                        data-testid={`vector-backfill-pause-${vj.id}`}
                      >
                        {t("timeseriesSpatialSuggestExports.vectorBackfillPauseBtn")}
                      </Button>
                    )}
                    {(vj.status === "PAUSED" || vj.status === "FAILED") && (
                      <Button
                        size="xs"
                        variant="primary"
                        icon={<Play size={10} />}
                        loading={vecBusyId === vj.id}
                        onClick={() => void handleVectorAction(vj.id, "resume")}
                        data-testid={`vector-backfill-resume-${vj.id}`}
                      >
                        {t("timeseriesSpatialSuggestExports.vectorBackfillResumeBtn")}
                      </Button>
                    )}
                    {vj.status !== "SUCCEEDED" && vj.status !== "CANCELLED" && (
                      <Button
                        size="xs"
                        icon={<Square size={10} />}
                        loading={vecBusyId === vj.id}
                        onClick={() => void handleVectorAction(vj.id, "cancel")}
                        data-testid={`vector-backfill-cancel-${vj.id}`}
                      >
                        {t("timeseriesSpatialSuggestExports.vectorBackfillCancelBtn")}
                      </Button>
                    )}
                  </div>
                </div>
                <div className="flex items-center justify-between font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
                  <span>
                    {vj.processedRows.toLocaleString()} / {Math.max(vj.totalEstimated, vj.processedRows).toLocaleString()}
                  </span>
                  <span>
                    {vj.lastPk ? `cursor=${vj.lastPk}` : ""} · {vj.rateLimitRps} rps
                  </span>
                </div>
                {vj.errorSummary && <Callout tone="danger">{vj.errorSummary}</Callout>}
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
