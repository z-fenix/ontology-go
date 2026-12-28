import React from "react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ThemeProvider, ToastProvider } from "./design-system";
import i18n from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { ModernToastProvider } from "./primitives";
import { NotificationsHubPage } from "./workspace/NotificationsHubPage";
import type { SessionConfig } from "./api";

const BASE_SESSION: SessionConfig = {
  actor: "alice",
  groups: "sys_admin,approvers",
  token: "test-jwt",
  ontology: "supply_chain",
  scenarioId: "",
  branch: "main",
};

function renderWithProviders(ui: React.ReactElement) {
  return render(
    <ThemeProvider>
      <ToastProvider>
        <ModernToastProvider>{ui}</ModernToastProvider>
      </ToastProvider>
    </ThemeProvider>,
  );
}

describe("Notification Center bilingual dictionary symmetry", () => {
  it("keeps zh-CN and en-US notifications keys 100% symmetric with zero CJK in en-US", () => {
    const zhKeys = Object.keys(zhCN.notifications).sort();
    const enKeys = Object.keys(enUS.notifications).sort();
    expect(zhKeys).toEqual(enKeys);
    for (const key of enKeys) {
      const val = enUS.notifications[key as keyof typeof enUS.notifications];
      expect(val).not.toMatch(/[\u4e00-\u9fff]/);
    }
  });
});

describe("NotificationsHubPage end-to-end interactions", () => {
  const originalFetch = globalThis.fetch;

  beforeEach(async () => {
    await i18n.changeLanguage("zh-CN");
  });

  afterEach(() => {
    globalThis.fetch = originalFetch;
    vi.restoreAllMocks();
  });

  it("renders inbox, marks items read, updates preferences, tests channels, and retries dead letters", async () => {
    const calls: string[] = [];
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method || "GET";
      calls.push(`${method} ${new URL(url, "http://127.0.0.1").pathname}`);

      if (url.includes("/api/v1/notifications/inbox/ntf_1/read")) {
        return new Response(
          JSON.stringify({
            id: "ntf_1",
            recipientId: "alice",
            ontology: "supply_chain",
            category: "ACTION_APPROVAL",
            severity: "URGENT",
            title: "待审批：加急调拨",
            body: "订单 ORD-99 等待审批",
            deepLink: "?page=approvals&ontology=supply_chain&id=apr_99",
            readAt: "2026-12-22T11:00:00Z",
            createdAt: "2026-12-22T10:55:00Z",
          }),
          { status: 200 },
        );
      }
      if (url.includes("/api/v1/notifications/inbox")) {
        return new Response(
          JSON.stringify({
            unreadCount: 1,
            data: [
              {
                id: "ntf_1",
                recipientId: "alice",
                ontology: "supply_chain",
                category: "ACTION_APPROVAL",
                severity: "URGENT",
                title: "待审批：加急调拨",
                body: "订单 ORD-99 等待审批",
                deepLink: "?page=approvals&ontology=supply_chain&id=apr_99",
                requesterId: "bob",
                resourceId: "apr_99",
                createdAt: "2026-12-22T10:55:00Z",
              },
            ],
          }),
          { status: 200 },
        );
      }
      if (url.includes("/api/v1/notifications/preferences")) {
        const body = init?.body ? JSON.parse(String(init.body)) : null;
        return new Response(
          JSON.stringify({
            data: body?.preferences ?? [
              {
                category: "ACTION_APPROVAL",
                inAppEnabled: true,
                emailEnabled: true,
                feishuEnabled: true,
                dingtalkEnabled: false,
              },
            ],
          }),
          { status: 200 },
        );
      }
      if (url.includes("/api/v1/notifications/channels/nch_1/test")) {
        return new Response(
          JSON.stringify({
            channelId: "nch_1",
            channelKind: "FEISHU",
            success: true,
            target: "审批飞书群",
            latencyMs: 42,
          }),
          { status: 200 },
        );
      }
      if (url.includes("/api/v1/notifications/channels")) {
        return new Response(
          JSON.stringify({
            data: [
              {
                channelId: "nch_1",
                name: "审批飞书群",
                kind: "FEISHU",
                enabled: true,
                eventTypes: ["ACTION_APPROVAL"],
                ontologyScope: ["supply_chain"],
                config: { webhookUrl: "https://open.feishu.cn/open-apis/bot/v2/hook/demo" },
                secretRef: "vault://feishu-sign",
                createdAt: "2026-12-22T10:00:00Z",
                updatedAt: "2026-12-22T10:00:00Z",
              },
            ],
          }),
          { status: 200 },
        );
      }
      if (url.includes("/api/v1/notifications/deliveries/ndl_1/retry")) {
        return new Response(
          JSON.stringify({
            deliveryId: "ndl_1",
            channelId: "nch_1",
            channelKind: "FEISHU",
            status: "PENDING",
            attempts: 0,
            maxAttempts: 5,
            nextAttemptAt: "2026-12-22T11:01:00Z",
            subject: "待审批：加急调拨",
            createdAt: "2026-12-22T10:55:00Z",
            updatedAt: "2026-12-22T11:01:00Z",
          }),
          { status: 200 },
        );
      }
      if (url.includes("/api/v1/notifications/deliveries")) {
        return new Response(
          JSON.stringify({
            deadLetterCount: 1,
            data: [
              {
                deliveryId: "ndl_1",
                channelId: "nch_1",
                channelKind: "FEISHU",
                recipientTarget: "审批飞书群",
                subject: "待审批：加急调拨",
                status: "DEAD_LETTER",
                attempts: 5,
                maxAttempts: 5,
                nextAttemptAt: "2026-12-22T10:55:00Z",
                lastError: "egress denied",
                createdAt: "2026-12-22T10:55:00Z",
                updatedAt: "2026-12-22T10:59:00Z",
              },
            ],
          }),
          { status: 200 },
        );
      }
      return new Response("{}", { status: 200 });
    }) as typeof fetch;

    const onOpen = vi.fn();
    let parentRenders = 0;
    function Wrapper() {
      parentRenders++;
      const [, setTick] = React.useState(0);
      return (
        <NotificationsHubPage
          session={BASE_SESSION}
          liveConnected
          onInboxChanged={() => setTick((n) => n + 1)}
          onOpenNotification={onOpen}
        />
      );
    }
    renderWithProviders(<Wrapper />);

    // 1. Inbox item renders & does NOT trigger an infinite refetch loop even with an inline onInboxChanged callback
    await waitFor(() => expect(screen.getByText("待审批：加急调拨")).toBeTruthy());
    const inboxGetCount = calls.filter((c) => c.startsWith("GET ") && c.endsWith("/api/v1/notifications/inbox")).length;
    expect(inboxGetCount).toBe(1);
    expect(parentRenders).toBeLessThan(5);
    fireEvent.click(screen.getByTestId("inbox-mark-read-ntf_1"));
    await waitFor(() => expect(calls.some((c) => c.startsWith("POST ") && c.endsWith("/api/v1/notifications/inbox/ntf_1/read"))).toBe(true));

    // 2. Switch to Preferences tab & save
    fireEvent.click(screen.getByTestId("tab-preferences"));
    await waitFor(() => expect(screen.getByTestId("save-preferences-btn")).toBeTruthy());
    fireEvent.click(screen.getByTestId("save-preferences-btn"));
    await waitFor(() => expect(calls.some((c) => c.startsWith("PUT ") && c.endsWith("/api/v1/notifications/preferences"))).toBe(true));

    // 3. Switch to Channels & Deliveries tab -> Test Send + Dead-Letter Retry
    fireEvent.click(screen.getByTestId("tab-channels"));
    await waitFor(() => expect(screen.getByTestId("test-channel-nch_1")).toBeTruthy());
    fireEvent.click(screen.getByTestId("test-channel-nch_1"));
    await waitFor(() => expect(screen.getByTestId("channel-test-result-nch_1").textContent).toMatch(/42\s*ms/));
    fireEvent.click(screen.getByTestId("retry-delivery-ndl_1"));
    await waitFor(() => expect(calls.some((c) => c.startsWith("POST ") && c.endsWith("/api/v1/notifications/deliveries/ndl_1/retry"))).toBe(true));
  });
});
