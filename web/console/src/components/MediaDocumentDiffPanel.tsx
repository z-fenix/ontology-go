import { GitCompare, History, Upload } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { diffMediaDocumentVersions, listMediaDocumentVersions, type SessionConfig } from "../api";
import { Badge, Button, Callout, FieldLabel, Modal, SegmentedControl, Select, Spinner } from "../design-system";
import { getCurrentLocale } from "../i18n";
import type { MediaDocument, MediaDocumentDiffResult, MediaDocumentVersion } from "../types";

export interface MediaDocumentDiffPanelProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  document: MediaDocument | null;
  onRequestUploadNewVersion?: (doc: MediaDocument) => void;
}

export function MediaDocumentDiffPanel({
  open,
  onClose,
  session,
  document: doc,
  onRequestUploadNewVersion,
}: MediaDocumentDiffPanelProps) {
  const isEn = getCurrentLocale() === "en-US";

  const [versions, setVersions] = useState<MediaDocumentVersion[]>([]);
  const [fromVer, setFromVer] = useState<number>(1);
  const [toVer, setToVer] = useState<number>(1);
  const [diff, setDiff] = useState<MediaDocumentDiffResult | null>(null);
  const [viewMode, setViewMode] = useState<"lines" | "chunks" | "timeline">("lines");
  const [loading, setLoading] = useState(false);
  const [errMsg, setErrMsg] = useState("");

  const loadDiff = useCallback(
    async (targetDoc: MediaDocument, fromV: number, toV: number) => {
      setLoading(true);
      setErrMsg("");
      try {
        const d = await diffMediaDocumentVersions(session, targetDoc.mediaSetId, targetDoc.id, fromV, toV);
        setDiff(d);
      } catch (e) {
        setErrMsg((e as Error).message);
        setDiff(null);
      } finally {
        setLoading(false);
      }
    },
    [session],
  );

  useEffect(() => {
    if (!open || !doc) return;
    let active = true;
    setLoading(true);
    setErrMsg("");
    void (async () => {
      try {
        const list = await listMediaDocumentVersions(session, doc.mediaSetId, doc.id);
        if (!active) return;
        setVersions(list);
        const latest = list[0]?.versionNum || 1;
        const prev = list.length >= 2 ? list[1].versionNum : latest;
        setFromVer(prev);
        setToVer(latest);
        if (list.length > 0) {
          const d = await diffMediaDocumentVersions(session, doc.mediaSetId, doc.id, prev, latest);
          if (active) setDiff(d);
        }
      } catch (e) {
        if (active) setErrMsg((e as Error).message);
      } finally {
        if (active) setLoading(false);
      }
    })();
    return () => {
      active = false;
    };
  }, [open, doc, session]);

  return (
    <Modal
      open={open}
      onClose={onClose}
      width={980}
      title={
        <div className="flex items-center gap-2 flex-wrap">
          <GitCompare size={15} style={{ color: "var(--accent)" }} />
          <span>{isEn ? "Document Version Timeline & Diff" : "文档多版本时间线与逐段 Diff 对比"}</span>
          {doc && (
            <Badge tone="blue" mono>
              {doc.logicalDocKey || doc.filename} · v{doc.versionNum || 1}
            </Badge>
          )}
        </div>
      }
    >
      {!doc ? null : (
        <div className="flex flex-col gap-3" data-testid="media-doc-diff-panel">
          {/* Controls bar */}
          <div className="flex items-end justify-between gap-3 flex-wrap">
            <div className="flex items-end gap-2 flex-wrap">
              <div className="w-40">
                <FieldLabel>{isEn ? "Base Version (From)" : "基线版本 (From)"}</FieldLabel>
                <Select
                  className="w-full"
                  value={fromVer}
                  onChange={(e) => {
                    const nextFrom = Number(e.target.value);
                    setFromVer(nextFrom);
                    void loadDiff(doc, nextFrom, toVer);
                  }}
                  data-testid="diff-from-version-select"
                >
                  {versions.map((v) => (
                    <option key={v.id} value={v.versionNum}>
                      v{v.versionNum} · {v.sha256.slice(0, 7)}
                    </option>
                  ))}
                </Select>
              </div>
              <div className="w-40">
                <FieldLabel>{isEn ? "Target Version (To)" : "对比版本 (To)"}</FieldLabel>
                <Select
                  className="w-full"
                  value={toVer}
                  onChange={(e) => {
                    const nextTo = Number(e.target.value);
                    setToVer(nextTo);
                    void loadDiff(doc, fromVer, nextTo);
                  }}
                  data-testid="diff-to-version-select"
                >
                  {versions.map((v) => (
                    <option key={v.id} value={v.versionNum}>
                      v{v.versionNum} · {v.sha256.slice(0, 7)}
                    </option>
                  ))}
                </Select>
              </div>
              {onRequestUploadNewVersion && (
                <Button
                  size="sm"
                  icon={<Upload size={13} />}
                  onClick={() => {
                    onClose();
                    onRequestUploadNewVersion(doc);
                  }}
                >
                  {isEn ? "Upload New Version" : "上传新版本"}
                </Button>
              )}
            </div>

            <SegmentedControl
              value={viewMode}
              onChange={(v) => setViewMode(v as "lines" | "chunks" | "timeline")}
              options={[
                { value: "lines", label: isEn ? "Line Diff" : "逐行红绿 Diff" },
                { value: "chunks", label: isEn ? "Section / Page Diff" : "分段/页码 Diff" },
                { value: "timeline", label: isEn ? `Versions (${versions.length})` : `版本时间线 (${versions.length})` },
              ]}
            />
          </div>

          {diff && (
            <div className="flex items-center gap-2 flex-wrap" data-testid="diff-stats-bar">
              <Badge tone="neutral" mono>
                v{diff.fromVersion.versionNum} → v{diff.toVersion.versionNum}
              </Badge>
              <Badge tone="green" mono>+{diff.stats.addedLines} {isEn ? "lines" : "新增行"}</Badge>
              <Badge tone="red" mono>-{diff.stats.removedLines} {isEn ? "lines" : "删除行"}</Badge>
              <Badge tone="amber" mono>~{diff.stats.modifiedChunks} {isEn ? "modified sections" : "变更分段"}</Badge>
              {diff.identical && <Badge tone="blue">{isEn ? "Identical" : "内容一致"}</Badge>}
            </div>
          )}

          {errMsg && <Callout tone="danger">{errMsg}</Callout>}

          {loading ? (
            <div className="py-12 text-center">
              <Spinner />
            </div>
          ) : viewMode === "lines" && diff ? (
            <div
              className="rounded-[10px] border overflow-auto max-h-[460px] font-mono text-[12px]"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
              data-testid="diff-lines-view"
            >
              {diff.lines.length === 0 ? (
                <div className="p-6 text-center" style={{ color: "var(--text-muted)" }}>
                  {isEn ? "No text lines recorded." : "暂无可比对的文本行。"}
                </div>
              ) : (
                <table className="w-full border-collapse">
                  <tbody>
                    {diff.lines.map((ln, idx) => {
                      const isAdd = ln.op === "ADDED";
                      const isDel = ln.op === "REMOVED";
                      return (
                        <tr
                          key={idx}
                          style={{
                            background: isAdd
                              ? "rgba(16, 185, 129, 0.12)"
                              : isDel
                                ? "rgba(239, 68, 68, 0.12)"
                                : "transparent",
                          }}
                        >
                          <td className="px-2 py-0.5 text-right select-none w-10 text-[11px]" style={{ color: "var(--text-faint)" }}>
                            {ln.oldLine || ""}
                          </td>
                          <td className="px-2 py-0.5 text-right select-none w-10 text-[11px]" style={{ color: "var(--text-faint)" }}>
                            {ln.newLine || ""}
                          </td>
                          <td
                            className="px-1.5 py-0.5 select-none w-5 font-bold"
                            style={{ color: isAdd ? "#059669" : isDel ? "#dc2626" : "var(--text-faint)" }}
                          >
                            {isAdd ? "+" : isDel ? "-" : " "}
                          </td>
                          <td className="px-2 py-0.5 whitespace-pre-wrap break-words" style={{ color: "var(--text-primary)" }}>
                            {ln.text}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              )}
            </div>
          ) : viewMode === "chunks" && diff ? (
            <div className="flex flex-col gap-2.5 max-h-[460px] overflow-y-auto" data-testid="diff-chunks-view">
              {diff.chunks.map((c, idx) => {
                const tone =
                  c.status === "ADDED"
                    ? "green"
                    : c.status === "REMOVED"
                      ? "red"
                      : c.status === "MODIFIED"
                        ? "amber"
                        : "neutral";
                return (
                  <div
                    key={idx}
                    className="rounded-[10px] border p-3 flex flex-col gap-2"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-2">
                        <Badge tone={tone}>{c.status}</Badge>
                        <span className="text-[12.5px] font-semibold">{c.sourceLocator}</span>
                        {c.pageNumber ? <span className="text-[11px] font-mono" style={{ color: "var(--text-faint)" }}>P.{c.pageNumber}</span> : null}
                      </div>
                    </div>
                    {c.status === "MODIFIED" ? (
                      <div className="grid grid-cols-1 md:grid-cols-2 gap-2 text-[12px]">
                        <div className="rounded-[8px] border p-2.5 whitespace-pre-wrap" style={{ background: "rgba(239,68,68,0.07)", borderColor: "rgba(239,68,68,0.25)" }}>
                          <div className="text-[10.5px] font-semibold text-red-600 mb-1">v{diff.fromVersion.versionNum}</div>
                          {c.beforeContent}
                        </div>
                        <div className="rounded-[8px] border p-2.5 whitespace-pre-wrap" style={{ background: "rgba(16,185,129,0.07)", borderColor: "rgba(16,185,129,0.25)" }}>
                          <div className="text-[10.5px] font-semibold text-emerald-600 mb-1">v{diff.toVersion.versionNum}</div>
                          {c.afterContent}
                        </div>
                      </div>
                    ) : (
                      <div className="text-[12px] whitespace-pre-wrap" style={{ color: "var(--text-secondary)" }}>
                        {c.afterContent || c.beforeContent}
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          ) : (
            <div className="flex flex-col gap-2 max-h-[460px] overflow-y-auto" data-testid="diff-timeline-view">
              {versions.map((v) => (
                <div
                  key={v.id}
                  className="rounded-[10px] border p-3 flex items-center justify-between gap-3 flex-wrap"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                >
                  <div className="flex items-center gap-2.5">
                    <History size={14} style={{ color: "var(--accent)" }} />
                    <div>
                      <div className="flex items-center gap-2">
                        <Badge tone="blue" mono>v{v.versionNum}</Badge>
                        <span className="text-[12.5px] font-semibold">{v.changeSummary || v.filename}</span>
                      </div>
                      <div className="text-[11px] font-mono mt-0.5" style={{ color: "var(--text-muted)" }}>
                        sha256: {v.sha256.slice(0, 12)} · {(v.byteSize / 1024).toFixed(1)} KB · {v.chunkCount} {isEn ? "chunks" : "分块"} · {v.uploadedBy || "system"}
                      </div>
                    </div>
                  </div>
                  <div className="text-[11.5px] font-mono" style={{ color: "var(--text-faint)" }}>
                    {v.createdAt?.slice(0, 19).replace("T", " ")}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    </Modal>
  );
}
