import { GlobalWorkerOptions, getDocument, type PDFDocumentProxy } from "pdfjs-dist";
import pdfWorkerUrl from "pdfjs-dist/build/pdf.worker.min.mjs?url";
import { ChevronLeft, ChevronRight, FileText, Highlighter, ZoomIn, ZoomOut } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Badge, Button, Spinner } from "../design-system";
import type { CitationBBox } from "../types";

// Air-gapped local Vite-bundled PDF.js worker — zero external CDN fetches.
if (typeof window !== "undefined" && !GlobalWorkerOptions.workerSrc) {
  GlobalWorkerOptions.workerSrc = pdfWorkerUrl;
}

export interface PdfCitationViewerProps {
  blobUrl: string;
  filename?: string;
  initialPage?: number;
  pageCountHint?: number;
  bboxes?: CitationBBox[];
  highlightQuote?: string;
  highlightLabel?: string;
  height?: number;
}

interface ComputedOverlayBox {
  page: number;
  x: number;
  y: number;
  w: number;
  h: number;
  source: "native" | "text-layer";
}

function clamp01(n: number): number {
  if (!Number.isFinite(n)) return 0;
  return Math.max(0, Math.min(1, n));
}

function normalizeSnippet(raw: string): string {
  return raw.toLowerCase().replace(/\s+/g, " ").trim();
}

export function PdfCitationViewer({
  blobUrl,
  filename,
  initialPage,
  pageCountHint = 1,
  bboxes,
  highlightQuote,
  highlightLabel,
  height = 460,
}: PdfCitationViewerProps) {
  const { t } = useTranslation();
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const pdfDocRef = useRef<PDFDocumentProxy | null>(null);

  const [numPages, setNumPages] = useState<number>(Math.max(1, pageCountHint));
  const [pageNum, setPageNum] = useState<number>(Math.max(1, initialPage || bboxes?.[0]?.page || 1));
  const [scale, setScale] = useState<number>(1.15);
  const [loading, setLoading] = useState<boolean>(false);
  const [docVersion, setDocVersion] = useState<number>(0);
  const [renderErr, setRenderErr] = useState<string>("");
  const [canvasDims, setCanvasDims] = useState<{ width: number; height: number }>({ width: 520, height: 680 });
  const [textLayerBoxes, setTextLayerBoxes] = useState<ComputedOverlayBox[]>([]);

  // Jump automatically whenever caller activates a citation with explicit page or native bbox.
  useEffect(() => {
    const targetPage = bboxes?.[0]?.page || initialPage;
    if (targetPage && targetPage >= 1) {
      setPageNum(Math.min(Math.max(1, targetPage), Math.max(numPages, targetPage)));
    }
  }, [bboxes, initialPage, numPages]);

  // Load PDF document locally via bundled worker.
  useEffect(() => {
    if (!blobUrl) return;
    let cancelled = false;
    setLoading(true);
    setRenderErr("");

    const task = getDocument({ url: blobUrl });
    task.promise
      .then((doc) => {
        if (cancelled) {
          void task.destroy().catch(() => undefined);
          return;
        }
        pdfDocRef.current = doc;
        setNumPages(doc.numPages);
        setPageNum((prev) => Math.min(Math.max(1, prev), doc.numPages));
        setDocVersion((v) => v + 1);
        setLoading(false);
      })
      .catch((err) => {
        if (cancelled) return;
        setRenderErr((err as Error)?.message || t("pdfViewer.renderUnavailable"));
        setLoading(false);
      });

    return () => {
      cancelled = true;
      void task.destroy().catch(() => undefined);
      pdfDocRef.current = null;
    };
  }, [blobUrl, t]);

  // Render active page to canvas AND run PDF.js text-layer coordinate fallback when native bboxes are absent.
  useEffect(() => {
    const doc = pdfDocRef.current;
    if (loading || !doc || pageNum < 1 || pageNum > doc.numPages) return;
    let cancelled = false;

    void (async () => {
      try {
        const page = await doc.getPage(pageNum);
        if (cancelled) return;
        const viewport = page.getViewport({ scale });
        setCanvasDims({ width: Math.round(viewport.width), height: Math.round(viewport.height) });

        const canvas = canvasRef.current;
        const ctx = canvas?.getContext("2d");
        if (canvas && ctx) {
          canvas.width = Math.round(viewport.width);
          canvas.height = Math.round(viewport.height);
          await page.render({ canvasContext: ctx, viewport, canvas }).promise;
        }

        // Priority 2: PDF.js text-layer coordinate localization when native bbox is absent.
        const hasNativeForPage = (bboxes ?? []).some((b) => b.page === pageNum);
        const needle = normalizeSnippet(highlightQuote || "");
        if (!hasNativeForPage && needle.length >= 3) {
          const textContent = await page.getTextContent();
          if (cancelled) return;
          const matches: ComputedOverlayBox[] = [];
          const tokens = needle.split(" ").filter((tok) => tok.length >= 2).slice(0, 6);
          for (const rawItem of textContent.items) {
            if (!("str" in rawItem) || !rawItem.str) continue;
            const itemNorm = normalizeSnippet(rawItem.str);
            const hit =
              itemNorm.includes(needle) ||
              (itemNorm.length >= 3 && needle.includes(itemNorm)) ||
              (tokens.length > 0 && tokens.some((tok) => itemNorm.includes(tok)));
            if (!hit) continue;

            const tr = rawItem.transform;
            if (!Array.isArray(tr) || tr.length < 6) continue;
            const [vx, vy] = viewport.convertToViewportPoint(tr[4], tr[5]);
            const itemW = Math.max(18, (rawItem.width || 40) * scale);
            const itemH = Math.max(12, (rawItem.height || Math.abs(tr[3]) || 12) * scale);
            const x = clamp01(vx / viewport.width);
            const y = clamp01((vy - itemH) / viewport.height);
            const w = clamp01(itemW / viewport.width);
            const h = clamp01((itemH * 1.25) / viewport.height);
            matches.push({ page: pageNum, x, y, w, h, source: "text-layer" });
            if (matches.length >= 6) break;
          }
          setTextLayerBoxes(matches);
        } else {
          setTextLayerBoxes([]);
        }
      } catch (err) {
        if (!cancelled) {
          setRenderErr((err as Error)?.message || t("pdfViewer.renderUnavailable"));
        }
      }
    })();

    return () => {
      cancelled = true;
    };
  }, [loading, docVersion, pageNum, scale, bboxes, highlightQuote, numPages, t]);

  const activeOverlays = useMemo<ComputedOverlayBox[]>(() => {
    const nativeForPage: ComputedOverlayBox[] = (bboxes ?? [])
      .filter((b) => b.page === pageNum)
      .map((b) => ({
        page: b.page,
        x: clamp01(b.x),
        y: clamp01(b.y),
        w: Math.max(0.02, clamp01(b.w)),
        h: Math.max(0.015, clamp01(b.h)),
        source: "native",
      }));
    if (nativeForPage.length > 0) return nativeForPage;
    return textLayerBoxes.filter((b) => b.page === pageNum);
  }, [bboxes, pageNum, textLayerBoxes]);

  const overlayMode = activeOverlays[0]?.source;

  return (
    <div
      className="flex flex-col gap-2 rounded-[8px] border overflow-hidden"
      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
      data-testid="pdf-citation-viewer"
    >
      {/* Toolbar */}
      <div
        className="flex items-center justify-between gap-2 px-2.5 py-1.5 flex-wrap border-b"
        style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
      >
        <div className="flex items-center gap-1.5 min-w-0">
          <FileText size={13} style={{ color: "var(--accent)" }} />
          <span className="text-[11.5px] font-medium truncate max-w-[160px]" title={filename}>
            {filename || "PDF"}
          </span>
          <Badge tone="neutral" mono data-testid="pdf-page-indicator">
            {t("pdfViewer.pageCounter", { current: pageNum, total: numPages })}
          </Badge>
          {activeOverlays.length > 0 && (
            <Badge tone="amber" mono data-testid="pdf-highlight-mode-badge">
              <Highlighter size={10} className="mr-1 inline" />
              {overlayMode === "native" ? t("pdfViewer.nativeBboxMode") : t("pdfViewer.textLayerMode")}
            </Badge>
          )}
        </div>

        <div className="flex items-center gap-1">
          <Button
            size="xs"
            icon={<ChevronLeft size={12} />}
            disabled={pageNum <= 1}
            onClick={() => setPageNum((p) => Math.max(1, p - 1))}
            title={t("pdfViewer.prevPage")}
          />
          <Button
            size="xs"
            icon={<ChevronRight size={12} />}
            disabled={pageNum >= numPages}
            onClick={() => setPageNum((p) => Math.min(numPages, p + 1))}
            title={t("pdfViewer.nextPage")}
          />
          <Button
            size="xs"
            icon={<ZoomOut size={12} />}
            disabled={scale <= 0.75}
            onClick={() => setScale((s) => Math.max(0.75, Number((s - 0.15).toFixed(2))))}
            title={t("pdfViewer.zoomOut")}
          />
          <span className="text-[11px] font-mono-num px-1" style={{ color: "var(--text-muted)" }}>
            {Math.round(scale * 100)}%
          </span>
          <Button
            size="xs"
            icon={<ZoomIn size={12} />}
            disabled={scale >= 2.0}
            onClick={() => setScale((s) => Math.min(2.0, Number((s + 0.15).toFixed(2))))}
            title={t("pdfViewer.zoomIn")}
          />
        </div>
      </div>

      {/* Active citation banner */}
      {(highlightLabel || highlightQuote) && (
        <div
          className="px-2.5 py-1.5 text-[11px] flex items-center gap-2 border-b"
          style={{ background: "rgba(245, 158, 11, 0.08)", borderColor: "var(--border-subtle)", color: "var(--text-secondary)" }}
          data-testid="pdf-active-citation-banner"
        >
          <Highlighter size={12} className="shrink-0 text-amber-600" />
          <div className="min-w-0 flex-1 truncate">
            {highlightLabel && <strong className="mr-1.5">{highlightLabel}</strong>}
            {highlightQuote && <span className="opacity-85">“{highlightQuote}”</span>}
          </div>
        </div>
      )}

      {/* Canvas + Normalized [0, 1] BBox Highlight Overlay Container */}
      <div
        className="overflow-auto flex justify-center p-2.5"
        style={{ maxHeight: height, minHeight: 280, background: "var(--bg-surface-muted)" }}
      >
        {loading ? (
          <div className="py-12">
            <Spinner label={t("pdfViewer.loading")} />
          </div>
        ) : (
          <div
            className="relative inline-block bg-white shadow-sm rounded-[4px] border"
            style={{
              width: canvasDims.width,
              minHeight: Math.min(canvasDims.height, height - 24),
              borderColor: "var(--border-subtle)",
            }}
            data-testid="pdf-page-stage"
          >
            <canvas ref={canvasRef} className="block max-w-full h-auto rounded-[4px]" />

            {renderErr && (
              <div
                className="absolute inset-0 flex flex-col items-center justify-center p-4 text-center text-[11.5px]"
                style={{ color: "var(--text-muted)", background: "rgba(255,255,255,0.9)" }}
              >
                <span>{renderErr}</span>
              </div>
            )}

            {/* Coordinate Highlight Overlays */}
            {activeOverlays.map((box, idx) => (
              <div
                key={`${box.page}-${idx}`}
                data-testid="pdf-citation-bbox-overlay"
                data-bbox-source={box.source}
                data-bbox-page={box.page}
                title={highlightQuote || highlightLabel || `P.${box.page}`}
                style={{
                  position: "absolute",
                  left: `${(box.x * 100).toFixed(2)}%`,
                  top: `${(box.y * 100).toFixed(2)}%`,
                  width: `${(box.w * 100).toFixed(2)}%`,
                  height: `${(box.h * 100).toFixed(2)}%`,
                  background: "rgba(245, 158, 11, 0.28)",
                  border: "2px solid #d97706",
                  borderRadius: 3,
                  pointerEvents: "none",
                  boxShadow: "0 0 0 2px rgba(245, 158, 11, 0.16)",
                }}
              />
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
