// Built-in OIDC / OAuth 2.0 PKCE (S256) browser client for Ontology IAM (:8087).

import { deployment } from "./deployment";
import { getCurrentLocale } from "./i18n";

export const OIDC_CLIENT_ID = "ontology-console";
export const IAM_API_BASE = import.meta.env.VITE_IAM_URL || "/iam";
export const IAM_PUBLIC_URL = (deployment.iamPublicUrl || import.meta.env.VITE_IAM_PUBLIC_URL || "http://127.0.0.1:8087").replace(/\/+$/, "");

export interface OidcUserInfo {
  sub: string;
  uid?: string;
  name: string;
  email?: string;
  org?: string;
  org_id?: string;
  groups: string[];
  roles?: string[];
  clearance?: string;
  markings?: string[];
  mfa_enabled?: boolean;
}

export interface StoredOidcSession {
  clientId: string;
  accessToken: string;
  refreshToken?: string;
  expiresAt: number; // epoch ms
  renewedAt?: number; // epoch ms
  user: OidcUserInfo;
}

/** A token with less time left than this is renewed before it is used. */
const RENEW_BEFORE_MS = 60_000;
/** A token renewed this recently is not renewed again because a service refuses it. */
const RENEWAL_PAUSE_MS = 30_000;

function storageKey(clientId: string): string {
  return `onto_iam_oidc:${clientId}`;
}

function pkceKey(clientId: string): string {
  return `onto_iam_pkce:${clientId}`;
}

function base64Url(bytes: Uint8Array): string {
  let bin = "";
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

async function sha256Base64Url(text: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return base64Url(new Uint8Array(digest));
}

function randomBase64Url(len = 32): string {
  const buf = new Uint8Array(len);
  crypto.getRandomValues(buf);
  return base64Url(buf);
}

export function readStoredSession(clientId: string): StoredOidcSession | null {
  try {
    const raw = localStorage.getItem(storageKey(clientId));
    if (!raw) return null;
    const parsed = JSON.parse(raw) as StoredOidcSession;
    if (!parsed?.accessToken || !parsed?.user?.sub) return null;
    return parsed;
  } catch {
    return null;
  }
}

export function saveStoredSession(sess: StoredOidcSession): void {
  localStorage.setItem(storageKey(sess.clientId), JSON.stringify(sess));
}

export function clearStoredSession(clientId: string): void {
  localStorage.removeItem(storageKey(clientId));
}

export async function fetchUserInfo(accessToken: string): Promise<OidcUserInfo> {
  const resp = await fetch(`${IAM_API_BASE}/oauth/userinfo`, {
    headers: { Authorization: `Bearer ${accessToken}`, Accept: "application/json" },
  });
  if (!resp.ok) {
    throw new Error(`userinfo HTTP ${resp.status}`);
  }
  const u = (await resp.json()) as OidcUserInfo;
  return {
    sub: u.sub,
    uid: u.uid,
    name: u.name || u.sub,
    email: u.email,
    org: u.org || u.org_id,
    org_id: u.org_id || u.org,
    groups: Array.isArray(u.groups) ? u.groups : [],
    roles: Array.isArray(u.roles) ? u.roles : [],
    clearance: u.clearance || "INTERNAL",
    markings: Array.isArray(u.markings) ? u.markings : [],
    mfa_enabled: Boolean(u.mfa_enabled),
  };
}

/** What the tab remembers while the user signs in at IAM. */
interface PendingLogin {
  verifier: string;
  state: string;
  redirectUri: string;
  /** The query of the address that the user came to, such as the link of a notification. */
  search?: string;
}

function readPendingLogin(clientId: string): PendingLogin | null {
  const raw = sessionStorage.getItem(pkceKey(clientId));
  return raw ? (JSON.parse(raw) as PendingLogin) : null;
}

/** The query that the page was opened with, also when the user had to sign in first. */
export function initialSearch(clientId: string): string {
  if (window.location.pathname !== "/auth/callback") return window.location.search;
  return readPendingLogin(clientId)?.search ?? "";
}

export async function startPKCELogin(clientId: string, prompt?: string): Promise<void> {
  const verifier = randomBase64Url(32);
  const challenge = await sha256Base64Url(verifier);
  const state = randomBase64Url(16);
  const redirectUri = `${window.location.origin}/auth/callback`;
  const pending: PendingLogin = { verifier, state, redirectUri, search: window.location.search };
  sessionStorage.setItem(pkceKey(clientId), JSON.stringify(pending));

  const params = new URLSearchParams({
    response_type: "code",
    client_id: clientId,
    redirect_uri: redirectUri,
    scope: "openid profile email groups offline_access ontology:read ontology:write iam:admin",
    state,
    code_challenge: challenge,
    code_challenge_method: "S256",
  });
  if (prompt) params.set("prompt", prompt);
  params.set("lang", getCurrentLocale());
  window.location.href = `${IAM_PUBLIC_URL}/oauth/authorize?${params.toString()}`;
}

export async function handleOidcCallback(clientId: string): Promise<StoredOidcSession | null> {
  if (window.location.pathname !== "/auth/callback") return null;
  const qs = new URLSearchParams(window.location.search);
  const pkce = readPendingLogin(clientId);
  const home = `/${pkce?.search ?? ""}`;
  const err = qs.get("error");
  if (err) {
    window.history.replaceState({}, "", home);
    throw new Error(`${err}: ${qs.get("error_description") || "SSO authorization failed"}`);
  }
  const code = qs.get("code");
  const state = qs.get("state");
  if (!code) return null;

  sessionStorage.removeItem(pkceKey(clientId));
  if (!pkce || (state && pkce.state !== state)) {
    window.history.replaceState({}, "", home);
    throw new Error("Invalid OIDC state or missing PKCE verifier");
  }

  const form = new URLSearchParams({
    grant_type: "authorization_code",
    client_id: clientId,
    code,
    redirect_uri: pkce.redirectUri,
    code_verifier: pkce.verifier,
  });
  const resp = await fetch(`${IAM_API_BASE}/oauth/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", Accept: "application/json" },
    body: form.toString(),
  });
  const data = (await resp.json()) as { access_token?: string; refresh_token?: string; expires_in?: number; error_description?: string };
  if (!resp.ok || !data.access_token) {
    window.history.replaceState({}, "", home);
    throw new Error(data.error_description || `Token exchange failed (HTTP ${resp.status})`);
  }
  const user = await fetchUserInfo(data.access_token);
  const sess: StoredOidcSession = {
    clientId,
    accessToken: data.access_token,
    refreshToken: data.refresh_token,
    expiresAt: Date.now() + (data.expires_in ?? 900) * 1000,
    user,
  };
  saveStoredSession(sess);
  window.history.replaceState({}, "", home);
  return sess;
}

/** Runs the task alone, also among the other tabs (locks exist in secure contexts, which the sign-in needs as well). */
async function exclusively<T>(name: string, task: () => Promise<T>): Promise<T> {
  return navigator.locks ? await navigator.locks.request(name, task) : task();
}

/** Saves the session unless somebody has signed in or out, or another tab has renewed it, in the meantime. */
function replaceStoredSession(before: StoredOidcSession, next: StoredOidcSession): void {
  if (readStoredSession(before.clientId)?.accessToken === before.accessToken) saveStoredSession(next);
}

async function refresh(cur: StoredOidcSession): Promise<StoredOidcSession | null> {
  if (!cur.refreshToken) {
    clearStoredSession(cur.clientId);
    return null;
  }
  const resp = await fetch(`${IAM_API_BASE}/oauth/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", Accept: "application/json" },
    body: new URLSearchParams({
      grant_type: "refresh_token",
      client_id: cur.clientId,
      refresh_token: cur.refreshToken,
    }).toString(),
  });
  if (resp.status === 400 || resp.status === 401) {
    if (readStoredSession(cur.clientId)?.accessToken === cur.accessToken) clearStoredSession(cur.clientId);
    return null;
  }
  const data = (await resp.json().catch(() => ({}))) as { access_token?: string; refresh_token?: string; expires_in?: number };
  if (!resp.ok || !data.access_token) throw new Error(`Token renewal failed (HTTP ${resp.status})`);
  const next: StoredOidcSession = {
    ...cur,
    accessToken: data.access_token,
    refreshToken: data.refresh_token || cur.refreshToken,
    expiresAt: Date.now() + (data.expires_in ?? 900) * 1000,
    renewedAt: Date.now(),
  };
  replaceStoredSession(cur, next); // at once: the old refresh token is used up, and using it again ends the session
  const user = await fetchUserInfo(next.accessToken).catch(() => null);
  if (!user) return next;
  const updated = { ...next, user };
  replaceStoredSession(next, updated);
  return updated;
}

let renewing: Promise<StoredOidcSession | null> | null = null;

/**
 * Renews the stored session, once for all requests and tabs that ask at the same time. `used` is the token that is
 * no longer good; if the session has another one by now, that one is returned. Null means that the sign-in has ended.
 */
function renewSession(clientId: string, used: string): Promise<StoredOidcSession | null> {
  renewing ??= exclusively(`onto_iam_renewal:${clientId}`, async () => {
    const cur = readStoredSession(clientId);
    if (!cur) return null;
    const usable = cur.expiresAt > Date.now() + RENEW_BEFORE_MS;
    if (usable && (cur.accessToken !== used || Date.now() - (cur.renewedAt ?? 0) < RENEWAL_PAUSE_MS)) return cur;
    return refresh(cur);
  }).finally(() => {
    renewing = null;
  });
  return renewing;
}

function claimsOf(token: string): { sub?: string; exp?: number } {
  try {
    return JSON.parse(atob(token.split(".")[1].replace(/-/g, "+").replace(/_/g, "/"))) as { sub?: string; exp?: number };
  } catch {
    return {};
  }
}

function ofSameUser(a: string, b: string): boolean {
  const sub = claimsOf(a).sub;
  return a === b || (!!sub && sub === claimsOf(b).sub);
}

/** The session that a token was issued in. It may have a newer token by now. */
function sessionOf(token: string): StoredOidcSession | null {
  const cur = readStoredSession(OIDC_CLIENT_ID);
  return cur && ofSameUser(cur.accessToken, token) ? cur : null;
}

/** A token for the same user that replaces one the service no longer accepts, or "" if the sign-in has ended. */
export async function renewedToken(token: string): Promise<string> {
  if (!sessionOf(token)) return "";
  const next = await renewSession(OIDC_CLIENT_ID, token);
  return next && ofSameUser(next.accessToken, token) ? next.accessToken : "";
}

const endListeners = new Set<() => void>();

/** Calls the listener when the sign-in has ended: it can no longer be renewed, or another tab has signed out. */
export function onSessionEnded(listener: () => void): () => void {
  const onStorage = (e: StorageEvent) => {
    if (e.key === storageKey(OIDC_CLIENT_ID) && !e.newValue) listener();
  };
  endListeners.add(listener);
  window.addEventListener("storage", onStorage);
  return () => {
    endListeners.delete(listener);
    window.removeEventListener("storage", onStorage);
  };
}

/**
 * fetch for requests with an access token. The pages keep the token they were opened with; it stands for the session,
 * whose current token is sent. That one is renewed shortly before it expires, or when the service refuses it.
 */
export async function authorizedFetch(url: string, init: RequestInit & { headers: Record<string, string> }): Promise<Response> {
  const given = init.headers["Authorization"]?.replace(/^Bearer /, "");
  if (!given) return fetch(url, init);
  const send = (token: string) => fetch(url, { ...init, headers: { ...init.headers, Authorization: `Bearer ${token}` } });

  const cur = sessionOf(given);
  let token = cur?.accessToken ?? given;
  if (cur && cur.expiresAt <= Date.now() + RENEW_BEFORE_MS) {
    token = (await renewedToken(token).catch(() => "")) || token;
  }
  const resp = await send(token);
  if (resp.status !== 401) return resp;
  let next: string;
  try {
    next = await renewedToken(token);
  } catch {
    return resp; // the sign-in service cannot be reached: the next request tries again
  }
  if (next) return next === token ? resp : send(next);
  if ((claimsOf(token).exp ?? Infinity) * 1000 <= Date.now()) endListeners.forEach((l) => l());
  return resp;
}

export async function ensureValidSession(clientId: string): Promise<StoredOidcSession | null> {
  const fromCb = await handleOidcCallback(clientId);
  if (fromCb) return fromCb;
  const cur = readStoredSession(clientId);
  if (!cur) return null;
  if (cur.expiresAt > Date.now() + RENEW_BEFORE_MS) {
    try {
      const updated = { ...cur, user: await fetchUserInfo(cur.accessToken) };
      replaceStoredSession(cur, updated);
      return updated;
    } catch {
      // Token revoked or IAM restarted: attempt refresh before clearing.
    }
  }
  return renewSession(clientId, cur.accessToken);
}

/** Whether this deployment lets people use the demo accounts without a password. */
export async function isDemoLoginEnabled(): Promise<boolean> {
  try {
    const resp = await fetch(`${IAM_API_BASE}/api/v1/iam/public/config`, { headers: { Accept: "application/json" } });
    return resp.ok && ((await resp.json()) as { demoLoginEnabled?: boolean }).demoLoginEnabled === true;
  } catch {
    return false;
  }
}

export async function demoQuickLogin(clientId: string, username: string): Promise<StoredOidcSession> {
  const resp = await fetch(`${IAM_API_BASE}/api/v1/iam/auth/demo-login`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Accept: "application/json" },
    body: JSON.stringify({ username, clientId }),
  });
  const data = (await resp.json()) as {
    tokens?: { access_token: string; refresh_token?: string; expires_in?: number };
    message?: string;
  };
  if (!resp.ok || !data.tokens?.access_token) {
    throw new Error(data.message || `Demo login failed (HTTP ${resp.status})`);
  }
  const user = await fetchUserInfo(data.tokens.access_token);
  const sess: StoredOidcSession = {
    clientId,
    accessToken: data.tokens.access_token,
    refreshToken: data.tokens.refresh_token,
    expiresAt: Date.now() + (data.tokens.expires_in ?? 900) * 1000,
    user,
  };
  saveStoredSession(sess);
  return sess;
}

export async function impersonateSession(
  clientId: string,
  username: string,
  currentAccessToken?: string,
): Promise<StoredOidcSession> {
  if (!currentAccessToken) {
    return demoQuickLogin(clientId, username);
  }
  const resp = await authorizedFetch(`${IAM_API_BASE}/api/v1/iam/impersonate`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Accept: "application/json",
      Authorization: `Bearer ${currentAccessToken}`,
    },
    body: JSON.stringify({ username, clientId }),
  });
  const data = (await resp.json()) as {
    tokens?: { access_token: string; refresh_token?: string; expires_in?: number };
    message?: string;
  };
  if (!resp.ok || !data.tokens?.access_token) {
    return demoQuickLogin(clientId, username);
  }
  const user = await fetchUserInfo(data.tokens.access_token);
  const sess: StoredOidcSession = {
    clientId,
    accessToken: data.tokens.access_token,
    refreshToken: data.tokens.refresh_token,
    expiresAt: Date.now() + (data.tokens.expires_in ?? 900) * 1000,
    user,
  };
  saveStoredSession(sess);
  return sess;
}

export async function logoutSSO(clientId: string): Promise<void> {
  const cur = readStoredSession(clientId);
  if (cur?.refreshToken) {
    await fetch(`${IAM_API_BASE}/oauth/revoke`, {
      method: "POST",
      headers: { "Content-Type": "application/x-www-form-urlencoded" },
      body: new URLSearchParams({ token: cur.refreshToken, client_id: clientId }).toString(),
    }).catch(() => {});
  }
  if (cur?.accessToken) {
    await fetch(`${IAM_API_BASE}/oauth/revoke`, {
      method: "POST",
      headers: { "Content-Type": "application/x-www-form-urlencoded" },
      body: new URLSearchParams({ token: cur.accessToken, client_id: clientId }).toString(),
    }).catch(() => {});
  }
  clearStoredSession(clientId);
  window.location.href = `${IAM_PUBLIC_URL}/oauth/logout?post_logout_redirect_uri=${encodeURIComponent(`${window.location.origin}/`)}`;
}
