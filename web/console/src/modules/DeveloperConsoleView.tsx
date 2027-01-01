import {
  AlertTriangle,
  CheckCircle2,
  Code2,
  Copy,
  Download,
  GitBranch,
  History,
  KeyRound,
  Layers,
  Package,
  Plus,
  RefreshCw,
  Save,
  Sparkles,
  Terminal,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createSDKApp,
  deleteSDKApp,
  downloadGeneratedSDKBlob,
  listBranches,
  listSDKAppReleases,
  listSDKApps,
  previewGeneratedSDK,
  publishSDKAppRelease,
  updateSDKApp,
  type SessionConfig,
} from "../api";
import { ProtocolPlaygroundPanel } from "../components/ProtocolPlaygroundPanel";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  FieldLabel,
  Input,
  Select,
  Spinner,
  useToast,
} from "../design-system";
import type {
  BranchRecord,
  CompiledOntology,
  GeneratedSDKPreview,
  SDKApplication,
  SDKApplicationInput,
  SDKApplicationRelease,
  SDKLanguage,
} from "../types";

interface DeveloperConsoleViewProps {
  session: SessionConfig;
  ontology: CompiledOntology | null;
}

type DevTab = "apps" | "code" | "releases" | "playground";

const SDK_LANGS: Array<{ id: SDKLanguage; labelKey: string }> = [
  { id: "react", labelKey: "developer.lang_react" },
  { id: "react-package", labelKey: "developer.lang_reactPackage" },
  { id: "ts", labelKey: "developer.lang_ts" },
  { id: "python", labelKey: "developer.lang_python" },
  { id: "java", labelKey: "developer.lang_java" },
  { id: "go", labelKey: "developer.lang_go" },
];

function triggerDownload(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function emptyDraft(): SDKApplicationInput {
  return {
    apiName: "",
    displayName: "",
    description: "",
    oauthClientId: "",
    objectTypes: [],
    interfaces: [],
    linkTypes: [],
    actionTypes: [],
    functionTypes: [],
    agentTypes: [],
    includeMediaSets: false,
    latestSdkVersion: "0.1.0",
  };
}

function appToDraft(app: SDKApplication): SDKApplicationInput {
  return {
    apiName: app.apiName,
    displayName: app.displayName,
    description: app.description ?? "",
    oauthClientId: app.oauthClientId ?? "",
    objectTypes: [...(app.objectTypes ?? [])],
    interfaces: [...(app.interfaces ?? [])],
    linkTypes: [...(app.linkTypes ?? [])],
    actionTypes: [...(app.actionTypes ?? [])],
    functionTypes: [...(app.functionTypes ?? [])],
    agentTypes: [...(app.agentTypes ?? [])],
    includeMediaSets: Boolean(app.includeMediaSets),
    latestSdkVersion: app.latestSdkVersion || "0.1.0",
  };
}

function bumpPatchSemVer(v: string): string {
  const m = v.trim().match(/^(\d+)\.(\d+)\.(\d+)/);
  if (!m) return "1.0.0";
  return `${m[1]}.${m[2]}.${Number(m[3]) + 1}`;
}

export function DeveloperConsoleView({ session, ontology }: DeveloperConsoleViewProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [tab, setTab] = useState<DevTab>("apps");
  const [branches, setBranches] = useState<BranchRecord[]>([]);
  const [sdkBranch, setSdkBranch] = useState<string>("main");
  const [apps, setApps] = useState<SDKApplication[]>([]);
  const [loadingApps, setLoadingApps] = useState(false);
  const [selectedId, setSelectedId] = useState<string>("");
  const [creating, setCreating] = useState(false);
  const [draft, setDraft] = useState<SDKApplicationInput>(emptyDraft());
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);

  // Code preview state
  const [lang, setLang] = useState<SDKLanguage>("react");
  const [preview, setPreview] = useState<GeneratedSDKPreview | null>(null);
  const [loadingPreview, setLoadingPreview] = useState(false);
  const [downloading, setDownloading] = useState(false);

  // Releases state
  const [releases, setReleases] = useState<SDKApplicationRelease[]>([]);
  const [loadingReleases, setLoadingReleases] = useState(false);
  const [releaseVersion, setReleaseVersion] = useState("1.0.0");
  const [releaseNotes, setReleaseNotes] = useState("");
  const [publishingRelease, setPublishingRelease] = useState(false);

  const selectedApp = useMemo(
    () => apps.find((a) => a.id === selectedId) ?? null,
    [apps, selectedId],
  );

  const availableAssets = useMemo(() => {
    const sortKeys = (m?: Record<string, unknown>) => Object.keys(m ?? {}).sort();
    return {
      objectTypes: sortKeys(ontology?.objectTypes),
      interfaces: sortKeys(ontology?.interfaceTypes),
      linkTypes: sortKeys(ontology?.linkTypes),
      actionTypes: sortKeys(ontology?.actionTypes),
      functionTypes: sortKeys(ontology?.functionTypes),
      agentTypes: sortKeys(ontology?.agentTypes),
    };
  }, [ontology]);

  const isDraftBranch = sdkBranch !== "" && sdkBranch !== "main";

  const loadBranchesList = useCallback(async () => {
    if (!session.ontology) return;
    try {
      const list = await listBranches(session);
      setBranches(list.filter((b) => b.status === "OPEN"));
    } catch {
      setBranches([]);
    }
  }, [session]);

  useEffect(() => {
    void loadBranchesList();
  }, [loadBranchesList]);

  const loadApps = useCallback(async () => {
    if (!session.ontology) return;
    setLoadingApps(true);
    try {
      const list = await listSDKApps(session, isDraftBranch ? sdkBranch : undefined);
      setApps(list);
      setSelectedId((prev) => {
        if (prev && list.some((a) => a.id === prev)) return prev;
        return list[0]?.id ?? "";
      });
    } catch {
      setApps([]);
    } finally {
      setLoadingApps(false);
    }
  }, [session, sdkBranch, isDraftBranch]);

  useEffect(() => {
    void loadApps();
  }, [loadApps]);

  useEffect(() => {
    if (creating) return;
    if (selectedApp) {
      setDraft(appToDraft(selectedApp));
      setReleaseVersion(bumpPatchSemVer(selectedApp.latestSdkVersion || "0.1.0"));
    } else {
      setDraft(emptyDraft());
    }
  }, [selectedApp, creating]);

  const loadPreview = useCallback(async (appId: string, targetLang: SDKLanguage, targetBranch: string) => {
    if (!appId) {
      setPreview(null);
      return;
    }
    setLoadingPreview(true);
    try {
      const res = await previewGeneratedSDK(session, appId, {
        lang: targetLang,
        branch: targetBranch && targetBranch !== "main" ? targetBranch : undefined,
      });
      setPreview(res);
    } catch (e) {
      setPreview(null);
      toast(t("developer.previewTitle"), { tone: "danger", detail: (e as Error).message });
    } finally {
      setLoadingPreview(false);
    }
  }, [session, toast, t]);

  useEffect(() => {
    if (tab === "code" && selectedId) {
      void loadPreview(selectedId, lang, sdkBranch);
    }
  }, [tab, selectedId, lang, sdkBranch, loadPreview]);

  const loadReleases = useCallback(async (appId: string) => {
    if (!appId) {
      setReleases([]);
      return;
    }
    setLoadingReleases(true);
    try {
      const list = await listSDKAppReleases(session, appId);
      setReleases(list);
    } catch {
      setReleases([]);
    } finally {
      setLoadingReleases(false);
    }
  }, [session]);

  useEffect(() => {
    if (tab === "releases" && selectedId) {
      void loadReleases(selectedId);
    }
  }, [tab, selectedId, loadReleases]);

  const toggleItem = (
    field: "objectTypes" | "interfaces" | "linkTypes" | "actionTypes" | "functionTypes" | "agentTypes",
    name: string,
  ) => {
    setDraft((prev) => {
      const list = prev[field] ?? [];
      const next = list.includes(name) ? list.filter((x) => x !== name) : [...list, name].sort();
      return { ...prev, [field]: next };
    });
  };

  const handleStartCreate = () => {
    setCreating(true);
    setDraft({
      ...emptyDraft(),
      objectTypes: availableAssets.objectTypes.slice(0, 1),
      actionTypes: availableAssets.actionTypes.slice(0, 1),
    });
  };

  const handleSaveApp = async () => {
    setSaving(true);
    try {
      if (creating) {
        const created = await createSDKApp(session, draft);
        toast(t("developer.createdToast", { name: created.apiName }), { tone: "success" });
        setCreating(false);
        await loadApps();
        setSelectedId(created.id);
      } else if (selectedApp) {
        const updated = await updateSDKApp(session, selectedApp.id, draft);
        toast(t("developer.updatedToast", { name: updated.apiName }), { tone: "success" });
        await loadApps();
        setSelectedId(updated.id);
      }
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    } finally {
      setSaving(false);
    }
  };

  const handleDeleteApp = async () => {
    if (!selectedApp) return;
    setDeleting(true);
    try {
      await deleteSDKApp(session, selectedApp.id);
      toast(t("developer.deletedToast", { name: selectedApp.apiName }), { tone: "success" });
      setSelectedId("");
      await loadApps();
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    } finally {
      setDeleting(false);
    }
  };

  const handleCleanDrift = () => {
    if (!selectedApp || !selectedApp.drift?.length) return;
    const missingByKind = new Map<string, Set<string>>();
    for (const d of selectedApp.drift) {
      const set = missingByKind.get(d.assetKind) ?? new Set<string>();
      set.add(d.assetName);
      missingByKind.set(d.assetKind, set);
    }
    setDraft((prev) => ({
      ...prev,
      objectTypes: prev.objectTypes.filter((x) => !missingByKind.get("objectType")?.has(x)),
      interfaces: prev.interfaces.filter((x) => !missingByKind.get("interface")?.has(x)),
      linkTypes: prev.linkTypes.filter((x) => !missingByKind.get("linkType")?.has(x)),
      actionTypes: prev.actionTypes.filter((x) => !missingByKind.get("actionType")?.has(x)),
      functionTypes: prev.functionTypes.filter((x) => !missingByKind.get("functionType")?.has(x)),
      agentTypes: (prev.agentTypes ?? []).filter((x) => !missingByKind.get("agentType")?.has(x)),
    }));
  };

  const handleDownload = async (targetLang: SDKLanguage) => {
    if (!selectedApp) return;
    setDownloading(true);
    try {
      const res = await downloadGeneratedSDKBlob(session, selectedApp.id, {
        lang: targetLang,
        branch: isDraftBranch ? sdkBranch : undefined,
      });
      triggerDownload(res.blob, res.filename);
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    } finally {
      setDownloading(false);
    }
  };

  const handleCopy = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      toast(t("developer.copiedToast"), { tone: "success" });
    } catch {
      toast(t("developer.copiedToast"), { tone: "info" });
    }
  };

  const handleDownloadWorkshopBridgeSdk = () => {
    const sdkSource = `// Zero-dependency typed postMessage bridge SDK for sandboxed Workshop customIframe widgets.
// Strict isolation: runs inside <iframe sandbox="allow-scripts" referrerPolicy="no-referrer" /> with zero JWT exposure.

export interface WorkshopHostState {
  ontology: string;
  appName: string;
  widgetId: string;
  variables: Record<string, unknown>;
}

export type WorkshopPluginOp = "setVariable" | "runAction" | "stageAction" | "queryObjects";

export interface WorkshopPluginRequest {
  type: "ONTO_PLUGIN_REQUEST";
  requestId: string;
  op: WorkshopPluginOp;
  payload: Record<string, unknown>;
}

export interface WorkshopHostResponse<T = unknown> {
  type: "ONTO_HOST_RESPONSE";
  requestId: string;
  ok: boolean;
  data?: T;
  error?: string;
}

export function createWorkshopBridge() {
  const listeners = new Set<(state: WorkshopHostState) => void>();
  const pending = new Map<string, { resolve: (v: unknown) => void; reject: (e: Error) => void }>();

  const onMessage = (event: MessageEvent) => {
    const msg = event.data as Record<string, unknown> | null;
    if (!msg || typeof msg !== "object") return;
    if (msg.type === "ONTO_HOST_STATE") {
      const state = msg.payload as WorkshopHostState;
      listeners.forEach((fn) => fn(state));
    } else if (msg.type === "ONTO_HOST_RESPONSE" && typeof msg.requestId === "string") {
      const entry = pending.get(msg.requestId);
      if (!entry) return;
      pending.delete(msg.requestId);
      if (msg.ok) entry.resolve(msg.data);
      else entry.reject(new Error(String(msg.error || "Bridge request rejected")));
    }
  };
  window.addEventListener("message", onMessage);

  function send<T = unknown>(op: WorkshopPluginOp, payload: Record<string, unknown>): Promise<T> {
    const requestId = "req_" + Math.random().toString(36).slice(2) + "_" + Date.now().toString(36);
    return new Promise<T>((resolve, reject) => {
      pending.set(requestId, { resolve: resolve as (v: unknown) => void, reject });
      const req: WorkshopPluginRequest = { type: "ONTO_PLUGIN_REQUEST", requestId, op, payload };
      window.parent.postMessage(req, "*");
    });
  }

  return {
    onState(cb: (state: WorkshopHostState) => void): () => void {
      listeners.add(cb);
      return () => listeners.delete(cb);
    },
    setVariable(name: string, value: unknown): Promise<{ updated: string }> {
      return send("setVariable", { name, value });
    },
    runAction(actionType: string, parameters: Record<string, unknown>): Promise<unknown> {
      return send("runAction", { actionType, parameters });
    },
    stageAction(actionType: string, parameters: Record<string, unknown>): Promise<unknown> {
      return send("stageAction", { actionType, parameters });
    },
    queryObjects(objectType: string, options?: { pageSize?: number; where?: Record<string, unknown> }): Promise<unknown> {
      return send("queryObjects", { objectType, ...(options ?? {}) });
    },
    dispose(): void {
      window.removeEventListener("message", onMessage);
      pending.clear();
      listeners.clear();
    },
  };
}
`;
    const blob = new Blob([sdkSource], { type: "text/typescript;charset=utf-8" });
    triggerDownload(blob, "workshop-widget-bridge.ts");
    toast(t("workspace.portal.bridgeSdkToast"), { tone: "success" });
  };

  const handlePublishRelease = async () => {
    if (!selectedApp || !releaseVersion.trim()) return;
    setPublishingRelease(true);
    try {
      const rel = await publishSDKAppRelease(session, selectedApp.id, {
        sdkVersion: releaseVersion.trim(),
        notes: releaseNotes.trim() || undefined,
      });
      toast(t("developer.releasePublishedToast", { app: selectedApp.apiName, version: rel.sdkVersion }), { tone: "success" });
      setReleaseNotes("");
      await loadApps();
      await loadReleases(selectedApp.id);
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    } finally {
      setPublishingRelease(false);
    }
  };

  const reactQuickstart = useMemo(() => {
    const appName = selectedApp?.apiName || "my-app";
    const firstObj =
      selectedApp?.closure?.explicitObjectTypes?.[0] ||
      selectedApp?.closure?.inferredObjectTypes?.[0] ||
      availableAssets.objectTypes[0] ||
      "WorkOrder";
    const firstAct =
      selectedApp?.closure?.explicitActionTypes?.[0] ||
      availableAssets.actionTypes[0] ||
      "assignWorkOrder";
    const actHook = `use${firstAct.charAt(0).toUpperCase()}${firstAct.slice(1)}`;
    return `import { createClient, OntologyProvider, use${firstObj}Search, use${firstObj}Watch, ${actHook} } from "./${appName}-react";

const client = createClient({
  queryUrl: "http://127.0.0.1:8082",
  actionUrl: "http://127.0.0.1:8081",
  token: () => authSession.accessToken,
});

export function AppRoot() {
  return (
    <OntologyProvider client={client}>
      <Board />
    </OntologyProvider>
  );
}

function Board() {
  const { data, loading } = use${firstObj}Search({ pageSize: 20 });
  const live = use${firstObj}Watch();
  const mutation = ${actHook}();
  return null; // data & live.items are strictly typed; mutation.apply() auto-invalidates caches
}`;
  }, [selectedApp, availableAssets]);

  if (!ontology) {
    return (
      <div className="p-5" data-testid="developer-console-view">
        <EmptyState title={t("developer.pageTitle")} description={t("developer.noOntologyHint")} />
      </div>
    );
  }

  return (
    <div className="p-5 flex flex-col gap-4" data-testid="developer-console-view">
      {/* Header & Tabs */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-[17px] font-semibold m-0 flex items-center gap-2" style={{ color: "var(--text-primary)" }}>
            <Code2 size={18} style={{ color: "var(--accent)" }} />
            {t("developer.pageTitle")}
            <Badge tone="blue" mono>
              {ontology.apiName} · v{ontology.version}
            </Badge>
          </h2>
          <p className="text-[12.5px] m-0 mt-1" style={{ color: "var(--text-muted)" }}>
            {t("developer.pageSubtitle")}
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            size="sm"
            variant="ghost"
            icon={<Download size={13} />}
            onClick={handleDownloadWorkshopBridgeSdk}
            data-testid="download-workshop-bridge-sdk-btn"
          >
            {t("workspace.portal.bridgeSdkDownload")}
          </Button>
          <div className="flex items-center gap-1.5">
            <GitBranch size={13} style={{ color: "var(--accent)" }} />
            <Select
              aria-label={t("developer.branchSelectorLabel")}
              value={sdkBranch}
              onChange={(e) => setSdkBranch(e.target.value)}
              className="font-mono-num text-[12px] h-8"
              data-testid="sdk-branch-select"
            >
              <option value="main">{t("developer.branchMainOption")}</option>
              {branches.map((b) => (
                <option key={b.name} value={b.name}>
                  {t("developer.branchDraftOption", { name: b.name, version: b.headVersion })}
                </option>
              ))}
            </Select>
          </div>
          {isDraftBranch && selectedApp?.preReleaseVersion && (
            <Badge tone="amber" mono data-testid="sdk-prerelease-badge">
              {t("developer.preReleaseBadge", { version: selectedApp.preReleaseVersion })}
            </Badge>
          )}
          <Button size="sm" icon={<RefreshCw size={13} />} loading={loadingApps} onClick={() => { void loadBranchesList(); void loadApps(); }}>
            {t("developer.refreshBtn")}
          </Button>
          <Button
            size="sm"
            variant="primary"
            icon={<Plus size={13} />}
            onClick={() => {
              setTab("apps");
              handleStartCreate();
            }}
            data-testid="sdk-new-app-btn"
          >
            {t("developer.newAppBtn")}
          </Button>
        </div>
      </div>

      {/* Draft Branch Co-Development Banner */}
      {isDraftBranch && (
        <Callout tone="warning" title={t("developer.preReleaseBannerTitle", { branch: sdkBranch })}>
          <div className="flex flex-wrap items-center justify-between gap-2 text-[12px]">
            <span>{t("developer.preReleaseBannerDesc")}</span>
            <Button size="xs" onClick={() => setSdkBranch("main")}>
              {t("developer.switchToMainBtn")}
            </Button>
          </div>
        </Callout>
      )}

      {/* Tab strip */}
      <div className="flex flex-wrap items-center gap-2 border-b pb-2" style={{ borderColor: "var(--border-subtle)" }}>
        {(
          [
            { id: "apps", label: t("developer.tabApps"), icon: <Layers size={13} /> },
            { id: "code", label: t("developer.tabCode"), icon: <Code2 size={13} /> },
            { id: "releases", label: t("developer.tabReleases"), icon: <History size={13} /> },
            { id: "playground", label: t("developer.tabPlayground"), icon: <Terminal size={13} /> },
          ] as const
        ).map((item) => (
          <Button
            key={item.id}
            size="sm"
            variant={tab === item.id ? "primary" : "default"}
            icon={item.icon}
            onClick={() => setTab(item.id)}
            data-testid={`dev-tab-${item.id}`}
          >
            {item.label}
          </Button>
        ))}
      </div>

      {/* TAB 1: SDK APPS & SCOPE */}
      {tab === "apps" && (
        <div className="grid grid-cols-12 gap-4 items-start">
          {/* Left: Apps List */}
          <Card className="col-span-12 lg:col-span-4">
            <CardHeader
              title={t("developer.appsListTitle")}
              action={<Badge mono>{apps.length}</Badge>}
            />
            <CardBody className="flex flex-col gap-2">
              {loadingApps ? (
                <div className="py-6 text-center"><Spinner /></div>
              ) : apps.length === 0 && !creating ? (
                <EmptyState
                  title={t("developer.emptyAppsTitle")}
                  description={t("developer.emptyAppsDesc")}
                />
              ) : (
                apps.map((app) => {
                  const active = !creating && app.id === selectedId;
                  return (
                    <button
                      key={app.id}
                      type="button"
                      onClick={() => {
                        setCreating(false);
                        setSelectedId(app.id);
                      }}
                      data-testid={`sdk-app-row-${app.apiName}`}
                      className="w-full text-left rounded-lg border p-3 transition-colors"
                      style={{
                        borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                        background: active ? "var(--bg-surface-muted)" : "var(--bg-surface)",
                      }}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-mono-num font-semibold text-[13px] truncate" style={{ color: "var(--text-primary)" }}>
                          {app.apiName}
                        </span>
                        <Badge tone="blue" mono>v{app.latestSdkVersion}</Badge>
                      </div>
                      <div className="text-[12px] mt-0.5 truncate" style={{ color: "var(--text-muted)" }}>
                        {app.displayName}
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5 mt-2">
                        {app.driftCount > 0 ? (
                          <Badge tone="red">
                            <AlertTriangle size={10} /> {t("developer.driftAlertBadge", { count: app.driftCount })}
                          </Badge>
                        ) : (
                          <Badge tone="green">
                            <CheckCircle2 size={10} /> {t("developer.driftSyncedBadge")}
                          </Badge>
                        )}
                        {app.oauthClientId && (
                          <Badge tone="neutral" mono>
                            <KeyRound size={10} /> {app.oauthClientId}
                          </Badge>
                        )}
                        {(app.agentTypes?.length ?? 0) > 0 && (
                          <Badge tone="ai">
                            <Sparkles size={10} /> {t("developer.agentsBadge", { count: app.agentTypes?.length ?? 0 })}
                          </Badge>
                        )}
                        {app.includeMediaSets && (
                          <Badge tone="blue">{t("developer.scopeMediaSetsBadge")}</Badge>
                        )}
                      </div>
                    </button>
                  );
                })
              )}
            </CardBody>
          </Card>

          {/* Right: App Editor + Transitive Closure + Drift */}
          <Card className="col-span-12 lg:col-span-8">
            <CardHeader
              title={creating ? t("developer.createAppTitle") : t("developer.appEditorTitle")}
              action={
                !creating && selectedApp ? (
                  <div className="flex items-center gap-2">
                    <Button
                      size="xs"
                      icon={<Code2 size={11} />}
                      onClick={() => setTab("code")}
                    >
                      {t("developer.tabCode")}
                    </Button>
                    <Button
                      size="xs"
                      variant="danger"
                      icon={<Trash2 size={11} />}
                      loading={deleting}
                      onClick={() => void handleDeleteApp()}
                      data-testid="sdk-delete-app-btn"
                    >
                      {t("developer.deleteAppBtn")}
                    </Button>
                  </div>
                ) : undefined
              }
            />
            <CardBody className="flex flex-col gap-4">
              {!creating && !selectedApp ? (
                <EmptyState
                  title={t("developer.emptyAppsTitle")}
                  description={t("developer.emptyAppsDesc")}
                />
              ) : (
                <>
                  {/* Contract Drift Banner */}
                  {!creating && selectedApp && selectedApp.driftCount > 0 && (
                    <Callout
                      tone="danger"
                      title={t("developer.driftBannerTitle", { version: selectedApp.ontologyVersion })}
                    >
                      <div className="flex flex-col gap-2 text-[12px]">
                        <p className="m-0">{t("developer.driftBannerDesc")}</p>
                        <ul className="m-0 pl-4 list-disc">
                          {selectedApp.drift.map((d, idx) => (
                            <li key={`${d.assetKind}-${d.assetName}-${idx}`} className="font-mono-num">
                              [{d.assetKind}] {d.assetName} — {d.message}
                            </li>
                          ))}
                        </ul>
                        <div>
                          <Button size="xs" onClick={handleCleanDrift} data-testid="sdk-clean-drift-btn">
                            {t("developer.cleanDriftBtn")}
                          </Button>
                        </div>
                      </div>
                    </Callout>
                  )}

                  {/* Metadata Inputs */}
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                    <div>
                      <FieldLabel required>{t("developer.apiNameLabel")}</FieldLabel>
                      <Input
                        value={draft.apiName}
                        onChange={(e) => setDraft((p) => ({ ...p, apiName: e.target.value }))}
                        placeholder={t("developer.apiNamePlaceholder")}
                        className="w-full font-mono-num text-[12px]"
                        data-testid="sdk-app-apiname-input"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("developer.displayNameLabel")}</FieldLabel>
                      <Input
                        value={draft.displayName}
                        onChange={(e) => setDraft((p) => ({ ...p, displayName: e.target.value }))}
                        placeholder={t("developer.displayNamePlaceholder")}
                        className="w-full"
                        data-testid="sdk-app-displayname-input"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("developer.oauthClientLabel")}</FieldLabel>
                      <Input
                        value={draft.oauthClientId ?? ""}
                        onChange={(e) => setDraft((p) => ({ ...p, oauthClientId: e.target.value }))}
                        placeholder={t("developer.oauthClientPlaceholder")}
                        className="w-full font-mono-num text-[12px]"
                        data-testid="sdk-app-oauth-input"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("developer.sdkVersionLabel")}</FieldLabel>
                      <Input
                        value={draft.latestSdkVersion ?? "0.1.0"}
                        onChange={(e) => setDraft((p) => ({ ...p, latestSdkVersion: e.target.value }))}
                        className="w-full font-mono-num text-[12px]"
                      />
                    </div>
                    <div className="md:col-span-2">
                      <FieldLabel>{t("developer.descriptionLabel")}</FieldLabel>
                      <Input
                        value={draft.description ?? ""}
                        onChange={(e) => setDraft((p) => ({ ...p, description: e.target.value }))}
                        placeholder={t("developer.descriptionPlaceholder")}
                        className="w-full"
                      />
                    </div>
                  </div>

                  {/* Scope Selector Grid */}
                  <div className="border-t pt-3 flex flex-col gap-3" style={{ borderColor: "var(--border-subtle)" }}>
                    <div className="text-[12.5px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                      <Sparkles size={13} style={{ color: "var(--accent)" }} />
                      {t("developer.scopeHeading")}
                    </div>

                    {(
                      [
                        { field: "objectTypes", label: t("developer.scopeObjects"), items: availableAssets.objectTypes },
                        { field: "actionTypes", label: t("developer.scopeActions"), items: availableAssets.actionTypes },
                        { field: "linkTypes", label: t("developer.scopeLinks"), items: availableAssets.linkTypes },
                        { field: "interfaces", label: t("developer.scopeInterfaces"), items: availableAssets.interfaces },
                        { field: "functionTypes", label: t("developer.scopeFunctions"), items: availableAssets.functionTypes },
                        { field: "agentTypes", label: t("developer.scopeAgents"), items: availableAssets.agentTypes },
                      ] as const
                    ).map((grp) => {
                      const selectedList = draft[grp.field] ?? [];
                      return (
                        <div key={grp.field} className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                          <div className="flex items-center justify-between gap-2 mb-2">
                            <span className="text-[12px] font-semibold" style={{ color: "var(--text-primary)" }}>
                              {grp.label} ({selectedList.length}/{grp.items.length})
                            </span>
                            <div className="flex items-center gap-1.5">
                              <Button
                                size="xs"
                                disabled={grp.items.length === 0}
                                onClick={() => setDraft((p) => ({ ...p, [grp.field]: [...grp.items] }))}
                              >
                                {t("developer.selectAllBtn")}
                              </Button>
                              <Button
                                size="xs"
                                disabled={selectedList.length === 0}
                                onClick={() => setDraft((p) => ({ ...p, [grp.field]: [] }))}
                              >
                                {t("developer.clearBtn")}
                              </Button>
                            </div>
                          </div>
                          {grp.items.length === 0 ? (
                            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                              {grp.field === "agentTypes" ? t("developer.scopeAgentsEmpty") : "—"}
                            </div>
                          ) : (
                            <div className="flex flex-wrap gap-1.5">
                              {grp.items.map((name) => {
                                const checked = selectedList.includes(name);
                                return (
                                  <label
                                    key={name}
                                    className="inline-flex items-center gap-1.5 rounded-md border px-2 py-1 text-[11.5px] font-mono-num cursor-pointer select-none"
                                    style={{
                                      borderColor: checked ? "var(--accent)" : "var(--border-subtle)",
                                      background: checked ? "var(--bg-surface)" : "transparent",
                                      color: "var(--text-primary)",
                                    }}
                                  >
                                    <input
                                      type="checkbox"
                                      checked={checked}
                                      onChange={() => toggleItem(grp.field, name)}
                                      data-testid={`scope-${grp.field}-${name}`}
                                    />
                                    {name}
                                  </label>
                                );
                              })}
                            </div>
                          )}
                        </div>
                      );
                    })}

                    {/* Unstructured Media Sets Least-Privilege Opt-in */}
                    <div
                      className="rounded-lg border p-2.5 flex items-center justify-between gap-3"
                      style={{
                        borderColor: draft.includeMediaSets ? "var(--accent)" : "var(--border-subtle)",
                        background: "var(--bg-surface-muted)",
                      }}
                    >
                      <div className="min-w-0">
                        <div className="text-[12px] font-semibold" style={{ color: "var(--text-primary)" }}>
                          {t("developer.scopeMediaSets")}
                        </div>
                        <div className="text-[11.5px] mt-0.5" style={{ color: "var(--text-muted)" }}>
                          {t("developer.scopeMediaSetsToggle")}
                        </div>
                      </div>
                      <label className="inline-flex items-center gap-2 cursor-pointer select-none shrink-0">
                        <input
                          type="checkbox"
                          checked={Boolean(draft.includeMediaSets)}
                          onChange={(e) => setDraft((p) => ({ ...p, includeMediaSets: e.target.checked }))}
                          data-testid="scope-include-media-sets"
                        />
                      </label>
                    </div>
                  </div>

                  {/* Transitive Closure Report (for saved apps) */}
                  {!creating && selectedApp && selectedApp.closure && (
                    <div className="rounded-lg border p-3 flex flex-col gap-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                      <div className="text-[12px] font-semibold" style={{ color: "var(--text-primary)" }}>
                        {t("developer.closureTitle")}
                      </div>
                      <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                        {t("developer.closureSummary", {
                          objects: (selectedApp.closure.explicitObjectTypes?.length ?? 0) + (selectedApp.closure.inferredObjectTypes?.length ?? 0),
                          interfaces: (selectedApp.closure.explicitInterfaces?.length ?? 0) + (selectedApp.closure.inferredInterfaces?.length ?? 0),
                          links: (selectedApp.closure.explicitLinkTypes?.length ?? 0) + (selectedApp.closure.inferredLinkTypes?.length ?? 0),
                          actions: selectedApp.closure.explicitActionTypes?.length ?? 0,
                          functions: selectedApp.closure.explicitFunctionTypes?.length ?? 0,
                          agents: selectedApp.closure.explicitAgentTypes?.length ?? 0,
                          media: selectedApp.closure.includeMediaSets ? t("developer.closureMediaEnabled") : "",
                        })}
                      </div>
                      <div className="flex flex-wrap gap-1.5">
                        {(selectedApp.closure.explicitObjectTypes ?? []).map((n) => (
                          <Badge key={`eo-${n}`} tone="blue" mono>{n} · {t("developer.closureExplicit")}</Badge>
                        ))}
                        {(selectedApp.closure.inferredObjectTypes ?? []).map((n) => (
                          <Badge key={`io-${n}`} tone="amber" mono>{n} · {t("developer.closureInferred")}</Badge>
                        ))}
                        {(selectedApp.closure.inferredInterfaces ?? []).map((n) => (
                          <Badge key={`ii-${n}`} tone="amber" mono>{n} · {t("developer.closureInferred")}</Badge>
                        ))}
                        {(selectedApp.closure.inferredLinkTypes ?? []).map((n) => (
                          <Badge key={`il-${n}`} tone="amber" mono>{n} · {t("developer.closureInferred")}</Badge>
                        ))}
                        {(selectedApp.closure.explicitAgentTypes ?? []).map((n) => (
                          <Badge key={`ea-${n}`} tone="ai" mono>{n} · {t("developer.closureExplicit")}</Badge>
                        ))}
                        {selectedApp.closure.includeMediaSets && (
                          <Badge tone="green">{t("developer.scopeMediaSetsBadge")}</Badge>
                        )}
                      </div>
                    </div>
                  )}

                  {/* Save / Cancel */}
                  <div className="flex items-center gap-2 pt-1">
                    <Button
                      variant="primary"
                      icon={<Save size={13} />}
                      loading={saving}
                      onClick={() => void handleSaveApp()}
                      data-testid="sdk-save-app-btn"
                    >
                      {creating ? t("developer.createSubmitBtn") : t("developer.saveAppBtn")}
                    </Button>
                    {creating && (
                      <Button onClick={() => setCreating(false)}>
                        {t("developer.cancelBtn")}
                      </Button>
                    )}
                  </div>
                </>
              )}
            </CardBody>
          </Card>
        </div>
      )}

      {/* TAB 2: CODE PREVIEW & DOWNLOAD */}
      {tab === "code" && (
        <div className="flex flex-col gap-4">
          {apps.length === 0 ? (
            <EmptyState title={t("developer.emptyAppsTitle")} description={t("developer.emptyAppsDesc")} />
          ) : (
            <>
              <Card>
                <CardHeader
                  title={t("developer.previewTitle")}
                  action={
                    selectedApp ? (
                      <div className="flex flex-wrap items-center gap-2">
                        {preview && (
                          <Badge tone={preview.isPreRelease ? "amber" : "neutral"} mono data-testid="sdk-preview-version-badge">
                            v{preview.sdkVersion} · {preview.branch || sdkBranch} · ont v{preview.ontologyVersion} · {preview.checksumSha256.slice(0, 10)}
                          </Badge>
                        )}
                        {preview?.code && (
                          <Button size="xs" icon={<Copy size={11} />} onClick={() => void handleCopy(preview.code || "")}>
                            {t("developer.copyCodeBtn")}
                          </Button>
                        )}
                        <Button
                          size="xs"
                          variant="primary"
                          icon={<Download size={11} />}
                          loading={downloading}
                          onClick={() => void handleDownload(lang)}
                          data-testid="sdk-download-btn"
                        >
                          {lang === "react-package" ? t("developer.downloadTarballBtn") : t("developer.downloadBtn")}
                        </Button>
                      </div>
                    ) : undefined
                  }
                />
                <CardBody className="flex flex-col gap-3">
                  <div className="grid grid-cols-1 md:grid-cols-12 gap-3 items-end">
                    <div className="md:col-span-4">
                      <FieldLabel>{t("developer.selectAppLabel")}</FieldLabel>
                      <Select
                        value={selectedId}
                        onChange={(e) => setSelectedId(e.target.value)}
                        className="w-full font-mono-num text-[12px]"
                      >
                        {apps.map((a) => (
                          <option key={a.id} value={a.id}>
                            {a.apiName} · v{a.latestSdkVersion}
                          </option>
                        ))}
                      </Select>
                    </div>
                    <div className="md:col-span-8">
                      <FieldLabel>{t("developer.langLabel")}</FieldLabel>
                      <div className="flex flex-wrap gap-1.5">
                        {SDK_LANGS.map((l) => (
                          <Button
                            key={l.id}
                            size="xs"
                            variant={lang === l.id ? "primary" : "default"}
                            onClick={() => setLang(l.id)}
                            data-testid={`sdk-lang-${l.id}`}
                          >
                            {t(l.labelKey)}
                          </Button>
                        ))}
                      </div>
                    </div>
                  </div>

                  {loadingPreview ? (
                    <div className="py-10 text-center"><Spinner /></div>
                  ) : preview?.isBinary ? (
                    <Callout tone="success" title={t("developer.tarballReadyTitle")}>
                      <div className="flex flex-wrap items-center justify-between gap-2 text-[12px]">
                        <span>{t("developer.tarballReadyDesc")}</span>
                        <Button
                          size="sm"
                          variant="primary"
                          icon={<Package size={13} />}
                          loading={downloading}
                          onClick={() => void handleDownload("react-package")}
                        >
                          {t("developer.downloadTarballBtn")} ({preview.filename})
                        </Button>
                      </div>
                    </Callout>
                  ) : preview?.code ? (
                    <pre
                      className="rounded-lg border p-3 overflow-auto text-[11.5px] font-mono-num m-0"
                      style={{
                        maxHeight: 420,
                        background: "var(--bg-surface-muted)",
                        borderColor: "var(--border-subtle)",
                        color: "var(--text-primary)",
                      }}
                      data-testid="sdk-code-preview"
                    >
                      {preview.code}
                    </pre>
                  ) : null}
                </CardBody>
              </Card>

              {/* Quickstart & CLI Cards */}
              <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
                <Card>
                  <CardHeader
                    title={t("developer.quickstartTitle")}
                    action={
                      <Button size="xs" icon={<Copy size={11} />} onClick={() => void handleCopy(reactQuickstart)}>
                        {t("developer.copyQuickstartBtn")}
                      </Button>
                    }
                  />
                  <CardBody>
                    <pre
                      className="rounded-lg border p-3 overflow-auto text-[11.5px] font-mono-num m-0"
                      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                    >
                      {reactQuickstart}
                    </pre>
                  </CardBody>
                </Card>

                <Card>
                  <CardHeader title={t("developer.cliCommandTitle")} />
                  <CardBody className="flex flex-col gap-2">
                    <pre
                      className="rounded-lg border p-3 overflow-auto text-[11.5px] font-mono-num m-0"
                      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                    >
{`# Generate zero-dependency React Hooks single file
ontoctl sdk generate --oms http://127.0.0.1:8080 \\
  --ontology ${ontology.apiName} \\
  --app ${selectedApp?.apiName || "my-app"}${isDraftBranch ? ` \\\n  --branch ${sdkBranch}` : ""} \\
  --lang react -o src/ontology-react.ts

# Export ready-to-publish React npm tarball (.tar.gz)
ontoctl sdk generate --oms http://127.0.0.1:8080 \\
  --ontology ${ontology.apiName} \\
  --app ${selectedApp?.apiName || "my-app"}${isDraftBranch ? ` \\\n  --branch ${sdkBranch}` : ""} \\
  --lang react-package -o ${selectedApp?.apiName || "my-app"}-sdk.tar.gz`}
                    </pre>
                  </CardBody>
                </Card>
              </div>
            </>
          )}
        </div>
      )}

      {/* TAB 3: SDK RELEASES LEDGER */}
      {tab === "releases" && (
        <div className="flex flex-col gap-4">
          {!selectedApp ? (
            <EmptyState title={t("developer.emptyAppsTitle")} description={t("developer.emptyAppsDesc")} />
          ) : (
            <>
              <Card>
                <CardHeader
                  title={t("developer.publishReleaseTitle")}
                  action={
                    <Badge tone="blue" mono>
                      {selectedApp.apiName} · v{selectedApp.latestSdkVersion}
                    </Badge>
                  }
                />
                <CardBody className="flex flex-col gap-3">
                  {isDraftBranch && (
                    <div data-testid="sdk-release-main-only-callout">
                      <Callout tone="danger" title={t("developer.releaseMainOnlyTitle")}>
                        <div className="flex flex-wrap items-center justify-between gap-2 text-[12px]">
                          <span>{t("developer.releaseMainOnlyDesc", { branch: sdkBranch })}</span>
                          <Button size="xs" onClick={() => setSdkBranch("main")}>
                            {t("developer.switchToMainBtn")}
                          </Button>
                        </div>
                      </Callout>
                    </div>
                  )}
                  {selectedApp.driftCount > 0 && (
                    <Callout tone="danger" title={t("developer.driftBannerTitle", { version: selectedApp.ontologyVersion })}>
                      {t("developer.driftBannerDesc")}
                    </Callout>
                  )}
                  <div className="grid grid-cols-1 md:grid-cols-12 gap-3 items-end">
                    <div className="md:col-span-3">
                      <FieldLabel required>{t("developer.releaseVersionLabel")}</FieldLabel>
                      <Input
                        value={releaseVersion}
                        onChange={(e) => setReleaseVersion(e.target.value)}
                        className="w-full font-mono-num text-[12px]"
                        disabled={isDraftBranch}
                        data-testid="sdk-release-version-input"
                      />
                    </div>
                    <div className="md:col-span-6">
                      <FieldLabel>{t("developer.releaseNotesLabel")}</FieldLabel>
                      <Input
                        value={releaseNotes}
                        onChange={(e) => setReleaseNotes(e.target.value)}
                        placeholder={t("developer.releaseNotesPlaceholder")}
                        className="w-full"
                        disabled={isDraftBranch}
                        data-testid="sdk-release-notes-input"
                      />
                    </div>
                    <div className="md:col-span-3">
                      <Button
                        variant="primary"
                        className="w-full"
                        loading={publishingRelease}
                        disabled={isDraftBranch || selectedApp.driftCount > 0}
                        onClick={() => void handlePublishRelease()}
                        data-testid="sdk-publish-release-btn"
                      >
                        {t("developer.publishReleaseBtn")}
                      </Button>
                    </div>
                  </div>
                </CardBody>
              </Card>

              <Card className="overflow-hidden">
                <CardHeader
                  title={t("developer.releasesTitle")}
                  action={<Badge mono>{releases.length}</Badge>}
                />
                {loadingReleases ? (
                  <CardBody className="py-8 text-center"><Spinner /></CardBody>
                ) : releases.length === 0 ? (
                  <CardBody className="py-8">
                    <EmptyState title={t("developer.noReleasesTitle")} description={t("developer.noReleasesDesc")} />
                  </CardBody>
                ) : (
                  <div className="overflow-x-auto">
                    <table className="console-table compact">
                      <thead>
                        <tr>
                          <th>{t("developer.colVersion")}</th>
                          <th>{t("developer.colOntologyVer")}</th>
                          <th>{t("developer.colLanguages")}</th>
                          <th>{t("developer.colChecksum")}</th>
                          <th>{t("developer.colAuthor")}</th>
                          <th>{t("developer.colTime")}</th>
                          <th>{t("developer.colNotes")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {releases.map((rel) => (
                          <tr key={rel.id} data-testid={`sdk-release-row-${rel.sdkVersion}`}>
                            <td><Badge tone="blue" mono>v{rel.sdkVersion}</Badge></td>
                            <td><Badge tone="green" mono>v{rel.ontologyVersion}</Badge></td>
                            <td>
                              <div className="flex flex-wrap gap-1">
                                {(rel.languages ?? []).map((l) => (
                                  <Badge key={l} tone="neutral" mono>{l}</Badge>
                                ))}
                              </div>
                            </td>
                            <td className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                              {rel.checksumSha256.slice(0, 14)}…
                            </td>
                            <td className="text-[12px]">{rel.createdBy || "—"}</td>
                            <td className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                              {new Date(rel.createdAt).toLocaleString()}
                            </td>
                            <td className="text-[12px]">{rel.notes || "—"}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </Card>
            </>
          )}
        </div>
      )}

      {/* TAB 4: LIVE REST / GRAPHQL / MCP INTERACTIVE PLAYGROUND */}
      {tab === "playground" && (
        <ProtocolPlaygroundPanel session={session} ontology={ontology} />
      )}
    </div>
  );
}
