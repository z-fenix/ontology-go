import { CheckCheck, Plus, RefreshCw, RotateCcw, Send } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createNotificationChannel,
  getNotificationPreferences,
  isForbidden,
  listNotificationChannels,
  listNotificationDeliveries,
  listNotificationInbox,
  markAllNotificationsRead,
  markNotificationRead,
  retryNotificationDelivery,
  testNotificationChannel,
  updateNotificationPreferences,
  type SessionConfig,
} from "../api";
import { translateApiError } from "../i18n/ontology";
import type {
  NotificationCategory,
  NotificationChannel,
  NotificationChannelKind,
  NotificationDelivery,
  NotificationInboxItem,
  NotificationPreference,
  NotificationTestResult,
} from "../types";
import {
  CheckboxField,
  DataTable,
  EmptyStateView,
  ModernButton,
  NoticeBanner,
  StatusIndicator,
  SwitchField,
  TabsBar,
  useModernToast,
} from "../primitives";

export interface NotificationsHubPageProps {
  session: SessionConfig;
  liveConnected?: boolean;
  onInboxChanged?: (items: NotificationInboxItem[], unread: number) => void;
  onOpenNotification?: (item: NotificationInboxItem) => void;
}

const ALL_CATEGORIES: Array<{ key: NotificationCategory; zh: string; en: string }> = [
  { key: "ACTION_APPROVAL", zh: "动作审批", en: "Action Approvals" },
  { key: "SCENARIO_APPROVAL", zh: "沙箱审批", en: "Scenario Approvals" },
  { key: "AGENT_APPROVAL", zh: "智能体审批", en: "Agent Approvals" },
  { key: "PROPOSAL_REVIEW", zh: "变更提案评审", en: "Proposal Reviews" },
  { key: "ACTION_NOTIFY", zh: "动作执行通知", en: "Action Notifications" },
  { key: "COMMENT_MENTION", zh: "评论与 @提及", en: "Comment Mentions" },
  { key: "EXTRACTION_REVIEW", zh: "文档提取复核", en: "Extraction Reviews" },
  { key: "REPORT_SUBSCRIPTION", zh: "活文档订阅", en: "Live Report Subscriptions" },
];

export function NotificationsHubPage({
  session,
  onInboxChanged,
  onOpenNotification,
}: NotificationsHubPageProps) {
  const { t, i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");
  const { pushToast } = useModernToast();

  const [tab, setTab] = useState<string>("inbox");

  // Inbox state
  const [unreadOnly, setUnreadOnly] = useState(false);
  const [inbox, setInbox] = useState<NotificationInboxItem[]>([]);
  const [unreadCount, setUnreadCount] = useState(0);
  const [inboxLoading, setInboxLoading] = useState(false);
  const [inboxError, setInboxError] = useState("");

  // Preferences state
  const [prefs, setPrefs] = useState<NotificationPreference[]>([]);
  const [prefsLoading, setPrefsLoading] = useState(false);
  const [prefsSaving, setPrefsSaving] = useState(false);
  const [prefsError, setPrefsError] = useState("");

  // External channels & deliveries state
  const [channels, setChannels] = useState<NotificationChannel[]>([]);
  const [deliveries, setDeliveries] = useState<NotificationDelivery[]>([]);
  const [deadLetterCount, setDeadLetterCount] = useState(0);
  const [channelsForbidden, setChannelsForbidden] = useState(false);
  const [channelsLoading, setChannelsLoading] = useState(false);
  const [channelsError, setChannelsError] = useState("");
  const [testingChannelId, setTestingChannelId] = useState("");
  const [lastTestByChannel, setLastTestByChannel] = useState<Record<string, NotificationTestResult>>({});
  const [retryingId, setRetryingId] = useState("");
  const [showCreateChannel, setShowCreateChannel] = useState(false);
  const [creatingChannel, setCreatingChannel] = useState(false);
  const [newChName, setNewChName] = useState("");
  const [newChKind, setNewChKind] = useState<NotificationChannelKind>("WECOM");
  const [newChUrl, setNewChUrl] = useState("");
  const [newChSecretRef, setNewChSecretRef] = useState("");
  const [newChSignAlg, setNewChSignAlg] = useState<"HMAC-SHA256" | "HMAC-SM3">("HMAC-SHA256");
  const [newChAtAll, setNewChAtAll] = useState(false);

  const onInboxChangedRef = useRef(onInboxChanged);
  onInboxChangedRef.current = onInboxChanged;

  const loadInbox = useCallback(async () => {
    setInboxLoading(true);
    setInboxError("");
    try {
      const res = await listNotificationInbox(session, { unreadOnly, limit: 100 });
      setInbox(res.data);
      setUnreadCount(res.unreadCount);
      onInboxChangedRef.current?.(res.data, res.unreadCount);
    } catch (e) {
      setInboxError(translateApiError(e, t));
    } finally {
      setInboxLoading(false);
    }
  }, [session, unreadOnly, t]);

  const loadPreferences = useCallback(async () => {
    setPrefsLoading(true);
    setPrefsError("");
    try {
      const existing = await getNotificationPreferences(session);
      const byCategory = new Map(existing.map((p) => [p.category, p]));
      const merged: NotificationPreference[] = ALL_CATEGORIES.map((c) => {
        const cur = byCategory.get(c.key);
        const isLiveReport = c.key === "REPORT_SUBSCRIPTION";
        return {
          category: c.key,
          inAppEnabled: cur ? cur.inAppEnabled : true,
          emailEnabled: cur ? cur.emailEnabled : false,
          feishuEnabled: isLiveReport ? false : cur ? cur.feishuEnabled : false,
          dingtalkEnabled: isLiveReport ? false : cur ? cur.dingtalkEnabled : false,
          wecomEnabled: isLiveReport ? false : cur ? (cur.wecomEnabled ?? true) : true,
          webhookEnabled: isLiveReport ? false : cur ? (cur.webhookEnabled ?? true) : true,
        };
      });
      setPrefs(merged);
    } catch (e) {
      setPrefsError(translateApiError(e, t));
    } finally {
      setPrefsLoading(false);
    }
  }, [session, t]);

  const loadChannels = useCallback(async () => {
    setChannelsLoading(true);
    setChannelsError("");
    setChannelsForbidden(false);
    try {
      const [chList, delRes] = await Promise.all([
        listNotificationChannels(session),
        listNotificationDeliveries(session, { limit: 100 }),
      ]);
      setChannels(chList);
      setDeliveries(delRes.data);
      setDeadLetterCount(delRes.deadLetterCount);
    } catch (e) {
      if (isForbidden(e)) {
        setChannelsForbidden(true);
      } else {
        setChannelsError(translateApiError(e, t));
      }
    } finally {
      setChannelsLoading(false);
    }
  }, [session, t]);

  useEffect(() => {
    void loadInbox();
  }, [loadInbox]);

  useEffect(() => {
    if (tab === "preferences" && prefs.length === 0) {
      void loadPreferences();
    } else if (tab === "channels") {
      void loadChannels();
    }
  }, [tab, prefs.length, loadPreferences, loadChannels]);

  const handleMarkAllRead = async () => {
    try {
      await markAllNotificationsRead(session);
      await loadInbox();
      pushToast(t("workspace.notificationsHub.markAllRead"), { tone: "success" });
    } catch (e) {
      pushToast(translateApiError(e, t), { tone: "error" });
    }
  };

  const handleMarkItemRead = async (item: NotificationInboxItem) => {
    if (item.readAt) return;
    try {
      await markNotificationRead(session, item.id);
      await loadInbox();
    } catch (e) {
      pushToast(translateApiError(e, t), { tone: "error" });
    }
  };

  const handleOpenItem = async (item: NotificationInboxItem) => {
    if (!item.readAt) {
      void markNotificationRead(session, item.id)
        .then(() => loadInbox())
        .catch(() => {});
    }
    onOpenNotification?.(item);
  };

  const togglePref = (
    category: NotificationCategory,
    channel: "inAppEnabled" | "emailEnabled" | "feishuEnabled" | "dingtalkEnabled" | "wecomEnabled" | "webhookEnabled",
    val: boolean,
  ) => {
    setPrefs((prev) =>
      prev.map((row) => (row.category === category ? { ...row, [channel]: val } : row)),
    );
  };

  const handleCreateChannel = async () => {
    if (!newChName.trim() || !newChUrl.trim()) return;
    setCreatingChannel(true);
    setChannelsError("");
    try {
      const cfg: Record<string, unknown> = { webhookUrl: newChUrl.trim() };
      if (newChKind === "WECOM") {
        cfg.atAll = newChAtAll;
      } else if (newChKind === "WEBHOOK") {
        cfg.signAlgorithm = newChSignAlg;
      }
      await createNotificationChannel(session, {
        name: newChName.trim(),
        kind: newChKind,
        enabled: true,
        config: cfg,
        secretRef: newChSecretRef.trim() || undefined,
      });
      pushToast(t("notifyExt.createdToast", { name: newChName.trim() }), { tone: "success" });
      setNewChName("");
      setNewChUrl("");
      setNewChSecretRef("");
      setShowCreateChannel(false);
      await loadChannels();
    } catch (e) {
      setChannelsError(translateApiError(e, t));
    } finally {
      setCreatingChannel(false);
    }
  };

  const handleSavePrefs = async () => {
    setPrefsSaving(true);
    setPrefsError("");
    try {
      const saved = await updateNotificationPreferences(session, prefs);
      if (saved.length > 0) {
        setPrefs((prev) => {
          const map = new Map(saved.map((p) => [p.category, p]));
          return prev.map((row) => map.get(row.category) ?? row);
        });
      }
      pushToast(t("workspace.notificationsHub.preferencesSaved"), { tone: "success" });
    } catch (e) {
      // Preserve unsaved toggles in state so user can retry without losing edits.
      setPrefsError(`${t("workspace.notificationsHub.preferencesSaveFailed")} (${translateApiError(e, t)})`);
    } finally {
      setPrefsSaving(false);
    }
  };

  const formatChannelTestError = (res: NotificationTestResult): string => {
    const secretRef = res.secretRef || "secret";
    if (res.errorCode === "SECRET_EMPTY") {
      return t("workspace.notificationsHub.testSecretEmpty", { secretRef });
    }
    if (res.errorCode === "SECRET_NOT_FOUND") {
      return t("workspace.notificationsHub.testSecretMissing", { secretRef });
    }
    if (res.errorCode === "SECRET_INVALID_FORMAT") {
      return t("workspace.notificationsHub.testSecretInvalid", { secretRef });
    }
    return res.error || "Test failed";
  };

  const handleTestChannel = async (channelId: string) => {
    setTestingChannelId(channelId);
    try {
      const res = await testNotificationChannel(session, channelId);
      setLastTestByChannel((prev) => ({ ...prev, [channelId]: res }));
      if (res.success) {
        pushToast(t("workspace.notificationsHub.testSuccess", { ms: res.latencyMs }), { tone: "success" });
      } else {
        pushToast(formatChannelTestError(res), { tone: "error" });
      }
    } catch (e) {
      pushToast(translateApiError(e, t), { tone: "error" });
    } finally {
      setTestingChannelId("");
    }
  };

  const handleRetryDelivery = async (deliveryId: string) => {
    setRetryingId(deliveryId);
    try {
      await retryNotificationDelivery(session, deliveryId);
      pushToast(t("workspace.notificationsHub.retrySuccess"), { tone: "success" });
      await loadChannels();
    } catch (e) {
      pushToast(translateApiError(e, t), { tone: "error" });
    } finally {
      setRetryingId("");
    }
  };

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="notifications-hub-page">
      {/* Title row (56px) */}
      <div
        className="h-14 px-5 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <h1 className="text-[20px] leading-[28px] font-semibold m-0">
          {t("workspace.notificationsHub.title")}
        </h1>
        <div className="flex items-center gap-2">
          {tab === "inbox" && (
            <>
              <CheckboxField
                label={t("workspace.notificationsHub.unreadOnly")}
                checked={unreadOnly}
                onChange={setUnreadOnly}
              />
              <ModernButton
                size="sm"
                variant="secondary"
                icon={<CheckCheck size={13} />}
                isDisabled={unreadCount === 0}
                onPress={() => void handleMarkAllRead()}
              >
                {t("workspace.notificationsHub.markAllRead")}
              </ModernButton>
            </>
          )}
          <ModernButton
            size="sm"
            variant="secondary"
            icon={<RefreshCw size={13} />}
            onPress={() => {
              if (tab === "inbox") void loadInbox();
              else if (tab === "preferences") void loadPreferences();
              else void loadChannels();
            }}
          >
            {t("workspace.env.manualRefresh")}
          </ModernButton>
        </div>
      </div>

      <div className="px-5 pt-2 shrink-0">
        <TabsBar
          aria-label={t("workspace.notificationsHub.title")}
          selectedKey={tab}
          onSelectionChange={setTab}
          items={[
            { id: "inbox", label: t("workspace.notificationsHub.tabInbox"), count: unreadCount },
            { id: "preferences", label: t("workspace.notificationsHub.tabPreferences") },
            { id: "channels", label: t("workspace.notificationsHub.tabChannels"), count: deadLetterCount > 0 ? deadLetterCount : undefined },
          ]}
        />
      </div>

      <div className="flex-1 min-h-0 overflow-y-auto p-5">
        {tab === "inbox" && (
          <div className="flex flex-col gap-3">
            {inboxError && (
              <NoticeBanner
                tone="danger"
                action={
                  <ModernButton size="sm" variant="secondary" onPress={() => void loadInbox()}>
                    {t("workspace.env.retry")}
                  </ModernButton>
                }
              >
                {inboxError}
              </NoticeBanner>
            )}
            <DataTable
              aria-label={t("workspace.notificationsHub.tabInbox")}
              loading={inboxLoading}
              rows={inbox}
              rowKey={(item) => item.id}
              onRowAction={(item) => void handleOpenItem(item)}
              emptyState={
                <EmptyStateView
                  kind={unreadOnly ? "no-results" : "empty"}
                  title={t("workspace.notificationsHub.emptyInboxTitle")}
                  description={t("workspace.notificationsHub.emptyInboxDesc")}
                  action={
                    unreadOnly ? (
                      <ModernButton variant="secondary" onPress={() => setUnreadOnly(false)}>
                        {t("workspace.approvals.clearFilters")}
                      </ModernButton>
                    ) : undefined
                  }
                />
              }
              columns={[
                {
                  key: "status",
                  header: t("workspace.overview.colStatus"),
                  width: "96px",
                  render: (item) => (
                    <StatusIndicator
                      tone={item.readAt ? "neutral" : "running"}
                      label={item.readAt ? (isEn ? "Read" : "已读") : isEn ? "Unread" : "未读"}
                    />
                  ),
                },
                {
                  key: "title",
                  header: isEn ? "Notification" : "通知内容",
                  render: (item) => (
                    <div className="min-w-0">
                      <div className="font-medium truncate">{item.title}</div>
                      {item.body && (
                        <div className="text-[12px] truncate" style={{ color: "var(--er-text-2)" }}>
                          {item.body}
                        </div>
                      )}
                    </div>
                  ),
                },
                {
                  key: "ontology",
                  header: t("workspace.env.ontologyLabel"),
                  width: "140px",
                  render: (item) => <span className="er-mono text-[12px]">{item.ontology || "—"}</span>,
                },
                {
                  key: "createdAt",
                  header: t("workspace.overview.colTime"),
                  width: "160px",
                  numeric: true,
                  render: (item) =>
                    item.createdAt ? new Date(item.createdAt).toLocaleString() : "—",
                },
                {
                  key: "actions",
                  header: isEn ? "Actions" : "操作",
                  width: "190px",
                  render: (item) => (
                    <div className="flex items-center gap-1.5" data-testid={`inbox-item-${item.id}`}>
                      {!item.readAt && (
                        <ModernButton
                          size="sm"
                          variant="ghost"
                          data-testid={`inbox-mark-read-${item.id}`}
                          onPress={() => void handleMarkItemRead(item)}
                        >
                          {t("notifications.markRead")}
                        </ModernButton>
                      )}
                      {item.deepLink && (
                        <ModernButton
                          size="sm"
                          variant="secondary"
                          data-testid={`inbox-open-${item.id}`}
                          onPress={() => void handleOpenItem(item)}
                        >
                          {t("notifications.openTarget")}
                        </ModernButton>
                      )}
                    </div>
                  ),
                },
              ]}
            />
          </div>
        )}

        {tab === "preferences" && (
          <div className="max-w-[820px] flex flex-col gap-4" data-testid="notification-preferences-panel">
            {prefsError && (
              <NoticeBanner tone="danger" data-testid="preferences-error-banner">
                {prefsError}
              </NoticeBanner>
            )}
            <table className="w-full border-collapse">
              <thead>
                <tr className="h-8 border-b" style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}>
                  <th className="px-3 text-left text-[12px] font-medium" style={{ color: "var(--er-text-2)" }}>
                    {isEn ? "Category" : "通知类别"}
                  </th>
                  <th className="px-3 text-center text-[12px] font-medium w-[110px]" style={{ color: "var(--er-text-2)" }}>
                    {t("workspace.notificationsHub.channelInApp")}
                  </th>
                  <th className="px-3 text-center text-[12px] font-medium w-[110px]" style={{ color: "var(--er-text-2)" }}>
                    {t("workspace.notificationsHub.channelEmail")}
                  </th>
                  <th className="px-3 text-center text-[12px] font-medium w-[110px]" style={{ color: "var(--er-text-2)" }}>
                    {t("workspace.notificationsHub.channelFeishu")}
                  </th>
                  <th className="px-3 text-center text-[12px] font-medium w-[110px]" style={{ color: "var(--er-text-2)" }}>
                    {t("workspace.notificationsHub.channelDingtalk")}
                  </th>
                  <th className="px-3 text-center text-[12px] font-medium w-[110px]" style={{ color: "var(--er-text-2)" }}>
                    {t("notifyExt.channelWeCom")}
                  </th>
                  <th className="px-3 text-center text-[12px] font-medium w-[120px]" style={{ color: "var(--er-text-2)" }}>
                    {t("notifyExt.channelWebhook")}
                  </th>
                </tr>
              </thead>
              <tbody>
                {prefs.map((row) => {
                  const meta = ALL_CATEGORIES.find((c) => c.key === row.category);
                  const isLiveReport = row.category === "REPORT_SUBSCRIPTION";
                  return (
                    <tr
                      key={row.category}
                      data-testid={`pref-row-${row.category}`}
                      className="h-10 border-b text-[13px]"
                      style={{ borderColor: "var(--er-line)" }}
                    >
                      <td className="px-3 font-medium">
                        {isEn ? meta?.en || row.category : meta?.zh || row.category}
                      </td>
                      <td className="px-3 text-center">
                        <SwitchField
                          aria-label={`${row.category}-inApp`}
                          checked={row.inAppEnabled}
                          disabled={prefsLoading}
                          onChange={(v) => togglePref(row.category, "inAppEnabled", v)}
                        />
                      </td>
                      <td className="px-3 text-center">
                        <SwitchField
                          aria-label={`${row.category}-email`}
                          checked={row.emailEnabled}
                          disabled={prefsLoading}
                          onChange={(v) => togglePref(row.category, "emailEnabled", v)}
                        />
                      </td>
                      <td className="px-3 text-center">
                        {isLiveReport ? (
                          <span
                            className="text-[12px]"
                            style={{ color: "var(--er-text-3)" }}
                            data-testid="pref-live-report-feishu-na"
                          >
                            {t("workspace.notificationsHub.notApplicable")}
                          </span>
                        ) : (
                          <SwitchField
                            aria-label={`${row.category}-feishu`}
                            checked={row.feishuEnabled}
                            disabled={prefsLoading}
                            onChange={(v) => togglePref(row.category, "feishuEnabled", v)}
                          />
                        )}
                      </td>
                      <td className="px-3 text-center">
                        {isLiveReport ? (
                          <span
                            className="text-[12px]"
                            style={{ color: "var(--er-text-3)" }}
                            data-testid="pref-live-report-dingtalk-na"
                          >
                            {t("workspace.notificationsHub.notApplicable")}
                          </span>
                        ) : (
                          <SwitchField
                            aria-label={`${row.category}-dingtalk`}
                            checked={row.dingtalkEnabled}
                            disabled={prefsLoading}
                            onChange={(v) => togglePref(row.category, "dingtalkEnabled", v)}
                          />
                        )}
                      </td>
                      <td className="px-3 text-center">
                        {isLiveReport ? (
                          <span className="text-[12px]" style={{ color: "var(--er-text-3)" }}>
                            {t("workspace.notificationsHub.notApplicable")}
                          </span>
                        ) : (
                          <SwitchField
                            aria-label={`${row.category}-wecom`}
                            checked={row.wecomEnabled ?? true}
                            disabled={prefsLoading}
                            onChange={(v) => togglePref(row.category, "wecomEnabled", v)}
                          />
                        )}
                      </td>
                      <td className="px-3 text-center">
                        {isLiveReport ? (
                          <span className="text-[12px]" style={{ color: "var(--er-text-3)" }}>
                            {t("workspace.notificationsHub.notApplicable")}
                          </span>
                        ) : (
                          <SwitchField
                            aria-label={`${row.category}-webhook`}
                            checked={row.webhookEnabled ?? true}
                            disabled={prefsLoading}
                            onChange={(v) => togglePref(row.category, "webhookEnabled", v)}
                          />
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>

            <div className="flex justify-end">
              <ModernButton
                variant="primary"
                loading={prefsSaving}
                onPress={() => void handleSavePrefs()}
                data-testid="save-preferences-btn"
              >
                {t("workspace.notificationsHub.savePreferences")}
              </ModernButton>
            </div>
          </div>
        )}

        {tab === "channels" && (
          <div className="flex flex-col gap-5" data-testid="notification-channels-panel">
            {channelsForbidden ? (
              <EmptyStateView
                kind="forbidden"
                title={t("workspace.notificationsHub.channelsForbiddenTitle")}
                description={t("workspace.notificationsHub.channelsForbiddenDesc")}
                missingRequirement={t("workspace.notificationsHub.channelsForbiddenReq")}
                data-testid="channels-forbidden-empty"
              />
            ) : (
              <>
                {channelsError && (
                  <NoticeBanner tone="danger">{channelsError}</NoticeBanner>
                )}

                <div className="flex items-center justify-between gap-2">
                  <div className="text-[13px] font-semibold">{t("workspace.notificationsHub.tabChannels")}</div>
                  <ModernButton
                    size="sm"
                    variant="primary"
                    icon={<Plus size={13} />}
                    onPress={() => setShowCreateChannel((v) => !v)}
                    data-testid="notify-add-channel-btn"
                  >
                    {t("notifyExt.btnCreateChannel")}
                  </ModernButton>
                </div>

                {showCreateChannel && (
                  <div
                    className="rounded-lg border p-4 flex flex-col gap-3"
                    style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
                    data-testid="notify-create-channel-form"
                  >
                    <div className="text-[13px] font-semibold">{t("notifyExt.createTitle")}</div>
                    <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
                      <label className="flex flex-col gap-1 text-[12px]">
                        <span style={{ color: "var(--er-text-2)" }}>{t("notifyExt.nameLabel")}</span>
                        <input
                          value={newChName}
                          onChange={(e) => setNewChName(e.target.value)}
                          placeholder="ops-wecom-bot"
                          className="h-8 px-2.5 rounded border text-[13px]"
                          style={{ borderColor: "var(--er-line)", background: "var(--er-surface)", color: "var(--er-text-1)" }}
                          data-testid="notify-channel-name-input"
                        />
                      </label>
                      <label className="flex flex-col gap-1 text-[12px]">
                        <span style={{ color: "var(--er-text-2)" }}>{t("notifyExt.kindLabel")}</span>
                        <select
                          value={newChKind}
                          onChange={(e) => setNewChKind(e.target.value as NotificationChannelKind)}
                          className="h-8 px-2 rounded border text-[13px]"
                          style={{ borderColor: "var(--er-line)", background: "var(--er-surface)", color: "var(--er-text-1)" }}
                          data-testid="notify-channel-kind-select"
                        >
                          <option value="WECOM">{t("notifyExt.kind_WECOM")}</option>
                          <option value="WEBHOOK">{t("notifyExt.kind_WEBHOOK")}</option>
                          <option value="FEISHU">{t("notifyExt.kind_FEISHU")}</option>
                          <option value="DINGTALK">{t("notifyExt.kind_DINGTALK")}</option>
                        </select>
                      </label>
                      <label className="flex flex-col gap-1 text-[12px]">
                        <span style={{ color: "var(--er-text-2)" }}>{t("notifyExt.secretRefLabel")}</span>
                        <input
                          value={newChSecretRef}
                          onChange={(e) => setNewChSecretRef(e.target.value)}
                          placeholder="vault://notify/signing-key"
                          className="h-8 px-2.5 rounded border text-[13px]"
                          style={{ borderColor: "var(--er-line)", background: "var(--er-surface)", color: "var(--er-text-1)" }}
                          data-testid="notify-channel-secret-input"
                        />
                      </label>
                    </div>
                    <div className="grid grid-cols-1 md:grid-cols-3 gap-3 items-end">
                      <label className="flex flex-col gap-1 text-[12px] md:col-span-2">
                        <span style={{ color: "var(--er-text-2)" }}>{t("notifyExt.webhookUrlLabel")}</span>
                        <input
                          value={newChUrl}
                          onChange={(e) => setNewChUrl(e.target.value)}
                          placeholder="https://qyapi.weixin.qq.com/cgi-bin/webhook/send"
                          className="h-8 px-2.5 rounded border text-[13px]"
                          style={{ borderColor: "var(--er-line)", background: "var(--er-surface)", color: "var(--er-text-1)" }}
                          data-testid="notify-channel-url-input"
                        />
                      </label>
                      {newChKind === "WEBHOOK" ? (
                        <label className="flex flex-col gap-1 text-[12px]">
                          <span style={{ color: "var(--er-text-2)" }}>{t("notifyExt.signAlgLabel")}</span>
                          <select
                            value={newChSignAlg}
                            onChange={(e) => setNewChSignAlg(e.target.value as "HMAC-SHA256" | "HMAC-SM3")}
                            className="h-8 px-2 rounded border text-[13px]"
                            style={{ borderColor: "var(--er-line)", background: "var(--er-surface)", color: "var(--er-text-1)" }}
                            data-testid="notify-channel-signalg-select"
                          >
                            <option value="HMAC-SHA256">HMAC-SHA256</option>
                            <option value="HMAC-SM3">HMAC-SM3</option>
                          </select>
                        </label>
                      ) : newChKind === "WECOM" ? (
                        <CheckboxField
                          label={t("notifyExt.atAllLabel")}
                          checked={newChAtAll}
                          onChange={setNewChAtAll}
                        />
                      ) : (
                        <div />
                      )}
                    </div>
                    <div className="flex justify-end gap-2">
                      <ModernButton size="sm" variant="secondary" onPress={() => setShowCreateChannel(false)}>
                        {t("common.cancel")}
                      </ModernButton>
                      <ModernButton
                        size="sm"
                        variant="primary"
                        loading={creatingChannel}
                        isDisabled={!newChName.trim() || !newChUrl.trim()}
                        onPress={() => void handleCreateChannel()}
                        data-testid="notify-save-channel-btn"
                      >
                        {t("notifyExt.btnSaveChannel")}
                      </ModernButton>
                    </div>
                  </div>
                )}

                <DataTable
                  aria-label={t("workspace.notificationsHub.tabChannels")}
                  loading={channelsLoading}
                  rows={channels}
                  rowKey={(c) => c.channelId}
                  columns={[
                    {
                      key: "name",
                      header: isEn ? "Channel" : "渠道名称",
                      render: (c) => (
                        <div>
                          <div className="font-medium">{c.name}</div>
                          {lastTestByChannel[c.channelId] && (
                            <div
                              data-testid={`channel-test-result-${c.channelId}`}
                              className="text-[12px]"
                              style={{
                                color: lastTestByChannel[c.channelId].success ? "var(--er-ok)" : "var(--er-danger)",
                              }}
                            >
                              {lastTestByChannel[c.channelId].success
                                ? t("workspace.notificationsHub.testSuccess", { ms: lastTestByChannel[c.channelId].latencyMs })
                                : formatChannelTestError(lastTestByChannel[c.channelId])}
                            </div>
                          )}
                        </div>
                      ),
                    },
                    {
                      key: "kind",
                      header: isEn ? "Type" : "类型",
                      width: "120px",
                      render: (c) => <span className="er-mono text-[12px]">{c.kind}</span>,
                    },
                    {
                      key: "status",
                      header: t("workspace.overview.colStatus"),
                      width: "110px",
                      render: (c) => (
                        <StatusIndicator
                          tone={c.enabled ? "ok" : "neutral"}
                          label={c.enabled ? (isEn ? "Enabled" : "已启用") : isEn ? "Disabled" : "已停用"}
                        />
                      ),
                    },
                    {
                      key: "action",
                      header: isEn ? "Actions" : "操作",
                      width: "140px",
                      render: (c) => (
                        <ModernButton
                          size="sm"
                          variant="secondary"
                          icon={<Send size={12} />}
                          loading={testingChannelId === c.channelId}
                          onPress={() => void handleTestChannel(c.channelId)}
                          data-testid={`test-channel-${c.channelId}`}
                        >
                          {t("workspace.notificationsHub.testChannel")}
                        </ModernButton>
                      ),
                    },
                  ]}
                />

                <div className="flex flex-col gap-2">
                  <div className="flex items-center justify-between">
                    <h2 className="text-[14px] font-semibold m-0">
                      {t("workspace.notificationsHub.deliveriesTitle")}
                    </h2>
                    {deadLetterCount > 0 && (
                      <StatusIndicator
                        tone="danger"
                        label={t("workspace.notificationsHub.deadLetterCount", { count: deadLetterCount })}
                      />
                    )}
                  </div>
                  <DataTable
                    aria-label={t("workspace.notificationsHub.deliveriesTitle")}
                    rows={deliveries}
                    rowKey={(d) => d.deliveryId}
                    columns={[
                      {
                        key: "subject",
                        header: isEn ? "Subject" : "主题",
                        render: (d) => (
                          <div className="min-w-0">
                            <div className="truncate">{d.subject}</div>
                            {d.lastError && (
                              <div className="text-[12px] truncate" style={{ color: "var(--er-danger)" }}>
                                {d.lastError}
                              </div>
                            )}
                          </div>
                        ),
                      },
                      {
                        key: "kind",
                        header: isEn ? "Channel" : "渠道",
                        width: "110px",
                        render: (d) => <span className="er-mono text-[12px]">{d.channelKind}</span>,
                      },
                      {
                        key: "status",
                        header: t("workspace.overview.colStatus"),
                        width: "120px",
                        render: (d) => (
                          <StatusIndicator
                            tone={d.status === "SENT" ? "ok" : d.status === "DEAD_LETTER" ? "danger" : "warn"}
                            label={d.status}
                          />
                        ),
                      },
                      {
                        key: "retry",
                        header: isEn ? "Action" : "操作",
                        width: "120px",
                        render: (d) =>
                          d.status === "DEAD_LETTER" ? (
                            <ModernButton
                              size="sm"
                              variant="secondary"
                              icon={<RotateCcw size={12} />}
                              loading={retryingId === d.deliveryId}
                              onPress={() => void handleRetryDelivery(d.deliveryId)}
                              data-testid={`retry-delivery-${d.deliveryId}`}
                            >
                              {t("workspace.notificationsHub.retryDelivery")}
                            </ModernButton>
                          ) : (
                            <span style={{ color: "var(--er-text-3)" }}>—</span>
                          ),
                      },
                    ]}
                  />
                </div>
              </>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
