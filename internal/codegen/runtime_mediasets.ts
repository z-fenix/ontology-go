// ---------------------------------------------------------------------------
// Multimodal Media Sets Runtime (emitted only when Media Sets are in SDK scope)
// ---------------------------------------------------------------------------

export interface MediaSet {
  id: string;
  orgId: string;
  ontology: string;
  apiName: string;
  displayName: string;
  description?: string;
  markings?: string[];
  embeddingDim: number;
  documentCount: number;
  chunkCount: number;
  createdBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface MediaDocument {
  id: string;
  orgId: string;
  mediaSetId: string;
  ontology: string;
  filename: string;
  logicalDocKey?: string;
  versionNum: number;
  contentType: string;
  fileExt: string;
  byteSize: number;
  sha256: string;
  objectType?: string;
  objectPk?: string;
  markings?: string[];
  pageCount: number;
  chunkCount: number;
  embeddingMode: string;
  status: string;
  errorMessage?: string;
  metadata?: Record<string, unknown>;
  uploadedBy?: string;
  createdAt: string;
  updatedAt: string;
}

export interface MediaUploadRequest {
  filename: string;
  contentType?: string;
  /** UTF-8 plain text content (mutually exclusive with contentBytes / contentBase64). */
  textContent?: string;
  /** Raw binary document bytes (encoded as base64 on the wire). */
  contentBytes?: Uint8Array;
  /** Pre-encoded base64 document payload. */
  contentBase64?: string;
  logicalDocKey?: string;
  changeSummary?: string;
  objectType?: string;
  objectPk?: string;
  markings?: string[];
  embeddingMode?: "live" | "deterministic" | string;
  metadata?: Record<string, unknown>;
}

export interface MediaSearchRequest {
  query: string;
  mediaSetId?: string;
  objectType?: string;
  objectPk?: string;
  mode?: "hybrid" | "semantic" | "keyword" | string;
  embeddingMode?: "live" | "deterministic" | string;
  topK?: number;
}

export interface MediaChunkHit {
  chunkId: string;
  mediaSetId: string;
  mediaSetName: string;
  documentId: string;
  filename: string;
  chunkIndex: number;
  content: string;
  pageNumber?: number;
  sheetName?: string;
  rowRange?: string;
  sourceLocator: string;
  citation: string;
  objectType?: string;
  objectPk?: string;
  markings?: string[];
  score: number;
  vectorScore?: number;
  textScore?: number;
}

export interface MediaSearchResponse {
  query: string;
  mode: string;
  embeddingMode?: string;
  hits: MediaChunkHit[];
}

function encodeBase64Bytes(bytes: Uint8Array): string {
  let binary = "";
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunk));
  }
  return btoa(binary);
}

/** Client operations for governed Media Sets document upload & pgvector/hybrid RAG search (/media-sets). */
export class MediaSetsClient {
  constructor(private readonly t: Transport) {}

  async listSets(): Promise<MediaSet[]> {
    const res = await this.t.request<{ mediaSets?: MediaSet[] }>("query", "GET", "/media-sets");
    return res?.mediaSets ?? [];
  }

  /** Uploads and indexes a document (PDF, Office, Markdown, text, audio, image) into a governed Media Set. */
  upload(mediaSetId: string, req: MediaUploadRequest): Promise<MediaDocument> {
    const body: Record<string, unknown> = {
      filename: req.filename,
    };
    if (req.contentType) body.contentType = req.contentType;
    if (req.logicalDocKey) body.logicalDocKey = req.logicalDocKey;
    if (req.changeSummary) body.changeSummary = req.changeSummary;
    if (req.objectType) body.objectType = req.objectType;
    if (req.objectPk) body.objectPk = req.objectPk;
    if (req.markings && req.markings.length > 0) body.markings = req.markings;
    if (req.embeddingMode) body.embeddingMode = req.embeddingMode;
    if (req.metadata) body.metadata = req.metadata;
    if (req.contentBase64) {
      body.contentBase64 = req.contentBase64;
    } else if (req.contentBytes) {
      body.contentBase64 = encodeBase64Bytes(req.contentBytes);
    } else if (req.textContent !== undefined) {
      body.textContent = req.textContent;
    }
    const headers = req.embeddingMode ? { "X-Embedding-Mode": req.embeddingMode } : undefined;
    return this.t.request("query", "POST", `/media-sets/${encodeURIComponent(mediaSetId)}/documents`, body, headers);
  }

  /** Executes permission-filtered hybrid, semantic, or keyword RAG search across Media Sets. */
  search(req: MediaSearchRequest): Promise<MediaSearchResponse> {
    const headers = req.embeddingMode ? { "X-Embedding-Mode": req.embeddingMode } : undefined;
    return this.t.request("query", "POST", "/media-sets/search", req, headers);
  }
}

export type MediaClient = MediaSetsClient;
