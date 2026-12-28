import { Globe, LogIn, Moon, ShieldCheck, Sun } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useTheme } from "../design-system";
import { getCurrentLocale, setAppLocale } from "../i18n";
import { demoQuickLogin, OIDC_CLIENT_ID, startPKCELogin, type StoredOidcSession } from "../oidc";
import { ModernButton, NoticeBanner } from "../primitives";

export interface LoginLandingViewProps {
  authError?: string;
  demoLoginEnabled?: boolean;
  onDemoSignedIn?: (session: StoredOidcSession) => void;
}

export function LoginLandingView({
  authError = "",
  demoLoginEnabled = false,
  onDemoSignedIn,
}: LoginLandingViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { theme, toggleTheme } = useTheme();
  const [busy, setBusy] = useState(false);
  const [localError, setLocalError] = useState("");

  const handleSso = async () => {
    setBusy(true);
    setLocalError("");
    try {
      await startPKCELogin(OIDC_CLIENT_ID);
    } catch (e) {
      setLocalError((e as Error).message || "SSO login failed");
      setBusy(false);
    }
  };

  const handleDevQuickLogin = async () => {
    setBusy(true);
    setLocalError("");
    try {
      const sess = await demoQuickLogin(OIDC_CLIENT_ID, import.meta.env.VITE_ACTOR || "alice");
      onDemoSignedIn?.(sess);
    } catch (e) {
      setLocalError((e as Error).message || "Quick login failed");
    } finally {
      setBusy(false);
    }
  };

  const errText = localError || authError;

  return (
    <div
      data-edition="modern"
      data-testid="modern-login-landing"
      className="h-full w-full flex flex-col"
      style={{ background: "var(--er-subtle)", color: "var(--er-text)" }}
    >
      <header
        className="h-14 px-6 border-b flex items-center justify-between shrink-0"
        style={{ background: "var(--er-canvas)", borderColor: "var(--er-line)" }}
      >
        <div className="flex items-center gap-2.5">
          <div
            className="h-7 w-7 rounded-[6px] inline-flex items-center justify-center"
            style={{ background: "var(--er-rail)", color: "#ffffff" }}
          >
            <ShieldCheck size={16} aria-hidden="true" />
          </div>
          <span className="text-[14px] font-semibold">Ontology Platform</span>
        </div>
        <div className="flex items-center gap-2">
          <ModernButton
            size="sm"
            variant="ghost"
            icon={<Globe size={14} />}
            onPress={() => setAppLocale(locale === "en-US" ? "zh-CN" : "en-US")}
          >
            {locale === "en-US" ? "中文" : "English"}
          </ModernButton>
          <ModernButton
            size="sm"
            variant="ghost"
            icon={theme === "dark" ? <Sun size={14} /> : <Moon size={14} />}
            onPress={toggleTheme}
            aria-label={t("workspace.avatar.theme")}
          >
            {theme === "dark" ? t("workspace.avatar.themeLight") : t("workspace.avatar.themeDark")}
          </ModernButton>
        </div>
      </header>

      <main className="flex-1 flex items-center justify-center p-6">
        <div
          className="w-[440px] max-w-full rounded-[6px] border p-7 flex flex-col gap-5"
          style={{
            background: "var(--er-canvas)",
            borderColor: "var(--er-line)",
            boxShadow: "var(--er-shadow-overlay)",
          }}
        >
          <div className="flex flex-col gap-1.5">
            <h1 className="text-[20px] leading-[28px] font-semibold m-0">
              {t("workspace.auth.title")}
            </h1>
            <p className="text-[13px] leading-[20px] m-0" style={{ color: "var(--er-text-2)" }}>
              {t("workspace.auth.subtitle")}
            </p>
          </div>

          {errText && (
            <NoticeBanner tone="danger" data-testid="login-error-banner">
              {errText}
            </NoticeBanner>
          )}

          <ModernButton
            variant="primary"
            loading={busy}
            icon={<LogIn size={14} />}
            className="w-full h-9"
            onPress={() => void handleSso()}
            data-testid="modern-sso-login-btn"
          >
            {t("workspace.auth.ssoButton")}
          </ModernButton>

          {demoLoginEnabled && (
            <div className="pt-4 border-t flex flex-col gap-2" style={{ borderColor: "var(--er-line)" }}>
              <div className="text-[12px]" style={{ color: "var(--er-text-3)" }}>
                {t("workspace.auth.devLoginTitle")}
              </div>
              <ModernButton
                variant="secondary"
                loading={busy}
                className="w-full"
                onPress={() => void handleDevQuickLogin()}
                data-testid="modern-dev-login-btn"
              >
                {t("workspace.auth.devLoginTitle")} ({import.meta.env.VITE_ACTOR || "alice"})
              </ModernButton>
            </div>
          )}
        </div>
      </main>
    </div>
  );
}
