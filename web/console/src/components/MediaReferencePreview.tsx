import React, { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  FileText,
  FileSpreadsheet,
  Image as ImageIcon,
  Volume2,
  ExternalLink,
  ShieldCheck,
  ShieldAlert,
  Eye,
  Trash2,
} from "lucide-react";
import {
  fetchObjectMediaReferenceContent,
  getObjectMediaReferenceMeta,
  objectMediaReferenceUrl,
  type SessionConfig,
} from "../api";
import { translateApiError } from "../i18n/ontology";
import type { MediaReferenceMetaResponse, MediaReferenceValue } from "../types";
import { Badge, Button, Callout, Modal, Spinner } from "../design-system";

export function isMediaReferenceValue(val: unknown): val is MediaReferenceValue {
  if (!val || typeof val !== "object" || Array.isArray(val)) return false;
  const rec = val as Record<string, unknown>;
  return Boolean(rec._erased === true || (typeof rec.mediaSet === "string" && typeof rec.documentId === "string"));
}

function mediaKind(mime?: string, filename?: string): "pdf" | "image" | "audio" | "ooxml" | "other" {
  const m = (mime || "").toLowerCase();
  const fn = (filename || "").toLowerCase();
  if (m.includes("pdf") || fn.endsWith(".pdf")) return "pdf";
  if (m.startsWith("image/") || /\.(png|jpe?g|webp|gif|svg)$/.test(fn)) return "image";
  if (m.startsWith("audio/") || /\.(mp3|wav|m4a|ogg|flac)$/.test(fn)) return "audio";
  if (
    m.includes("officedocument") ||
    m.includes("msword") ||
    m.includes("ms-excel") ||
    /\.(docx|xlsx|pptx)$/.test(fn)
  ) {
    return "ooxml";
  }
  return "other";
}

function MediaKindIcon({ kind }: { kind: "pdf" | "image" | "audio" | "ooxml" | "other" }) {
  switch (kind) {
    case "image":
      return <ImageIcon size={12} />;
    case "audio":
      return <Volume2 size={12} />;
    case "ooxml":
      return <FileSpreadsheet size={12} />;
    default:
      return <FileText size={12} />;
  }
}

export interface MediaReferenceBadgeProps {
  session: SessionConfig;
  objectType: string;
  pk: string;
  property: string;
  value: MediaReferenceValue;
  compact?: boolean;
}

export const MediaReferenceBadge: React.FC<MediaReferenceBadgeProps> = ({
  session,
  objectType,
  pk,
  property,
  value,
  compact = false,
}) => {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);

  if (value._erased) {
    return (
      <Badge tone="red" data-testid={`media-ref-erased-${property}`}>
        <Trash2 size={10} /> {t("mediaRef.erasedTombstone")}
      </Badge>
    );
  }

  const kind = mediaKind(value.mimeType, value.filename);
  const label = value.filename || value.documentId || t("mediaRef.badgeLabel");

  return (
    <>
      <button
        type="button"
        onClick={(e) => {
          e.stopPropagation();
          setOpen(true);
        }}
        className="inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 text-[11.5px] font-medium transition-colors max-w-full cursor-pointer"
        style={{
          background: "var(--accent-soft)",
          borderColor: "var(--border-default)",
          color: "var(--accent-text)",
        }}
        title={`${value.mediaSet || ""} / ${value.documentId || ""}`}
        data-testid={`media-ref-badge-${objectType}-${pk}-${property}`}
      >
        <MediaKindIcon kind={kind} />
        <span className="truncate max-w-[180px]">{label}</span>
        {value.page && value.page > 0 ? (
          <span className="font-mono-num text-[10px] opacity-80">p.{value.page}</span>
        ) : null}
        {!compact && <Eye size={11} className="shrink-0 opacity-80" />}
      </button>

      {open && (
        <MediaReferencePreviewModal
          open={open}
          onClose={() => setOpen(false)}
          session={session}
          objectType={objectType}
          pk={pk}
          property={property}
          initialRef={value}
        />
      )}
    </>
  );
};

interface MediaReferencePreviewModalProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  objectType: string;
  pk: string;
  property: string;
  initialRef: MediaReferenceValue;
}

const MediaReferencePreviewModal: React.FC<MediaReferencePreviewModalProps> = ({
  open,
  onClose,
  session,
  objectType,
  pk,
  property,
  initialRef,
}) => {
  const { t, i18n } = useTranslation();
  const isEn = (i18n.language || "").toLowerCase().startsWith("en");
  const localizeLocator = (loc: string): string => {
    if (!isEn) return loc;
    return loc
      .replace(/^段落\s*(\d+)/, "Paragraph $1")
      .replace(/^第\s*(\d+)\s*页/, "Page $1")
      .replace(/^幻灯片\s*(\d+)/, "Slide $1")
      .replace(/^工作表\s*/, "Sheet ");
  };
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [meta, setMeta] = useState<MediaReferenceMetaResponse | null>(null);
  const [blobUrl, setBlobUrl] = useState<string | null>(null);
  const [blobMime, setBlobMime] = useState<string>("");

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    let createdUrl: string | null = null;
    setLoading(true);
    setError(null);
    setMeta(null);
    setBlobUrl(null);

    (async () => {
      try {
        const m = await getObjectMediaReferenceMeta(session, objectType, pk, property);
        if (cancelled) return;
        setMeta(m);
        const kind = mediaKind(m.document?.contentType || m.reference?.mimeType, m.document?.filename || m.reference?.filename);
        if (kind === "pdf" || kind === "image" || kind === "audio") {
          try {
            const bin = await fetchObjectMediaReferenceContent(session, objectType, pk, property);
            if (!cancelled && bin.blob.size > 0) {
              createdUrl = URL.createObjectURL(bin.blob);
              setBlobUrl(createdUrl);
              setBlobMime(bin.contentType || m.document?.contentType || "");
            }
          } catch {
            // Metadata and indexed chunks remain viewable even if raw bytes are absent.
          }
        }
      } catch (e) {
        if (!cancelled) {
          const msg = translateApiError(e, t);
          setError(msg.includes("MEDIA_REFERENCE_ACCESS_DENIED") ? t("mediaRef.accessDenied") : msg);
        }
      } finally {
        if (!cancelled) setLoading(false);
      }
    })();

    return () => {
      cancelled = true;
      if (createdUrl) URL.revokeObjectURL(createdUrl);
    };
  }, [open, session, objectType, pk, property, t]);

  const activeRef = meta?.reference ?? initialRef;
  const activeMime = meta?.document?.contentType || blobMime || activeRef.mimeType || "";
  const activeFilename = meta?.document?.filename || activeRef.filename || activeRef.documentId || "";
  const kind = mediaKind(activeMime, activeFilename);
  const targetPage = activeRef.page || 0;
  const streamUrl = objectMediaReferenceUrl(session, objectType, pk, property);

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={`${t("mediaRef.previewTitle")} · ${activeFilename}`}
      width={820}
    >
      <div className="space-y-3" data-testid="media-ref-preview-modal">
        {loading ? (
          <div className="py-10 flex items-center justify-center gap-2 text-[12.5px]" style={{ color: "var(--text-muted)" }}>
            <Spinner />
            <span>{t("mediaRef.loadingPreview")}</span>
          </div>
        ) : error ? (
          <Callout tone="danger" title={t("mediaRef.accessDenied")}>
            <div className="flex items-center gap-1.5 text-[12px]">
              <ShieldAlert size={14} className="shrink-0" />
              <span>{error}</span>
            </div>
          </Callout>
        ) : (
          <>
            <div
              className="rounded-lg border px-3 py-2 flex items-center justify-between gap-2 flex-wrap text-[11.5px]"
              style={{
                background: "var(--bg-subtle)",
                borderColor: "var(--border-subtle)",
                color: "var(--text-secondary)",
              }}
            >
              <div className="flex items-center gap-1.5">
                <ShieldCheck size={14} style={{ color: "var(--status-green)" }} />
                <span>{t("mediaRef.dualGateBanner")}</span>
              </div>
              <Button
                size="xs"
                icon={<ExternalLink size={11} />}
                onClick={() => window.open(blobUrl || streamUrl, "_blank", "noopener,noreferrer")}
              >
                {t("mediaRef.openStream")}
              </Button>
            </div>

            {/* Canonical Metadata Grid */}
            <div
              className="grid grid-cols-2 sm:grid-cols-3 gap-2 rounded-lg border p-3 text-[11.5px]"
              style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
            >
              <div>
                <div style={{ color: "var(--text-muted)" }}>{t("mediaRef.metaMediaSet")}</div>
                <div className="font-mono-num font-medium" style={{ color: "var(--text-primary)" }}>
                  {meta?.mediaSet?.apiName || activeRef.mediaSet || "—"}
                </div>
              </div>
              <div>
                <div style={{ color: "var(--text-muted)" }}>{t("mediaRef.metaDocument")}</div>
                <div className="font-mono-num font-medium truncate" style={{ color: "var(--text-primary)" }}>
                  {meta?.document?.id || activeRef.documentId || "—"}
                </div>
              </div>
              <div>
                <div style={{ color: "var(--text-muted)" }}>{t("mediaRef.metaVersion")}</div>
                <div className="font-mono-num font-medium" style={{ color: "var(--text-primary)" }}>
                  v{meta?.document?.versionNum || activeRef.versionNum || 1}
                </div>
              </div>
              <div>
                <div style={{ color: "var(--text-muted)" }}>{t("mediaRef.metaMime")}</div>
                <div className="font-mono-num font-medium truncate" style={{ color: "var(--text-primary)" }}>
                  {activeMime || "—"}
                </div>
              </div>
              <div>
                <div style={{ color: "var(--text-muted)" }}>{t("mediaRef.metaPage")}</div>
                <div className="font-mono-num font-medium" style={{ color: "var(--text-primary)" }}>
                  {targetPage > 0 ? `p.${targetPage}` : activeRef.locator || "—"}
                </div>
              </div>
              <div>
                <div style={{ color: "var(--text-muted)" }}>{t("mediaRef.metaSha256")}</div>
                <div className="font-mono-num font-medium truncate" style={{ color: "var(--text-primary)" }}>
                  {(meta?.document?.sha256 || activeRef.sha256 || "—").slice(0, 16)}
                </div>
              </div>
            </div>

            {/* Inline Multimodal Renderer */}
            {kind === "image" && blobUrl && (
              <div className="space-y-1.5">
                <div className="text-[11.5px] font-medium" style={{ color: "var(--text-secondary)" }}>
                  {t("mediaRef.imageSection")}
                </div>
                <div
                  className="rounded-lg border p-2 flex items-center justify-center max-h-[360px] overflow-auto"
                  style={{ background: "var(--bg-subtle)", borderColor: "var(--border-subtle)" }}
                >
                  <img src={blobUrl} alt={activeFilename} className="max-h-[340px] object-contain rounded" />
                </div>
              </div>
            )}

            {kind === "audio" && (
              <div className="space-y-2">
                <div className="text-[11.5px] font-medium" style={{ color: "var(--text-secondary)" }}>
                  {t("mediaRef.asrTranscriptSection")}
                </div>
                {blobUrl && (
                  <audio controls className="w-full" src={blobUrl} data-testid="media-ref-audio-player" />
                )}
              </div>
            )}

            {kind === "pdf" && blobUrl && (
              <div className="space-y-1.5">
                <div className="text-[11.5px] font-medium" style={{ color: "var(--text-secondary)" }}>
                  {t("mediaRef.pdfBboxSection")}
                </div>
                <iframe
                  title={activeFilename}
                  src={targetPage > 0 ? `${blobUrl}#page=${targetPage}` : blobUrl}
                  className="w-full h-[320px] rounded-lg border"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                />
              </div>
            )}

            {/* Indexed Chunks with PDF BBox / OOXML Sheet / ASR Timestamps */}
            <div className="space-y-1.5">
              <div className="text-[11.5px] font-medium" style={{ color: "var(--text-secondary)" }}>
                {kind === "ooxml"
                  ? t("mediaRef.ooxmlChunksSection")
                  : kind === "pdf"
                    ? t("mediaRef.pdfBboxSection")
                    : kind === "audio"
                      ? t("mediaRef.asrTranscriptSection")
                      : t("mediaRef.documentChunksSection")}
              </div>
              {meta?.chunks && meta.chunks.length > 0 ? (
                <div className="max-h-[220px] overflow-y-auto space-y-1.5 pr-1">
                  {meta.chunks.slice(0, 12).map((ch) => {
                    const isTargetPage = targetPage > 0 && ch.pageNumber === targetPage;
                    return (
                      <div
                        key={ch.id}
                        className="rounded-md border p-2.5 text-[12px]"
                        style={{
                          background: isTargetPage ? "var(--accent-soft)" : "var(--bg-subtle)",
                          borderColor: isTargetPage ? "var(--accent)" : "var(--border-subtle)",
                        }}
                      >
                        <div className="flex items-center gap-1.5 flex-wrap mb-1">
                          {ch.sourceLocator && <Badge tone="blue" mono>{localizeLocator(ch.sourceLocator)}</Badge>}
                          {ch.pageNumber ? <Badge mono>p.{ch.pageNumber}</Badge> : null}
                          {ch.sheetName ? <Badge tone="green" mono>{ch.sheetName}</Badge> : null}
                          {ch.bboxes && ch.bboxes.length > 0 && (
                            <Badge tone="amber" mono>
                              bbox ×{ch.bboxes.length}
                            </Badge>
                          )}
                        </div>
                        <div className="whitespace-pre-wrap break-words leading-relaxed" style={{ color: "var(--text-primary)" }}>
                          {ch.content}
                        </div>
                      </div>
                    );
                  })}
                </div>
              ) : (
                <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                  {t("mediaRef.noChunks")}
                </div>
              )}
            </div>
          </>
        )}
      </div>
    </Modal>
  );
};
