import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { PdfCitationViewer, type PdfCitationViewerProps } from "./components/PdfCitationViewer";
import "./modules/MediaSetsView";

// Stands in for PDF.js: a document of three pages, whose second page has the quoted text.
const pdfjs = vi.hoisted(() => ({ loaded: false }));
const pageTexts = ["Cover page", "EGT limit is 650C", "Appendix"];

vi.mock("./pdf/pdfjs", () => {
  pdfjs.loaded = true;
  const viewport = { width: 600, height: 800, convertToViewportPoint: (x: number, y: number) => [x, 800 - y] };
  return {
    getDocument: () => ({
      promise: Promise.resolve({
        numPages: pageTexts.length,
        getPage: async (n: number) => ({
          getViewport: () => viewport,
          render: () => ({ promise: Promise.resolve() }),
          getTextContent: async () => ({
            items: [{ str: pageTexts[n - 1], transform: [1, 0, 0, 12, 60, 640], width: 120, height: 12 }],
          }),
        }),
      }),
      destroy: async () => {},
    }),
  };
});

function openViewer(props: Partial<PdfCitationViewerProps> = {}, Viewer = PdfCitationViewer) {
  return render(<Viewer blobUrl="blob:manual" filename="manual.pdf" {...props} />);
}

const pageIndicator = () => screen.getByTestId("pdf-page-indicator").textContent;

describe("PDF citation viewer", () => {
  it("loads PDF.js only when a PDF is opened, not with the pages that can open one", async () => {
    expect(pdfjs.loaded).toBe(false);
    openViewer();
    await waitFor(() => expect(pageIndicator()).toBe("Page 1 / 3"));
    expect(pdfjs.loaded).toBe(true);
  });

  it("turns to the cited page and marks the cited box, only on that page", async () => {
    openViewer({ bboxes: [{ page: 2, x: 0.1, y: 0.2, w: 0.5, h: 0.05 }] });

    const box = await screen.findByTestId("pdf-citation-bbox-overlay");
    expect(pageIndicator()).toBe("Page 2 / 3");
    expect(box.dataset.bboxSource).toBe("native");
    expect([box.style.left, box.style.top, box.style.width, box.style.height]).toEqual(["10%", "20%", "50%", "5%"]);
  });

  it("finds the quote in the text of the page when the citation has no box", async () => {
    openViewer({ initialPage: 2, highlightQuote: "EGT limit is 650C" });

    const box = await screen.findByTestId("pdf-citation-bbox-overlay");
    expect(box.dataset.bboxSource).toBe("text-layer");
    expect(box.style.left).toBe("10%");

    fireEvent.click(screen.getByTitle("Next Page"));
    await waitFor(() => expect(screen.queryByTestId("pdf-citation-bbox-overlay")).toBeNull());
    expect(pageIndicator()).toBe("Page 3 / 3");
  });

  it("keeps the page around it working when PDF.js cannot be loaded", async () => {
    vi.resetModules();
    vi.doMock("./components/PdfDocumentView", () => {
      throw new Error("Failed to fetch dynamically imported module");
    });
    vi.spyOn(console, "error").mockImplementation(() => {}); // React reports what the boundary catches
    const fresh = await import("./components/PdfCitationViewer");

    openViewer({}, fresh.PdfCitationViewer);
    expect(await screen.findByText("The PDF viewer failed to load. Refresh the page and try again.")).toBeTruthy();
  });
});

describe("builtins that PDF.js needs", () => {
  const withResolvers = Object.getOwnPropertyDescriptor(Promise, "withResolvers");
  const transfer = Object.getOwnPropertyDescriptor(ArrayBuffer.prototype, "transferToFixedLength");
  afterEach(() => {
    if (withResolvers) Object.defineProperty(Promise, "withResolvers", withResolvers);
    if (transfer) Object.defineProperty(ArrayBuffer.prototype, "transferToFixedLength", transfer);
  });

  it("are there in an engine that lacks them", async () => {
    Reflect.deleteProperty(Promise, "withResolvers");
    Reflect.deleteProperty(ArrayBuffer.prototype, "transferToFixedLength");
    await import("./pdf/missingBuiltins");

    expect(Promise).toHaveProperty("withResolvers");
    expect(ArrayBuffer.prototype).toHaveProperty("transferToFixedLength");
  });
});
