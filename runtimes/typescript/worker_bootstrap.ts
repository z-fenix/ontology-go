// Runs inside a worker_threads Worker spawned by invokeIsolated() in runtime.ts
// (ONTO_RUNTIME_ISOLATE_WORKER=true). A Worker starts with empty module state — it does not share
// memory with the main thread — so this file re-imports the entry file named in
// workerData.entryFile to run its top-level register() calls again, in this worker, before
// invoking the one request it was given. It then posts the [status, body] result back and lets
// the worker exit; runtime.ts terminates it either way once a message arrives (or the configured
// timeout elapses, whichever is first).
//
// The entry file's own top-level code MUST NOT call serve() unconditionally: isMainThread is
// false in here, so a guard like example_functions.ts's (`if (isMainThread && ...) serve(...)`)
// is required, or this worker would also try to bind the runtime's HTTP port and crash with
// EADDRINUSE.
import { parentPort, workerData } from "node:worker_threads";
import { invoke, invokeTransform, type InvocationRequest, type TransformRequest } from "./runtime.ts";

interface BootstrapData {
  entryFile: string;
  kind?: "function" | "transform";
  req: InvocationRequest | TransformRequest;
}

async function main(): Promise<void> {
  const { entryFile, kind, req } = workerData as BootstrapData;
  if (!entryFile) throw new Error("ONTO_RUNTIME_ISOLATE_WORKER needs an entry file (opts.isolation.entryFile or argv[1])");
  await import(entryFile);
  if (kind === "transform") {
    parentPort?.postMessage(await invokeTransform(req as TransformRequest));
    return;
  }
  parentPort?.postMessage(await invoke(req as InvocationRequest));
}

main().catch((err: unknown) => {
  const e = err as Error;
  parentPort?.postMessage([500, { message: `${e?.name ?? "Error"}: ${e?.message ?? String(err)}` }]);
});
