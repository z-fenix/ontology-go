import { screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { listOntologies, type SessionConfig } from "./api";
import { App } from "./App";
import { OIDC_CLIENT_ID, onSessionEnded, readStoredSession, saveStoredSession, type StoredOidcSession } from "./oidc";
import { type BackendRequest, failure, startBackend } from "./testing/backend";
import { renderPage, session } from "./testing/fixtures";

const ONTOLOGIES = "/oms/api/v1/ontologies";
const TOKEN = "/iam/oauth/token";
const USERINFO = "/iam/oauth/userinfo";
const MINUTE = 60_000;

/** An access token of the user; n tells the tokens of one user apart. */
function tokenOf(sub: string, n: number, expiresAt = Date.now() + 15 * MINUTE): string {
  return `h.${btoa(JSON.stringify({ sub, n, exp: Math.floor(expiresAt / 1000) }))}.s`;
}

function signIn(sub: string, lifetime: number): SessionConfig {
  const accessToken = tokenOf(sub, 1, Date.now() + lifetime);
  saveStoredSession(stored(sub, accessToken, "refresh-1", Date.now() + lifetime));
  return { ...session, actor: sub, token: accessToken };
}

function stored(sub: string, accessToken: string, refreshToken: string, expiresAt: number): StoredOidcSession {
  return { clientId: OIDC_CLIENT_ID, accessToken, refreshToken, expiresAt, user: { sub, name: sub, groups: [] } };
}

const bearer = (r: BackendRequest) => r.headers.get("Authorization")?.replace("Bearer ", "");

/** Issues the tokens 2, 3, … and accepts only those that `accepts` allows. Like the real one, it takes a refresh token once. */
function services(accepts: (token: string) => boolean, routes: Parameters<typeof startBackend>[0] = {}) {
  let n = 1;
  const backend = startBackend({
    [`POST ${TOKEN}`]: (req) => {
      if (new URLSearchParams(String(req.body)).get("refresh_token") !== `refresh-${n}`) return failure(400, "invalid_grant");
      n += 1;
      return { access_token: tokenOf("alice", n), refresh_token: `refresh-${n}`, expires_in: 900 };
    },
    [`GET ${USERINFO}`]: () => ({ sub: "alice", name: "Alice", groups: [] }),
    [`GET ${ONTOLOGIES}`]: (req) => (accepts(bearer(req) ?? "") ? { ontologies: [] } : failure(401, "expired")),
    ...routes,
  });
  return { ...backend, sent: () => backend.to("GET", ONTOLOGIES).map(bearer) };
}

const isCurrent = (n: number) => (token: string) => JSON.parse(atob(token.split(".")[1])).n >= n;

beforeEach(() => localStorage.clear());
afterEach(() => vi.unstubAllGlobals());

describe("the access token of a page that stays open", () => {
  it("is renewed before it expires, once for all requests", async () => {
    const cfg = signIn("alice", 30_000);
    const backend = services(isCurrent(2));
    await Promise.all([listOntologies(cfg), listOntologies(cfg), listOntologies(cfg)]);
    await listOntologies(cfg);
    expect(backend.to("POST", TOKEN)).toHaveLength(1);
    expect(new Set(backend.sent())).toEqual(new Set([readStoredSession(OIDC_CLIENT_ID)?.accessToken]));
    expect(backend.sent()).toHaveLength(4);
  });

  it("is renewed when a service refuses it, and the request is sent again", async () => {
    const cfg = signIn("alice", 10 * MINUTE);
    const backend = services(isCurrent(2));
    await expect(listOntologies(cfg)).resolves.toEqual([]);
    expect(backend.sent()).toEqual([cfg.token, readStoredSession(OIDC_CLIENT_ID)?.accessToken]);
  });

  it("is not renewed over and over for a service that refuses every token", async () => {
    const cfg = signIn("alice", 10 * MINUTE);
    const backend = services(() => false);
    await expect(listOntologies(cfg)).rejects.toThrow();
    await expect(listOntologies(cfg)).rejects.toThrow();
    expect(backend.to("POST", TOKEN)).toHaveLength(1);
    expect(backend.sent()).toHaveLength(3);
  });

  it("is taken from another tab that renewed it while this one waited", async () => {
    const cfg = signIn("alice", 30_000);
    const backend = services(isCurrent(7));
    const other = tokenOf("alice", 7);
    vi.stubGlobal("navigator", {
      ...navigator,
      locks: {
        request: (_: string, task: () => Promise<unknown>) => {
          saveStoredSession(stored("alice", other, "refresh-7", Date.now() + 15 * MINUTE));
          return task();
        },
      },
    });
    await listOntologies(cfg);
    expect(backend.sent()).toEqual([other]);
    expect(backend.to("POST", TOKEN)).toHaveLength(0);
  });

  it("is never replaced by that of another user", async () => {
    const cfg = signIn("alice", 10 * MINUTE);
    signIn("bob", 10 * MINUTE);
    const backend = services(() => true);
    await listOntologies(cfg);
    expect(backend.sent()).toEqual([cfg.token]);
  });

  it("stays in place while the sign-in service is down", async () => {
    const cfg = signIn("alice", -MINUTE);
    services(isCurrent(2), { [`POST ${TOKEN}`]: () => failure(503, "down") });
    const ended = vi.fn();
    const stop = onSessionEnded(ended);
    await expect(listOntologies(cfg)).rejects.toThrow();
    stop();
    expect(ended).not.toHaveBeenCalled();
    expect(readStoredSession(OIDC_CLIENT_ID)?.refreshToken).toBe("refresh-1");
  });

  it("keeps the new refresh token even if the user cannot be read", async () => {
    const cfg = signIn("alice", 30_000);
    services(isCurrent(2), { [`GET ${USERINFO}`]: () => failure(503, "down") });
    await listOntologies(cfg);
    expect(readStoredSession(OIDC_CLIENT_ID)?.refreshToken).toBe("refresh-2");
  });
});

it("asks for a new sign-in once the session has ended", async () => {
  signIn("alice", 10 * MINUTE);
  let revoked = false;
  services(() => !revoked, {
    [`POST ${TOKEN}`]: () => failure(400, "invalid_grant"),
  });
  renderPage(<App />);
  await screen.findAllByText(/Alice/);
  // Fifteen minutes later, on the same page.
  revoked = true;
  const cfg = signIn("alice", -MINUTE);
  await expect(listOntologies(cfg)).rejects.toThrow();
  expect(await screen.findByText("Your sign-in has ended. Please sign in again.")).toBeTruthy();
});
