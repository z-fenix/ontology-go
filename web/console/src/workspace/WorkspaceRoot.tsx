import type { StoredOidcSession } from "../oidc";
import { requestSwitchToLegacyEdition } from "../edition/rollout";
import { useTranslation } from "react-i18next";

export interface WorkspaceRootProps {
  initialSession?: StoredOidcSession | null;
  initialAuthError?: string;
  demoLoginEnabled?: boolean;
  onSessionUpdated?: (session: StoredOidcSession | null) => void;
}

export function WorkspaceRoot({ initialSession }: WorkspaceRootProps) {
  const { i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");

  return (
    <div
      data-edition="modern"
      data-testid="modern-workspace-root"
      className="er-shell-viewport flex-col items-center justify-center gap-4 p-8"
    >
      <h1 className="text-[20px] font-semibold m-0">
        {isEn ? "Ontology Workspace" : "Ontology 控制台"}
      </h1>
      <p className="text-[13px] m-0" style={{ color: "var(--er-text-2)" }}>
        {initialSession?.user?.name || initialSession?.user?.sub || (isEn ? "Not signed in" : "未登录")}
      </p>
      <button
        type="button"
        data-testid="modern-switch-to-legacy"
        onClick={() => requestSwitchToLegacyEdition()}
        className="h-8 px-3 rounded-[4px] border text-[13px] cursor-pointer"
        style={{
          borderColor: "var(--er-control)",
          background: "var(--er-canvas)",
          color: "var(--er-text)",
        }}
      >
        {isEn ? "Switch to legacy version" : "返回旧版"}
      </button>
    </div>
  );
}
