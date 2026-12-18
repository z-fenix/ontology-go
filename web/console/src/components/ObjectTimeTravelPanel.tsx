import { ArrowRight, Clock, History, Lock, RefreshCw, Rewind } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { getObjectAtTimestamp, getObjectHistory, type SessionConfig } from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, EmptyState, Input, Spinner, type BadgeTone } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveLabel } from "../i18n/ontology";
import type { CompiledOntology, ObjectHistorySnapshot, ObjectView } from "../types";

interface Props {
  ontology: CompiledOntology;
  session: SessionConfig;
  object: ObjectView;
}

function opTone(op: string): BadgeTone {
  switch (op.toUpperCase()) {
    case "CREATE":
      return "green";
    case "MODIFY":
      return "blue";
    case "DELETE":
      return "red";
    case "SYNC":
      return "ai";
    default:
      return "neutral";
  }
}

function fmt(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "object") return JSON.stringify(v);
  return String(v);
}

export function ObjectTimeTravelPanel({ ontology, session, object }: Props) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const ot = ontology.objectTypes[object.type];

  const [snapshots, setSnapshots] = useState<ObjectHistorySnapshot[]>([]);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");

  const [asOfInput, setAsOfInput] = useState<string>(() => new Date().toISOString());
  const [asOfBusy, setAsOfBusy] = useState(false);
  const [asOfResult, setAsOfResult] = useState<ObjectView | null>(null);
  const [asOfErr, setAsOfErr] = useState("");
  const [asOfTimestamp, setAsOfTimestamp] = useState("");

  const loadHistory = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      const res = await getObjectHistory(session, object.type, object.pk, 50);
      setSnapshots(res.snapshots ?? []);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, [session, object.type, object.pk]);

  useEffect(() => {
    setAsOfResult(null);
    setAsOfErr("");
    void loadHistory();
  }, [loadHistory]);

  const runTimeTravel = async (ts: string) => {
    const clean = ts.trim();
    if (!clean) return;
    setAsOfInput(clean);
    setAsOfBusy(true);
    setAsOfErr("");
    try {
      const snap = await getObjectAtTimestamp(session, object.type, object.pk, clean);
      setAsOfResult(snap);
      setAsOfTimestamp(clean);
    } catch (e) {
      setAsOfResult(null);
      setAsOfErr((e as Error).message);
    } finally {
      setAsOfBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-3" data-testid="object-time-travel-panel">
      {/* As-Of Point-in-Time Query Bar */}
      <Card>
        <CardHeader
          title={
            <span className="flex items-center gap-1.5">
              <Rewind size={13} style={{ color: "var(--accent)" }} />
              {isEn ? "Time-Travel Snapshot Query (?asOf)" : "时间旅行快照查询 (?asOf)"}
            </span>
          }
          action={
            <Button size="xs" icon={<RefreshCw size={11} />} onClick={() => void loadHistory()} loading={loading} />
          }
        />
        <CardBody className="flex flex-col gap-2.5">
          <div className="flex items-center gap-2">
            <Input
              value={asOfInput}
              onChange={(e) => setAsOfInput(e.target.value)}
              placeholder="2026-12-18T10:00:00Z"
              className="h-8 text-[12px] font-mono-num flex-1"
              data-testid="timetravel-asof-input"
            />
            <Button
              size="xs"
              variant="primary"
              icon={<Clock size={12} />}
              loading={asOfBusy}
              onClick={() => void runTimeTravel(asOfInput)}
              data-testid="timetravel-query-btn"
            >
              {isEn ? "Inspect As-Of" : "重建历史快照"}
            </Button>
          </div>
          {asOfErr && <Callout tone="warning">{asOfErr}</Callout>}
          {asOfResult && (
            <div
              className="rounded-lg border p-2.5 flex flex-col gap-2"
              style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
              data-testid="timetravel-snapshot-result"
            >
              <div className="flex items-center justify-between gap-2 text-[11.5px]">
                <Badge tone="ai" mono>asOf: {asOfTimestamp}</Badge>
                <Badge tone="blue" mono>v{asOfResult.version}</Badge>
              </div>
              <div className="grid grid-cols-2 gap-1.5 text-[11.5px]">
                {Object.entries(asOfResult.properties ?? {}).map(([k, v]) => {
                  const isR = (asOfResult.__redacted ?? []).includes(k);
                  return (
                    <div key={k} className="rounded border px-2 py-1" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                      <div className="text-[10px]" style={{ color: "var(--text-muted)" }}>
                        {resolveLabel(ot?.properties?.[k], locale, k)}
                      </div>
                      <div className="font-mono-num font-medium truncate">
                        {isR ? <Badge tone="amber"><Lock size={9} /> {isEn ? "Redacted" : "脱敏"}</Badge> : fmt(v)}
                      </div>
                    </div>
                  );
                })}
              </div>
            </div>
          )}
        </CardBody>
      </Card>

      {/* Version Timeline & Field-Level Diffs */}
      <Card>
        <CardHeader
          title={
            <span className="flex items-center gap-1.5">
              <History size={13} style={{ color: "var(--accent)" }} />
              {isEn ? "Version History & Field Diffs" : "对象版本变更时间线与字段级 Diff"}
            </span>
          }
          action={<Badge mono>{snapshots.length}</Badge>}
        />
        <CardBody className="py-2.5">
          {err && <Callout tone="danger">{err}</Callout>}
          {loading ? (
            <div className="py-6 text-center"><Spinner /></div>
          ) : snapshots.length === 0 ? (
            <EmptyState
              title={isEn ? "No version snapshots recorded yet" : "该对象尚未产生版本快照"}
              description={
                isEn
                  ? "Every Action write or Indexer sync automatically appends an immutable before/after snapshot here."
                  : "执行任意 Action 回写或 Indexer 同步后，此处会自动记录不可变的前后字段级 Diff 快照。"
              }
            />
          ) : (
            <div className="flex flex-col gap-2.5">
              {snapshots.map((sn) => {
                const redSet = new Set(sn.__redacted ?? []);
                return (
                  <div
                    key={sn.id}
                    className="rounded-lg border p-2.5 flex flex-col gap-1.5"
                    style={{ borderColor: "var(--border-subtle)" }}
                    data-testid={`history-snap-v${sn.version}`}
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex items-center gap-1.5 flex-wrap">
                        <Badge tone="blue" mono>v{sn.version}</Badge>
                        <Badge tone={opTone(sn.op)} mono>{sn.op}</Badge>
                        <Badge tone="neutral" mono>{sn.source}</Badge>
                        <span className="text-[11px] font-mono-num" style={{ color: "var(--text-secondary)" }}>
                          {sn.actor || "system"}
                        </span>
                      </div>
                      <div className="flex items-center gap-1.5">
                        <span className="text-[10.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                          {new Date(sn.recordedAt).toLocaleString()}
                        </span>
                        <Button
                          size="xs"
                          icon={<Rewind size={10} />}
                          onClick={() => void runTimeTravel(sn.recordedAt)}
                        >
                          {isEn ? "Snapshot" : "回溯"}
                        </Button>
                      </div>
                    </div>

                    {(sn.changedFields ?? []).length > 0 && (
                      <div className="flex flex-col gap-1 pt-1 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                        {sn.changedFields.slice(0, 8).map((field) => {
                          const isR = redSet.has(field);
                          return (
                            <div key={field} className="flex items-center gap-1.5 text-[11.5px] font-mono-num flex-wrap">
                              <span className="font-semibold" style={{ color: "var(--text-secondary)" }}>
                                {resolveLabel(ot?.properties?.[field], locale, field)}:
                              </span>
                              {isR ? (
                                <Badge tone="amber"><Lock size={9} /> {isEn ? "Redacted" : "脱敏"}</Badge>
                              ) : (
                                <>
                                  <span className="line-through opacity-60">{fmt(sn.beforeProps?.[field])}</span>
                                  <ArrowRight size={10} />
                                  <span style={{ color: "var(--accent)" }}>{fmt(sn.afterProps?.[field])}</span>
                                </>
                              )}
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </CardBody>
      </Card>
    </div>
  );
}
