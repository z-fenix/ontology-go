import { Suspense, lazy } from "react";
import { useTranslation } from "react-i18next";
import type { SessionConfig } from "../api";
import { Spinner } from "../design-system";
import type { CompiledOntology, OntologySummary } from "../types";
import { ChecklistPanel, NoticeBanner } from "../primitives";

const PackageMarketplaceView = lazy(() =>
  import("../modules/PackageMarketplaceView").then((m) => ({ default: m.PackageMarketplaceView })),
);
const DeveloperConsoleView = lazy(() =>
  import("../modules/DeveloperConsoleView").then((m) => ({ default: m.DeveloperConsoleView })),
);

export interface EcosystemWorkspaceProps {
  mode: "packages" | "developer-console";
  session: SessionConfig;
  ontology: CompiledOntology | null;
  ontologies: OntologySummary[];
  userGroups: string[];
  userRoles: string[];
  onSwitchOntology: (apiName: string) => void;
  onOntologyUpdated: () => void;
}

export function EcosystemWorkspace({
  mode,
  session,
  ontology,
  ontologies,
  userGroups,
  userRoles,
  onSwitchOntology,
  onOntologyUpdated,
}: EcosystemWorkspaceProps) {
  const { i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");

  const isOwnerOrAdmin = [...userGroups, ...userRoles].some((v) =>
    ["platform_admin", "sys_admin", "org_admin", "ontology_owner"].includes(v.trim().toLowerCase()),
  );

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid={`ecosystem-workspace-${mode}`}>
      <div
        className="h-14 px-5 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <h1 className="text-[20px] leading-[28px] font-semibold m-0">
          {mode === "packages"
            ? isEn
              ? "Packages"
              : "软件包"
            : isEn
              ? "Developer Console"
              : "开发者中心"}
        </h1>
      </div>

      {mode === "packages" && (
        <div className="px-5 pt-3 shrink-0">
          <ChecklistPanel
            title={isEn ? "Package Signature & Preflight Rules" : "软件包签名与安装预检说明"}
            items={[
              {
                id: "sig",
                label: isEn ? "Signature verification policy" : "签名状态检查",
                status: "pass",
                detail: isEn
                  ? "Invalid signatures are always blocked; unsigned/untrusted archives follow deployment policy."
                  : "签名无效的包禁止安装；未签名或不受信任包按平台部署签名策略判定。",
              },
              {
                id: "preflight",
                label: isEn ? "Cross-environment preflight required" : "修改版本、目标本体或参数后需重新预检",
                status: "confirm",
              },
            ]}
          />
        </div>
      )}

      {mode === "developer-console" && !isOwnerOrAdmin && (
        <div className="px-5 pt-3 shrink-0">
          <NoticeBanner tone="neutral" data-testid="prompt-template-rbac-notice">
            {isEn
              ? "System prompt templates are restricted to ontology owners and registered external applications."
              : "提示模板包含完整系统提示词，仅向本体所有者组及已登记的外部开发者应用开放。"}
          </NoticeBanner>
        </div>
      )}

      <div className="flex-1 min-h-0 overflow-y-auto p-5">
        <Suspense
          fallback={
            <div className="flex-1 flex items-center justify-center p-8">
              <Spinner label={isEn ? "Loading workspace..." : "正在加载模块..."} />
            </div>
          }
        >
          {mode === "packages" ? (
            <PackageMarketplaceView
              session={session}
              ontologies={ontologies}
              onSwitchOntology={onSwitchOntology}
              onOntologyUpdated={onOntologyUpdated}
            />
          ) : (
            <DeveloperConsoleView session={session} ontology={ontology} />
          )}
        </Suspense>
      </div>
    </div>
  );
}
