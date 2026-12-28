import { Bell, CheckCheck } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import type { NotificationInboxItem } from "../types";
import { ModernButton } from "../primitives";

export interface NotificationBellPopoverProps {
  unreadCount: number;
  items: NotificationInboxItem[];
  onOpenNotification: (item: NotificationInboxItem) => void;
  onMarkAllRead: () => void;
  onOpenInbox: () => void;
}

export function formatUnreadBadge(count: number): string {
  if (count > 99) return "99+";
  return String(count);
}

export function NotificationBellPopover({
  unreadCount,
  items,
  onOpenNotification,
  onMarkAllRead,
  onOpenInbox,
}: NotificationBellPopoverProps) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    const onDocClick = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDocClick);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDocClick);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  return (
    <div ref={rootRef} className="relative">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-label={t("workspace.env.notificationsAria", { count: unreadCount })}
        aria-expanded={open}
        data-testid="env-notification-bell"
        className="relative h-8 px-2 rounded-[4px] border inline-flex items-center gap-1.5 text-[12px] cursor-pointer"
        style={{
          background: "var(--er-canvas)",
          borderColor: "var(--er-line)",
          color: "var(--er-text)",
        }}
      >
        <Bell size={15} aria-hidden="true" />
        {unreadCount > 0 && (
          <span
            data-testid="env-notification-badge"
            className="min-w-[18px] h-[18px] px-1 rounded-full text-[11px] font-semibold er-mono inline-flex items-center justify-center"
            style={{
              background: "var(--er-danger)",
              color: "#ffffff",
            }}
          >
            {formatUnreadBadge(unreadCount)}
          </span>
        )}
      </button>

      {open && (
        <div
          role="dialog"
          aria-label={t("workspace.notificationsHub.title")}
          data-testid="notification-bell-popover"
          className="absolute right-0 mt-1.5 w-[360px] rounded-[6px] border z-50 overflow-hidden"
          style={{
            background: "var(--er-canvas)",
            borderColor: "var(--er-line)",
            boxShadow: "var(--er-shadow-overlay)",
          }}
        >
          <div
            className="px-3.5 py-2.5 border-b flex items-center justify-between gap-2"
            style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
          >
            <strong className="text-[13px] font-semibold">
              {t("workspace.notificationsHub.title")}
              {unreadCount > 0 ? ` (${formatUnreadBadge(unreadCount)})` : ""}
            </strong>
            {unreadCount > 0 && (
              <ModernButton
                size="sm"
                variant="ghost"
                icon={<CheckCheck size={13} />}
                onPress={() => onMarkAllRead()}
              >
                {t("workspace.notificationsHub.markAllRead")}
              </ModernButton>
            )}
          </div>

          <div className="max-h-[320px] overflow-y-auto divide-y" style={{ borderColor: "var(--er-line)" }}>
            {items.length === 0 ? (
              <div className="px-4 py-8 text-center text-[12px]" style={{ color: "var(--er-text-3)" }}>
                {t("workspace.notificationsHub.bellEmpty")}
              </div>
            ) : (
              items.slice(0, 8).map((item) => (
                <button
                  key={item.id}
                  type="button"
                  onClick={() => {
                    setOpen(false);
                    onOpenNotification(item);
                  }}
                  className="w-full text-left px-3.5 py-2.5 border-0 cursor-pointer flex flex-col gap-0.5 hover:bg-[var(--er-subtle)]"
                  style={{
                    background: item.readAt ? "var(--er-canvas)" : "var(--er-accent-bg)",
                  }}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-[13px] font-medium truncate" style={{ color: "var(--er-text)" }}>
                      {item.title}
                    </span>
                    <span className="text-[11px] er-mono shrink-0" style={{ color: "var(--er-text-3)" }}>
                      {item.createdAt ? new Date(item.createdAt).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) : ""}
                    </span>
                  </div>
                  {item.body && (
                    <span className="text-[12px] line-clamp-2" style={{ color: "var(--er-text-2)" }}>
                      {item.body}
                    </span>
                  )}
                </button>
              ))
            )}
          </div>

          <div
            className="px-3.5 py-2 border-t flex justify-end"
            style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
          >
            <ModernButton
              size="sm"
              variant="ghost"
              onPress={() => {
                setOpen(false);
                onOpenInbox();
              }}
            >
              {t("workspace.notificationsHub.openInbox")}
            </ModernButton>
          </div>
        </div>
      )}
    </div>
  );
}
