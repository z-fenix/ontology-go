// Built-in OIDC / OAuth 2.0 PKCE (S256) browser client for Ontology IAM (:8087).

import { getCurrentLocale } from "./i18n";

export const OIDC_CLIENT_ID = "ontology-console";
export const IAM_API_BASE = import.meta.env.VITE_IAM_URL || "/iam";
export const IAM_PUBLIC_URL = (import.meta.env.VITE_IAM_PUBLIC_URL || "http://127.0.0.1:8087").replace(/\/+$/, "");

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
  user: OidcUserInfo;
}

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

export async function startPKCELogin(clientId: string, prompt?: string): Promise<void> {
  const verifier = randomBase64Url(32);
  const challenge = await sha256Base64Url(verifier);
  const state = randomBase64Url(16);
  const redirectUri = `${window.location.origin}/auth/callback`;
  sessionStorage.setItem(pkceKey(clientId), JSON.stringify({ verifier, state, redirectUri }));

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
  const err = qs.get("error");
  if (err) {
    window.history.replaceState({}, "", "/");
    throw new Error(`${err}: ${qs.get("error_description") || "SSO authorization failed"}`);
  }
  const code = qs.get("code");
  const state = qs.get("state");
  if (!code) return null;

  const rawPkce = sessionStorage.getItem(pkceKey(clientId));
  sessionStorage.removeItem(pkceKey(clientId));
  const pkce = rawPkce ? (JSON.parse(rawPkce) as { verifier: string; state: string; redirectUri: string }) : null;
  if (!pkce || (state && pkce.state !== state)) {
    window.history.replaceState({}, "", "/");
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
    window.history.replaceState({}, "", "/");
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
  window.history.replaceState({}, "", "/");
  return sess;
}

export async function refreshStoredSession(clientId: string, cur: StoredOidcSession): Promise<StoredOidcSession | null> {
  if (!cur.refreshToken) return null;
  const form = new URLSearchParams({
    grant_type: "refresh_token",
    client_id: clientId,
    refresh_token: cur.refreshToken,
  });
  const resp = await fetch(`${IAM_API_BASE}/oauth/token`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded", Accept: "application/json" },
    body: form.toString(),
  });
  if (!resp.ok) {
    clearStoredSession(clientId);
    return null;
  }
  const data = (await resp.json()) as { access_token?: string; refresh_token?: string; expires_in?: number };
  if (!data.access_token) return null;
  const user = await fetchUserInfo(data.access_token);
  const next: StoredOidcSession = {
    clientId,
    accessToken: data.access_token,
    refreshToken: data.refresh_token || cur.refreshToken,
    expiresAt: Date.now() + (data.expires_in ?? 900) * 1000,
    user,
  };
  saveStoredSession(next);
  return next;
}

export async function ensureValidSession(clientId: string): Promise<StoredOidcSession | null> {
  const fromCb = await handleOidcCallback(clientId);
  if (fromCb) return fromCb;
  const cur = readStoredSession(clientId);
  if (!cur) return null;
  if (cur.expiresAt > Date.now() + 60_000) {
    try {
      const user = await fetchUserInfo(cur.accessToken);
      const updated = { ...cur, user };
      saveStoredSession(updated);
      return updated;
    } catch {
      // Token revoked or IAM restarted: attempt refresh before clearing.
    }
  }
  return refreshStoredSession(clientId, cur);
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
  const resp = await fetch(`${IAM_API_BASE}/api/v1/iam/impersonate`, {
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
