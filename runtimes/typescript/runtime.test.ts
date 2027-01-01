// node --experimental-strip-types --test runtimes/typescript/runtime.test.ts

import { test, before, after } from "node:test";
import assert from "node:assert/strict";
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { fileURLToPath } from "node:url";
import { edit, invoke, invokeTransform, register, registerQuery, registerTransform, Rejected, serve, type InvocationRequest } from "./runtime.ts";
import "./example_functions.ts";
import "./isolation_fixture.ts";

const isolationFixture = fileURLToPath(new URL("./isolation_fixture.ts", import.meta.url));

async function startIsolated(opts: Parameters<typeof serve>[0]): Promise<{ port: number; close: () => void }> {
  const server = serve({ port: 0, host: "127.0.0.1", ...opts });
  await new Promise<void>((resolve) => server.once("listening", resolve));
  const port = (server.address() as AddressInfo).port;
  return { port, close: () => server.close() };
}

async function postSleep(port: number, seconds: number): Promise<{ status: number; body: any }> {
  const resp = await fetch(`http://127.0.0.1:${port}/functions/sleep`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ params: { seconds } }),
  });
  return { status: resp.status, body: await resp.json() };
}

let reader: Server;
let readerURL = "";

before(async () => {
  // Plays the Action Service's read callback.
  reader = createServer((req, res) => {
    let raw = "";
    req.on("data", (c) => (raw += c));
    req.on("end", () => {
      if (req.url?.includes("/webhooks/weatherApi")) {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ status: 200, body: "{\"windKnots\":28}", json: { windKnots: 28 } }));
        return;
      }
      if (req.url?.includes("/osdk/api/v1/ontologies/mro/objectSets/aggregate")) {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ groups: [{ metrics: { count: 3 } }] }));
        return;
      }
      const body = raw ? JSON.parse(raw) : {};
      if (req.url?.includes("/system/")) {
        const invoice = { type: "Invoice", pk: "I-1", version: 2, props: { number: "100" } };
        if (req.url.endsWith("/search")) {
          const ok = body.type === "Invoice";
          res.writeHead(ok ? 200 : 422, { "Content-Type": "application/json" });
          res.end(JSON.stringify(ok ? { data: [invoice], nextPageToken: body.pageSize === 1 ? "p2" : "" } : { errorCode: "SYSTEM_READ_NOT_DECLARED", message: "not listed" }));
          return;
        }
        if (req.url.endsWith("/search-around")) {
          const ok = body.type === "Invoice" && (body.link === "invoiceLines" || Array.isArray(body.hops));
          res.writeHead(ok ? 200 : 422, { "Content-Type": "application/json" });
          res.end(JSON.stringify(ok ? { data: [{ type: "InvoiceLine", pk: "IL-1", version: 1, props: { qty: 2 } }] } : { errorCode: "SYSTEM_READ_NOT_DECLARED", message: "not listed" }));
          return;
        }
        if (req.url.endsWith("/aggregate")) {
          const ok = body.type === "Invoice";
          res.writeHead(ok ? 200 : 422, { "Content-Type": "application/json" });
          res.end(JSON.stringify(ok ? { groups: [{ metrics: { count: 1, sum_amount: 250 } }] } : { errorCode: "SYSTEM_READ_NOT_DECLARED", message: "not listed" }));
          return;
        }
        const known = body.type === "Invoice" && (body.eq?.number === "100" || body.pk === "I-1");
        res.writeHead(known ? 200 : 422, { "Content-Type": "application/json" });
        res.end(JSON.stringify(!known ? { errorCode: "SYSTEM_READ_NOT_DECLARED", message: "not listed" } : req.url.endsWith("/get") ? invoice : { data: [invoice] }));
        return;
      }
      if (req.url?.endsWith("/search") && body.type === "WorkOrder") {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ data: [{ type: "WorkOrder", pk: "WO-1", version: 4, props: { status: "OPEN", hours: 12 } }], nextPageToken: body.pageSize === 1 ? "tok2" : "" }));
        return;
      }
      if (req.url?.endsWith("/search-around") && body.type === "Aircraft") {
        const edgeOK = body.edgeWhere?.eq?.field === "role" || body.hops?.[0]?.edgeWhere?.eq?.field === "role";
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ data: edgeOK ? [{ type: "WorkOrder", pk: "WO-EDGE", version: 2, props: { status: "OPEN" } }] : [] }));
        return;
      }
      if (req.url?.endsWith("/aggregate") && (body.type === "WorkOrder" || body.objectSet)) {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ groups: [{ group: { status: "OPEN" }, metrics: { count: 2, sum_hours: 18 } }], truncated: false }));
        return;
      }
      const ok = req.url?.endsWith("/find") && body.type === "WorkOrder";
      const out = ok ? { data: [{ type: "WorkOrder", pk: "WO-1", version: 4, props: { status: "OPEN" } }], hasMore: body.limit === 1 } : { message: "not visible" };
      res.writeHead(ok ? 200 : 404, { "Content-Type": "application/json" });
      res.end(JSON.stringify(out));
    });
  });
  await new Promise<void>((r) => reader.listen(0, "127.0.0.1", () => r()));
  readerURL = `http://127.0.0.1:${(reader.address() as AddressInfo).port}/internal/function-reads/tok`;
});

after(() => reader.close());

function request(status = "ACTIVE"): InvocationRequest {
  return {
    ref: "groundAircraft",
    actor: { id: "alice", kind: "USER" },
    params: { reason: "bird strike" },
    objects: { aircraft: { type: "Aircraft", pk: "B-1234", version: 2, props: { status } } },
    lists: {},
    reader: { url: readerURL },
  };
}

test("groundAircraft returns edits", async () => {
  const [status, body] = (await invoke(request())) as [number, { edits: any[] }];
  assert.equal(status, 200);
  assert.deepEqual(body.edits[0], { op: "MODIFY", type: "Aircraft", pk: "B-1234", changes: { status: "GROUNDED" }, expectedVersion: 2 });
  assert.equal(body.edits[1].pk, "WO-1");
  assert.equal(body.edits[1].expectedVersion, 4);
  assert.equal(body.edits[2].op, "CREATE");
  assert.equal(body.edits[2].changes.tailNumber, "B-1234");
});

test("a search says whether there are more matches, and has no limit unless asked", async () => {
  const seen: unknown[] = [];
  register("searches", async (ctx) => {
    for (const opts of [{ limit: 1 }, {}]) {
      const found = await ctx.find("WorkOrder", opts);
      seen.push([found.length, found.map((o) => o.pk), found.hasMore]);
    }
    return [];
  });
  const [status] = await invoke({ ...request(), ref: "searches" });
  assert.equal(status, 200);
  assert.deepEqual(seen, [[1, ["WO-1"], true], [1, ["WO-1"], false]]);
});

test("reads as a service account go to their own address", async () => {
  const seen: unknown[] = [];
  register("systemReads", async (ctx) => {
    if (!ctx.systemReader) {
      seen.push("none");
      return [];
    }
    seen.push((await ctx.systemReader.find("Invoice", { eq: { number: "100" } })).map((o) => o.pk));
    seen.push((await ctx.systemReader.get("Invoice", "I-1")).props);
    await assert.rejects(ctx.systemReader.find("Payment"), /not listed/);
    return [];
  });
  const req = request();
  req.ref = "systemReads";
  await invoke(req);
  req.reader.systemUrl = `${readerURL}/system`;
  const [status, body] = await invoke(req);
  assert.equal(status, 200, JSON.stringify(body));
  assert.deepEqual(seen, ["none", ["I-1"], { number: "100" }]);
});

test("links carry the versions of both objects", () => {
  const aircraft = { type: "Aircraft", pk: "B-1234", version: 2, props: {} };
  const workOrder = { type: "WorkOrder", pk: "WO-1", version: 4, props: {} };
  const link = { type: "Aircraft", pk: "B-1234", linkType: "aircraftWorkOrders", expectedVersion: 2, target: { type: "WorkOrder", pk: "WO-1", expectedVersion: 4 } };
  assert.deepEqual(edit.link(aircraft, "aircraftWorkOrders", workOrder), { op: "LINK", ...link });
  assert.deepEqual(edit.unlink(aircraft, "aircraftWorkOrders", workOrder), { op: "UNLINK", ...link });
  assert.deepEqual(edit.link(aircraft, "aircraftWorkOrders", { type: "WorkOrder", pk: "WO-NEW" }).target, { type: "WorkOrder", pk: "WO-NEW" });
});

test("business rule rejection is a 422 with its code", async () => {
  const [status, body] = (await invoke(request("GROUNDED"))) as [number, any];
  assert.equal(status, 422);
  assert.equal(body.errorCode, "ALREADY_GROUNDED");
});

test("unknown function is a 404", async () => {
  const [status] = await invoke({ ...request(), ref: "nope" });
  assert.equal(status, 404);
});

test("a failing read is reported as a failure", async () => {
  const [status, body] = (await invoke({ ...request(), reader: { url: "http://127.0.0.1:1/x" } })) as [number, any];
  assert.equal(status, 500);
  assert.ok(body.message);
});

test("concurrency limit rejects a call beyond the configured maximum", async () => {
  const { port, close } = await startIsolated({ isolation: { maxConcurrency: 1 } });
  try {
    const first = postSleep(port, 0.3);
    await new Promise((r) => setTimeout(r, 50)); // let the first call take the one slot
    const second = await postSleep(port, 0);
    assert.equal(second.status, 503);
    assert.equal((await first).status, 200);
  } finally {
    close();
  }
});

test("call timeout returns 504 without waiting for the call to finish", async () => {
  const { port, close } = await startIsolated({ isolation: { callTimeoutMs: 200 } });
  try {
    const start = Date.now();
    const { status, body } = await postSleep(port, 2);
    assert.equal(status, 504, JSON.stringify(body));
    assert.ok(Date.now() - start < 1500, "must not wait for the full 2s sleep");
  } finally {
    close();
  }
});

test("Worker isolation runs the function in a worker and returns its result", async () => {
  const { port, close } = await startIsolated({ isolation: { isolateWorker: true, entryFile: isolationFixture, callTimeoutMs: 5000 } });
  try {
    const { status, body } = await postSleep(port, 0);
    assert.equal(status, 200, JSON.stringify(body));
    assert.deepEqual(body.edits, []);
  } finally {
    close();
  }
});

test("Worker isolation times out and terminates the worker", async () => {
  const { port, close } = await startIsolated({ isolation: { isolateWorker: true, entryFile: isolationFixture, callTimeoutMs: 200 } });
  try {
    const { status, body } = await postSleep(port, 5);
    assert.equal(status, 504, JSON.stringify(body));
  } finally {
    close();
  }
});

registerQuery("estimateTurnaround", async (ctx) => {
  const weather = await ctx.webhook("weatherApi", { query: { station: "SIN" } });
  const agg: any = await ctx.osdkFetch("/api/v1/ontologies/mro/objectSets/aggregate", {
    body: { objectSet: ctx.objectSets.assets },
  });
  const wind = (weather.json as any)?.windKnots ?? 0;
  const count = agg.groups?.[0]?.metrics?.count ?? 0;
  return { delayMinutes: wind + count * 10, scenarioId: ctx.scenarioId };
});

test("registerQuery invokes webhook egress and OSDK proxy and returns output", async () => {
  const [status, body] = (await invoke({
    ref: "estimateTurnaround",
    kind: "query",
    ontology: "mro",
    scenarioId: "ri.scenario.s1",
    actor: { id: "alice", kind: "USER" },
    params: {},
    objects: {},
    lists: {},
    objectSets: { assets: { base: { interfaceType: "LocatedAsset" } } },
    reader: { url: readerURL, osdkUrl: `${readerURL}/osdk` },
  })) as [number, { output: any }];
  assert.equal(status, 200);
  assert.deepEqual(body.output, { delayMinutes: 58, scenarioId: "ri.scenario.s1" });
});

test("search, searchAround (with edgeWhere), aggregate, and systemReader graph/aggregate callbacks", async () => {
  const seen: Record<string, unknown> = {};
  register("graphAndAggCallbacks", async (ctx) => {
    const page = await ctx.search("WorkOrder", {
      where: { eq: { field: "status", value: "OPEN" } },
      orderBy: [{ field: "hours", direction: "desc" }],
      pageSize: 1,
    });
    const around = await ctx.searchAround({
      type: "Aircraft",
      pk: "B-1234",
      link: "aircraftWorkOrders",
      edgeWhere: { eq: { field: "role", value: "PRIMARY" } },
    });
    const agg = await ctx.aggregate({
      type: "WorkOrder",
      groupBy: ["status"],
      metrics: [{ op: "count" }, { op: "sum", field: "hours" }],
    });
    seen.page = { pks: page.data.map((o) => o.pk), next: page.nextPageToken };
    seen.around = around.data.map((o) => o.pk);
    seen.agg = agg.groups;
    if (ctx.systemReader) {
      const sp = await ctx.systemReader.search("Invoice", { pageSize: 1 });
      const sa = await ctx.systemReader.searchAround({ type: "Invoice", pk: "I-1", link: "invoiceLines" });
      const sagg = await ctx.systemReader.aggregate({ type: "Invoice", metrics: [{ op: "sum", field: "amount" }] });
      seen.sys = { sp: sp.data.map((o) => o.pk), next: sp.nextPageToken, sa: sa.data.map((o) => o.pk), sagg: sagg.groups };
    }
    return [];
  });
  const req = request();
  req.ref = "graphAndAggCallbacks";
  req.reader.systemUrl = `${readerURL}/system`;
  const [status, body] = await invoke(req);
  assert.equal(status, 200, JSON.stringify(body));
  assert.deepEqual(seen.page, { pks: ["WO-1"], next: "tok2" });
  assert.deepEqual(seen.around, ["WO-EDGE"]);
  assert.deepEqual(seen.agg, [{ group: { status: "OPEN" }, metrics: { count: 2, sum_hours: 18 } }]);
  assert.deepEqual(seen.sys, {
    sp: ["I-1"],
    next: "p2",
    sa: ["IL-1"],
    sagg: [{ metrics: { count: 1, sum_amount: 250 } }],
  });
});

test("registerTransform exposes /functions, /healthz, multi-input JSON_BATCH, Rejected 422, raw S3_PARQUET, and worker isolation", async () => {
  registerTransform("tsJoinOrdersRates", async (ctx) => {
    const rateMap = new Map<string, number>();
    for (const r of ctx.input("rates")) {
      rateMap.set(String(r.code), Number(r.rate ?? 0));
    }
    return ctx.input("orders").map((o) => {
      const qty = Number(o.qty ?? 0);
      if (qty < 0) throw new Rejected("NEGATIVE_QTY", "qty must be >= 0");
      return { id: o.id, total: qty * (rateMap.get(String(o.code)) ?? 0) };
    });
  });

  registerTransform(
    "tsRawMultiParquet",
    async (ctx) => {
      const left = await ctx.downloadInput("left");
      const right = await ctx.downloadInput("right");
      const combined = Buffer.concat([Buffer.from(left), Buffer.from("|"), Buffer.from(right)]);
      await ctx.uploadOutput(combined);
      return { rowsWritten: 3 };
    },
    { rawParquet: true },
  );

  // 1. Direct invokeTransform: 404, 422 Rejected, 501 non-raw S3_PARQUET
  const [st404] = await invokeTransform({ ref: "missingTransform", rows: [] });
  assert.equal(st404, 404);
  const [st422, b422] = (await invokeTransform({
    ref: "tsJoinOrdersRates",
    inputs: { orders: [{ id: "O-BAD", code: "ENG", qty: -1 }], rates: [{ code: "ENG", rate: 100 }] },
  })) as [number, any];
  assert.equal(st422, 422);
  assert.equal(b422.errorCode, "NEGATIVE_QTY");
  const [st501, b501] = (await invokeTransform({
    ref: "tsJoinOrdersRates",
    mode: "S3_PARQUET",
    inputUrl: "http://127.0.0.1:1/in.parquet",
    outputUrl: "http://127.0.0.1:1/out.parquet",
  })) as [number, any];
  assert.equal(st501, 501);
  assert.equal(b501.errorCode, "PARQUET_BRIDGE_REQUIRES_RAW_MODE");

  // 2. HTTP /functions manifest, /healthz, bearer auth, and multi-input POST /transforms/<ref>
  const { port, close } = await startIsolated({ token: "ts-tok" });
  try {
    const manResp = await fetch(`http://127.0.0.1:${port}/functions`);
    assert.equal(manResp.status, 200);
    const manBody = (await manResp.json()) as { functions: Array<{ ref: string; kind: string }> };
    assert.ok(manBody.functions.some((f) => f.ref === "tsJoinOrdersRates" && f.kind === "transform"));

    const hzResp = await fetch(`http://127.0.0.1:${port}/healthz`);
    assert.equal(hzResp.status, 200);
    const hzBody = (await hzResp.json()) as { transforms: string[] };
    assert.ok(hzBody.transforms.includes("tsJoinOrdersRates"));

    const unauth = await fetch(`http://127.0.0.1:${port}/transforms/tsJoinOrdersRates`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({}),
    });
    assert.equal(unauth.status, 401);

    const okResp = await fetch(`http://127.0.0.1:${port}/transforms/tsJoinOrdersRates`, {
      method: "POST",
      headers: { "Content-Type": "application/json", Authorization: "Bearer ts-tok" },
      body: JSON.stringify({
        mode: "JSON_BATCH",
        inputs: {
          orders: [{ id: "O-1", code: "ENG", qty: 4 }],
          rates: [{ code: "ENG", rate: 125 }],
        },
      }),
    });
    assert.equal(okResp.status, 200);
    const okBody = (await okResp.json()) as { rows: Array<Record<string, unknown>> };
    assert.deepEqual(okBody.rows, [{ id: "O-1", total: 500 }]);

    // 3. Raw S3_PARQUET multi-input presigned GET/PUT round-trip
    let uploaded = Buffer.alloc(0);
    const mockS3 = createServer((req, res) => {
      if (req.method === "GET") {
        res.writeHead(200);
        res.end(req.url === "/left" ? "PAR-LEFT" : "PAR-RIGHT");
        return;
      }
      const chunks: Buffer[] = [];
      req.on("data", (c) => chunks.push(c as Buffer));
      req.on("end", () => {
        uploaded = Buffer.concat(chunks);
        res.writeHead(200);
        res.end();
      });
    });
    await new Promise<void>((r) => mockS3.listen(0, "127.0.0.1", () => r()));
    const s3Port = (mockS3.address() as AddressInfo).port;
    try {
      const pqResp = await fetch(`http://127.0.0.1:${port}/transforms/tsRawMultiParquet`, {
        method: "POST",
        headers: { "Content-Type": "application/json", Authorization: "Bearer ts-tok" },
        body: JSON.stringify({
          mode: "S3_PARQUET",
          inputUrls: {
            left: `http://127.0.0.1:${s3Port}/left`,
            right: `http://127.0.0.1:${s3Port}/right`,
          },
          outputUrl: `http://127.0.0.1:${s3Port}/out`,
        }),
      });
      assert.equal(pqResp.status, 200);
      const pqBody = (await pqResp.json()) as { rowsWritten: number };
      assert.equal(pqBody.rowsWritten, 3);
      assert.equal(uploaded.toString("utf8"), "PAR-LEFT|PAR-RIGHT");
    } finally {
      mockS3.close();
    }
  } finally {
    close();
  }

  // 4. Worker-isolated transform execution
  const iso = await startIsolated({ isolation: { isolateWorker: true, entryFile: isolationFixture, callTimeoutMs: 5000 } });
  try {
    const resp = await fetch(`http://127.0.0.1:${iso.port}/transforms/workerJoinOrdersRates`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        mode: "JSON_BATCH",
        inputs: {
          orders: [{ id: "O-W", code: "AVN", qty: 2 }],
          rates: [{ code: "AVN", rate: 300 }],
        },
      }),
    });
    assert.equal(resp.status, 200);
    const body = (await resp.json()) as { rows: Array<Record<string, unknown>> };
    assert.deepEqual(body.rows, [{ id: "O-W", total: 600 }]);
  } finally {
    iso.close();
  }
});
