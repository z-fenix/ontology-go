import { ExternalLink, Layers, LayoutDashboard, Shield, Sparkles } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { ApiError, getWorkshopApp, type SessionConfig } from "../api";
import { Badge, Button, Callout, Card, CardBody, EmptyState, useToast } from "../design-system";
import { getCurrentLocale } from "../i18n";
import type { CompiledOntology, I18nMap, WorkshopAccessPolicy, WorkshopAppSpec } from "../types";
import { WorkshopAppRenderer, type WorkshopNavigateAppRequest } from "../views/ViewEngine";

interface WorkshopAppsViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  initialAppName?: string;
  initialPageId?: string;
  initialSavedViewId?: string;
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
  initialSavedViewId,
  onSessionChange,
  onOpenStudio,
}: WorkshopAppsViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const apps = useMemo(
    () => Object.values(ontology.workshopApps ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.workshopApps],
  );
  const viewsCount = Object.keys(ontology.objectViews ?? {}).length;

  const [activeAppName, setActiveAppName] = useState<string>(initialAppName || apps[0]?.apiName || "");
  const [activePageId, setActivePageId] = useState<string>(initialPageId || "");
  const [pendingVarParams, setPendingVarParams] = useState<Record<string, string>>(() => {
    if (typeof window === "undefined") return {};
    const out: Record<string, string> = {};
    new URLSearchParams(window.location.search).forEach((val, key) => {
      if (key.startsWith("var_") && val) out[key.slice(4)] = val;
    });
    return out;
  });
  const [deniedAppName, setDeniedAppName] = useState<string>("");

  const syncCrossAppUrl = useCallback(
    (appName: string, pageId: string, varParams: Record<string, string>) => {
      if (typeof window === "undefined") return;
      const url = new URL(window.location.href);
      url.searchParams.set("ontology", ontology.apiName);
      url.searchParams.set("app", appName);
      if (pageId) {
        url.searchParams.set("page", pageId);
      } else {
        url.searchParams.delete("page");
      }
      for (const k of Array.from(url.searchParams.keys())) {
        if (k.startsWith("var_")) url.searchParams.delete(k);
      }
      for (const [k, v] of Object.entries(varParams)) {
        if (v) url.searchParams.set(`var_${k}`, v);
      }
      window.history.replaceState(null, "", url.toString());
    },
    [ontology.apiName],
  );

  const handleNavigateApp = useCallback(
    async (req: WorkshopNavigateAppRequest) => {
      const target = req.targetApp;
      if (!target) return;
      if (apps.some((a) => a.apiName === target)) {
        setDeniedAppName("");
        setActiveAppName(target);
        setActivePageId(req.pageId || "");
        setPendingVarParams(req.variableBindings ?? {});
        syncCrossAppUrl(target, req.pageId || "", req.variableBindings ?? {});
        return;
      }
      // Target app is not in caller's pre-filtered compiled catalog: probe OMS directly to honor 403 APP_ACCESS_DENIED.
      try {
        const fetched = await getWorkshopApp(session, target);
        if (fetched?.apiName) {
          setDeniedAppName("");
          setActiveAppName(fetched.apiName);
          setActivePageId(req.pageId || "");
          setPendingVarParams(req.variableBindings ?? {});
          syncCrossAppUrl(fetched.apiName, req.pageId || "", req.variableBindings ?? {});
        }
      } catch (err) {
        if (err instanceof ApiError && (err.status === 403 || err.errorCode === "APP_ACCESS_DENIED")) {
          setDeniedAppName(target);
          toast(t("workshopOps.crossAppDeniedToast", { app: target }), { tone: "danger" });
        }
      }
    },
    [apps, session, syncCrossAppUrl, t, toast],
  );

  useEffect(() => {
    setDeniedAppName("");
    if (!initialAppName) return;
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
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [initialAppName, ontology.apiName]);

  useEffect(() => {
    if (!deniedAppName && apps.length > 0 && !apps.some((a) => a.apiName === activeAppName)) {
      setActiveAppName(apps[0].apiName);
    }
  }, [apps, activeAppName, deniedAppName]);

  const activeApp = apps.find((a) => a.apiName === activeAppName) ?? apps[0];

  if (deniedAppName && !apps.some((a) => a.apiName === deniedAppName)) {
    return (
      <div className="flex flex-col gap-4" data-testid="workshop-app-access-denied">
        <Callout
          tone="danger"
          title={`${t("appBuilder.accessDeniedTitle")} (${deniedAppName})`}
          action={
            apps.length > 0 ? (
              <Button
                size="xs"
                onClick={() => {
                  setDeniedAppName("");
                  if (!apps.some((a) => a.apiName === activeAppName)) {
                    setActiveAppName(apps[0].apiName);
                  }
                }}
              >
                {t("workshopOps.crossAppBackBtn")}
              </Button>
            ) : undefined
          }
        >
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

  const resolvedSavedViewId =
    initialSavedViewId ||
    (typeof window !== "undefined" ? new URLSearchParams(window.location.search).get("savedView") || "" : "");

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
                      setDeniedAppName("");
                      setActiveAppName(a.apiName);
                      setActivePageId("");
                      setPendingVarParams({});
                      syncCrossAppUrl(a.apiName, "", {});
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
        initialPageId={activePageId}
        initialSavedViewId={resolvedSavedViewId || undefined}
        initialVarParams={pendingVarParams}
        syncUrl
        onPageChange={setActivePageId}
        onNavigateApp={(req) => void handleNavigateApp(req)}
        onSessionChange={onSessionChange}
      />
    </div>
  );
}
