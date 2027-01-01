// TypeScript function runtime for ontology-go actions. No dependencies; runs on Node 22.6+ with
// type stripping (node --experimental-strip-types), or after compiling with tsc.
//
//   import { register, serve, edit, Rejected } from "./runtime.ts";
//   register("groundAircraft", async (ctx) => [edit.modify(ctx.objects.aircraft, { status: "GROUNDED" })]);
//   serve({ port: 9200 });
//
// The Action Service POSTs each invocation to /functions/<ref>. A function returns edits and may
// read more objects with ctx.get / ctx.find, which call back into the Action Service with the
// caller's permissions. Throw Rejected for a business-rule failure (HTTP 422); any other error is
// reported as FUNCTION_FAILED.

import { createServer, type IncomingMessage, type ServerResponse, type Server } from "node:http";
import { Worker } from "node:worker_threads";

export interface Obj {
  type: string;
  pk: string;
  version: number;
  props: Record<string, unknown>;
}

/** The objects a search returned. `hasMore` says that others match, or that this could not be ruled out. */
export type Found = Obj[] & { hasMore: boolean };

export interface Edit {
  op: "CREATE" | "MODIFY" | "DELETE" | "LINK" | "UNLINK";
  type: string;
  pk: string;
  changes?: Record<string, unknown>;
  expectedVersion?: number;
  linkType?: string;
  target?: { type: string; pk: string; expectedVersion?: number };
}

export interface WebhookCallOptions {
  pathSuffix?: string;
  query?: Record<string, string>;
  headers?: Record<string, string>;
  body?: Record<string, unknown>;
}

export interface WebhookCallResult {
  status: number;
  body: string;
  json?: unknown;
}

export interface InvocationRequest {
  ref: string;
  kind?: "action" | "query";
  ontology?: string;
  scenarioId?: string;
  actor: { id: string; kind: string; onBehalfOf?: string };
  params: Record<string, unknown>;
  objects: Record<string, Obj | null>;
  lists: Record<string, Obj[]>;
  objectSets?: Record<string, unknown>;
  reader: { url: string; osdkUrl?: string; systemUrl?: string };
}

export class Rejected extends Error {
  code: string;
  constructor(code: string, message: string) {
    super(message);
    this.code = code;
  }
}

export class ReadError extends Error {}

export interface SearchOptions {
  where?: Record<string, unknown>;
  orderBy?: Array<{ field: string; direction?: "asc" | "desc" }>;
  pageSize?: number;
  pageToken?: string;
}

export interface SearchPage {
  data: Obj[];
  nextPageToken?: string;
}

export interface SearchAroundHop {
  link: string;
  edgeWhere?: Record<string, unknown>;
  where?: Record<string, unknown>;
}

export interface SearchAroundOptions {
  type: string;
  pk?: string;
  where?: Record<string, unknown>;
  link?: string;
  edgeWhere?: Record<string, unknown>;
  hops?: SearchAroundHop[];
  targetWhere?: Record<string, unknown>;
  orderBy?: Array<{ field: string; direction?: "asc" | "desc" }>;
  pageSize?: number;
  pageToken?: string;
}

export interface AggregateMetric {
  op: "count" | "countDistinct" | "sum" | "avg" | "min" | "max" | string;
  field?: string;
  name?: string;
}

export interface AggregateOptions {
  type?: string;
  objectSet?: Record<string, unknown>;
  where?: Record<string, unknown>;
  groupBy?: string[];
  metrics?: AggregateMetric[];
  limit?: number;
}

export interface AggregateGroup {
  group?: Record<string, unknown>;
  metrics: Record<string, unknown>;
}

export interface AggregateResult {
  groups: AggregateGroup[];
  truncated?: boolean;
}

/**
 * Reads the properties that the action type lists in function.systemReader, as the service account named there and
 * whatever the caller may see. If a read is not complete, or fails for another reason than a missing object, the whole
 * action fails, whatever the function returns. The caller sees what ends up in edits and rejections.
 */
export interface SystemReader {
  /** Reads one object; throws ReadError if there is none. */
  get(type: string, pk: string): Promise<Obj>;
  /** Finds every object that matches; more than 10000 are an error. */
  find(type: string, opts?: { eq?: Record<string, unknown>; in?: Record<string, unknown[]> }): Promise<Obj[]>;
  /** Searches declared properties with full Where filtering, sorting, and pagination. */
  search(type: string, opts?: SearchOptions): Promise<SearchPage>;
  /** Traverses 1..3 declared graph hops with optional edgeWhere filtering. */
  searchAround(opts: SearchAroundOptions): Promise<SearchPage>;
  /** Runs server-side aggregations over declared object types and properties. */
  aggregate(opts: AggregateOptions): Promise<AggregateResult>;
}

export class Context {
  ref: string;
  ontology: string;
  scenarioId: string;
  actor: InvocationRequest["actor"];
  params: Record<string, unknown>;
  objects: Record<string, Obj>;
  lists: Record<string, Obj[]>;
  objectSets: Record<string, unknown>;
  /** Base URL for passing directly into generated OSDK clients (`new MroClient({ baseUrl: ctx.osdkUrl })`). */
  osdkUrl: string;
  /** Reads as a service account; undefined unless the action type declares function.systemReader. */
  systemReader?: SystemReader;
  private readerURL: string;

  constructor(req: InvocationRequest) {
    this.ref = req.ref;
    this.ontology = req.ontology ?? "";
    this.scenarioId = req.scenarioId ?? "";
    this.actor = req.actor ?? { id: "", kind: "" };
    this.params = req.params ?? {};
    this.objects = {};
    for (const [k, v] of Object.entries(req.objects ?? {})) {
      if (v) this.objects[k] = v;
    }
    this.lists = req.lists ?? {};
    this.objectSets = req.objectSets ?? {};
    this.readerURL = req.reader?.url ?? "";
    const systemUrl = req.reader?.systemUrl;
    if (systemUrl) {
      this.systemReader = {
        get: (type, pk) => this.call("get", { type, pk }, systemUrl),
        find: async (type, opts = {}) => (await this.call("find", { type, eq: opts.eq, in: opts.in }, systemUrl)).data ?? [],
        search: async (type, opts = {}) => {
          const out = await this.call("search", { type, ...opts }, systemUrl);
          return { data: (out.data ?? []) as Obj[], nextPageToken: out.nextPageToken };
        },
        searchAround: async (opts) => {
          const out = await this.call("search-around", opts, systemUrl);
          return { data: (out.data ?? []) as Obj[], nextPageToken: out.nextPageToken };
        },
        aggregate: async (opts) => {
          const out = await this.call("aggregate", opts, systemUrl);
          return { groups: (out.groups ?? []) as AggregateGroup[], truncated: out.truncated === true };
        },
      };
    }
    this.osdkUrl = req.reader?.osdkUrl ?? (this.readerURL ? `${this.readerURL}/osdk` : "");
  }

  private async call(op: string, body: unknown, base = this.readerURL): Promise<any> {
    const resp = await fetch(`${base}/${op}`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(10_000),
    });
    const data: any = await resp.json().catch(() => ({}));
    if (!resp.ok) throw new ReadError(`${op} failed (HTTP ${resp.status}): ${data.message ?? ""}`);
    return data;
  }

  /** Reads one object; throws ReadError if it is missing or not visible to the caller. */
  get(type: string, pk: string): Promise<Obj> {
    return this.call("get", { type, pk });
  }

  /**
   * Finds the visible objects that match equality / membership filters. With a limit (1 to 10000) it returns at most
   * that many, and `hasMore` on the result says whether others match or this could not be ruled out. Without one it
   * returns all of them, or throws a ReadError if there are more than 10000.
   */
  async find(type: string, opts: { eq?: Record<string, unknown>; in?: Record<string, unknown[]>; limit?: number } = {}): Promise<Found> {
    const out = await this.call("find", { type, eq: opts.eq, in: opts.in, limit: opts.limit });
    return Object.assign((out.data ?? []) as Obj[], { hasMore: out.hasMore === true });
  }

  /** Searches objects with full Where filtering, sorting, and cursor pagination under the caller's permissions. */
  async search(type: string, opts: SearchOptions = {}): Promise<SearchPage> {
    const out = await this.call("search", { type, ...opts });
    return { data: (out.data ?? []) as Obj[], nextPageToken: out.nextPageToken };
  }

  /** Traverses 1..3 relationship hops (with optional edgeWhere) under the caller's permissions. */
  async searchAround(opts: SearchAroundOptions): Promise<SearchPage> {
    const out = await this.call("search-around", opts);
    return { data: (out.data ?? []) as Obj[], nextPageToken: out.nextPageToken };
  }

  /** Runs server-side aggregations (count/sum/avg/min/max/groupBy) under the caller's permissions. */
  async aggregate(opts: AggregateOptions): Promise<AggregateResult> {
    const out = await this.call("aggregate", opts);
    return { groups: (out.groups ?? []) as AggregateGroup[], truncated: out.truncated === true };
  }

  /** Calls a declarative webhook declared in this function's `webhooks` allowlist via the host egress proxy. */
  webhook(name: string, opts: WebhookCallOptions = {}): Promise<WebhookCallResult> {
    return this.call(`webhooks/${encodeURIComponent(name)}`, opts);
  }

  /** Issues a read-only request against the caller- and scenario-bound internal OSDK query proxy. */
  async osdkFetch<T = unknown>(path: string, init: { method?: "GET" | "POST"; body?: unknown } = {}): Promise<T> {
    const rel = path.startsWith("/") ? path : `/${path}`;
    const resp = await fetch(`${this.osdkUrl}${rel}`, {
      method: init.method ?? (init.body !== undefined ? "POST" : "GET"),
      headers: init.body !== undefined ? { "Content-Type": "application/json" } : undefined,
      body: init.body !== undefined ? JSON.stringify(init.body) : undefined,
      signal: AbortSignal.timeout(10_000),
    });
    const data: any = await resp.json().catch(() => ({}));
    if (!resp.ok) throw new ReadError(`osdk ${rel} failed (HTTP ${resp.status}): ${data.message ?? ""}`);
    return data as T;
  }
}

type Ref = Obj | { type: string; pk: string; version?: number };

function versioned(o: Ref): { expectedVersion?: number } {
  return o.version ? { expectedVersion: o.version } : {};
}

// The platform refuses to change an object without the version that the function read, so that a concurrent change is
// never overwritten. Pass the objects that the function received or read. A plain { type, pk } will do only for an
// object that an earlier edit of the same call created or changed.
export const edit = {
  create(type: string, pk: string, changes: Record<string, unknown>): Edit {
    return { op: "CREATE", type, pk, changes };
  },
  modify(o: Ref, changes: Record<string, unknown>): Edit {
    return { op: "MODIFY", type: o.type, pk: o.pk, changes, ...versioned(o) };
  },
  delete(o: Ref): Edit {
    return { op: "DELETE", type: o.type, pk: o.pk, ...versioned(o) };
  },
  link(o: Ref, linkType: string, target: Ref): Edit {
    return { op: "LINK", type: o.type, pk: o.pk, linkType, target: { type: target.type, pk: target.pk, ...versioned(target) }, ...versioned(o) };
  },
  unlink(o: Ref, linkType: string, target: Ref): Edit {
    return { op: "UNLINK", type: o.type, pk: o.pk, linkType, target: { type: target.type, pk: target.pk, ...versioned(target) }, ...versioned(o) };
  },
};

export type Fn = (ctx: Context) => Edit[] | Promise<Edit[]>;
export type QueryFn<T = unknown> = (ctx: Context) => T | Promise<T>;

export interface TransformRequest {
  ref: string;
  mode?: "JSON_BATCH" | "S3_PARQUET" | string;
  ontology?: string;
  params?: Record<string, unknown>;
  rows?: Array<Record<string, unknown>>;
  inputs?: Record<string, Array<Record<string, unknown>>>;
  inputUrl?: string;
  inputUrls?: Record<string, string>;
  outputUrl?: string;
}

export interface TransformOptions {
  /** When true in S3_PARQUET mode, the handler calls ctx.downloadInput()/ctx.uploadOutput() directly. */
  rawParquet?: boolean;
}

export class TransformContext {
  ref: string;
  mode: string;
  ontology: string;
  params: Record<string, unknown>;
  rows: Array<Record<string, unknown>>;
  inputs: Record<string, Array<Record<string, unknown>>>;
  inputUrl: string;
  inputUrls: Record<string, string>;
  outputUrl: string;

  constructor(req: TransformRequest) {
    this.ref = req.ref ?? "";
    this.mode = (req.mode ?? "JSON_BATCH").toUpperCase();
    this.ontology = req.ontology ?? "";
    this.params = req.params ?? {};
    this.inputs = {};
    for (const [k, v] of Object.entries(req.inputs ?? {})) {
      this.inputs[k] = Array.isArray(v) ? [...v] : [];
    }
    this.rows = Array.isArray(req.rows) ? [...req.rows] : [];
    if (Object.keys(this.inputs).length === 0 && this.rows.length > 0) {
      this.inputs = { input: this.rows };
    } else if (this.rows.length === 0 && Object.keys(this.inputs).length > 0) {
      const firstKey = Object.keys(this.inputs)[0];
      this.rows = [...this.inputs[firstKey]];
    }
    this.inputUrls = {};
    for (const [k, v] of Object.entries(req.inputUrls ?? {})) {
      if (v) this.inputUrls[k] = v;
    }
    this.inputUrl = req.inputUrl ?? "";
    if (Object.keys(this.inputUrls).length === 0 && this.inputUrl) {
      this.inputUrls = { input: this.inputUrl };
    } else if (!this.inputUrl && Object.keys(this.inputUrls).length > 0) {
      this.inputUrl = this.inputUrls[Object.keys(this.inputUrls)[0]];
    }
    this.outputUrl = req.outputUrl ?? "";
  }

  /** Returns the rows of a named upstream input alias (or empty array if absent). */
  input(alias: string): Array<Record<string, unknown>> {
    return this.inputs[alias] ?? [];
  }

  /** Downloads raw S3_PARQUET input bytes from presigned inputUrls[alias] (or inputUrl). */
  async downloadInput(alias?: string, timeoutMs = 120_000): Promise<Uint8Array> {
    const targetUrl = alias !== undefined ? this.inputUrls[alias] : this.inputUrl;
    if (!targetUrl) {
      throw new Error(`inputUrl is empty (mode=${this.mode}, alias=${alias ?? ""})`);
    }
    const resp = await fetch(targetUrl, { method: "GET", signal: AbortSignal.timeout(timeoutMs) });
    if (!resp.ok) throw new Error(`downloadInput failed (HTTP ${resp.status})`);
    return new Uint8Array(await resp.arrayBuffer());
  }

  /** Uploads raw Parquet bytes to the presigned S3 outputUrl. */
  async uploadOutput(parquetBytes: Uint8Array | Buffer, timeoutMs = 120_000): Promise<void> {
    if (!this.outputUrl) {
      throw new Error(`outputUrl is empty (mode=${this.mode})`);
    }
    const resp = await fetch(this.outputUrl, {
      method: "PUT",
      headers: { "Content-Type": "application/octet-stream" },
      body: parquetBytes,
      signal: AbortSignal.timeout(timeoutMs),
    });
    if (!resp.ok) throw new Error(`uploadOutput failed (HTTP ${resp.status})`);
  }
}

export type TransformFn = (
  ctx: TransformContext,
) =>
  | Array<Record<string, unknown>>
  | number
  | { rowsWritten: number }
  | Promise<Array<Record<string, unknown>> | number | { rowsWritten: number }>;

const functions = new Map<string, Fn>();
const queryFunctions = new Map<string, QueryFn>();
const transforms = new Map<string, { fn: TransformFn; rawParquet: boolean }>();

export function register(ref: string, fn: Fn): void {
  functions.set(ref, fn);
}

/** Registers a read-only FunctionType handler returning a typed value (`{ output }`). */
export function registerQuery<T = unknown>(ref: string, fn: QueryFn<T>): void {
  queryFunctions.set(ref, fn);
}

/** Registers a single- or multi-input batch pipeline @transform exposed at POST /transforms/<ref>. */
export function registerTransform(ref: string, fn: TransformFn, opts: TransformOptions = {}): void {
  transforms.set(ref, { fn, rawParquet: opts.rawParquet === true });
}

// Per-call isolation (Spec 5.3). Configured once by serve() from the ONTO_RUNTIME_* environment
// variables documented in runtimes/README.md, or pass isolation overrides to serve() directly.
export interface IsolationOptions {
  /** Calls in flight at once, 0 = unlimited (default 0). */
  maxConcurrency?: number;
  /** Milliseconds before a call is abandoned and 504 returned, 0 = unlimited (default 0). */
  callTimeoutMs?: number;
  /**
   * Run each call in its own worker_threads Worker instead of the event loop, with
   * ONTO_RUNTIME_MAX_OLD_GENERATION_MB / ONTO_RUNTIME_MAX_STACK_MB as Worker resourceLimits. This
   * needs the file that calls register() to be re-importable by path (entryFile below): the
   * worker starts fresh and re-runs that file's top-level register() calls to learn the same
   * functions, since Worker instances do not share memory with the main thread.
   */
  isolateWorker?: boolean;
  /** The file whose top-level code calls register(); required when isolateWorker is true. */
  entryFile?: string;
  maxOldGenerationMb?: number;
  maxStackMb?: number;
}

let isolation: Required<Omit<IsolationOptions, "entryFile">> & { entryFile: string } = {
  maxConcurrency: 0, callTimeoutMs: 0, isolateWorker: false, entryFile: "", maxOldGenerationMb: 0, maxStackMb: 0,
};

/** A minimal counting semaphore; Node has no built-in one. */
class Semaphore {
  private available: number;
  private waiters: Array<() => void> = [];

  constructor(capacity: number) {
    this.available = capacity;
  }

  async acquire(): Promise<void> {
    if (this.available > 0) {
      this.available--;
      return;
    }
    await new Promise<void>((resolve) => this.waiters.push(resolve));
    this.available--;
  }

  /** Non-blocking: returns false (and does not acquire) when the semaphore is at capacity. */
  tryAcquire(): boolean {
    if (this.available <= 0) return false;
    this.available--;
    return true;
  }

  release(): void {
    this.available++;
    const next = this.waiters.shift();
    if (next) next();
  }
}

let semaphore: Semaphore | null = null;

/**
 * Runs req in its own Worker (ONTO_RUNTIME_ISOLATE_WORKER=true), which worker_bootstrap.ts starts
 * by re-importing isolation.entryFile so the worker's own module registry has the same
 * register()ed functions, then calling invoke() there. A timeout terminates the Worker outright
 * — unlike the non-isolated path below, this one really does stop a call that overran, at the
 * cost of a fresh Worker (and re-running the entry file's top-level code) per call.
 */
function invokeIsolated(req: InvocationRequest | TransformRequest, kind: "function" | "transform" = "function"): Promise<[number, unknown]> {
  return new Promise((resolve) => {
    const resourceLimits: Record<string, number> = {};
    if (isolation.maxOldGenerationMb > 0) resourceLimits.maxOldGenerationSizeMb = isolation.maxOldGenerationMb;
    if (isolation.maxStackMb > 0) resourceLimits.stackSizeMb = isolation.maxStackMb;
    const worker = new Worker(new URL("./worker_bootstrap.ts", import.meta.url), {
      workerData: { entryFile: isolation.entryFile, req, kind },
      resourceLimits,
    });
    let settled = false;
    const finish = (result: [number, unknown]) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(result);
      void worker.terminate();
    };
    const timer = isolation.callTimeoutMs > 0
      ? setTimeout(() => finish([504, { message: `function exceeded ONTO_RUNTIME_CALL_TIMEOUT_MS (${isolation.callTimeoutMs}ms)` }]),
          isolation.callTimeoutMs)
      : null;
    worker.once("message", (msg: [number, unknown]) => finish(msg));
    worker.once("error", (err) => finish([500, { message: `${err.name}: ${err.message}` }]));
    worker.once("exit", (code) => {
      if (code !== 0) finish([500, { message: `worker exited with code ${code}` }]);
    });
  });
}

/** Runs one pipeline @transform invocation and returns [status, body]. Exposed for tests. */
export async function invokeTransform(req: TransformRequest): Promise<[number, unknown]> {
  const entry = transforms.get(req.ref);
  if (!entry) {
    return [404, { errorCode: "TRANSFORM_NOT_REGISTERED", message: `transform "${req.ref}" is not registered` }];
  }
  const ctx = new TransformContext(req);
  try {
    if (ctx.mode === "S3_PARQUET") {
      if (!entry.rawParquet) {
        return [501, {
          errorCode: "PARQUET_BRIDGE_REQUIRES_RAW_MODE",
          message: "TypeScript zero-dependency runtime supports S3_PARQUET via registerTransform(ref, fn, { rawParquet: true }) or JSON_BATCH mode",
        }];
      }
      const out = await entry.fn(ctx);
      if (out && typeof out === "object" && !Array.isArray(out) && "rowsWritten" in out) {
        return [200, out];
      }
      return [200, { rowsWritten: typeof out === "number" ? out : Array.isArray(out) ? out.length : 0 }];
    }
    const out = await entry.fn(ctx);
    return [200, { rows: Array.isArray(out) ? out : [] }];
  } catch (e) {
    if (e instanceof Rejected) return [422, { errorCode: e.code, message: e.message }];
    const err = e as Error;
    return [500, { message: `${err?.name ?? "Error"}: ${err?.message ?? String(e)}` }];
  }
}

/** Runs one invocation and returns [status, body]. Exposed for tests. */
export async function invoke(req: InvocationRequest): Promise<[number, unknown]> {
  const qfn = queryFunctions.get(req.ref);
  if (qfn && req.kind !== "action") {
    try {
      return [200, { output: await qfn(new Context(req)) }];
    } catch (e) {
      if (e instanceof Rejected) return [422, { errorCode: e.code, message: e.message }];
      const err = e as Error;
      return [500, { message: `${err?.name ?? "Error"}: ${err?.message ?? String(e)}` }];
    }
  }
  const fn = functions.get(req.ref);
  if (!fn) return [404, { errorCode: "FUNCTION_NOT_REGISTERED", message: `function "${req.ref}" is not registered` }];
  try {
    const out = await fn(new Context(req));
    if (req.kind === "query") return [200, { output: out }];
    return [200, { edits: out ?? [] }];
  } catch (e) {
    if (e instanceof Rejected) return [422, { errorCode: e.code, message: e.message }];
    const err = e as Error;
    return [500, { message: `${err?.name ?? "Error"}: ${err?.message ?? String(e)}` }];
  }
}

/** Runs req through invoke(), honouring the configured concurrency limit, call timeout and
 * (optionally) Worker isolation. Always resolves to a [status, body] pair.
 */
async function dispatch(req: InvocationRequest): Promise<[number, unknown]> {
  if (isolation.isolateWorker) return invokeIsolated(req);
  if (!isolation.callTimeoutMs) return invoke(req);
  return new Promise((resolve) => {
    let settled = false;
    const timer = setTimeout(() => {
      if (settled) return;
      settled = true;
      resolve([504, {
        message: `function exceeded ONTO_RUNTIME_CALL_TIMEOUT_MS (${isolation.callTimeoutMs}ms); it keeps ` +
          "running in the background (there is no safe way to cancel a plain async call) but its result is discarded",
      }]);
    }, isolation.callTimeoutMs);
    invoke(req).then((result) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(result);
    });
  });
}

async function dispatchTransform(req: TransformRequest): Promise<[number, unknown]> {
  if (isolation.isolateWorker) return invokeIsolated(req, "transform");
  if (!isolation.callTimeoutMs) return invokeTransform(req);
  return new Promise((resolve) => {
    let settled = false;
    const timer = setTimeout(() => {
      if (settled) return;
      settled = true;
      resolve([504, {
        message: `transform exceeded ONTO_RUNTIME_CALL_TIMEOUT_MS (${isolation.callTimeoutMs}ms)`,
      }]);
    }, isolation.callTimeoutMs);
    invokeTransform(req).then((result) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve(result);
    });
  });
}

const MAX_REQUEST = 32 << 20;

function send(res: ServerResponse, status: number, body: unknown): void {
  const raw = JSON.stringify(body);
  res.writeHead(status, { "Content-Type": "application/json", "Content-Length": Buffer.byteLength(raw) });
  res.end(raw);
}

async function readBody(req: IncomingMessage): Promise<string> {
  let size = 0;
  const chunks: Buffer[] = [];
  for await (const c of req) {
    size += (c as Buffer).length;
    if (size > MAX_REQUEST) throw new Error("request too large");
    chunks.push(c as Buffer);
  }
  return Buffer.concat(chunks).toString("utf8");
}

function envInt(name: string, def: number): number {
  const v = process.env[name];
  if (!v) return def;
  const n = Number(v);
  return Number.isFinite(n) ? n : def;
}

/**
 * Serves registered functions. token defaults to ONTO_FUNCTION_RUNTIME_TOKEN. Isolation settings
 * default to the ONTO_RUNTIME_* environment variables (see runtimes/README.md); pass
 * opts.isolation to override them. isolateWorker needs opts.isolation.entryFile (or
 * process.argv[1], used by default) to be the file whose top-level code calls register().
 */
export function serve(opts: { port?: number; host?: string; token?: string; isolation?: IsolationOptions } = {}): Server {
  const token = opts.token ?? process.env.ONTO_FUNCTION_RUNTIME_TOKEN ?? "";
  const o = opts.isolation ?? {};
  isolation = {
    maxConcurrency: o.maxConcurrency ?? envInt("ONTO_RUNTIME_MAX_CONCURRENCY", 0),
    callTimeoutMs: o.callTimeoutMs ?? envInt("ONTO_RUNTIME_CALL_TIMEOUT_MS", 0),
    isolateWorker: o.isolateWorker ?? process.env.ONTO_RUNTIME_ISOLATE_WORKER?.toLowerCase() === "true",
    entryFile: o.entryFile ?? process.argv[1] ?? "",
    maxOldGenerationMb: o.maxOldGenerationMb ?? envInt("ONTO_RUNTIME_MAX_OLD_GENERATION_MB", 0),
    maxStackMb: o.maxStackMb ?? envInt("ONTO_RUNTIME_MAX_STACK_MB", 0),
  };
  semaphore = isolation.maxConcurrency > 0 ? new Semaphore(isolation.maxConcurrency) : null;

  const server = createServer(async (req, res) => {
    if (req.method === "GET" && req.url === "/healthz") {
      const all = new Set<string>([...functions.keys(), ...queryFunctions.keys()]);
      return send(res, 200, {
        functions: [...all].sort(),
        transforms: [...transforms.keys()].sort(),
      });
    }
    if (req.method === "GET" && req.url === "/functions") {
      const items: Array<{ ref: string; kind: "action" | "query" | "transform" }> = [];
      for (const ref of [...functions.keys()].sort()) items.push({ ref, kind: "action" });
      for (const ref of [...queryFunctions.keys()].sort()) items.push({ ref, kind: "query" });
      for (const ref of [...transforms.keys()].sort()) items.push({ ref, kind: "transform" });
      return send(res, 200, { functions: items });
    }
    const isFunc = req.method === "POST" && req.url?.startsWith("/functions/");
    const isTransform = req.method === "POST" && req.url?.startsWith("/transforms/");
    if (!isFunc && !isTransform) return send(res, 404, { message: "not found" });
    if (token && req.headers.authorization !== `Bearer ${token}`) return send(res, 401, { message: "unauthorized" });
    let rawBody: any;
    try {
      rawBody = JSON.parse(await readBody(req));
    } catch {
      return send(res, 400, { message: "invalid request body" });
    }

    if (semaphore && !semaphore.tryAcquire()) {
      return send(res, 503, { message: "at ONTO_RUNTIME_MAX_CONCURRENCY; try again shortly" });
    }
    try {
      if (isTransform) {
        const tReq = rawBody as TransformRequest;
        tReq.ref = decodeURIComponent(req.url!.slice("/transforms/".length));
        const [status, out] = await dispatchTransform(tReq);
        send(res, status, out);
      } else {
        const fReq = rawBody as InvocationRequest;
        fReq.ref = decodeURIComponent(req.url!.slice("/functions/".length));
        const [status, out] = await dispatch(fReq);
        send(res, status, out);
      }
    } finally {
      semaphore?.release();
    }
  });
  server.listen(opts.port ?? 9200, opts.host ?? "0.0.0.0", () => {
    console.log(`typescript function runtime on :${opts.port ?? 9200}: functions=[${[...functions.keys()].join(", ") || "(none)"}] transforms=[${[...transforms.keys()].join(", ") || "(none)"}] ` +
      `(maxConcurrency=${isolation.maxConcurrency || "unlimited"} callTimeoutMs=${isolation.callTimeoutMs || "unlimited"} ` +
      `isolateWorker=${isolation.isolateWorker})`);
  });
  return server;
}
