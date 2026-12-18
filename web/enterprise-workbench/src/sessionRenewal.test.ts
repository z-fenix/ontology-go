import { beforeEach, describe, expect, it, vi } from "vitest";
import { downloadAuthorizedAttachment, parseQuestionnaireExcel, parseReconExcel, searchObjects, streamAgentEvents } from "./api";
import { OIDC_CLIENT_ID, onSessionEnded, readStoredSession, saveStoredSession } from "./oidc";
import type { Persona } from "./types";

const persona = (accessToken: string) => ({ userId: "alice", groups: "", accessToken }) as Persona;

/** Everything the app sends with the token it was opened with. The answers do not matter here. */
const requests: Record<string, (token: string) => Promise<unknown>> = {
  "a search": (token) => searchObjects(persona(token), "WorkbenchTask").catch(() => null),
  "a download": (token) => downloadAuthorizedAttachment(persona(token), "a1").catch(() => null),
  "a reconciliation file": (token) => parseReconExcel(persona(token), new File(["x"], "x.xlsx"), "INBOUND").catch(() => null),
  "a questionnaire": (token) =>
    parseQuestionnaireExcel(persona(token), { useSample: true, entityCode: "E1", targetLang: "en" }).catch(() => null),
  "a subscription": async (token) => streamAgentEvents(persona(token), "s1", () => undefined),
};

const TOKEN_URL = "/iam/oauth/token";

/** An access token of alice; n tells them apart. */
function tokenOf(n: number, expiresAt = Date.now() + 15 * 60_000): string {
  return `h.${btoa(JSON.stringify({ sub: "alice", n, exp: Math.floor(expiresAt / 1000) }))}.s`;
}

/** Signs alice in with token 1 and starts services that issue the tokens 2, 3, … and refuse those below `oldest`. */
function signIn(lifetime: number, oldest: number, renewable = true) {
  const first = tokenOf(1, Date.now() + lifetime);
  saveStoredSession({
    clientId: OIDC_CLIENT_ID,
    accessToken: first,
    refreshToken: "refresh-1",
    expiresAt: Date.now() + lifetime,
    user: { sub: "alice", name: "Alice", groups: [] },
  });
  let n = 1;
  const sent: string[] = [];
  let renewals = 0;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const url = String(input);
    if (url === TOKEN_URL) {
      renewals += 1;
      const used = new URLSearchParams(String(init.body)).get("refresh_token");
      if (!renewable || used !== `refresh-${n}`) return Response.json({ error: "invalid_grant" }, { status: 400 });
      n += 1;
      return Response.json({ access_token: tokenOf(n), refresh_token: `refresh-${n}`, expires_in: 900 });
    }
    if (url.endsWith("/oauth/userinfo")) return Response.json({ sub: "alice", name: "Alice", groups: [] });
    const token = new Headers(init.headers).get("Authorization")?.replace("Bearer ", "") ?? "";
    sent.push(token);
    if (!token || JSON.parse(atob(token.split(".")[1])).n < oldest) return Response.json({ message: "expired" }, { status: 401 });
    return Response.json({ data: [] });
  });
  return { first, sent, renewals: () => renewals, current: () => readStoredSession(OIDC_CLIENT_ID)?.accessToken };
}

beforeEach(() => localStorage.clear());

describe("a page that stays open", () => {
  it.each(Object.entries(requests))("renews an expiring token before it sends %s", async (_, request) => {
    const services = signIn(30_000, 2);
    await request(services.first);
    await vi.waitFor(() => expect(services.sent).toEqual([services.current()]));
    expect(services.current()).not.toBe(services.first);
  });

  it.each(Object.entries(requests))("repeats %s with a new token when the old one is refused", async (_, request) => {
    const services = signIn(10 * 60_000, 2);
    await request(services.first);
    await vi.waitFor(() => expect(services.sent).toEqual([services.first, services.current()]));
  });

  it("renews once for requests sent together", async () => {
    const services = signIn(30_000, 2);
    await Promise.all(Object.values(requests).flatMap((request) => [request(services.first), request(services.first)]));
    expect(services.renewals()).toBe(1);
  });

  it("learns that the session has ended", async () => {
    const services = signIn(-1000, 2, false);
    const ended = vi.fn();
    const stop = onSessionEnded(ended);
    await Object.values(requests)[0](services.first);
    stop();
    expect(ended).toHaveBeenCalledOnce();
    expect(services.current()).toBeUndefined();
  });
});
