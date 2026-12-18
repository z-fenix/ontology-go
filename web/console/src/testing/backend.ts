import { vi } from "vitest";

export interface BackendRequest {
  method: string;
  path: string;
  query: URLSearchParams;
  headers: Headers;
  body: unknown;
}

type Reply = unknown | Response | Promise<unknown>;
type Handler = (req: BackendRequest) => Reply;

/** Answers an error the way the services do. */
export function failure(status: number, message: string): Response {
  return new Response(JSON.stringify({ error: { code: "TEST", message }, message }), { status });
}

/**
 * Stands in for the services behind the console: replaces fetch, answers the given routes
 * ("METHOD /path", without the query string) and records every request. Other routes answer 404.
 */
export function startBackend(routes: Record<string, Handler>) {
  const requests: BackendRequest[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const url = new URL(String(input), window.location.origin);
    const raw = init.body;
    const req: BackendRequest = {
      method: init.method ?? "GET",
      path: url.pathname,
      query: url.searchParams,
      headers: new Headers(init.headers),
      body: typeof raw === "string" && /^[[{]/.test(raw) ? JSON.parse(raw) : raw,
    };
    requests.push(req);
    const handler = routes[`${req.method} ${req.path}`];
    if (!handler) return failure(404, `no route for ${req.method} ${req.path}`);
    const reply = await handler(req);
    return reply instanceof Response ? reply : new Response(JSON.stringify(reply), { status: 200 });
  });
  return {
    requests,
    to: (method: string, path: string) => requests.filter((r) => r.method === method && r.path === path),
  };
}
