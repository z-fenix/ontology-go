import { ExternalLink, Layers, LayoutDashboard, Shield, Sparkles } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { ApiError, getWorkshopApp, type SessionConfig } from "../api";
import { Badge, Button, Callout, Card, CardBody, EmptyState } from "../design-system";
import { getCurrentLocale } from "../i18n";
import type { CompiledOntology, I18nMap, WorkshopAccessPolicy, WorkshopAppSpec } from "../types";
import { WorkshopAppRenderer } from "../views/ViewEngine";

interface WorkshopAppsViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  initialAppName?: string;
  initialPageId?: string;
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

function isRestrictedPolicy(pol?: WorkshopAccessPolicy): boolean {
  return Boolean(
    pol &&
      ((pol.allowedGroups?.length ?? 0) > 0 ||
        (pol.allowedRoles?.length ?? 0) > 0 ||
        (pol.requiredMarkings?.length ?? 0) > 0),
  );
}

function totalWidgetCount(app: WorkshopAppSpec): number {
  if (app.pages && app.pages.length > 0) {
    return app.pages.reduce((sum, pg) => sum + (pg.widgets?.length ?? 0), 0);
  }
  return (app.widgets ?? []).length;
}

export function WorkshopAppsView({
  ontology,
  session,
  initialAppName,
  initialPageId,
  onSessionChange,
  onOpenStudio,
}: WorkshopAppsViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();

  const apps = useMemo(
    () => Object.values(ontology.workshopApps ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.workshopApps],
  );
  const viewsCount = Object.keys(ontology.objectViews ?? {}).length;

  const [activeAppName, setActiveAppName] = useState<string>(initialAppName || apps[0]?.apiName || "");
  const [activePageId, setActivePageId] = useState<string>(initialPageId || "");
  const [deniedAppName, setDeniedAppName] = useState<string>("");

  useEffect(() => {
    setDeniedAppName("");
    if (initialAppName) {
      if (apps.some((a) => a.apiName === initialAppName)) {
        setActiveAppName(initialAppName);
        return;
      }
      // Probe OMS directly so deep-linking to an access-restricted app renders an explicit 403 explanation.
      let cancelled = false;
      getWorkshopApp(session, initialAppName)
        .then((fetched) => {
          if (!cancelled && fetched?.apiName) {
            setActiveAppName(fetched.apiName);
          }
        })
        .catch((err) => {
          if (cancelled) return;
          if (err instanceof ApiError && (err.status === 403 || err.errorCode === "APP_ACCESS_DENIED")) {
            setDeniedAppName(initialAppName);
          }
        });
      return () => {
        cancelled = true;
      };
    }
    if (!apps.some((a) => a.apiName === activeAppName)) {
      setActiveAppName(apps[0]?.apiName || "");
    }
  }, [apps, activeAppName, initialAppName, session]);

  const activeApp = apps.find((a) => a.apiName === activeAppName) ?? apps[0];

  if (deniedAppName && !apps.some((a) => a.apiName === deniedAppName)) {
    return (
      <div className="flex flex-col gap-4" data-testid="workshop-app-access-denied">
        <Callout tone="danger" title={`${t("appBuilder.accessDeniedTitle")} (${deniedAppName})`}>
          {t("appBuilder.accessDeniedDesc")}
        </Callout>
      </div>
    );
  }

  if (apps.length === 0) {
    return (
      <div className="flex flex-col gap-4">
        <Card>
          <CardBody className="py-12">
            <EmptyState
              icon={<LayoutDashboard size={28} />}
              title={t("appBuilder.noAppsTitle")}
              description={t("appBuilder.noAppsDesc", { viewsCount })}
              action={
                onOpenStudio ? (
                  <Button variant="primary" icon={<Sparkles size={14} />} onClick={onOpenStudio}>
                    {t("appBuilder.openStudioBtn")}
                  </Button>
                ) : undefined
              }
            />
          </CardBody>
        </Card>
      </div>
    );
  }

  const pageCount = activeApp.pages && activeApp.pages.length > 0 ? activeApp.pages.length : 1;
  const widgetCount = totalWidgetCount(activeApp);
  const hasRestrictedAccess =
    isRestrictedPolicy(activeApp.access) || (activeApp.pages ?? []).some((pg) => isRestrictedPolicy(pg.access));

  const standaloneUrl = `${window.location.origin}${window.location.pathname}?ontology=${encodeURIComponent(
    ontology.apiName,
  )}&app=${encodeURIComponent(activeApp.apiName)}${
    pageCount > 1 && activePageId ? `&page=${encodeURIComponent(activePageId)}` : ""
  }`;

  return (
    <div className="flex flex-col gap-4">
      {/* Header selector bar */}
      <Card>
        <CardBody className="py-3 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-start gap-3 min-w-0 flex-1">
            <div
              className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl mt-0.5"
              style={{ background: "var(--accent-soft)", color: "var(--accent)" }}
            >
              <LayoutDashboard size={18} />
            </div>
            <div className="min-w-0 flex-1">
              <div className="flex items-center gap-2 flex-wrap">
                <h2 className="text-[15px] font-semibold" style={{ color: "var(--text-primary)" }}>
                  {localized(activeApp.i18n, activeApp.displayName || activeApp.apiName, locale)}
                </h2>
                <Badge tone="blue" mono>
                  {activeApp.apiName}
                </Badge>
                {pageCount > 1 && (
                  <Badge tone="green">{t("appBuilder.pagesCount", { count: pageCount })}</Badge>
                )}
                <Badge tone="neutral">
                  <Layers size={10} /> {t("appBuilder.widgetsCount", { count: widgetCount })}
                </Badge>
                <Badge tone="ai">{t("appBuilder.varsCount", { count: (activeApp.variables ?? []).length })}</Badge>
                {hasRestrictedAccess && (
                  <Badge tone="amber">
                    <Shield size={10} /> {t("appBuilder.restrictedPolicyBadge")}
                  </Badge>
                )}
              </div>
              <p className="text-[12px] mt-0.5 truncate" style={{ color: "var(--text-muted)" }}>
                {localizedDesc(activeApp.i18n, activeApp.description, locale)}
              </p>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {apps.length > 1 && (
              <div
                className="flex items-center gap-1 rounded-lg border p-0.5"
                style={{ borderColor: "var(--border-subtle)" }}
              >
                {apps.map((a) => (
                  <button
                    key={a.apiName}
                    type="button"
                    onClick={() => {
                      setActiveAppName(a.apiName);
                      setActivePageId("");
                    }}
                    className="rounded-md px-2.5 py-1 text-[12px] font-medium transition-colors cursor-pointer"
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
                {t("appBuilder.standaloneApp")}
              </Button>
            </a>
          </div>
        </CardBody>
      </Card>

      {/* Generic declarative multi-page Workshop renderer */}
      <WorkshopAppRenderer
        ontology={ontology}
        session={session}
        appSpec={activeApp}
        initialPageId={initialPageId}
        syncUrl
        onPageChange={setActivePageId}
        onSessionChange={onSessionChange}
      />
    </div>
  );
}
