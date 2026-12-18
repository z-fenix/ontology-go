import { ExternalLink, Layers, LayoutDashboard, Sparkles } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import type { SessionConfig } from "../api";
import { Badge, Button, Card, CardBody, EmptyState } from "../design-system";
import { getCurrentLocale } from "../i18n";
import type { CompiledOntology, I18nMap } from "../types";
import { WorkshopAppRenderer } from "../views/ViewEngine";

interface WorkshopAppsViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  initialAppName?: string;
  onSessionChange?: (patch: Partial<SessionConfig>) => void;
  onOpenStudio?: () => void;
}

function localized(i18n: I18nMap | undefined, fallback: string, locale: string): string {
  const entry = i18n?.[locale] ?? i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"];
  return entry?.displayName || fallback;
}

function localizedDesc(i18n: I18nMap | undefined, fallback: string | undefined, locale: string): string {
  const entry = i18n?.[locale] ?? i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"];
  return entry?.description || fallback || "";
}

export function WorkshopAppsView({
  ontology,
  session,
  initialAppName,
  onSessionChange,
  onOpenStudio,
}: WorkshopAppsViewProps) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";

  const apps = useMemo(
    () => Object.values(ontology.workshopApps ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.workshopApps],
  );
  const viewsCount = Object.keys(ontology.objectViews ?? {}).length;

  const [activeAppName, setActiveAppName] = useState<string>(initialAppName || apps[0]?.apiName || "");

  useEffect(() => {
    if (initialAppName && apps.some((a) => a.apiName === initialAppName)) {
      setActiveAppName(initialAppName);
      return;
    }
    if (!apps.some((a) => a.apiName === activeAppName)) {
      setActiveAppName(apps[0]?.apiName || "");
    }
  }, [apps, activeAppName, initialAppName]);

  const activeApp = apps.find((a) => a.apiName === activeAppName) ?? apps[0];

  if (apps.length === 0) {
    return (
      <div className="flex flex-col gap-4">
        <Card>
          <CardBody className="py-12">
            <EmptyState
              icon={<LayoutDashboard size={28} />}
              title={isEn ? "No declarative Workshop apps in this ontology" : "当前本体尚未声明 Workshop 运营工作台应用"}
              description={
                isEn
                  ? `Add a views/*.yaml file declaring workshopApps (and objectViews) via Git or Model Studio. (${viewsCount} ObjectView specs compiled)`
                  : `可通过 Git 或分支建模工作室新增 views/*.yaml 文件声明 workshopApps 与 objectViews，即可零前端代码自动渲染响应式业务工作台。（当前已编译 ${viewsCount} 个对象视图）`
              }
              action={
                onOpenStudio ? (
                  <Button variant="primary" icon={<Sparkles size={14} />} onClick={onOpenStudio}>
                    {isEn ? "Open Model Studio" : "前往分支建模工作室创建视图"}
                  </Button>
                ) : undefined
              }
            />
          </CardBody>
        </Card>
      </div>
    );
  }

  const standaloneUrl = `${window.location.origin}${window.location.pathname}?ontology=${encodeURIComponent(
    ontology.apiName,
  )}&app=${encodeURIComponent(activeApp.apiName)}`;

  return (
    <div className="flex flex-col gap-4">
      {/* Header selector bar */}
      <Card>
        <CardBody className="py-3 flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-2 min-w-0">
            <div
              className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl"
              style={{ background: "var(--accent-soft)", color: "var(--accent)" }}
            >
              <LayoutDashboard size={18} />
            </div>
            <div className="min-w-0">
              <div className="flex items-center gap-2 flex-wrap">
                <h2 className="text-[15px] font-semibold" style={{ color: "var(--text-primary)" }}>
                  {localized(activeApp.i18n, activeApp.displayName || activeApp.apiName, locale)}
                </h2>
                <Badge tone="blue" mono>{activeApp.apiName}</Badge>
                <Badge tone="neutral">
                  <Layers size={10} /> {(activeApp.widgets ?? []).length} {isEn ? "widgets" : "组件"}
                </Badge>
                <Badge tone="ai">
                  {(activeApp.variables ?? []).length} {isEn ? "reactive vars" : "联动变量"}
                </Badge>
              </div>
              <p className="text-[12px] mt-0.5 truncate" style={{ color: "var(--text-muted)" }}>
                {localizedDesc(activeApp.i18n, activeApp.description, locale)}
              </p>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {apps.length > 1 && (
              <div className="flex items-center gap-1 rounded-lg border p-0.5" style={{ borderColor: "var(--border-subtle)" }}>
                {apps.map((a) => (
                  <button
                    key={a.apiName}
                    type="button"
                    onClick={() => setActiveAppName(a.apiName)}
                    className="rounded-md px-2.5 py-1 text-[12px] font-medium transition-colors"
                    style={
                      a.apiName === activeApp.apiName
                        ? { background: "var(--accent)", color: "#fff" }
                        : { color: "var(--text-secondary)" }
                    }
                  >
                    {localized(a.i18n, a.displayName || a.apiName, locale)}
                  </button>
                ))}
              </div>
            )}
            <a href={standaloneUrl} target="_blank" rel="noopener noreferrer">
              <Button size="xs" icon={<ExternalLink size={12} />}>
                {isEn ? "Standalone App" : "独立应用窗口"}
              </Button>
            </a>
          </div>
        </CardBody>
      </Card>

      {/* Generic declarative Workshop renderer */}
      <WorkshopAppRenderer
        ontology={ontology}
        session={session}
        appSpec={activeApp}
        onSessionChange={onSessionChange}
      />
    </div>
  );
}
