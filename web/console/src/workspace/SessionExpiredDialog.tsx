import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { OIDC_CLIENT_ID, readStoredSession, startPKCELogin, type StoredOidcSession } from "../oidc";
import { ConfirmDialog } from "../primitives";

export interface SessionExpiredDialogProps {
  open: boolean;
  onRestored: (session: StoredOidcSession) => void;
}

/**
 * In-place modal shown when the access session expires so the active page,
 * filters, and unsaved form inputs remain mounted in memory.
 */
export function SessionExpiredDialog({ open, onRestored }: SessionExpiredDialogProps) {
  const { t } = useTranslation();
  const [redirecting, setRedirecting] = useState(false);

  // If the user re-authenticates in another tab, pick up the fresh token immediately.
  useEffect(() => {
    if (!open) return;
    const onStorage = (e: StorageEvent) => {
      if (e.key === `onto_iam_oidc:${OIDC_CLIENT_ID}` && e.newValue) {
        const fresh = readStoredSession(OIDC_CLIENT_ID);
        if (fresh?.accessToken) {
          onRestored(fresh);
        }
      }
    };
    window.addEventListener("storage", onStorage);
    return () => window.removeEventListener("storage", onStorage);
  }, [open, onRestored]);

  return (
    <ConfirmDialog
      open={open}
      onClose={() => {}}
      dismissable={false}
      busy={redirecting}
      title={t("workspace.auth.sessionExpiredTitle")}
      description={
        <div className="flex flex-col gap-2">
          <p className="m-0">{t("workspace.auth.sessionExpiredDesc")}</p>
          <p className="m-0 text-[12px]" style={{ color: "var(--er-text-3)" }}>
            {t("workspace.auth.reSignInHint")}
          </p>
        </div>
      }
      confirmLabel={t("workspace.auth.reSignIn")}
      onConfirm={() => {
        setRedirecting(true);
        void startPKCELogin(OIDC_CLIENT_ID, "login").catch(() => setRedirecting(false));
      }}
      data-testid="session-expired-dialog"
    />
  );
}
