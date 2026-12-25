import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MediaReferenceBadge } from "./components/MediaReferencePreview";
import { setAppLocale } from "./i18n";
import { ToastProvider } from "./design-system";
import type { SessionConfig } from "./api";

const session: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "engineering",
  branch: "main",
  token: "",
  scenarioId: "",
};

describe("MediaReference inline preview & dual-gate authorization UI", () => {
  const origFetch = globalThis.fetch;

  beforeEach(() => {
    setAppLocale("zh-CN");
  });

  afterEach(() => {
    globalThis.fetch = origFetch;
    vi.restoreAllMocks();
  });

  it("renders compact badge and opens dual-gate multimodal preview modal in zh-CN & en-US", async () => {
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("?meta=true")) {
        return new Response(
          JSON.stringify({
            objectType: "WorkOrder",
            pk: "WO-1",
            property: "manualReference",
            reference: {
              mediaSet: "maintenance_manuals",
              documentId: "doc_amm01",
              versionNum: 2,
              page: 4,
              mimeType: "application/pdf",
              filename: "amm-29-11-00.pdf",
              sha256: "abcdef1234567890",
            },
            mediaSet: { id: "ms_1", apiName: "maintenance_manuals" },
            document: {
              id: "doc_amm01",
              filename: "amm-29-11-00.pdf",
              contentType: "application/pdf",
              versionNum: 2,
              sha256: "abcdef1234567890",
            },
            chunks: [
              {
                id: "chk_1",
                chunkIndex: 0,
                pageNumber: 4,
                sourceLocator: "p.4",
                content: "Check green hydraulic pump pressure relief valve.",
                bboxes: [{ page: 4, x: 10, y: 20, w: 100, h: 18 }],
              },
            ],
            contentUrl: "/api/v1/ontologies/mro/objects/WorkOrder/WO-1/media/manualReference",
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response(new Blob(["%PDF-1.4"], { type: "application/pdf" }), {
        status: 200,
        headers: { "Content-Type": "application/pdf" },
      });
    }) as typeof fetch;

    const { rerender } = render(
      <ToastProvider>
        <MediaReferenceBadge
          session={session}
          objectType="WorkOrder"
          pk="WO-1"
          property="manualReference"
          value={{
            mediaSet: "maintenance_manuals",
            documentId: "doc_amm01",
            page: 4,
            mimeType: "application/pdf",
            filename: "amm-29-11-00.pdf",
          }}
        />
      </ToastProvider>,
    );

    const badge = screen.getByTestId("media-ref-badge-WorkOrder-WO-1-manualReference");
    expect(badge.textContent).toContain("amm-29-11-00.pdf");
    expect(badge.textContent).toContain("p.4");

    fireEvent.click(badge);

    await waitFor(() => {
      expect(screen.getByTestId("media-ref-preview-modal")).toBeTruthy();
      expect(screen.getByText(/双门禁交集鉴权/)).toBeTruthy();
      expect(screen.getByText(/Check green hydraulic pump pressure relief valve/)).toBeTruthy();
    });

    setAppLocale("en-US");
    rerender(
      <ToastProvider>
        <MediaReferenceBadge
          session={session}
          objectType="WorkOrder"
          pk="WO-1"
          property="manualReference"
          value={{ _erased: true }}
        />
      </ToastProvider>,
    );
    expect(screen.getByTestId("media-ref-erased-manualReference").textContent).toContain("Compliance Erased");
  });

  it("renders fail-closed dual-gate 403 MEDIA_REFERENCE_ACCESS_DENIED callout cleanly", async () => {
    setAppLocale("en-US");
    globalThis.fetch = vi.fn(async () =>
      new Response(
        JSON.stringify({
          errorCode: "MEDIA_REFERENCE_ACCESS_DENIED",
          message: "caller lacks markings",
        }),
        { status: 403, headers: { "Content-Type": "application/json" } },
      ),
    ) as typeof fetch;

    render(
      <ToastProvider>
        <MediaReferenceBadge
          session={session}
          objectType="WorkOrder"
          pk="WO-2"
          property="manualReference"
          value={{
            mediaSet: "classified_manuals",
            documentId: "doc_secret",
            mimeType: "application/pdf",
            filename: "secret.pdf",
          }}
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("media-ref-badge-WorkOrder-WO-2-manualReference"));
    await waitFor(() => {
      expect(screen.getAllByText(/Dual-gate access denied/i).length).toBeGreaterThan(0);
    });
  });
});
