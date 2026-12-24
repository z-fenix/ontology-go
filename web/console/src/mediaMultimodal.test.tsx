import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { I18nextProvider } from "react-i18next";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import { MediaSetsView } from "./modules/MediaSetsView";
import type { CompiledOntology, MediaChunk, MediaDocument, MediaSet } from "./types";

const listMediaSetsMock = vi.fn();
const listMediaDocumentsMock = vi.fn();
const listMediaChunksMock = vi.fn();
const listMediaDraftsMock = vi.fn();
const listMediaPipelinesMock = vi.fn();
const uploadMediaFileMock = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    listMediaSets: (...args: unknown[]) => listMediaSetsMock(...args),
    listMediaDocuments: (...args: unknown[]) => listMediaDocumentsMock(...args),
    listMediaChunks: (...args: unknown[]) => listMediaChunksMock(...args),
    listMediaDrafts: (...args: unknown[]) => listMediaDraftsMock(...args),
    listMediaPipelines: (...args: unknown[]) => listMediaPipelinesMock(...args),
    uploadMediaFile: (...args: unknown[]) => uploadMediaFileMock(...args),
  };
});

const SAMPLE_ONTOLOGY: CompiledOntology = {
  apiName: "mro",
  displayName: "Aviation MRO",
  version: 2,
  objectTypes: {
    Aircraft: {
      apiName: "Aircraft",
      displayName: "Aircraft",
      primaryKey: "tailNumber",
      propertyOrder: ["tailNumber"],
      properties: {
        tailNumber: { apiName: "tailNumber", type: { base: "string" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
  functionTypes: {},
};

const SAMPLE_SESSION = {
  omsUrl: "http://127.0.0.1:8080",
  queryUrl: "http://127.0.0.1:8082",
  actionUrl: "http://127.0.0.1:8081",
  iamUrl: "http://127.0.0.1:8087",
  ontology: "mro",
  scenarioId: "",
  token: "tok",
  actor: "alice",
  groups: "platform-admin",
  markings: "",
};

const SAMPLE_SETS: MediaSet[] = [
  {
    id: "ms_docs",
    orgId: "default",
    ontology: "mro",
    apiName: "fleet_docs",
    displayName: "Fleet Manuals & Briefings",
    embeddingDim: 1024,
    documentCount: 3,
    chunkCount: 5,
    createdAt: "2026-12-24T00:00:00Z",
    updatedAt: "2026-12-24T00:00:00Z",
  },
];

const SAMPLE_DOCS: MediaDocument[] = [
  {
    id: "doc_docx",
    orgId: "default",
    mediaSetId: "ms_docs",
    ontology: "mro",
    filename: "turbine-sop.docx",
    versionNum: 1,
    contentType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
    fileExt: ".docx",
    byteSize: 24576,
    sha256: "aaa",
    pageCount: 2,
    chunkCount: 2,
    embeddingMode: "deterministic",
    status: "INDEXED",
    createdAt: "2026-12-24T01:00:00Z",
    updatedAt: "2026-12-24T01:00:00Z",
  },
  {
    id: "doc_pptx",
    orgId: "default",
    mediaSetId: "ms_docs",
    ontology: "mro",
    filename: "q4-fleet-briefing.pptx",
    versionNum: 1,
    contentType: "application/vnd.openxmlformats-officedocument.presentationml.presentation",
    fileExt: ".pptx",
    byteSize: 81920,
    sha256: "bbb",
    pageCount: 12,
    chunkCount: 12,
    embeddingMode: "deterministic",
    status: "INDEXED",
    createdAt: "2026-12-24T01:05:00Z",
    updatedAt: "2026-12-24T01:05:00Z",
  },
  {
    id: "doc_mp3",
    orgId: "default",
    mediaSetId: "ms_docs",
    ontology: "mro",
    filename: "cockpit-handover.mp3",
    versionNum: 1,
    contentType: "audio/mpeg",
    fileExt: ".mp3",
    byteSize: 120400,
    sha256: "ccc",
    pageCount: 1,
    chunkCount: 1,
    embeddingMode: "deterministic",
    status: "INDEXED",
    metadata: { isAudio: true, audioDurationSec: 42.6, audioLanguage: "en", asrModel: "whisper-1" },
    createdAt: "2026-12-24T01:10:00Z",
    updatedAt: "2026-12-24T01:10:00Z",
  },
];

const SAMPLE_AUDIO_CHUNKS: MediaChunk[] = [
  {
    id: "chk_audio_1",
    mediaSetId: "ms_docs",
    documentId: "doc_mp3",
    chunkIndex: 0,
    content: "[00:12 - 00:35] Hydraulics pressure drop on Bay 4 valve.",
    tokenEstimate: 18,
    pageNumber: 1,
    sourceLocator: "[00:12 - 00:35]",
    createdAt: "2026-12-24T01:10:00Z",
  },
];

describe("MediaSetsView multimodal OOXML (.docx/.pptx) & ASR audio support", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    listMediaSetsMock.mockResolvedValue(SAMPLE_SETS);
    listMediaDocumentsMock.mockResolvedValue(SAMPLE_DOCS);
    listMediaChunksMock.mockResolvedValue(SAMPLE_AUDIO_CHUNKS);
    listMediaDraftsMock.mockResolvedValue([]);
    listMediaPipelinesMock.mockResolvedValue([]);
  });

  afterEach(() => {
    cleanup();
  });

  it("renders Word, PPT, and Audio badges, accepts OOXML/audio uploads, shows timestamped chunks, and translates 503 ASR_NOT_CONFIGURED in zh-CN & en-US", async () => {
    for (const locale of ["zh-CN", "en-US"] as const) {
      setAppLocale(locale);
      const { unmount } = render(
        <I18nextProvider i18n={i18n}>
          <ToastProvider>
            <MediaSetsView ontology={SAMPLE_ONTOLOGY} session={SAMPLE_SESSION} />
          </ToastProvider>
        </I18nextProvider>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("media-fmt-badge-doc_docx")).toBeTruthy();
      });

      expect(screen.getByTestId("media-fmt-badge-doc_docx").textContent).toBe(
        locale === "zh-CN" ? "Word 文档" : "Word Doc",
      );
      expect(screen.getByTestId("media-fmt-badge-doc_pptx").textContent).toBe(
        locale === "zh-CN" ? "PPT 演示稿" : "PPT Deck",
      );
      expect(screen.getByTestId("media-fmt-badge-doc_mp3").textContent).toBe(
        locale === "zh-CN" ? "音频转写" : "Audio ASR",
      );

      // Select audio document and verify timestamp chunk & audio metadata badge render cleanly.
      fireEvent.click(screen.getByText("cockpit-handover.mp3"));
      await waitFor(() => {
        expect(screen.getByTestId("media-audio-meta-badge")).toBeTruthy();
      });
      expect(screen.getByTestId("media-audio-meta-badge").textContent).toContain("00:43");
      expect(screen.getAllByText(/\[00:12 - 00:35\]/).length).toBeGreaterThanOrEqual(2);

      // Open upload modal and confirm accept list includes .docx, .pptx, .mp3, .wav, .m4a, .ogg.
      fireEvent.click(screen.getByTestId("media-open-ingest-btn"));
      const fileInput = await screen.findByTestId("media-upload-file-input");
      const acceptAttr = fileInput.getAttribute("accept") || "";
      for (const ext of [".docx", ".pptx", ".mp3", ".wav", ".m4a", ".ogg"]) {
        expect(acceptAttr).toContain(ext);
      }

      // Upload audio file when ONTO_ASR_URL is unconfigured -> surfaces translated 503 ASR_NOT_CONFIGURED message.
      uploadMediaFileMock.mockRejectedValueOnce(new ApiError(503, "ASR_NOT_CONFIGURED", "audio transcription service is not configured"));
      const mp3File = new File(["ID3fake"], "briefing.mp3", { type: "audio/mpeg" });
      fireEvent.change(fileInput, { target: { files: [mp3File] } });
      const submitBtn = screen.getByRole("button", { name: locale === "zh-CN" ? /解析并写入 pgvector/ : /Ingest & Index/ });
      fireEvent.click(submitBtn);

      await waitFor(() => {
        expect(
          screen.getByText(
            locale === "zh-CN"
              ? /未配置语音转写服务（ONTO_ASR_URL）/
              : /Audio transcription service \(ONTO_ASR_URL\) is not configured/,
          ),
        ).toBeTruthy();
      });

      unmount();
    }
  });
});
