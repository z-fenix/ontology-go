import { useCallback, useState } from "react";
import { AlertCircle, CheckCircle2, Info, X } from "lucide-react";

export type ToastKind = "success" | "error" | "info";

export interface Toast {
  id: number;
  kind: ToastKind;
  text: string;
}

let nextId = 1;

export function useToasts() {
  const [toasts, setToasts] = useState<Toast[]>([]);
  const dismiss = useCallback((id: number) => setToasts((t) => t.filter((x) => x.id !== id)), []);
  const push = useCallback(
    (kind: ToastKind, text: string) => {
      const id = nextId++;
      setToasts((t) => [...t, { id, kind, text }]);
      if (kind !== "error") {
        window.setTimeout(() => dismiss(id), 5000);
      }
    },
    [dismiss],
  );
  return { toasts, push, dismiss };
}

export function ToastStack(props: { toasts: Toast[]; onDismiss: (id: number) => void }) {
  return (
    <div className="toasts" role="status" aria-live="polite" data-testid="mro-toast-stack">
      {props.toasts.map((t) => (
        <div key={t.id} className={`toast toast-${t.kind}`} role={t.kind === "error" ? "alert" : "status"}>
          <div style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
            {t.kind === "success" ? (
              <CheckCircle2 size={15} aria-hidden="true" />
            ) : t.kind === "error" ? (
              <AlertCircle size={15} aria-hidden="true" />
            ) : (
              <Info size={15} aria-hidden="true" />
            )}
            <span>{t.text}</span>
          </div>
          <button
            type="button"
            aria-label="关闭通知"
            onClick={() => props.onDismiss(t.id)}
            style={{ border: 0, background: "transparent", color: "inherit", cursor: "pointer", padding: 2 }}
          >
            <X size={14} />
          </button>
        </div>
      ))}
    </div>
  );
}
