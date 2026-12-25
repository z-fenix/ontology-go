import {
  Bell,
  CheckCheck,
  ExternalLink,
  Mail,
  MessageSquare,
  Pencil,
  Plus,
  RefreshCw,
  RotateCcw,
  Send,
  Settings2,
  SlidersHorizontal,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  createNotificationChannel,
  deleteNotificationChannel,
  getNotificationPreferences,
  listNotificationChannels,
  listNotificationDeliveries,
  listNotificationInbox,
  markAllNotificationsRead,
  markNotificationRead,
  retryNotificationDelivery,
  testNotificationChannel,
  updateNotificationChannel,
  updateNotificationPreferences,
  type SessionConfig,
} from "../api";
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
  Modal,
  SegmentedControl,
  Select,
  Spinner,
  Switch,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  NotificationCategory,
  NotificationChannel,
  NotificationChannelInput,
  NotificationChannelKind,
  NotificationDelivery,
  NotificationInboxItem,
  NotificationPreference,
  NotificationSeverity,
  NotificationTestResult,
} from "../types";

const ALL_CATEGORIES: NotificationCategory[] = [
  "ACTION_APPROVAL",
  "SCENARIO_APPROVAL",
  "AGENT_APPROVAL",
  "PROPOSAL_REVIEW",
  "ACTION_NOTIFY",
  "COMMENT_MENTION",
  "EXTRACTION_REVIEW",
  "REPORT_SUBSCRIPTION",
];

type NotifyTab = "inbox" | "preferences" | "channels";

function severityTone(sev: NotificationSeverity): "red" | "amber" | "blue" {
  if (sev === "URGENT") return "red";
  if (sev === "WARNING") return "amber";
  return "blue";
}

function deliveryTone(status: string): "green" | "amber" | "red" | "blue" {
  if (status === "SENT") return "green";
  if (status === "DEAD_LETTER") return "red";
  if (status === "SENDING") return "blue";
  return "amber";
}

function channelKindTone(kind: NotificationChannelKind): "blue" | "ai" | "green" {
  if (kind === "FEISHU") return "blue";
  if (kind === "DINGTALK") return "ai";
  return "green";
}

interface ChannelFormState {
  name: string;
  kind: NotificationChannelKind;
  enabled: boolean;
  eventTypes: NotificationCategory[];
  ontologyScopeText: string;
  secretRef: string;
  webhookUrl: string;
  atAll: boolean;
  smtpHost: string;
  smtpPort: string;
  smtpTlsMode: "starttls" | "tls" | "none";
  smtpUsername: string;
  smtpFromAddress: string;
  smtpFromName: string;
}

function emptyChannelForm(): ChannelFormState {
  return {
    name: "",
    kind: "FEISHU",
    enabled: true,
    eventTypes: [],
    ontologyScopeText: "",
    secretRef: "",
    webhookUrl: "",
    atAll: false,
    smtpHost: "",
    smtpPort: "587",
    smtpTlsMode: "starttls",
    smtpUsername: "",
    smtpFromAddress: "",
    smtpFromName: "",
  };
}

function formFromChannel(ch: NotificationChannel): ChannelFormState {
  const cfg = ch.config || {};
  return {
    name: ch.name,
    kind: ch.kind,
    enabled: ch.enabled,
    eventTypes: ch.eventTypes ?? [],
    ontologyScopeText: (ch.ontologyScope ?? []).join(", "),
    secretRef: ch.secretRef || "",
    webhookUrl: String(cfg.webhookUrl ?? ""),
    atAll: Boolean(cfg.atAll),
    smtpHost: String(cfg.host ?? ""),
    smtpPort: String(cfg.port ?? 587),
    smtpTlsMode: (String(cfg.tlsMode ?? "starttls") as "starttls" | "tls" | "none") || "starttls",
    smtpUsername: String(cfg.username ?? ""),
    smtpFromAddress: String(cfg.fromAddress ?? ""),
    smtpFromName: String(cfg.fromName ?? ""),
  };
}

export interface NotificationsViewProps {
  session: SessionConfig;
  liveConnected?: boolean;
  onInboxChanged?: (items: NotificationInboxItem[], unreadCount: number) => void;
  onOpenNotification?: (item: NotificationInboxItem) => void;
}

export function NotificationsView({
  session,
  liveConnected = false,
  onInboxChanged,
  onOpenNotification,
}: NotificationsViewProps) {
  const { t } = useTranslation();
  const { toast } = useToast();
  const [activeTab, setActiveTab] = useState<NotifyTab>("inbox");

  // Inbox state
  const [inboxItems, setInboxItems] = useState<NotificationInboxItem[]>([]);
  const [unreadCount, setUnreadCount] = useState<number>(0);
  const [unreadOnly, setUnreadOnly] = useState<boolean>(false);
  const [categoryFilter, setCategoryFilter] = useState<string>("");
  const [inboxLoading, setInboxLoading] = useState<boolean>(false);
  const [inboxErr, setInboxErr] = useState<string>("");

  // Preferences state
  const [prefs, setPrefs] = useState<NotificationPreference[]>([]);
  const [prefsLoading, setPrefsLoading] = useState<boolean>(false);
  const [prefsSaving, setPrefsSaving] = useState<boolean>(false);
  const [prefsErr, setPrefsErr] = useState<string>("");

  // Admin channels & deliveries state
  const [channels, setChannels] = useState<NotificationChannel[]>([]);
  const [deliveries, setDeliveries] = useState<NotificationDelivery[]>([]);
  const [deadLetterCount, setDeadLetterCount] = useState<number>(0);
  const [deliveryStatusFilter, setDeliveryStatusFilter] = useState<string>("");
  const [adminLoading, setAdminLoading] = useState<boolean>(false);
  const [adminForbidden, setAdminForbidden] = useState<boolean>(false);
  const [adminErr, setAdminErr] = useState<string>("");
  const [testingChannelId, setTestingChannelId] = useState<string>("");
  const [lastTestResult, setLastTestResult] = useState<NotificationTestResult | null>(null);
  const [retryingId, setRetryingId] = useState<string>("");

  // Channel create/edit modal state
  const [modalOpen, setModalOpen] = useState<boolean>(false);
  const [editingId, setEditingId] = useState<string>("");
  const [form, setForm] = useState<ChannelFormState>(emptyChannelForm);
  const [savingChannel, setSavingChannel] = useState<boolean>(false);
  const [formErr, setFormErr] = useState<string>("");

  const onInboxChangedRef = useRef(onInboxChanged);
  onInboxChangedRef.current = onInboxChanged;

  const loadInbox = useCallback(async () => {
    setInboxLoading(true);
    setInboxErr("");
    try {
      const res = await listNotificationInbox(session, {
        unreadOnly,
        category: categoryFilter || undefined,
        limit: 80,
      });
      setInboxItems(res.data);
      setUnreadCount(res.unreadCount);
      if (!unreadOnly && !categoryFilter) {
        onInboxChangedRef.current?.(res.data, res.unreadCount);
      }
    } catch (e) {
      setInboxErr(translateApiError(e, t));
    } finally {
      setInboxLoading(false);
    }
  }, [session.actor, session.groups, session.token, unreadOnly, categoryFilter, t]);

  const loadPreferences = useCallback(async () => {
    setPrefsLoading(true);
    setPrefsErr("");
    try {
      const list = await getNotificationPreferences(session);
      setPrefs(list);
    } catch (e) {
      setPrefsErr(translateApiError(e, t));
    } finally {
      setPrefsLoading(false);
    }
  }, [session, t]);

  const loadAdmin = useCallback(async () => {
    setAdminLoading(true);
    setAdminErr("");
    setAdminForbidden(false);
    try {
      const [chs, delivRes] = await Promise.all([
        listNotificationChannels(session),
        listNotificationDeliveries(session, { status: deliveryStatusFilter || undefined, limit: 80 }),
      ]);
      setChannels(chs);
      setDeliveries(delivRes.data);
      setDeadLetterCount(delivRes.deadLetterCount);
    } catch (e) {
      if (e instanceof ApiError && e.status === 403) {
        setAdminForbidden(true);
      } else {
        setAdminErr(translateApiError(e, t));
      }
    } finally {
      setAdminLoading(false);
    }
  }, [session, deliveryStatusFilter, t]);

  useEffect(() => {
    void loadInbox();
  }, [loadInbox]);

  useEffect(() => {
    if (activeTab === "preferences") {
      void loadPreferences();
    } else if (activeTab === "channels") {
      void loadAdmin();
    }
  }, [activeTab, loadPreferences, loadAdmin]);

  const handleMarkRead = async (item: NotificationInboxItem) => {
    try {
      const updated = await markNotificationRead(session, item.id);
      const nextItems = inboxItems.map((it) => (it.id === item.id ? updated : it));
      const nextUnread = item.readAt ? unreadCount : Math.max(0, unreadCount - 1);
      setInboxItems(unreadOnly ? nextItems.filter((it) => !it.readAt) : nextItems);
      setUnreadCount(nextUnread);
      onInboxChanged?.(nextItems, nextUnread);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  // Whoever opens the notification marks it as read; this only shows it, in case the inbox stays on screen.
  const handleOpen = (item: NotificationInboxItem) => {
    if (!item.readAt) {
      const readAt = new Date().toISOString();
      setInboxItems((prev) => prev.map((it) => (it.id === item.id ? { ...it, readAt } : it)));
      setUnreadCount((n) => Math.max(0, n - 1));
    }
    onOpenNotification?.(item);
  };

  const handleMarkAllRead = async () => {
    try {
      const res = await markAllNotificationsRead(session);
      const nowISO = new Date().toISOString();
      const nextItems = inboxItems.map((it) => (it.readAt ? it : { ...it, readAt: nowISO }));
      setInboxItems(unreadOnly ? [] : nextItems);
      setUnreadCount(0);
      onInboxChanged?.(nextItems, 0);
      toast(t("notifications.markAllDoneToast", { count: res.updated }), { tone: "success" });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handleSavePrefs = async () => {
    setPrefsSaving(true);
    setPrefsErr("");
    try {
      const saved = await updateNotificationPreferences(session, prefs);
      setPrefs(saved);
      toast(t("notifications.prefsSavedToast"), { tone: "success" });
    } catch (e) {
      setPrefsErr(translateApiError(e, t));
    } finally {
      setPrefsSaving(false);
    }
  };

  const openCreateModal = () => {
    setEditingId("");
    setForm(emptyChannelForm());
    setFormErr("");
    setModalOpen(true);
  };

  const openEditModal = (ch: NotificationChannel) => {
    setEditingId(ch.channelId);
    setForm(formFromChannel(ch));
    setFormErr("");
    setModalOpen(true);
  };

  const handleSaveChannel = async () => {
    setSavingChannel(true);
    setFormErr("");
    try {
      const ontologyScope = form.ontologyScopeText
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);
      const config: Record<string, unknown> =
        form.kind === "EMAIL_SMTP"
          ? {
              host: form.smtpHost.trim(),
              port: Number(form.smtpPort) || 587,
              tlsMode: form.smtpTlsMode,
              username: form.smtpUsername.trim(),
              fromAddress: form.smtpFromAddress.trim(),
              fromName: form.smtpFromName.trim(),
            }
          : {
              webhookUrl: form.webhookUrl.trim(),
              atAll: form.atAll,
            };
      const payload: NotificationChannelInput = {
        name: form.name.trim(),
        kind: form.kind,
        enabled: form.enabled,
        eventTypes: form.eventTypes,
        ontologyScope,
        config,
        secretRef: form.secretRef.trim(),
      };
      if (editingId) {
        const updated = await updateNotificationChannel(session, editingId, payload);
        toast(t("notifications.channelUpdatedToast", { name: updated.name }), { tone: "success" });
      } else {
        const created = await createNotificationChannel(session, payload);
        toast(t("notifications.channelCreatedToast", { name: created.name }), { tone: "success" });
      }
      setModalOpen(false);
      await loadAdmin();
    } catch (e) {
      setFormErr(translateApiError(e, t));
    } finally {
      setSavingChannel(false);
    }
  };

  const handleDeleteChannel = async (ch: NotificationChannel) => {
    try {
      await deleteNotificationChannel(session, ch.channelId);
      toast(t("notifications.channelDeletedToast", { name: ch.name }), { tone: "success" });
      await loadAdmin();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handleTestChannel = async (ch: NotificationChannel) => {
    setTestingChannelId(ch.channelId);
    setLastTestResult(null);
    try {
      const res = await testNotificationChannel(session, ch.channelId);
      setLastTestResult(res);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setTestingChannelId("");
    }
  };

  const handleRetryDelivery = async (d: NotificationDelivery) => {
    setRetryingId(d.deliveryId);
    try {
      await retryNotificationDelivery(session, d.deliveryId);
      toast(t("notifications.retryQueuedToast", { id: d.deliveryId }), { tone: "success" });
      await loadAdmin();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setRetryingId("");
    }
  };

  const toggleFormCategory = (cat: NotificationCategory) => {
    setForm((prev) => ({
      ...prev,
      eventTypes: prev.eventTypes.includes(cat)
        ? prev.eventTypes.filter((c) => c !== cat)
        : [...prev.eventTypes, cat],
    }));
  };

  const updatePrefField = (
    category: NotificationCategory,
    field: "inAppEnabled" | "emailEnabled" | "feishuEnabled" | "dingtalkEnabled",
    nextVal: boolean,
  ) => {
    setPrefs((prev) => prev.map((p) => (p.category === category ? { ...p, [field]: nextVal } : p)));
  };

  return (
    <div className="p-5 max-w-[1360px] mx-auto flex flex-col gap-4" data-testid="notifications-view">
      {/* Header Banner */}
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="flex items-center gap-2.5 flex-wrap">
            <h1 className="text-[19px] font-bold m-0" style={{ color: "var(--text-primary)" }}>
              {t("notifications.title")}
            </h1>
            {unreadCount > 0 ? (
              <Badge tone="red" mono>
                {t("notifications.unreadBadge", { count: unreadCount })}
              </Badge>
            ) : (
              <Badge tone="green">{t("notifications.allRead")}</Badge>
            )}
            {liveConnected && (
              <Badge tone="blue">
                <span className="inline-block w-1.5 h-1.5 rounded-full bg-current mr-1" />
                {t("notifications.liveConnected")}
              </Badge>
            )}
          </div>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-secondary)" }}>
            {t("notifications.subtitle")}
          </p>
        </div>

        <SegmentedControl<NotifyTab>
          value={activeTab}
          onChange={setActiveTab}
          options={[
            { value: "inbox", label: t("notifications.tabInbox"), icon: <Bell size={13} /> },
            { value: "preferences", label: t("notifications.tabPreferences"), icon: <SlidersHorizontal size={13} /> },
            { value: "channels", label: t("notifications.tabChannels"), icon: <Settings2 size={13} /> },
          ]}
        />
      </div>

      {/* TAB 1: INBOX */}
      {activeTab === "inbox" && (
        <Card>
          <CardHeader
            title={
              <span className="inline-flex items-center gap-2">
                <Bell size={15} />
                {t("notifications.tabInbox")}
              </span>
            }
            action={
              <div className="flex flex-wrap items-center gap-2">
                <SegmentedControl<"all" | "unread">
                  value={unreadOnly ? "unread" : "all"}
                  onChange={(v) => setUnreadOnly(v === "unread")}
                  options={[
                    { value: "all", label: t("notifications.filterAll") },
                    { value: "unread", label: t("notifications.filterUnread") },
                  ]}
                />
                <Select
                  aria-label={t("notifications.filterCategoryAll")}
                  value={categoryFilter}
                  onChange={(e) => setCategoryFilter(e.target.value)}
                  className="h-8 text-[12px] w-[170px]"
                >
                  <option value="">{t("notifications.filterCategoryAll")}</option>
                  {ALL_CATEGORIES.map((cat) => (
                    <option key={cat} value={cat}>
                      {t(`notifications.category_${cat}`)}
                    </option>
                  ))}
                </Select>
                <Button
                  size="sm"
                  variant="default"
                  icon={<CheckCheck size={13} />}
                  disabled={unreadCount === 0}
                  onClick={() => void handleMarkAllRead()}
                >
                  {t("notifications.markAllRead")}
                </Button>
                <Button size="sm" variant="ghost" icon={<RefreshCw size={13} />} onClick={() => void loadInbox()}>
                  {t("common.refresh")}
                </Button>
              </div>
            }
          />
          <CardBody>
            {inboxErr && <Callout tone="danger" className="mb-3">{inboxErr}</Callout>}
            {inboxLoading ? (
              <div className="py-10 flex justify-center">
                <Spinner />
              </div>
            ) : inboxItems.length === 0 ? (
              <EmptyState
                icon={<Bell size={22} />}
                title={t("notifications.emptyInbox")}
                description={t("notifications.emptyInboxHint")}
              />
            ) : (
              <div className="flex flex-col divide-y" style={{ borderColor: "var(--border-subtle)" }}>
                {inboxItems.map((item) => {
                  const isUnread = !item.readAt;
                  return (
                    <div
                      key={item.id}
                      data-testid={`inbox-item-${item.id}`}
                      className="py-3 px-2 flex flex-wrap items-start justify-between gap-3 transition-colors"
                      style={{
                        background: isUnread ? "var(--accent-soft)" : "transparent",
                        borderColor: "var(--border-subtle)",
                      }}
                    >
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-2 flex-wrap">
                          {isUnread && (
                            <span
                              className="inline-block w-2 h-2 rounded-full shrink-0"
                              style={{ background: "var(--accent)" }}
                            />
                          )}
                          <Badge tone={severityTone(item.severity)}>
                            {t(`notifications.severity_${item.severity}`)}
                          </Badge>
                          <Badge tone="neutral">{t(`notifications.category_${item.category}`)}</Badge>
                          {item.ontology && (
                            <Badge tone="ai" mono>
                              {item.ontology}
                            </Badge>
                          )}
                          <span className="text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                            {new Date(item.createdAt).toLocaleString()}
                          </span>
                        </div>
                        <div className="mt-1.5 text-[13.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                          {item.title}
                        </div>
                        {item.body && (
                          <div className="mt-0.5 text-[12.5px]" style={{ color: "var(--text-secondary)" }}>
                            {item.body}
                          </div>
                        )}
                        {(item.requesterId || item.resourceId) && (
                          <div className="mt-1 flex items-center gap-3 text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                            {item.requesterId && (
                              <span>
                                {t("notifications.requesterLabel")}: <strong>{item.requesterId}</strong>
                              </span>
                            )}
                            {item.resourceId && <span className="font-mono-num">{item.resourceId}</span>}
                          </div>
                        )}
                      </div>
                      <div className="flex items-center gap-2 shrink-0">
                        {item.deepLink && onOpenNotification && (
                          <Button
                            size="xs"
                            variant="primary"
                            icon={<ExternalLink size={12} />}
                            onClick={() => handleOpen(item)}
                          >
                            {t("notifications.openTarget")}
                          </Button>
                        )}
                        {isUnread && (
                          <Button size="xs" variant="default" onClick={() => void handleMarkRead(item)}>
                            {t("notifications.markRead")}
                          </Button>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </CardBody>
        </Card>
      )}

      {/* TAB 2: PERSONAL PREFERENCES */}
      {activeTab === "preferences" && (
        <Card>
          <CardHeader
            title={
              <span className="inline-flex items-center gap-2">
                <SlidersHorizontal size={15} />
                {t("notifications.tabPreferences")}
              </span>
            }
            subtitle={t("notifications.prefsSubtitle")}
            action={
              <Button
                size="sm"
                variant="primary"
                loading={prefsSaving}
                onClick={() => void handleSavePrefs()}
                data-testid="save-prefs-btn"
              >
                {t("notifications.savePrefsBtn")}
              </Button>
            }
          />
          <CardBody>
            {prefsErr && <Callout tone="danger" className="mb-3">{prefsErr}</Callout>}
            {prefsLoading ? (
              <div className="py-10 flex justify-center">
                <Spinner />
              </div>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full text-[12.5px] border-collapse">
                  <thead>
                    <tr style={{ borderBottom: "1px solid var(--border-subtle)", color: "var(--text-muted)" }}>
                      <th className="text-left py-2.5 px-3 font-semibold">{t("notifications.prefsColCategory")}</th>
                      <th className="text-center py-2.5 px-3 font-semibold">{t("notifications.prefsColInApp")}</th>
                      <th className="text-center py-2.5 px-3 font-semibold">{t("notifications.prefsColEmail")}</th>
                      <th className="text-center py-2.5 px-3 font-semibold">{t("notifications.prefsColFeishu")}</th>
                      <th className="text-center py-2.5 px-3 font-semibold">{t("notifications.prefsColDingTalk")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {prefs.map((p) => (
                      <tr key={p.category} style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                        <td className="py-3 px-3 font-medium" style={{ color: "var(--text-primary)" }}>
                          <div>{t(`notifications.category_${p.category}`)}</div>
                          <div className="text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                            {p.category}
                          </div>
                        </td>
                        <td className="py-3 px-3 text-center">
                          <Switch
                            checked={p.inAppEnabled}
                            onChange={(v) => updatePrefField(p.category, "inAppEnabled", v)}
                          />
                        </td>
                        <td className="py-3 px-3 text-center">
                          <Switch
                            checked={p.emailEnabled}
                            onChange={(v) => updatePrefField(p.category, "emailEnabled", v)}
                          />
                        </td>
                        <td className="py-3 px-3 text-center">
                          <Switch
                            checked={p.feishuEnabled}
                            onChange={(v) => updatePrefField(p.category, "feishuEnabled", v)}
                          />
                        </td>
                        <td className="py-3 px-3 text-center">
                          <Switch
                            checked={p.dingtalkEnabled}
                            onChange={(v) => updatePrefField(p.category, "dingtalkEnabled", v)}
                          />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </CardBody>
        </Card>
      )}

      {/* TAB 3: EXTERNAL CHANNELS & DELIVERY LOG */}
      {activeTab === "channels" && (
        <div className="flex flex-col gap-4">
          {adminForbidden ? (
            <Callout tone="warning" title={t("common.ownerOnlyTitle")}>
              {t("common.ownerOnlyDescription")}
            </Callout>
          ) : (
            <>
              <Card>
                <CardHeader
                  title={
                    <span className="inline-flex items-center gap-2">
                      <Mail size={15} />
                      {t("notifications.channelsTitle")}
                    </span>
                  }
                  subtitle={t("notifications.channelsSubtitle")}
                  action={
                    <div className="flex items-center gap-2">
                      <Button size="sm" variant="primary" icon={<Plus size={13} />} onClick={openCreateModal} data-testid="add-channel-btn">
                        {t("notifications.newChannelBtn")}
                      </Button>
                      <Button size="sm" variant="ghost" icon={<RefreshCw size={13} />} onClick={() => void loadAdmin()}>
                        {t("common.refresh")}
                      </Button>
                    </div>
                  }
                />
                <CardBody>
                  {adminErr && <Callout tone="danger" className="mb-3">{adminErr}</Callout>}
                  {lastTestResult && (
                    <Callout tone={lastTestResult.success ? "success" : "danger"} className="mb-3">
                      {lastTestResult.success
                        ? t("notifications.testSuccessBanner", {
                            ms: lastTestResult.latencyMs,
                            target: lastTestResult.target || lastTestResult.channelKind,
                          })
                        : t("notifications.testFailedBanner", {
                            ms: lastTestResult.latencyMs,
                            error: lastTestResult.error || "unknown error",
                          })}
                    </Callout>
                  )}
                  {adminLoading ? (
                    <div className="py-8 flex justify-center">
                      <Spinner />
                    </div>
                  ) : channels.length === 0 ? (
                    <EmptyState
                      icon={<MessageSquare size={22} />}
                      title={t("notifications.channelsTitle")}
                      description={t("notifications.noChannelsHint")}
                    />
                  ) : (
                    <div className="grid grid-cols-1 lg:grid-cols-2 gap-3">
                      {channels.map((ch) => (
                        <div
                          key={ch.channelId}
                          data-testid={`channel-card-${ch.channelId}`}
                          className="rounded-[10px] border p-3.5 flex flex-col gap-2"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                        >
                          <div className="flex items-start justify-between gap-2">
                            <div className="min-w-0">
                              <div className="flex items-center gap-2 flex-wrap">
                                <span className="font-semibold text-[13.5px]" style={{ color: "var(--text-primary)" }}>
                                  {ch.name}
                                </span>
                                <Badge tone={channelKindTone(ch.kind)}>
                                  {t(`notifications.kind_${ch.kind}`)}
                                </Badge>
                                <Badge tone={ch.enabled ? "green" : "neutral"}>
                                  {ch.enabled ? t("notifications.enabledBadge") : t("notifications.disabledBadge")}
                                </Badge>
                              </div>
                              <div className="mt-1 text-[11.5px] font-mono-num truncate" style={{ color: "var(--text-muted)" }}>
                                {ch.kind === "EMAIL_SMTP"
                                  ? `${String(ch.config.host ?? "")}:${String(ch.config.port ?? 587)} (${String(ch.config.tlsMode ?? "starttls")})`
                                  : String(ch.config.webhookUrl ?? "")}
                              </div>
                            </div>
                            <div className="flex items-center gap-1.5 shrink-0">
                              <Button
                                size="xs"
                                variant="default"
                                icon={<Send size={11} />}
                                loading={testingChannelId === ch.channelId}
                                onClick={() => void handleTestChannel(ch)}
                              >
                                {t("notifications.testChannelBtn")}
                              </Button>
                              <Button size="xs" variant="ghost" icon={<Pencil size={11} />} onClick={() => openEditModal(ch)}>
                                {t("notifications.editBtn")}
                              </Button>
                              <Button
                                size="xs"
                                variant="ghost"
                                icon={<Trash2 size={11} />}
                                onClick={() => void handleDeleteChannel(ch)}
                              >
                                {t("notifications.deleteBtn")}
                              </Button>
                            </div>
                          </div>
                          <div className="flex flex-wrap items-center gap-1.5 text-[11px]" style={{ color: "var(--text-secondary)" }}>
                            {ch.secretRef && (
                              <Badge tone="neutral" mono>
                                {ch.secretRef}
                              </Badge>
                            )}
                            {(ch.eventTypes ?? []).map((et) => (
                              <Badge key={et} tone="blue">
                                {t(`notifications.category_${et}`)}
                              </Badge>
                            ))}
                            {(ch.ontologyScope ?? []).map((ont) => (
                              <Badge key={ont} tone="ai" mono>
                                {ont}
                              </Badge>
                            ))}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </CardBody>
              </Card>

              {/* Delivery Log & Dead-Letter Retry */}
              <Card>
                <CardHeader
                  title={
                    <span className="inline-flex items-center gap-2">
                      <RotateCcw size={15} />
                      {t("notifications.deliveriesTitle")}
                    </span>
                  }
                  subtitle={t("notifications.deliveriesSubtitle")}
                  action={
                    <div className="flex items-center gap-2">
                      {deadLetterCount > 0 && (
                        <Badge tone="red" mono>
                          {t("notifications.deadLetterBadge", { count: deadLetterCount })}
                        </Badge>
                      )}
                      <Select
                        aria-label={t("notifications.colStatus")}
                        value={deliveryStatusFilter}
                        onChange={(e) => setDeliveryStatusFilter(e.target.value)}
                        className="h-8 text-[12px] w-[150px]"
                      >
                        <option value="">{t("notifications.statusAll")}</option>
                        <option value="PENDING">{t("notifications.status_PENDING")}</option>
                        <option value="SENDING">{t("notifications.status_SENDING")}</option>
                        <option value="SENT">{t("notifications.status_SENT")}</option>
                        <option value="DEAD_LETTER">{t("notifications.status_DEAD_LETTER")}</option>
                      </Select>
                    </div>
                  }
                />
                <CardBody>
                  {deliveries.length === 0 ? (
                    <EmptyState
                      icon={<Send size={20} />}
                      title={t("notifications.deliveriesTitle")}
                      description={t("notifications.noDeliveriesHint")}
                    />
                  ) : (
                    <div className="overflow-x-auto">
                      <table className="w-full text-[12px] border-collapse">
                        <thead>
                          <tr style={{ borderBottom: "1px solid var(--border-subtle)", color: "var(--text-muted)" }}>
                            <th className="text-left py-2 px-2.5 font-semibold">{t("notifications.colChannel")}</th>
                            <th className="text-left py-2 px-2.5 font-semibold">{t("notifications.colTarget")}</th>
                            <th className="text-left py-2 px-2.5 font-semibold">{t("notifications.colSubject")}</th>
                            <th className="text-left py-2 px-2.5 font-semibold">{t("notifications.colStatus")}</th>
                            <th className="text-left py-2 px-2.5 font-semibold">{t("notifications.colAttempts")}</th>
                            <th className="text-left py-2 px-2.5 font-semibold">{t("notifications.colError")}</th>
                            <th className="text-right py-2 px-2.5 font-semibold">{t("notifications.colActions")}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {deliveries.map((d) => (
                            <tr key={d.deliveryId} style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                              <td className="py-2.5 px-2.5 whitespace-nowrap">
                                <Badge tone={channelKindTone(d.channelKind)}>
                                  {t(`notifications.kind_${d.channelKind}`)}
                                </Badge>
                              </td>
                              <td className="py-2.5 px-2.5 font-mono-num">{d.recipientTarget || "—"}</td>
                              <td className="py-2.5 px-2.5 max-w-[260px] truncate" title={d.subject}>
                                {d.subject}
                              </td>
                              <td className="py-2.5 px-2.5 whitespace-nowrap">
                                <Badge tone={deliveryTone(d.status)}>
                                  {t(`notifications.status_${d.status}`)}
                                </Badge>
                              </td>
                              <td className="py-2.5 px-2.5 font-mono-num whitespace-nowrap">
                                {d.attempts}/{d.maxAttempts}
                              </td>
                              <td className="py-2.5 px-2.5 max-w-[280px] truncate" style={{ color: "var(--danger-text)" }} title={d.lastError}>
                                {d.lastError || "—"}
                              </td>
                              <td className="py-2.5 px-2.5 text-right whitespace-nowrap">
                                {d.status === "DEAD_LETTER" && (
                                  <Button
                                    size="xs"
                                    variant="warning"
                                    icon={<RotateCcw size={11} />}
                                    loading={retryingId === d.deliveryId}
                                    onClick={() => void handleRetryDelivery(d)}
                                  >
                                    {t("notifications.retryBtn")}
                                  </Button>
                                )}
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </CardBody>
              </Card>
            </>
          )}
        </div>
      )}

      {/* Channel Create / Edit Modal */}
      <Modal
        open={modalOpen}
        onClose={() => setModalOpen(false)}
        title={editingId ? t("notifications.editChannelTitle") : t("notifications.createChannelTitle")}
        width={580}
        footer={
          <div className="flex items-center justify-end gap-2">
            <Button variant="default" onClick={() => setModalOpen(false)}>
              {t("notifications.cancelBtn")}
            </Button>
            <Button variant="primary" loading={savingChannel} onClick={() => void handleSaveChannel()} data-testid="save-channel-btn">
              {t("notifications.saveChannelBtn")}
            </Button>
          </div>
        }
      >
        <div className="flex flex-col gap-3">
          {formErr && <Callout tone="danger">{formErr}</Callout>}
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <FieldLabel required>{t("notifications.channelNameLabel")}</FieldLabel>
              <Input
                value={form.name}
                onChange={(e) => setForm((f) => ({ ...f, name: e.target.value }))}
                placeholder={t("notifications.channelNamePlaceholder")}
              />
            </div>
            <div>
              <FieldLabel required>{t("notifications.channelKindLabel")}</FieldLabel>
              <Select
                value={form.kind}
                onChange={(e) => setForm((f) => ({ ...f, kind: e.target.value as NotificationChannelKind }))}
              >
                <option value="FEISHU">{t("notifications.kind_FEISHU")}</option>
                <option value="DINGTALK">{t("notifications.kind_DINGTALK")}</option>
                <option value="EMAIL_SMTP">{t("notifications.kind_EMAIL_SMTP")}</option>
              </Select>
            </div>
          </div>

          {form.kind === "EMAIL_SMTP" ? (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <div>
                <FieldLabel required>{t("notifications.smtpHostLabel")}</FieldLabel>
                <Input
                  value={form.smtpHost}
                  onChange={(e) => setForm((f) => ({ ...f, smtpHost: e.target.value }))}
                  placeholder="smtp.example.com"
                />
              </div>
              <div>
                <FieldLabel required>{t("notifications.smtpPortLabel")}</FieldLabel>
                <Input
                  value={form.smtpPort}
                  onChange={(e) => setForm((f) => ({ ...f, smtpPort: e.target.value }))}
                  placeholder="587"
                />
              </div>
              <div>
                <FieldLabel>{t("notifications.smtpTlsLabel")}</FieldLabel>
                <Select
                  value={form.smtpTlsMode}
                  onChange={(e) => setForm((f) => ({ ...f, smtpTlsMode: e.target.value as "starttls" | "tls" | "none" }))}
                >
                  <option value="starttls">{t("notifications.smtpTlsStarttls")}</option>
                  <option value="tls">{t("notifications.smtpTlsImplicit")}</option>
                  <option value="none">{t("notifications.smtpTlsNone")}</option>
                </Select>
              </div>
              <div>
                <FieldLabel>{t("notifications.smtpUserLabel")}</FieldLabel>
                <Input
                  value={form.smtpUsername}
                  onChange={(e) => setForm((f) => ({ ...f, smtpUsername: e.target.value }))}
                  placeholder="noreply@example.com"
                />
              </div>
              <div>
                <FieldLabel required>{t("notifications.smtpFromAddrLabel")}</FieldLabel>
                <Input
                  value={form.smtpFromAddress}
                  onChange={(e) => setForm((f) => ({ ...f, smtpFromAddress: e.target.value }))}
                  placeholder="noreply@example.com"
                />
              </div>
              <div>
                <FieldLabel>{t("notifications.smtpFromNameLabel")}</FieldLabel>
                <Input
                  value={form.smtpFromName}
                  onChange={(e) => setForm((f) => ({ ...f, smtpFromName: e.target.value }))}
                  placeholder="Ontology Platform"
                />
              </div>
            </div>
          ) : (
            <div className="flex flex-col gap-2.5">
              <div>
                <FieldLabel required>{t("notifications.webhookUrlLabel")}</FieldLabel>
                <Input
                  value={form.webhookUrl}
                  onChange={(e) => setForm((f) => ({ ...f, webhookUrl: e.target.value }))}
                  placeholder={t("notifications.webhookUrlPlaceholder")}
                />
              </div>
              <Switch
                checked={form.atAll}
                onChange={(v) => setForm((f) => ({ ...f, atAll: v }))}
                label={t("notifications.atAllLabel")}
              />
            </div>
          )}

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <FieldLabel>{t("notifications.secretRefLabel")}</FieldLabel>
              <Input
                value={form.secretRef}
                onChange={(e) => setForm((f) => ({ ...f, secretRef: e.target.value }))}
                placeholder={t("notifications.secretRefPlaceholder")}
              />
            </div>
            <div>
              <FieldLabel>{t("notifications.ontologyScopeLabel")}</FieldLabel>
              <Input
                value={form.ontologyScopeText}
                onChange={(e) => setForm((f) => ({ ...f, ontologyScopeText: e.target.value }))}
                placeholder={t("notifications.ontologyScopePlaceholder")}
              />
            </div>
          </div>

          <div>
            <FieldLabel>{t("notifications.eventTypesLabel")}</FieldLabel>
            <div className="flex flex-wrap gap-1.5">
              {ALL_CATEGORIES.map((cat) => {
                const selected = form.eventTypes.includes(cat);
                return (
                  <button
                    key={cat}
                    type="button"
                    onClick={() => toggleFormCategory(cat)}
                    className="px-2.5 py-1 rounded-full text-[11.5px] border cursor-pointer transition-colors"
                    style={
                      selected
                        ? {
                            background: "var(--accent-soft)",
                            borderColor: "var(--accent-border)",
                            color: "var(--accent-text)",
                            fontWeight: 600,
                          }
                        : {
                            background: "var(--bg-surface-muted)",
                            borderColor: "var(--border-subtle)",
                            color: "var(--text-secondary)",
                          }
                    }
                  >
                    {t(`notifications.category_${cat}`)}
                  </button>
                );
              })}
            </div>
          </div>

          <Switch
            checked={form.enabled}
            onChange={(v) => setForm((f) => ({ ...f, enabled: v }))}
            label={t("notifications.enabledLabel")}
          />
        </div>
      </Modal>
    </div>
  );
}
