import { Component, lazy, Suspense, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Callout, Spinner } from "../design-system";
import type { CitationBBox } from "../types";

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

// PDF.js is loaded with the first PDF, so that a browser that cannot run it still opens the console.
const PdfDocumentView = lazy(() => import("./PdfDocumentView").then((m) => ({ default: m.PdfDocumentView })));

/** Without it, a viewer that fails to load would take the whole page down. */
class ViewerBoundary extends Component<{ fallback: ReactNode; children: ReactNode }, { failed: boolean }> {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    return this.state.failed ? this.props.fallback : this.props.children;
  }
}

export function PdfCitationViewer(props: PdfCitationViewerProps) {
  const { t } = useTranslation();
  return (
    <ViewerBoundary fallback={<Callout tone="danger">{t("pdfViewer.loadFailed")}</Callout>}>
      <Suspense fallback={<Spinner label={t("pdfViewer.loading")} />}>
        <PdfDocumentView {...props} />
      </Suspense>
    </ViewerBoundary>
  );
}
