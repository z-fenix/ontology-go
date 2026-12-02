// Registers a "sleep" function for runtime.test.ts's isolation tests (concurrency limit, call
// timeout, Worker isolation). worker_bootstrap.ts re-imports this file inside a Worker for the
// isolated-mode tests, so it must have no side effects beyond register() — no top-level serve().
import { register } from "./runtime.ts";

register("sleep", async (ctx) => {
  const seconds = Number(ctx.params.seconds ?? 0);
  await new Promise((resolve) => setTimeout(resolve, seconds * 1000));
  return [];
});
