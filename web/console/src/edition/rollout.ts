import { IAM_API_BASE } from "../oidc";

export type ConsoleEdition = "modern" | "legacy";
export type EditionPreference = ConsoleEdition | null;

export const EDITION_PREF_KEY = "ontology_console_edition_pref";
const EDITION_EVENT = "ontology:edition-change";

export interface PublicRolloutConfig {
  demoLoginEnabled: boolean;
  useNewLoginPage: boolean;
}

export interface EditionResolutionInput {
  signedIn: boolean;
  canUseNewConsole: boolean;
  useNewLoginPage: boolean;
  preference: EditionPreference;
}

export function readEditionPreference(): EditionPreference {
  try {
    const raw = localStorage.getItem(EDITION_PREF_KEY);
    if (raw === "legacy" || raw === "modern") return raw;
  } catch {
    // Ignore storage read failures in restricted contexts.
  }
  return null;
}

export function writeEditionPreference(pref: EditionPreference): void {
  try {
    if (pref === null) {
      localStorage.removeItem(EDITION_PREF_KEY);
    } else {
      localStorage.setItem(EDITION_PREF_KEY, pref);
    }
  } catch {
    // Ignore storage write failures in restricted contexts.
  }
  if (typeof window !== "undefined") {
    window.dispatchEvent(new CustomEvent<EditionPreference>(EDITION_EVENT, { detail: pref }));
  }
}

export function requestSwitchToLegacyEdition(): void {
  writeEditionPreference("legacy");
}

export function requestSwitchToModernEdition(): void {
  writeEditionPreference("modern");
}

export function subscribeEditionPreference(listener: (pref: EditionPreference) => void): () => void {
  if (typeof window === "undefined") return () => {};
  const onCustom = (e: Event) => {
    const detail = (e as CustomEvent<EditionPreference>).detail;
    listener(detail === "legacy" || detail === "modern" ? detail : readEditionPreference());
  };
  const onStorage = (e: StorageEvent) => {
    if (e.key === EDITION_PREF_KEY) {
      listener(readEditionPreference());
    }
  };
  window.addEventListener(EDITION_EVENT, onCustom);
  window.addEventListener("storage", onStorage);
  return () => {
    window.removeEventListener(EDITION_EVENT, onCustom);
    window.removeEventListener("storage", onStorage);
  };
}

export function resolveActiveEdition(input: EditionResolutionInput): ConsoleEdition {
  if (input.signedIn) {
    return input.canUseNewConsole && input.preference !== "legacy" ? "modern" : "legacy";
  }
  return input.useNewLoginPage && input.preference !== "legacy" ? "modern" : "legacy";
}

export async function fetchPublicRolloutConfig(): Promise<PublicRolloutConfig> {
  try {
    const resp = await fetch(`${IAM_API_BASE}/api/v1/iam/public/config`, {
      headers: { Accept: "application/json" },
      cache: "no-store",
    });
    if (!resp.ok) {
      return { demoLoginEnabled: false, useNewLoginPage: false };
    }
    const data = (await resp.json().catch(() => ({}))) as {
      demoLoginEnabled?: unknown;
      useNewLoginPage?: unknown;
    };
    return {
      demoLoginEnabled: data.demoLoginEnabled === true,
      useNewLoginPage: data.useNewLoginPage === true,
    };
  } catch {
    return { demoLoginEnabled: false, useNewLoginPage: false };
  }
}

export async function fetchUserRolloutEligibility(accessToken: string): Promise<boolean> {
  if (!accessToken) return false;
  try {
    const resp = await fetch(`${IAM_API_BASE}/api/v1/iam/me`, {
      headers: {
        Authorization: `Bearer ${accessToken}`,
        Accept: "application/json",
      },
      cache: "no-store",
    });
    if (!resp.ok) return false;
    const data = (await resp.json().catch(() => ({}))) as { canUseNewConsole?: unknown };
    return data.canUseNewConsole === true;
  } catch {
    return false;
  }
}

export function syncDocumentEditionAttribute(edition: ConsoleEdition): void {
  if (typeof document !== "undefined") {
    document.documentElement.dataset.edition = edition;
  }
}
