import {
  BarChart3,
  Bookmark,
  BookmarkPlus,
  Link2,
  RefreshCw,
  Save,
  Share2,
  Star,
  Trash2,
  Users,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Area,
  AreaChart,
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  Line,
  LineChart,
  Pie,
  PieChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";
import {
  aggregateObjects,
  aggregateObjectSet,
  createWorkshopSavedView,
  deleteWorkshopSavedView,
  evaluateTimeSeriesFormula,
  getQuiverBoard,
  getWorkshopSavedView,
  listWorkshopSavedViews,
  listWorkshopSavedViewShares,
  replaceWorkshopSavedViewShares,
  updateWorkshopSavedView,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  FieldLabel,
  Input,
  Select,
  Spinner,
  Switch,
  Textarea,
  useToast,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, translateApiError } from "../i18n/ontology";
import type {
  CompiledOntology,
  ObjectView,
  QuiverBoard,
  TimeSeriesFormulaRef,
  TimeSeriesFormulaStep,
  WorkshopQuiverCardConfig,
  WorkshopSavedView,
  WorkshopSavedViewShare,
  WorkshopSavedViewState,
  WorkshopWidgetSpec,
} from "../types";
import type { ObjectSetState } from "./ViewEngine";

const QUIVER_CARD_PALETTE = [
  "#2563eb",
  "#10b981",
  "#f59e0b",
  "#ef4444",
  "#8b5cf6",
  "#06b6d4",
  "#ec4899",
  "#14b8a6",
];

// ============================================================================
// 1. Workshop Zero-Cache Saved Views Toolbar & Share/Save Drawers
// ============================================================================

export interface WorkshopSavedViewsBarProps {
  session: SessionConfig;
  ontologyApiName: string;
  appName: string;
  pageId: string;
  initialSavedViewId?: string;
  hasUrlVarOverrides?: boolean;
  syncUrl?: boolean;
  onCaptureState: () => WorkshopSavedViewState;
  onApplyState: (state: WorkshopSavedViewState) => void;
}

export function WorkshopSavedViewsBar({
  session,
  ontologyApiName,
  appName,
  pageId,
  initialSavedViewId,
  hasUrlVarOverrides = false,
  syncUrl = false,
  onCaptureState,
  onApplyState,
}: WorkshopSavedViewsBarProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [views, setViews] = useState<WorkshopSavedView[]>([]);
  const [loading, setLoading] = useState(false);
  const [activeViewId, setActiveViewId] = useState<string>("");
  const [directView, setDirectView] = useState<WorkshopSavedView | null>(null);

  // Save new view drawer
  const [saveOpen, setSaveOpen] = useState(false);
  const [saveName, setSaveName] = useState("");
  const [saveDesc, setSaveDesc] = useState("");
  const [saveVisibility, setSaveVisibility] = useState<"PRIVATE" | "SHARED" | "ORG">("PRIVATE");
  const [saveIsDefault, setSaveIsDefault] = useState(false);
  const [saving, setSaving] = useState(false);

  // Share drawer
  const [shareOpen, setShareOpen] = useState(false);
  const [shareVisibility, setShareVisibility] = useState<"PRIVATE" | "SHARED" | "ORG">("SHARED");
  const [shares, setShares] = useState<WorkshopSavedViewShare[]>([]);
  const [newShareKind, setNewShareKind] = useState<"USER" | "GROUP">("GROUP");
  const [newShareId, setNewShareId] = useState("");
  const [newShareRole, setNewShareRole] = useState<"VIEWER" | "EDITOR">("VIEWER");
  const [savingShares, setSavingShares] = useState(false);

  const [mutating, setMutating] = useState(false);
  const autoAppliedKeyRef = useRef<string>("");
  const onApplyRef = useRef(onApplyState);
  onApplyRef.current = onApplyState;

  const activeView = useMemo(
    () => views.find((v) => v.viewId === activeViewId) ?? (directView?.viewId === activeViewId ? directView : undefined),
    [views, activeViewId, directView],
  );

  const syncSavedViewUrl = useCallback(
    (nextId: string) => {
      if (!syncUrl || typeof window === "undefined") return;
      const url = new URL(window.location.href);
      if (nextId) {
        url.searchParams.set("savedView", nextId);
      } else {
        url.searchParams.delete("savedView");
      }
      window.history.replaceState(null, "", url.toString());
    },
    [syncUrl],
  );

  const reloadViews = useCallback(async () => {
    if (!ontologyApiName || !appName) return;
    setLoading(true);
    try {
      const list = await listWorkshopSavedViews(session, { appName, pageId });
      setViews(list);
      const applyKey = `${ontologyApiName}:${appName}:${pageId}:${initialSavedViewId || ""}`;
      if (autoAppliedKeyRef.current !== applyKey) {
        autoAppliedKeyRef.current = applyKey;
        if (initialSavedViewId) {
          const inList = list.find((v) => v.viewId === initialSavedViewId);
          if (inList) {
            setActiveViewId(inList.viewId);
            setDirectView(null);
            onApplyRef.current(inList.state ?? {});
          } else {
            try {
              const fetched = await getWorkshopSavedView(session, initialSavedViewId);
              if (fetched?.viewId) {
                setDirectView(fetched);
                setActiveViewId(fetched.viewId);
                onApplyRef.current(fetched.state ?? {});
              }
            } catch {
              // Deep-link view inaccessible or deleted: fail softly without blocking Workshop rendering.
            }
          }
        } else if (!hasUrlVarOverrides) {
          const ownDefault =
            list.find((v) => v.isDefault && v.ownerId === session.actor) ?? list.find((v) => v.isDefault);
          if (ownDefault) {
            setActiveViewId(ownDefault.viewId);
            onApplyRef.current(ownDefault.state ?? {});
          }
        }
      }
    } catch {
      setViews([]);
    } finally {
      setLoading(false);
    }
  }, [appName, hasUrlVarOverrides, initialSavedViewId, ontologyApiName, pageId, session]);

  useEffect(() => {
    void reloadViews();
  }, [reloadViews]);

  const handleSelectView = (nextId: string) => {
    setActiveViewId(nextId);
    syncSavedViewUrl(nextId);
    if (!nextId) {
      onApplyState({});
      return;
    }
    const found = views.find((v) => v.viewId === nextId) ?? (directView?.viewId === nextId ? directView : undefined);
    if (found) {
      onApplyState(found.state ?? {});
    }
  };

  const handleSaveNew = async () => {
    const trimmed = saveName.trim();
    if (!trimmed) return;
    setSaving(true);
    try {
      const declarativeState = onCaptureState();
      const created = await createWorkshopSavedView(session, {
        appName,
        pageId: pageId || undefined,
        name: trimmed,
        description: saveDesc.trim() || undefined,
        visibility: saveVisibility,
        isDefault: saveIsDefault,
        state: declarativeState,
      });
      setViews((prev) => {
        const next = prev.map((v) =>
          saveIsDefault && v.ownerId === created.ownerId ? { ...v, isDefault: false } : v,
        );
        return [created, ...next];
      });
      setActiveViewId(created.viewId);
      setDirectView(null);
      syncSavedViewUrl(created.viewId);
      setSaveOpen(false);
      setSaveName("");
      setSaveDesc("");
      setSaveVisibility("PRIVATE");
      setSaveIsDefault(false);
      toast(t("workshopSavedViews.savedToast"), { tone: "success" });
    } catch (err) {
      toast(translateApiError(err, t), { tone: "danger" });
    } finally {
      setSaving(false);
    }
  };

  const handleUpdateCurrentState = async () => {
    if (!activeView) return;
    setMutating(true);
    try {
      const updated = await updateWorkshopSavedView(session, activeView.viewId, {
        state: onCaptureState(),
      });
      setViews((prev) => prev.map((v) => (v.viewId === updated.viewId ? updated : v)));
      if (directView?.viewId === updated.viewId) setDirectView(updated);
      toast(t("workshopSavedViews.updatedToast"), { tone: "success" });
    } catch (err) {
      toast(translateApiError(err, t), { tone: "danger" });
    } finally {
      setMutating(false);
    }
  };

  const handleToggleDefault = async () => {
    if (!activeView) return;
    setMutating(true);
    const nextDefault = !activeView.isDefault;
    try {
      const updated = await updateWorkshopSavedView(session, activeView.viewId, { isDefault: nextDefault });
      setViews((prev) =>
        prev.map((v) => {
          if (v.viewId === updated.viewId) return updated;
          if (nextDefault && v.ownerId === updated.ownerId) return { ...v, isDefault: false };
          return v;
        }),
      );
      if (directView?.viewId === updated.viewId) setDirectView(updated);
      toast(t("workshopSavedViews.updatedToast"), { tone: "success" });
    } catch (err) {
      toast(translateApiError(err, t), { tone: "danger" });
    } finally {
      setMutating(false);
    }
  };

  const handleRefreshSchema = async () => {
    if (!activeView) return;
    setMutating(true);
    try {
      const updated = await updateWorkshopSavedView(session, activeView.viewId, {
        state: activeView.state ?? {},
      });
      setViews((prev) => prev.map((v) => (v.viewId === updated.viewId ? updated : v)));
      if (directView?.viewId === updated.viewId) setDirectView(updated);
      toast(t("workshopSavedViews.schemaRefreshedToast"), { tone: "success" });
    } catch (err) {
      toast(translateApiError(err, t), { tone: "danger" });
    } finally {
      setMutating(false);
    }
  };

  const handleCopyDeepLink = async () => {
    if (!activeView || typeof window === "undefined") return;
    const url = new URL(window.location.href);
    url.searchParams.set("ontology", ontologyApiName);
    url.searchParams.set("app", appName);
    if (pageId) url.searchParams.set("page", pageId);
    url.searchParams.set("savedView", activeView.viewId);
    try {
      await navigator.clipboard?.writeText(url.toString());
    } catch {
      // Clipboard may be unavailable in headless environments; still surface confirmation.
    }
    toast(t("workshopSavedViews.linkCopiedToast"), { tone: "info" });
  };

  const handleOpenShare = async () => {
    if (!activeView) return;
    setShareVisibility(activeView.visibility);
    setShares(activeView.shares ?? []);
    setShareOpen(true);
    try {
      const fetched = await listWorkshopSavedViewShares(session, activeView.viewId);
      setShares(fetched);
    } catch {
      // Keep optimistic list
    }
  };

  const handleAddShareRow = () => {
    const id = newShareId.trim();
    if (!id) return;
    setShares((prev) => {
      const filtered = prev.filter((s) => !(s.granteeKind === newShareKind && s.granteeId === id));
      return [...filtered, { granteeKind: newShareKind, granteeId: id, role: newShareRole }];
    });
    setNewShareId("");
  };

  const handleSaveShares = async () => {
    if (!activeView) return;
    setSavingShares(true);
    try {
      const saved = await replaceWorkshopSavedViewShares(session, activeView.viewId, shares, shareVisibility);
      setViews((prev) =>
        prev.map((v) =>
          v.viewId === activeView.viewId ? { ...v, visibility: shareVisibility, shares: saved } : v,
        ),
      );
      if (directView?.viewId === activeView.viewId) {
        setDirectView({ ...directView, visibility: shareVisibility, shares: saved });
      }
      setShareOpen(false);
      toast(t("workshopSavedViews.sharesSavedToast"), { tone: "success" });
    } catch (err) {
      toast(translateApiError(err, t), { tone: "danger" });
    } finally {
      setSavingShares(false);
    }
  };

  const handleDeleteCurrent = async () => {
    if (!activeView) return;
    setMutating(true);
    try {
      await deleteWorkshopSavedView(session, activeView.viewId);
      setViews((prev) => prev.filter((v) => v.viewId !== activeView.viewId));
      if (directView?.viewId === activeView.viewId) setDirectView(null);
      setActiveViewId("");
      syncSavedViewUrl("");
      toast(t("workshopSavedViews.deletedToast"), { tone: "info" });
    } catch (err) {
      toast(translateApiError(err, t), { tone: "danger" });
    } finally {
      setMutating(false);
    }
  };

  const canEdit = activeView?.myRole === "OWNER" || activeView?.myRole === "EDITOR";
  const isOwner = activeView?.myRole === "OWNER";
  const hasStaleWarning = Boolean(
    activeView && ((activeView.staleProperties?.length ?? 0) > 0 || activeView.schemaOutdated),
  );

  const visibilityLabel = (vis: WorkshopSavedView["visibility"]) => {
    if (vis === "ORG") return t("workshopSavedViews.visibilityOrg");
    if (vis === "SHARED") return t("workshopSavedViews.visibilityShared");
    return t("workshopSavedViews.visibilityPrivate");
  };

  const selectOptions = useMemo(() => {
    if (directView && !views.some((v) => v.viewId === directView.viewId)) {
      return [directView, ...views];
    }
    return views;
  }, [directView, views]);

  return (
    <div className="flex flex-col gap-2" data-testid="workshop-saved-views-bar">
      <Card>
        <CardBody className="py-2 px-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2 min-w-0 flex-1">
            <span
              className="inline-flex items-center gap-1.5 text-[12px] font-semibold shrink-0"
              style={{ color: "var(--text-secondary)" }}
            >
              <Bookmark size={13} style={{ color: "var(--accent)" }} />
              {t("workshopSavedViews.barLabel")}
            </span>
            <Select
              value={activeViewId}
              onChange={(e) => handleSelectView(e.target.value)}
              className="h-8 text-[12px] min-w-[220px] max-w-[320px]"
              data-testid="saved-view-select"
              disabled={loading}
            >
              <option value="">{t("workshopSavedViews.defaultPlaceholder")}</option>
              {selectOptions.map((v) => (
                <option key={v.viewId} value={v.viewId}>
                  {v.name}
                  {v.isDefault ? ` · ${t("workshopSavedViews.defaultBadge")}` : ""} ({visibilityLabel(v.visibility)})
                </option>
              ))}
            </Select>
            {activeView && (
              <>
                <Badge tone={activeView.visibility === "ORG" ? "green" : activeView.visibility === "SHARED" ? "blue" : "neutral"}>
                  {visibilityLabel(activeView.visibility)}
                </Badge>
                {activeView.isDefault && (
                  <Badge tone="amber">
                    <Star size={10} className="mr-0.5" />
                    {t("workshopSavedViews.defaultBadge")}
                  </Badge>
                )}
              </>
            )}
            <Badge tone="neutral">{t("workshopSavedViews.zeroCacheTag")}</Badge>
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            <Button
              size="xs"
              variant="primary"
              icon={<BookmarkPlus size={12} />}
              onClick={() => setSaveOpen(true)}
              data-testid="saved-view-open-save-btn"
            >
              {t("workshopSavedViews.saveBtn")}
            </Button>
            {activeView && canEdit && (
              <Button
                size="xs"
                icon={<Save size={12} />}
                loading={mutating}
                onClick={() => void handleUpdateCurrentState()}
                data-testid="saved-view-update-btn"
              >
                {t("workshopSavedViews.updateStateBtn")}
              </Button>
            )}
            {activeView && isOwner && (
              <Button
                size="xs"
                icon={<Star size={12} />}
                loading={mutating}
                onClick={() => void handleToggleDefault()}
                data-testid="saved-view-default-btn"
              >
                {activeView.isDefault
                  ? t("workshopSavedViews.unsetDefaultBtn")
                  : t("workshopSavedViews.setDefaultBtn")}
              </Button>
            )}
            {activeView && (
              <Button
                size="xs"
                icon={<Link2 size={12} />}
                onClick={() => void handleCopyDeepLink()}
                data-testid="saved-view-copy-link-btn"
              >
                {t("workshopSavedViews.copyLinkBtn")}
              </Button>
            )}
            {activeView && isOwner && (
              <Button
                size="xs"
                icon={<Share2 size={12} />}
                onClick={() => void handleOpenShare()}
                data-testid="saved-view-share-btn"
              >
                {t("workshopSavedViews.shareBtn")}
              </Button>
            )}
            {activeView && isOwner && (
              <Button
                size="xs"
                variant="danger"
                icon={<Trash2 size={12} />}
                loading={mutating}
                onClick={() => void handleDeleteCurrent()}
                data-testid="saved-view-delete-btn"
              >
                {t("workshopSavedViews.deleteBtn")}
              </Button>
            )}
          </div>
        </CardBody>
      </Card>

      {hasStaleWarning && activeView && (
        <div data-testid="saved-view-stale-banner">
          <Callout
            tone="warning"
            title={t("workshopSavedViews.staleBannerTitle")}
            action={
              canEdit ? (
                <Button
                  size="xs"
                  variant="primary"
                  icon={<RefreshCw size={12} />}
                  loading={mutating}
                  onClick={() => void handleRefreshSchema()}
                  data-testid="saved-view-refresh-schema-btn"
                >
                  {t("workshopSavedViews.refreshSchemaBtn")}
                </Button>
              ) : undefined
            }
          >
            {(activeView.staleProperties?.length ?? 0) > 0
              ? t("workshopSavedViews.staleBannerDesc", { props: activeView.staleProperties!.join(", ") })
              : t("workshopSavedViews.schemaOutdatedDesc", {
                  saved: activeView.ontologyVersion,
                  current: activeView.currentOntologyVersion ?? activeView.ontologyVersion,
                })}
          </Callout>
        </div>
      )}

      {/* Save Declarative View Drawer */}
      <Drawer
        open={saveOpen}
        onClose={() => setSaveOpen(false)}
        title={t("workshopSavedViews.saveModalTitle")}
        width={460}
      >
        <div className="flex flex-col gap-3.5" data-testid="saved-view-save-drawer">
          <Callout tone="info">{t("workshopSavedViews.saveModalHint")}</Callout>
          <div>
            <FieldLabel required>{t("workshopSavedViews.fieldName")}</FieldLabel>
            <Input
              className="w-full"
              value={saveName}
              onChange={(e) => setSaveName(e.target.value)}
              placeholder={t("workshopSavedViews.fieldNamePlaceholder")}
              data-testid="saved-view-name-input"
            />
          </div>
          <div>
            <FieldLabel>{t("workshopSavedViews.fieldDescription")}</FieldLabel>
            <Textarea
              className="w-full"
              rows={2}
              value={saveDesc}
              onChange={(e) => setSaveDesc(e.target.value)}
              placeholder={t("workshopSavedViews.fieldDescriptionPlaceholder")}
            />
          </div>
          <div>
            <FieldLabel>{t("workshopSavedViews.fieldVisibility")}</FieldLabel>
            <Select
              className="w-full"
              value={saveVisibility}
              onChange={(e) => setSaveVisibility(e.target.value as "PRIVATE" | "SHARED" | "ORG")}
              data-testid="saved-view-visibility-select"
            >
              <option value="PRIVATE">{t("workshopSavedViews.visibilityPrivate")}</option>
              <option value="SHARED">{t("workshopSavedViews.visibilityShared")}</option>
              <option value="ORG">{t("workshopSavedViews.visibilityOrg")}</option>
            </Select>
          </div>
          <label className="inline-flex items-center gap-2 text-[12.5px] cursor-pointer">
            <Switch checked={saveIsDefault} onChange={setSaveIsDefault} />
            <span style={{ color: "var(--text-primary)" }}>{t("workshopSavedViews.fieldIsDefault")}</span>
          </label>
          <div className="flex items-center justify-end gap-2 pt-2">
            <Button size="sm" onClick={() => setSaveOpen(false)}>
              {t("workshopSavedViews.cancelBtn")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              loading={saving}
              disabled={!saveName.trim()}
              onClick={() => void handleSaveNew()}
              data-testid="saved-view-save-submit-btn"
            >
              {t("workshopSavedViews.saveSubmitBtn")}
            </Button>
          </div>
        </div>
      </Drawer>

      {/* Share ACL Drawer */}
      <Drawer
        open={shareOpen}
        onClose={() => setShareOpen(false)}
        title={t("workshopSavedViews.shareModalTitle")}
        width={480}
      >
        <div className="flex flex-col gap-3.5" data-testid="saved-view-share-drawer">
          <div>
            <FieldLabel>{t("workshopSavedViews.fieldVisibility")}</FieldLabel>
            <Select
              className="w-full"
              value={shareVisibility}
              onChange={(e) => setShareVisibility(e.target.value as "PRIVATE" | "SHARED" | "ORG")}
            >
              <option value="PRIVATE">{t("workshopSavedViews.visibilityPrivate")}</option>
              <option value="SHARED">{t("workshopSavedViews.visibilityShared")}</option>
              <option value="ORG">{t("workshopSavedViews.visibilityOrg")}</option>
            </Select>
          </div>

          <div className="grid grid-cols-12 gap-2 items-end">
            <div className="col-span-3">
              <Select
                className="w-full"
                value={newShareKind}
                onChange={(e) => setNewShareKind(e.target.value as "USER" | "GROUP")}
              >
                <option value="GROUP">{t("workshopSavedViews.shareKindGroup")}</option>
                <option value="USER">{t("workshopSavedViews.shareKindUser")}</option>
              </Select>
            </div>
            <div className="col-span-5">
              <Input
                className="w-full"
                value={newShareId}
                onChange={(e) => setNewShareId(e.target.value)}
                placeholder={t("workshopSavedViews.sharePrincipalPlaceholder")}
                data-testid="saved-view-share-grantee-input"
              />
            </div>
            <div className="col-span-4">
              <Select
                className="w-full"
                value={newShareRole}
                onChange={(e) => setNewShareRole(e.target.value as "VIEWER" | "EDITOR")}
              >
                <option value="VIEWER">{t("workshopSavedViews.shareRoleViewer")}</option>
                <option value="EDITOR">{t("workshopSavedViews.shareRoleEditor")}</option>
              </Select>
            </div>
          </div>

          <Button size="xs" icon={<Users size={12} />} onClick={handleAddShareRow} disabled={!newShareId.trim()}>
            {t("workshopSavedViews.addShareBtn")}
          </Button>

          {shares.length === 0 ? (
            <div className="text-[12px] py-2" style={{ color: "var(--text-muted)" }}>
              {t("workshopSavedViews.emptyShares")}
            </div>
          ) : (
            <div className="flex flex-col gap-1.5">
              {shares.map((sh) => (
                <div
                  key={`${sh.granteeKind}:${sh.granteeId}`}
                  className="flex items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 text-[12px]"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                >
                  <div className="flex items-center gap-2 min-w-0">
                    <Badge tone="neutral">
                      {sh.granteeKind === "GROUP"
                        ? t("workshopSavedViews.shareKindGroup")
                        : t("workshopSavedViews.shareKindUser")}
                    </Badge>
                    <span className="font-mono-num truncate" style={{ color: "var(--text-primary)" }}>
                      {sh.granteeId}
                    </span>
                    <Badge tone={sh.role === "EDITOR" ? "blue" : "neutral"}>
                      {sh.role === "EDITOR"
                        ? t("workshopSavedViews.shareRoleEditor")
                        : t("workshopSavedViews.shareRoleViewer")}
                    </Badge>
                  </div>
                  <Button
                    size="xs"
                    variant="ghost"
                    onClick={() =>
                      setShares((prev) =>
                        prev.filter((x) => !(x.granteeKind === sh.granteeKind && x.granteeId === sh.granteeId)),
                      )
                    }
                  >
                    {t("workshopSavedViews.removeShareBtn")}
                  </Button>
                </div>
              ))}
            </div>
          )}

          <div className="flex items-center justify-end gap-2 pt-2">
            <Button size="sm" onClick={() => setShareOpen(false)}>
              {t("workshopSavedViews.cancelBtn")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              loading={savingShares}
              onClick={() => void handleSaveShares()}
              data-testid="saved-view-share-submit-btn"
            >
              {t("workshopSavedViews.shareSaveBtn")}
            </Button>
          </div>
        </div>
      </Drawer>
    </div>
  );
}

// ============================================================================
// 2. Workshop Parameterized Embedded Quiver Card Widget (VW015)
// ============================================================================

export interface WorkshopQuiverCardWidgetProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  variables: Record<string, unknown>;
  objectSets: Record<string, ObjectSetState>;
  refreshTick: number;
  onChartClick: (groupKey: string, value: number) => void;
}

interface ResolvedQuiverCardSpec {
  cardKind: "aggregate_chart" | "metric" | "timeseries_formula";
  objectType: string;
  interfaceType?: string;
  chartType: "bar" | "line" | "area" | "pie" | "donut";
  groupBy: string;
  metricOp: string;
  metricField?: string;
  unit?: string;
  boardName?: string;
  formulaSeries?: TimeSeriesFormulaRef[];
  formulaSteps?: TimeSeriesFormulaStep[];
  timeseriesProperty?: string;
}

function asString(v: unknown): string {
  return typeof v === "string" ? v.trim() : "";
}

function resolveCardFromBoard(
  board: QuiverBoard | null,
  cfg: WorkshopQuiverCardConfig | undefined,
  fallbackObjectType: string,
  fallbackInterfaceType?: string,
): ResolvedQuiverCardSpec {
  const cards = board?.cards ?? [];
  const picked =
    (cfg?.cardId ? cards.find((c) => asString(c.id) === cfg.cardId || asString(c.cardId) === cfg.cardId) : undefined) ??
    cards[0];

  const rawKind = asString(cfg?.cardKind) || asString(picked?.kind) || asString(picked?.cardKind) || "aggregate_chart";
  const cardKind: ResolvedQuiverCardSpec["cardKind"] =
    rawKind === "metric"
      ? "metric"
      : rawKind === "timeseries_formula" || rawKind === "formula"
        ? "timeseries_formula"
        : "aggregate_chart";

  const objectType = asString(cfg?.objectType) || asString(picked?.objectType) || fallbackObjectType;
  const interfaceType = asString(cfg?.interfaceType) || asString(picked?.interfaceType) || fallbackInterfaceType || undefined;
  const rawChartType = asString(cfg?.chartType) || asString(picked?.chartType) || "bar";
  const chartType: ResolvedQuiverCardSpec["chartType"] =
    rawChartType === "line" || rawChartType === "area" || rawChartType === "pie" || rawChartType === "donut"
      ? rawChartType
      : "bar";
  const groupBy = asString(cfg?.groupBy) || asString(picked?.groupBy);
  const metricOp = asString(cfg?.metricOp) || asString(picked?.metricOp) || "count";
  const metricField = asString(cfg?.metricField) || asString(picked?.metricField) || undefined;
  const unit = asString(cfg?.unit) || asString(picked?.unit) || undefined;
  const timeseriesProperty = asString(picked?.property) || asString(picked?.timeseriesProperty) || undefined;

  const formulaSeries = Array.isArray(picked?.series) ? (picked.series as TimeSeriesFormulaRef[]) : undefined;
  const formulaSteps = Array.isArray(picked?.steps) ? (picked.steps as TimeSeriesFormulaStep[]) : undefined;

  return {
    cardKind,
    objectType,
    interfaceType,
    chartType,
    groupBy,
    metricOp,
    metricField,
    unit,
    boardName: board?.name,
    formulaSeries,
    formulaSteps,
    timeseriesProperty,
  };
}

export function WorkshopQuiverCardWidget({
  ontology,
  session,
  widget,
  title,
  variables,
  objectSets,
  refreshTick,
  onChartClick,
}: WorkshopQuiverCardWidgetProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const cfg = widget.quiverCard;
  const clickable = (widget.events?.onChartClick?.length ?? 0) > 0;

  const [board, setBoard] = useState<QuiverBoard | null>(null);
  const [loadingBoard, setLoadingBoard] = useState(Boolean(cfg?.boardId));
  const [loadingData, setLoadingData] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [buckets, setBuckets] = useState<Array<{ rawKey: string; label: string; value: number }>>([]);
  const [metricValue, setMetricValue] = useState<number | null>(null);
  const [formulaPoints, setFormulaPoints] = useState<Array<{ ts: string; label: string; value: number }>>([]);

  // Fetch persisted Quiver board definition when boardId is configured.
  useEffect(() => {
    const bid = cfg?.boardId?.trim();
    if (!bid) {
      setBoard(null);
      setLoadingBoard(false);
      return;
    }
    let cancelled = false;
    setLoadingBoard(true);
    setError(null);
    getQuiverBoard(session, bid)
      .then((b) => {
        if (!cancelled) setBoard(b);
      })
      .catch((err) => {
        if (!cancelled) setError(translateApiError(err, t));
      })
      .finally(() => {
        if (!cancelled) setLoadingBoard(false);
      });
    return () => {
      cancelled = true;
    };
  }, [cfg?.boardId, session.ontology, session.branch, session.token]);

  const inputSet = widget.inputVariable ? objectSets[widget.inputVariable] : undefined;
  const resolved = useMemo(
    () =>
      resolveCardFromBoard(
        board,
        cfg,
        widget.objectType || inputSet?.objectType || "",
        inputSet?.interfaceType,
      ),
    [board, cfg, widget.objectType, inputSet?.objectType, inputSet?.interfaceType],
  );

  // Resolve parameterBindings against live Workshop variables & objectSets.
  const boundSummary = useMemo(() => {
    const scalarFilters: Record<string, string> = {};
    const inheritedFilters: Record<string, string> = { ...(inputSet?.filters ?? {}) };
    let narrowTo = inputSet?.narrowToObjectType || "";
    const boundBadges: Array<{ param: string; value: string }> = [];
    let selectedPk = "";

    for (const [paramKey, varRef] of Object.entries(cfg?.parameterBindings ?? {})) {
      const cleanRef = varRef.trim();
      if (!cleanRef) continue;
      if (objectSets[cleanRef]) {
        const os = objectSets[cleanRef];
        for (const [fk, fv] of Object.entries(os.filters ?? {})) {
          if (fv && fv.trim()) inheritedFilters[fk] = fv.trim();
        }
        if (os.narrowToObjectType) narrowTo = os.narrowToObjectType;
        boundBadges.push({ param: paramKey, value: cleanRef });
        continue;
      }
      const parts = cleanRef.split(".");
      const rootVal = variables[parts[0]];
      if (rootVal && typeof rootVal === "object" && "pk" in (rootVal as Record<string, unknown>)) {
        const obj = rootVal as ObjectView;
        const val = !parts[1] || parts[1] === "pk" ? obj.pk : String(obj.properties?.[parts[1]] ?? "");
        if (!selectedPk) selectedPk = obj.pk;
        if (val) {
          scalarFilters[paramKey] = val;
          boundBadges.push({ param: paramKey, value: val });
        }
      } else if (rootVal !== undefined && rootVal !== null && String(rootVal).trim() !== "") {
        const strVal = String(rootVal).trim();
        scalarFilters[paramKey] = strVal;
        boundBadges.push({ param: paramKey, value: strVal });
      }
    }
    return { scalarFilters, inheritedFilters, narrowTo, boundBadges, selectedPk };
  }, [cfg?.parameterBindings, inputSet?.filters, inputSet?.narrowToObjectType, objectSets, variables]);

  const propsMap = useMemo(() => {
    if (resolved.interfaceType && ontology.interfaceTypes?.[resolved.interfaceType]) {
      return ontology.interfaceTypes[resolved.interfaceType].properties ?? {};
    }
    return ontology.objectTypes?.[resolved.objectType]?.properties ?? {};
  }, [ontology, resolved.interfaceType, resolved.objectType]);

  const effectiveWhere = useMemo(() => {
    const clauses: Record<string, unknown>[] = [];
    const combined: Record<string, string> = { ...boundSummary.inheritedFilters, ...boundSummary.scalarFilters };
    for (const [field, value] of Object.entries(combined)) {
      if (!value.trim() || !propsMap[field]) continue;
      const prop = propsMap[field];
      const base = prop?.type?.base;
      if (base === "integer" || base === "long" || base === "double" || base === "decimal") {
        const num = Number(value);
        if (Number.isFinite(num)) {
          clauses.push({ eq: { field, value: num } });
        }
        continue;
      }
      if (base === "boolean") {
        clauses.push({ eq: { field, value: value.trim().toLowerCase() === "true" } });
        continue;
      }
      const hasEnum = Boolean(
        prop?.constraints?.enum?.length ||
          (prop?.valueType && ontology.valueTypes?.[prop.valueType]?.constraints?.enum?.length),
      );
      clauses.push(hasEnum || field in boundSummary.scalarFilters ? { eq: { field, value } } : { contains: { field, value } });
    }
    if (inputSet?.extraWhere && Object.keys(inputSet.extraWhere).length > 0) {
      clauses.push(inputSet.extraWhere);
    }
    return clauses.length > 1 ? { and: clauses } : clauses[0];
  }, [boundSummary.inheritedFilters, boundSummary.scalarFilters, inputSet?.extraWhere, ontology.valueTypes, propsMap]);

  const querySignature = useMemo(
    () =>
      JSON.stringify({
        resolved,
        effectiveWhere,
        narrowTo: boundSummary.narrowTo,
        selectedPk: boundSummary.selectedPk,
        ontology: session.ontology,
        branch: session.branch,
        scenarioId: session.scenarioId,
        refreshTick,
      }),
    [resolved, effectiveWhere, boundSummary.narrowTo, boundSummary.selectedPk, session.ontology, session.branch, session.scenarioId, refreshTick],
  );

  useEffect(() => {
    if (loadingBoard) return;
    let cancelled = false;

    const run = async () => {
      setLoadingData(true);
      setError(null);
      try {
        if (resolved.cardKind === "timeseries_formula") {
          const baseSeries: TimeSeriesFormulaRef[] =
            resolved.formulaSeries && resolved.formulaSeries.length > 0
              ? resolved.formulaSeries.map((s) => ({
                  ...s,
                  pk: s.pk.startsWith("{{") && boundSummary.selectedPk ? boundSummary.selectedPk : s.pk,
                }))
              : resolved.objectType && boundSummary.selectedPk && resolved.timeseriesProperty
                ? [
                    {
                      alias: "s1",
                      objectType: resolved.objectType,
                      pk: boundSummary.selectedPk,
                      property: resolved.timeseriesProperty,
                    },
                  ]
                : [];
          if (baseSeries.length === 0) {
            setFormulaPoints([]);
            return;
          }
          const steps: TimeSeriesFormulaStep[] =
            resolved.formulaSteps && resolved.formulaSteps.length > 0
              ? resolved.formulaSteps
              : [{ output: "out", op: "rollingMean", input: baseSeries[0].alias, window: 3 }];
          const res = await evaluateTimeSeriesFormula(session, { series: baseSeries, steps, limit: 200 });
          if (cancelled) return;
          const targetSeries = res.series[res.series.length - 1] ?? res.series[0];
          setFormulaPoints(
            (targetSeries?.points ?? []).map((pt) => ({
              ts: pt.ts,
              label: pt.ts.slice(0, 16).replace("T", " "),
              value: Number(pt.value.toFixed(2)),
            })),
          );
          return;
        }

        const isIface = Boolean(resolved.interfaceType && ontology.interfaceTypes?.[resolved.interfaceType]);
        if (!isIface && (!resolved.objectType || !ontology.objectTypes?.[resolved.objectType])) {
          setBuckets([]);
          setMetricValue(null);
          return;
        }

        const metricDef = [
          {
            name: "value",
            op: resolved.metricOp || "count",
            ...(resolved.metricOp === "count" ? {} : { field: resolved.metricField }),
          },
        ];

        const buildAst = () => {
          let ast: Record<string, unknown> = isIface
            ? { base: { interfaceType: resolved.interfaceType } }
            : { base: { objectType: resolved.objectType } };
          if (effectiveWhere) ast = { filter: { from: ast, where: effectiveWhere } };
          if (isIface && boundSummary.narrowTo) ast = { narrowTo: { from: ast, objectType: boundSummary.narrowTo } };
          return ast;
        };

        if (resolved.cardKind === "metric") {
          const res = isIface
            ? await aggregateObjectSet(session, { objectSet: buildAst(), metrics: metricDef })
            : await aggregateObjects(session, resolved.objectType, { where: effectiveWhere, metrics: metricDef });
          if (cancelled) return;
          const rawVal = res.groups?.[0]?.metrics?.value;
          setMetricValue(rawVal == null ? (resolved.metricOp === "count" ? 0 : null) : Number(rawVal));
          setBuckets([]);
          return;
        }

        // aggregate_chart
        const groupProp = resolved.groupBy ? propsMap[resolved.groupBy] : undefined;
        const aggReq = {
          ...(resolved.groupBy ? { groupBy: [resolved.groupBy] } : {}),
          metrics: metricDef,
          limit: 12,
        };
        const res = isIface
          ? await aggregateObjectSet(session, { objectSet: buildAst(), ...aggReq })
          : await aggregateObjects(session, resolved.objectType, { where: effectiveWhere, ...aggReq });
        if (cancelled) return;
        const rows = (res.groups ?? []).map((g) => {
          const gMap = g.group ?? {};
          const rawVal = resolved.groupBy ? gMap[resolved.groupBy] : Object.values(gMap)[0];
          const rawKey = rawVal === null || rawVal === undefined || rawVal === "" ? "" : String(rawVal);
          const enumRes = rawKey && groupProp ? resolveEnumLabel(rawKey, groupProp, ontology, locale) : null;
          const label = enumRes?.isLocalized ? enumRes.label : rawKey || "—";
          const num = Number(g.metrics?.value ?? Object.values(g.metrics ?? {})[0] ?? 0);
          return {
            rawKey,
            label,
            value: Number.isFinite(num) ? Number(num.toFixed(2)) : 0,
          };
        });
        rows.sort((a, b) => b.value - a.value);
        setBuckets(rows);
      } catch (err) {
        if (!cancelled) setError(translateApiError(err, t));
      } finally {
        if (!cancelled) setLoadingData(false);
      }
    };

    void run();
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [loadingBoard, querySignature]);

  const tooltipStyle = {
    background: "var(--bg-elevated, var(--bg-surface))",
    border: "1px solid var(--border-subtle)",
    borderRadius: 8,
    fontSize: 12,
    color: "var(--text-primary)",
  };

  return (
    <Card className="h-full" data-testid="workshop-quiver-card" data-widget-id={widget.id}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5 min-w-0">
            <BarChart3 size={14} style={{ color: "var(--accent)" }} />
            <span className="truncate">{title}</span>
          </span>
        }
        action={
          <div className="flex flex-wrap items-center gap-1.5">
            <Badge tone="ai">
              {resolved.boardName
                ? `${t("workshopQuiverCard.boardSourceBadge")}: ${resolved.boardName}`
                : t("workshopQuiverCard.inlineCardBadge")}
            </Badge>
            {session.branch && session.branch !== "main" && (
              <Badge tone="blue" mono>
                {t("workshopQuiverCard.branchBadge")}: {session.branch}
              </Badge>
            )}
            {session.scenarioId && (
              <Badge tone="amber" mono>
                {t("workshopQuiverCard.scenarioBadge")}: {session.scenarioId}
              </Badge>
            )}
          </div>
        }
      />
      <CardBody className="flex flex-col gap-3">
        {boundSummary.boundBadges.length > 0 && (
          <div className="flex flex-wrap items-center gap-1.5 text-[11px]" data-testid={`quiver-card-params-${widget.id}`}>
            <span style={{ color: "var(--text-muted)" }}>{t("workshopQuiverCard.boundParamsLabel")}:</span>
            {boundSummary.boundBadges.map((b) => (
              <Badge key={`${b.param}:${b.value}`} tone="neutral" mono>
                {b.param}={b.value}
              </Badge>
            ))}
          </div>
        )}

        {error && <Callout tone="danger">{error}</Callout>}

        {loadingBoard || loadingData ? (
          <div className="py-10 text-center">
            <Spinner label={t("workshopQuiverCard.loadingBoard")} />
          </div>
        ) : resolved.cardKind === "metric" ? (
          <div className="py-6 flex flex-col items-center justify-center gap-1" data-testid={`quiver-card-metric-${widget.id}`}>
            <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("workshopQuiverCard.metricLabel")} · {resolved.metricOp.toUpperCase()}
              {resolved.metricField ? `(${resolveLabel(propsMap[resolved.metricField], locale, resolved.metricField)})` : ""}
            </span>
            <div className="text-[32px] font-bold font-mono-num" style={{ color: "var(--text-primary)" }}>
              {metricValue === null ? "—" : metricValue.toLocaleString(undefined, { maximumFractionDigits: 2 })}
              {resolved.unit && (
                <span className="text-[14px] font-normal ml-1.5" style={{ color: "var(--text-muted)" }}>
                  {resolved.unit}
                </span>
              )}
            </div>
          </div>
        ) : resolved.cardKind === "timeseries_formula" ? (
          formulaPoints.length === 0 ? (
            <EmptyState title={t("workshopQuiverCard.emptyData")} />
          ) : (
            <div className="h-[220px] w-full">
              <ResponsiveContainer width="100%" height="100%">
                <LineChart data={formulaPoints}>
                  <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                  <XAxis dataKey="label" tick={{ fontSize: 11, fill: "var(--text-muted)" }} />
                  <YAxis tick={{ fontSize: 11, fill: "var(--text-muted)" }} />
                  <Tooltip contentStyle={tooltipStyle} />
                  <Line type="monotone" dataKey="value" stroke="var(--accent)" strokeWidth={2} dot={{ r: 2 }} />
                </LineChart>
              </ResponsiveContainer>
            </div>
          )
        ) : buckets.length === 0 ? (
          <EmptyState title={t("workshopQuiverCard.emptyData")} />
        ) : (
          <>
            <div className="h-[220px] w-full">
              <ResponsiveContainer width="100%" height="100%">
                {resolved.chartType === "pie" || resolved.chartType === "donut" ? (
                  <PieChart>
                    <Pie
                      data={buckets}
                      dataKey="value"
                      nameKey="label"
                      cx="50%"
                      cy="50%"
                      innerRadius={resolved.chartType === "donut" ? 45 : 0}
                      outerRadius={78}
                      onClick={(entry) => {
                        const rec = entry as unknown as {
                          rawKey?: string;
                          value?: number;
                          payload?: { rawKey?: string; value?: number };
                        };
                        const rk = rec?.rawKey ?? rec?.payload?.rawKey;
                        const val = rec?.value ?? rec?.payload?.value ?? 0;
                        if (rk !== undefined) onChartClick(String(rk), Number(val));
                      }}
                    >
                      {buckets.map((entry, idx) => (
                        <Cell
                          key={entry.rawKey || idx}
                          fill={QUIVER_CARD_PALETTE[idx % QUIVER_CARD_PALETTE.length]}
                          cursor={clickable ? "pointer" : "default"}
                        />
                      ))}
                    </Pie>
                    <Tooltip contentStyle={tooltipStyle} />
                  </PieChart>
                ) : resolved.chartType === "line" ? (
                  <LineChart
                    data={buckets}
                    onClick={(st) => {
                      const payload = (st as { activePayload?: Array<{ payload?: { rawKey: string; value: number } }> })
                        ?.activePayload?.[0]?.payload;
                      if (payload) onChartClick(payload.rawKey, payload.value);
                    }}
                  >
                    <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                    <XAxis dataKey="label" tick={{ fontSize: 11, fill: "var(--text-muted)" }} />
                    <YAxis tick={{ fontSize: 11, fill: "var(--text-muted)" }} />
                    <Tooltip contentStyle={tooltipStyle} />
                    <Line type="monotone" dataKey="value" stroke="var(--accent)" strokeWidth={2} />
                  </LineChart>
                ) : resolved.chartType === "area" ? (
                  <AreaChart
                    data={buckets}
                    onClick={(st) => {
                      const payload = (st as { activePayload?: Array<{ payload?: { rawKey: string; value: number } }> })
                        ?.activePayload?.[0]?.payload;
                      if (payload) onChartClick(payload.rawKey, payload.value);
                    }}
                  >
                    <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                    <XAxis dataKey="label" tick={{ fontSize: 11, fill: "var(--text-muted)" }} />
                    <YAxis tick={{ fontSize: 11, fill: "var(--text-muted)" }} />
                    <Tooltip contentStyle={tooltipStyle} />
                    <Area type="monotone" dataKey="value" stroke="var(--accent)" fill="var(--accent-soft)" />
                  </AreaChart>
                ) : (
                  <BarChart data={buckets}>
                    <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                    <XAxis dataKey="label" tick={{ fontSize: 11, fill: "var(--text-muted)" }} />
                    <YAxis tick={{ fontSize: 11, fill: "var(--text-muted)" }} />
                    <Tooltip contentStyle={tooltipStyle} />
                    <Bar
                      dataKey="value"
                      radius={[4, 4, 0, 0]}
                      onClick={(entry) => {
                        const p = (entry as unknown as { payload?: { rawKey: string; value: number } })?.payload;
                        if (p) onChartClick(p.rawKey, p.value);
                      }}
                    >
                      {buckets.map((entry, idx) => (
                        <Cell
                          key={entry.rawKey || idx}
                          fill={QUIVER_CARD_PALETTE[idx % QUIVER_CARD_PALETTE.length]}
                          cursor={clickable ? "pointer" : "default"}
                        />
                      ))}
                    </Bar>
                  </BarChart>
                )}
              </ResponsiveContainer>
            </div>

            {/* Interactive bucket chips: legible legend + deterministic click target for onChartClick */}
            <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
              <div className="flex flex-wrap items-center gap-1.5">
                {buckets.slice(0, 8).map((b, idx) => (
                  <button
                    key={b.rawKey || idx}
                    type="button"
                    data-testid={`quiver-card-bucket-${b.rawKey || idx}`}
                    onClick={() => onChartClick(b.rawKey, b.value)}
                    className="inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 text-[11px] transition-colors cursor-pointer"
                    style={{
                      borderColor: "var(--border-subtle)",
                      background: "var(--bg-subtle)",
                      color: "var(--text-primary)",
                    }}
                  >
                    <span
                      className="inline-block h-2 w-2 rounded-full"
                      style={{ background: QUIVER_CARD_PALETTE[idx % QUIVER_CARD_PALETTE.length] }}
                    />
                    <span>{b.label}</span>
                    <span className="font-mono-num" style={{ color: "var(--text-muted)" }}>
                      {b.value}
                      {resolved.unit ? ` ${resolved.unit}` : ""}
                    </span>
                  </button>
                ))}
              </div>
              {clickable && (
                <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                  {t("workshopQuiverCard.clickToFilterHint")}
                </span>
              )}
            </div>
          </>
        )}
      </CardBody>
    </Card>
  );
}
