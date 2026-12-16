// ---------------------------------------------------------------------------
// Runtime (dependency-free; uses the global fetch of Node 18+ and browsers)
// ---------------------------------------------------------------------------

/** Primary key of an object, as sent to and returned by the API. */
export type PK = string;

export interface ObjectRef<T extends string = string> {
  type: T;
  pk: PK;
}

/** An object as returned by the query service. Hidden properties are null and listed in __redacted. */
export interface OntologyObject<T extends string, P> {
  type: T;
  pk: PK;
  rid: string;
  version: number;
  properties: P;
  __redacted?: Array<keyof P & string>;
}

/** How results were limited to the caller's objects (see the query service OpenAPI). */
export type Visibility = "none" | "pushdown" | "per_object" | "scatter";

export interface Page<O> {
  data: O[];
  nextPageToken?: string;
  ontologyVersion: number;
  visibility?: Visibility;
  /** A per_object search stopped at the scan limit with fewer results than requested; keep paging. */
  scanLimited?: boolean;
}

/** One full-text, semantic, or hybrid search result: the visible object plus its relevance score. */
export interface SearchHit<T extends string, P> extends OntologyObject<T, P> {
  score: number;
}

export interface SearchResultPage<T extends string, P> {
  data: Array<SearchHit<T, P>>;
  ontologyVersion: number;
  visibility?: Visibility;
}

export type Scalar = string | number | boolean | null;

export interface GeoPoint {
  lat: number;
  lon: number;
}

/** Leaf scalar and spatial comparisons shared by object and interface filters. */
export type ScalarWhere<F extends string = string> =
  | { eq: { field: F; value: Scalar } }
  | { gt: { field: F; value: Scalar } }
  | { gte: { field: F; value: Scalar } }
  | { lt: { field: F; value: Scalar } }
  | { lte: { field: F; value: Scalar } }
  | { contains: { field: F; value: Scalar } }
  | { startsWith: { field: F; value: string } }
  | { in: { field: F; values: Scalar[] } }
  | { isNull: { field: F } }
  | { withinDistance: { field: F; center: GeoPoint; distanceMeters: number } }
  | { withinBoundingBox: { field: F; topLeft: GeoPoint; bottomRight: GeoPoint } };

/** Object-set filter (one operator per condition). */
export type Where<F extends string = string> =
  | ScalarWhere<F>
  | { and: Where<F>[] }
  | { or: Where<F>[] }
  | { not: Where<F> }
  | { link: { path: string; where?: Where<string> } };

export interface OrderBy<F extends string = string> {
  field: F;
  direction?: "asc" | "desc";
}

export interface SearchRequest<F extends string = string, W = Where<F>> {
  where?: W;
  orderBy?: OrderBy<F>[];
  pageSize?: number;
  pageToken?: string;
  ontologyVersion?: number;
}

export interface TextSearchRequest<W = Where<string>> {
  query: string;
  where?: W;
  pageSize?: number;
  ontologyVersion?: number;
}

export interface SemanticSearchRequest<W = Where<string>> {
  query: string;
  where?: W;
  k?: number;
  ontologyVersion?: number;
}

export interface HybridSearchRequest<W = Where<string>> {
  query: string;
  where?: W;
  pageSize?: number;
  k?: number;
  textWeight?: number;
  vectorWeight?: number;
  ontologyVersion?: number;
}

export interface Metric<F extends string = string> {
  op: "count" | "sum" | "avg" | "min" | "max";
  field?: F;
  name?: string;
}

export interface AggregateRequest<F extends string = string, W = Where<F>> {
  where?: W;
  groupBy?: F[];
  metrics?: Metric<F>[];
  limit?: number;
  ontologyVersion?: number;
}

export interface InterfaceAggregateRequest<F extends string = string, W = Where<F>> {
  where?: W;
  groupBy?: F[];
  metrics?: Metric<F>[];
  limit?: number;
  ontologyVersion?: number;
}

/** Composable ObjectSet algebra AST (base, ref, filter, searchAround, union, intersect, subtract). */
export type ObjectSetDef =
  | { base: { objectType?: string; interfaceType?: string } }
  | { ref: { objectSetId: string } }
  | { filter: { from: ObjectSetDef; where?: Where<string> } }
  | { searchAround: { from: ObjectSetDef; link: string } }
  | { union: ObjectSetDef[] }
  | { intersect: ObjectSetDef[] }
  | { subtract: { left: ObjectSetDef; right: ObjectSetDef } };

export interface ObjectSetHandle {
  objectSetId: string;
  objectType?: string;
  interfaceType?: string;
  objectSet?: ObjectSetDef;
  ontologyVersion?: number;
  expiresAt: string;
}

export interface ObjectSetSearchRequest<F extends string = string> {
  objectSet: ObjectSetDef;
  orderBy?: OrderBy<F>[];
  pageSize?: number;
  pageToken?: string;
  ontologyVersion?: number;
}

export interface ObjectSetAggregateRequest<F extends string = string> {
  objectSet: ObjectSetDef;
  groupBy?: F[];
  metrics?: Metric<F>[];
  limit?: number;
  ontologyVersion?: number;
}

export interface AggregateResult {
  groups: Array<{ group?: Record<string, unknown>; metrics: Record<string, unknown> }>;
  truncated: boolean;
  ontologyVersion: number;
  visibility?: Visibility;
}

export interface CriterionResult {
  index: number;
  passed: boolean;
  message?: string;
}

export interface EditSummary {
  created: ObjectRef[];
  modified: ObjectRef[];
  deleted: ObjectRef[];
  links: Array<{ op: string; linkType: string; from: ObjectRef; to: ObjectRef }>;
}

export interface ActionResult {
  actionRid?: string;
  scenarioId?: string;
  status: "VALID" | "COMMITTED" | "WRITEBACK_PENDING" | "SCENARIO_RECORDED" | string;
  ontologyVersion: number;
  validation: { result: "VALID" | "INVALID"; criteria: CriterionResult[] };
  edits: EditSummary;
  consistencyToken?: string;
}

export type ScenarioStatus = "OPEN" | "PENDING_APPROVAL" | "COMMITTED" | "DISCARDED" | "SCHEMA_OUTDATED";

export interface Scenario {
  scenarioId: string;
  ontology: string;
  baseOntologyVersion: number;
  name: string;
  description?: string;
  status: ScenarioStatus;
  createdBy: string;
  createdAt: string;
  updatedAt: string;
  committedAt?: string;
  editCount?: number;
  actionCount?: number;
}

export interface ScenarioActionEntry {
  seq: number;
  actionType: string;
  parameters?: Record<string, unknown>;
  actor: string;
  recordedAt: string;
}

export interface ScenarioDetail extends Scenario {
  edits?: EditSummary;
  actions?: ScenarioActionEntry[];
}

export interface Attachment {
  attachmentId: string;
  ontology: string;
  filename: string;
  contentType: string;
  sizeBytes: number;
  sha256: string;
  status: "STAGING" | "BOUND";
  objectType?: string;
  objectPk?: string;
  property?: string;
  uploadedBy: string;
  createdAt: string;
  expiresAt?: string;
}

export interface AttachmentDownload {
  attachmentId: string;
  filename: string;
  contentType: string;
  sizeBytes: number;
  downloadUrl: string;
  expiresAt: string;
}

export interface FunctionResult<R> {
  function: string;
  output: R;
  ontologyVersion: number;
}

export interface ContextRequest {
  seeds: ObjectRef[];
  maxHops?: number;
  maxTokens?: number;
  maxObjects?: number;
  includeLogs?: boolean;
  includeAttachments?: boolean;
  ontologyVersion?: number;
}

export interface ContextNode {
  type: string;
  pk: PK;
  rid: string;
  version: number;
  hop: number;
  title?: string;
  properties: Record<string, unknown>;
  __redacted?: string[];
  logs?: Array<{ rid: string; pk: string; actionType?: string; status?: string; actor?: string; createdAt?: string }>;
  attachments?: Array<{ property: string; attachmentId: string; filename: string; contentType: string; sizeBytes: number; excerpt?: string }>;
}

export interface ContextResult {
  nodes: ContextNode[];
  edges: Array<{ from: { type: string; pk: PK; rid?: string }; link: string; to: { type: string; pk: PK; rid?: string } }>;
  citations: Array<{ rid: string; type: string; pk: PK; hop: number; title?: string }>;
  markdown: string;
  usedTokens: number;
  maxTokens: number;
  truncated: boolean;
  ontologyVersion: number;
}

/** A non-2xx response. errorCode is stable (e.g. SUBMISSION_CRITERIA_FAILED, STALE_OBJECT). */
export class OntologyError extends Error {
  constructor(
    readonly status: number,
    readonly errorCode: string,
    message: string,
    readonly details?: Record<string, unknown>,
  ) {
    super(`${errorCode}: ${message}`);
    this.name = "OntologyError";
  }
}

export interface ClientOptions {
  /** query-service base URL, e.g. https://ontology.example.com */
  queryUrl: string;
  /** action-service base URL; defaults to queryUrl (when both sit behind one gateway). */
  actionUrl?: string;
  /** Returns a bearer token for each request (OIDC access token). */
  token?: () => string | Promise<string>;
  /** Optional Copy-on-Write Scenario ID forwarded as X-Onto-Scenario on reads and action applies. */
  scenarioId?: string;
  /** Extra headers on every request (e.g. X-Actor for a dev backend). */
  headers?: Record<string, string>;
  /** Custom fetch (tests, proxies). Defaults to globalThis.fetch. */
  fetch?: typeof fetch;
}

export class Transport {
  private readonly f: typeof fetch;
  constructor(private readonly opts: ClientOptions, readonly ontology: string) {
    const f = opts.fetch ?? globalThis.fetch;
    if (!f) throw new Error("no fetch implementation available; pass ClientOptions.fetch");
    this.f = f;
  }

  withScenario(scenarioId: string): Transport {
    return new Transport({ ...this.opts, scenarioId }, this.ontology);
  }

  private buildHeaders(extra?: Record<string, string>, jsonBody = false): Record<string, string> {
    const h: Record<string, string> = { Accept: "application/json", ...(this.opts.headers ?? {}) };
    if (this.opts.scenarioId) h["X-Onto-Scenario"] = this.opts.scenarioId;
    if (jsonBody) h["Content-Type"] = "application/json";
    if (extra) Object.assign(h, extra);
    return h;
  }

  async request<T>(service: "query" | "action", method: string, path: string, body?: unknown, headers?: Record<string, string>): Promise<T> {
    const h = this.buildHeaders(headers, body !== undefined);
    return this.send<T>(service, method, path, body === undefined ? undefined : JSON.stringify(body), h);
  }

  async requestRaw<T>(service: "query" | "action", method: string, path: string, body: BodyInit, headers?: Record<string, string>): Promise<T> {
    const h = this.buildHeaders(headers, false);
    return this.send<T>(service, method, path, body, h);
  }

  private async send<T>(service: "query" | "action", method: string, path: string, body: BodyInit | undefined, h: Record<string, string>): Promise<T> {
    const base = service === "action" ? (this.opts.actionUrl ?? this.opts.queryUrl) : this.opts.queryUrl;
    if (this.opts.token) h["Authorization"] = `Bearer ${await this.opts.token()}`;
    const res = await this.f(base.replace(/\/+$/, "") + `/api/v1/ontologies/${encodeURIComponent(this.ontology)}` + path, {
      method,
      headers: h,
      body,
    });
    const text = await res.text();
    let json: any = undefined;
    if (text) {
      try {
        json = JSON.parse(text);
      } catch {
        json = undefined;
      }
    }
    if (!res.ok) {
      throw new OntologyError(res.status, json?.errorCode ?? "HTTP_" + res.status, json?.message ?? text, json?.details);
    }
    return json as T;
  }
}

/** Typed access to one object type. */
export class ObjectSet<T extends string, P, L extends string, W = Where<keyof P & string>> {
  constructor(private readonly t: Transport, readonly type: T) {}

  private path(...parts: string[]): string {
    return "/objects/" + [this.type, ...parts].map(encodeURIComponent).join("/");
  }

  /** One object, or throws OntologyError (404 OBJECT_NOT_FOUND when missing or not visible). */
  get(pk: PK): Promise<OntologyObject<T, P>> {
    return this.t.request("query", "GET", this.path(pk));
  }

  /** One object, or undefined when it is missing or not visible. */
  async find(pk: PK): Promise<OntologyObject<T, P> | undefined> {
    try {
      return await this.get(pk);
    } catch (e) {
      if (e instanceof OntologyError && e.status === 404) return undefined;
      throw e;
    }
  }

  search(req: SearchRequest<keyof P & string, W> = {}): Promise<Page<OntologyObject<T, P>>> {
    return this.t.request("query", "POST", this.path("search"), req);
  }

  /** Iterates over every matching object, following page tokens. */
  async *all(req: Omit<SearchRequest<keyof P & string, W>, "pageToken"> = {}): AsyncGenerator<OntologyObject<T, P>> {
    let pageToken: string | undefined;
    do {
      const page = await this.search({ ...req, pageToken });
      for (const o of page.data) yield o;
      pageToken = page.nextPageToken;
    } while (pageToken);
  }

  aggregate(req: AggregateRequest<keyof P & string, W> = {}): Promise<AggregateResult> {
    return this.t.request("query", "POST", this.path("aggregate"), req);
  }

  /** Full-text BM25 search with an optional scalar pre-filter. */
  textSearch(req: TextSearchRequest<W>): Promise<SearchResultPage<T, P>> {
    return this.t.request("query", "POST", this.path("search", "text"), req);
  }

  /** Vector k-NN semantic search with an optional scalar pre-filter. */
  semanticSearch(req: SemanticSearchRequest<W>): Promise<SearchResultPage<T, P>> {
    return this.t.request("query", "POST", this.path("search", "semantic"), req);
  }

  /** Hybrid Reciprocal Rank Fusion (BM25 + k-NN) search with an optional scalar pre-filter. */
  hybridSearch(req: HybridSearchRequest<W>): Promise<SearchResultPage<T, P>> {
    return this.t.request("query", "POST", this.path("search", "hybrid"), req);
  }

  /** Objects linked through navigation name `link`. */
  links<R = OntologyObject<string, Record<string, unknown>>>(pk: PK, link: L, pageSize?: number): Promise<Page<R>> {
    const q = pageSize ? `?pageSize=${pageSize}` : "";
    return this.t.request("query", "GET", this.path(pk, "links", link) + q);
  }

  /** Starts a composable ObjectSet expression rooted at this object type. */
  asExpr(): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { base: { objectType: this.type } });
  }
}

/** Typed access to an interface type across all implementing object types. */
export class InterfaceSet<P, W = Where<keyof P & string>, Impl extends string = string> {
  constructor(private readonly t: Transport, readonly apiName: string) {}

  private path(op: string): string {
    return `/interfaces/${encodeURIComponent(this.apiName)}/${op}`;
  }

  search(req: SearchRequest<keyof P & string, W> = {}): Promise<Page<OntologyObject<Impl, P>>> {
    return this.t.request("query", "POST", this.path("search"), req);
  }

  /** Iterates over every matching object implementing this interface, following scatter page tokens. */
  async *all(req: Omit<SearchRequest<keyof P & string, W>, "pageToken"> = {}): AsyncGenerator<OntologyObject<Impl, P>> {
    let pageToken: string | undefined;
    do {
      const page = await this.search({ ...req, pageToken });
      for (const o of page.data) yield o;
      pageToken = page.nextPageToken;
    } while (pageToken);
  }

  aggregate(req: InterfaceAggregateRequest<keyof P & string, W> = {}): Promise<AggregateResult> {
    return this.t.request("query", "POST", this.path("aggregate"), req);
  }

  /** Starts a composable ObjectSet expression rooted at this interface type. */
  asExpr(): ObjectSetExpr<Impl, P> {
    return new ObjectSetExpr<Impl, P>(this.t, { base: { interfaceType: this.apiName } });
  }
}

function unwrapObjectSet(x: ObjectSetExpr<any, any> | ObjectSetDef): ObjectSetDef {
  return x instanceof ObjectSetExpr ? x.ast : x;
}

/** Composable ObjectSet expression supporting filter, searchAround, union, intersect, subtract, and 24h handles. */
export class ObjectSetExpr<T extends string = string, P = Record<string, unknown>> {
  constructor(private readonly t: Transport, readonly ast: ObjectSetDef) {}

  filter(where: Where<keyof P & string>): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { filter: { from: this.ast, where: where as Where<string> } });
  }

  searchAround<NT extends string = string, NP = Record<string, unknown>>(link: string): ObjectSetExpr<NT, NP> {
    return new ObjectSetExpr<NT, NP>(this.t, { searchAround: { from: this.ast, link } });
  }

  union(...others: Array<ObjectSetExpr<T, P> | ObjectSetDef>): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { union: [this.ast, ...others.map(unwrapObjectSet)] });
  }

  intersect(...others: Array<ObjectSetExpr<T, P> | ObjectSetDef>): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { intersect: [this.ast, ...others.map(unwrapObjectSet)] });
  }

  subtract(exclude: ObjectSetExpr<T, P> | ObjectSetDef): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { subtract: { left: this.ast, right: unwrapObjectSet(exclude) } });
  }

  /** Registers this ObjectSet AST on query-service and returns a 24h-TTL handle. */
  register(): Promise<ObjectSetHandle> {
    return this.t.request("query", "POST", "/objectSets", { objectSet: this.ast });
  }

  search(req: Omit<ObjectSetSearchRequest<keyof P & string>, "objectSet"> = {}): Promise<Page<OntologyObject<T, P>>> {
    return this.t.request("query", "POST", "/objectSets/search", { ...req, objectSet: this.ast });
  }

  aggregate(req: Omit<ObjectSetAggregateRequest<keyof P & string>, "objectSet"> = {}): Promise<AggregateResult> {
    return this.t.request("query", "POST", "/objectSets/aggregate", { ...req, objectSet: this.ast });
  }
}

/** Client operations for composable ObjectSets and 24h-TTL handles (/objectSets). */
export class ObjectSetClient {
  constructor(private readonly t: Transport) {}

  create(objectSet: ObjectSetDef | ObjectSetExpr<any, any>): Promise<ObjectSetHandle> {
    return this.t.request("query", "POST", "/objectSets", { objectSet: unwrapObjectSet(objectSet) });
  }

  get(objectSetId: string): Promise<ObjectSetHandle> {
    return this.t.request("query", "GET", `/objectSets/${encodeURIComponent(objectSetId)}`);
  }

  fromRef<T extends string = string, P = Record<string, unknown>>(objectSetId: string): ObjectSetExpr<T, P> {
    return new ObjectSetExpr<T, P>(this.t, { ref: { objectSetId } });
  }

  search<T extends string = string, P = Record<string, unknown>>(req: ObjectSetSearchRequest): Promise<Page<OntologyObject<T, P>>> {
    return this.t.request("query", "POST", "/objectSets/search", req);
  }

  aggregate(req: ObjectSetAggregateRequest): Promise<AggregateResult> {
    return this.t.request("query", "POST", "/objectSets/aggregate", req);
  }
}

export interface ApplyOptions {
  /** Makes retries safe: the same key with the same parameters returns the first result. */
  idempotencyKey?: string;
  ontologyVersion?: number;
}

/** Typed access to one action type. */
export class Action<A> {
  constructor(private readonly t: Transport, readonly apiName: string) {}

  private path(op: string): string {
    return `/actions/${encodeURIComponent(this.apiName)}/${op}`;
  }

  /** Checks parameters, permissions and preconditions without writing anything. */
  validate(params: A, opts: ApplyOptions = {}): Promise<ActionResult> {
    return this.t.request("action", "POST", this.path("validate"), { parameters: params, ontologyVersion: opts.ontologyVersion });
  }

  /** Runs the action. Throws OntologyError on rejection (422 criteria, 403 permission, 409 conflict). */
  apply(params: A, opts: ApplyOptions = {}): Promise<ActionResult> {
    const headers = opts.idempotencyKey ? { "Idempotency-Key": opts.idempotencyKey } : undefined;
    return this.t.request("action", "POST", this.path("apply"), { parameters: params, ontologyVersion: opts.ontologyVersion }, headers);
  }

  /** Runs the action for each parameter set; each item commits or fails independently. */
  applyBatch(items: A[]): Promise<{ results: Array<{ index: number; result?: ActionResult; error?: { errorCode: string; message: string } }> }> {
    return this.t.request("action", "POST", this.path("applyBatch"), { requests: items.map((p) => ({ parameters: p })) });
  }
}

function unwrapParamValue(v: unknown): unknown {
  if (v instanceof ObjectSetExpr) return v.ast;
  if (Array.isArray(v)) return v.map(unwrapParamValue);
  return v;
}

/** Typed access to one read-only FunctionType (/functions/{fn}/execute). */
export class QueryFunction<A, R> {
  constructor(private readonly t: Transport, readonly apiName: string) {}

  execute(params: A, opts: { ontologyVersion?: number } = {}): Promise<FunctionResult<R>> {
    const wire: Record<string, unknown> = {};
    if (params && typeof params === "object") {
      for (const [k, v] of Object.entries(params as Record<string, unknown>)) {
        wire[k] = unwrapParamValue(v);
      }
    }
    return this.t.request("query", "POST", `/functions/${encodeURIComponent(this.apiName)}/execute`, {
      parameters: wire,
      ontologyVersion: opts.ontologyVersion,
    });
  }
}

/** Client operations for Copy-on-Write sandbox Scenarios (/scenarios). */
export class ScenarioClient {
  constructor(private readonly t: Transport) {}

  create(req: { name: string; description?: string }): Promise<Scenario> {
    return this.t.request("action", "POST", "/scenarios", req);
  }

  list(status?: ScenarioStatus): Promise<{ data: Scenario[] }> {
    const q = status ? `?status=${encodeURIComponent(status)}` : "";
    return this.t.request("action", "GET", `/scenarios${q}`);
  }

  get(scenarioId: string): Promise<ScenarioDetail> {
    return this.t.request("action", "GET", `/scenarios/${encodeURIComponent(scenarioId)}`);
  }

  propose(scenarioId: string): Promise<Scenario> {
    return this.t.request("action", "POST", `/scenarios/${encodeURIComponent(scenarioId)}/propose`, {});
  }

  commit(scenarioId: string): Promise<Scenario> {
    return this.t.request("action", "POST", `/scenarios/${encodeURIComponent(scenarioId)}/commit`, {});
  }

  upgrade(scenarioId: string): Promise<Scenario> {
    return this.t.request("action", "POST", `/scenarios/${encodeURIComponent(scenarioId)}/upgrade`, {});
  }

  discard(scenarioId: string): Promise<Scenario> {
    return this.t.request("action", "POST", `/scenarios/${encodeURIComponent(scenarioId)}/discard`, {});
  }
}

/** Client operations for two-phase S3 Attachments (/attachments). */
export class AttachmentClient {
  constructor(private readonly t: Transport) {}

  upload(data: Uint8Array | ArrayBuffer | Blob | string, opts: { filename?: string; contentType?: string } = {}): Promise<Attachment> {
    const headers: Record<string, string> = { "Content-Type": opts.contentType ?? "application/octet-stream" };
    if (opts.filename) headers["X-Attachment-Filename"] = opts.filename;
    return this.t.requestRaw("query", "POST", "/attachments/upload", data as BodyInit, headers);
  }

  get(attachmentId: string): Promise<Attachment> {
    return this.t.request("query", "GET", `/attachments/${encodeURIComponent(attachmentId)}`);
  }

  download(attachmentId: string): Promise<AttachmentDownload> {
    return this.t.request("query", "GET", `/attachments/${encodeURIComponent(attachmentId)}/download`);
  }
}
