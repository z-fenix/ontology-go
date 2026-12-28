import { Suspense, lazy, useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Spinner } from "../design-system";
import { ensureValidSession, OIDC_CLIENT_ID, readStoredSession, type StoredOidcSession } from "../oidc";
import {
  fetchPublicRolloutConfig,
  fetchUserRolloutEligibility,
  readEditionPreference,
  resolveActiveEdition,
  subscribeEditionPreference,
  syncDocumentEditionAttribute,
  type ConsoleEdition,
  type EditionPreference,
} from "./rollout";

const LegacyConsoleApp = lazy(() => import("../App").then((m) => ({ default: m.App })));
const ModernWorkspaceRoot = lazy(() => import("../workspace/WorkspaceRoot").then((m) => ({ default: m.WorkspaceRoot })));

export interface ConsoleEditionGateProps {
  /** Optional override for tests to avoid async lazy loading delays if desired. */
  initialEdition?: ConsoleEdition;
}

export function ConsoleEditionGate({ initialEdition }: ConsoleEditionGateProps = {}) {
  const { i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");

  const [ready, setReady] = useState<boolean>(Boolean(initialEdition));
  const [preference, setPreference] = useState<EditionPreference>(() => readEditionPreference());
  const [useNewLoginPage, setUseNewLoginPage] = useState<boolean>(false);
  const [demoLoginEnabled, setDemoLoginEnabled] = useState<boolean>(false);
  const [signedIn, setSignedIn] = useState<boolean>(false);
  const [canUseNewConsole, setCanUseNewConsole] = useState<boolean>(false);
  const [bootSession, setBootSession] = useState<StoredOidcSession | null>(null);
  const [bootAuthError, setBootAuthError] = useState<string>("");

  const evaluateRollout = useCallback(async () => {
    const publicCfg = await fetchPublicRolloutConfig();
    setUseNewLoginPage(publicCfg.useNewLoginPage);
    setDemoLoginEnabled(publicCfg.demoLoginEnabled);

    let activeSession: StoredOidcSession | null = null;
    try {
      const isCallback = typeof window !== "undefined" && window.location.pathname === "/auth/callback";
      if (isCallback || readStoredSession(OIDC_CLIENT_ID)) {
        activeSession = await ensureValidSession(OIDC_CLIENT_ID);
      }
    } catch (err) {
      setBootAuthError((err as Error).message || "Authentication failed");
    }

    setBootSession(activeSession);
    const hasToken = Boolean(activeSession?.accessToken);
    setSignedIn(hasToken);

    if (hasToken && activeSession?.accessToken) {
      const eligible = await fetchUserRolloutEligibility(activeSession.accessToken);
      setCanUseNewConsole(eligible);
    } else {
      setCanUseNewConsole(false);
    }
    setReady(true);
  }, []);

  useEffect(() => {
    if (initialEdition) {
      syncDocumentEditionAttribute(initialEdition);
      return;
    }
    let cancelled = false;
    void evaluateRollout().catch(() => {
      if (!cancelled) {
        setCanUseNewConsole(false);
        setUseNewLoginPage(false);
        setReady(true);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [evaluateRollout, initialEdition]);

  useEffect(() => {
    return subscribeEditionPreference((nextPref) => {
      setPreference(nextPref);
      if (!initialEdition) {
        const stored = readStoredSession(OIDC_CLIENT_ID);
        if (stored?.accessToken) {
          setSignedIn(true);
          setBootSession(stored);
          void fetchUserRolloutEligibility(stored.accessToken).then(setCanUseNewConsole);
        } else {
          setSignedIn(false);
          setCanUseNewConsole(false);
        }
      }
    });
  }, [initialEdition]);

  const activeEdition: ConsoleEdition =
    initialEdition ??
    resolveActiveEdition({
      signedIn,
      canUseNewConsole,
      useNewLoginPage,
      preference,
    });

  useEffect(() => {
    if (ready) {
      syncDocumentEditionAttribute(activeEdition);
    }
  }, [ready, activeEdition]);

  if (!ready) {
    return (
      <div className="h-full w-full flex items-center justify-center" data-testid="edition-gate-loading">
        <Spinner label={isEn ? "Loading console..." : "正在加载控制台..."} />
      </div>
    );
  }

  return (
    <Suspense
      fallback={
        <div className="h-full w-full flex items-center justify-center" data-testid="edition-bundle-loading">
          <Spinner label={isEn ? "Loading workspace..." : "正在加载界面模块..."} />
        </div>
      }
    >
      {activeEdition === "modern" ? (
        <ModernWorkspaceRoot
          initialSession={bootSession}
          initialAuthError={bootAuthError}
          demoLoginEnabled={demoLoginEnabled}
          onSessionUpdated={(next) => {
            setBootSession(next);
            const hasToken = Boolean(next?.accessToken);
            setSignedIn(hasToken);
            if (hasToken && next?.accessToken) {
              void fetchUserRolloutEligibility(next.accessToken).then(setCanUseNewConsole);
            } else {
              setCanUseNewConsole(false);
            }
          }}
        />
      ) : (
        <LegacyConsoleApp />
      )}
    </Suspense>
  );
}
