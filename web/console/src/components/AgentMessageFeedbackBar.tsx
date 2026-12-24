import { CheckCircle2, ShieldCheck, ThumbsDown, ThumbsUp, X } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import {
  submitAgentMessageFeedback,
  type AgentMessageFeedback,
  type SessionConfig,
} from "../api";
import { Badge, Button, Textarea, useToast } from "../design-system";

interface Props {
  session: SessionConfig;
  sessionId: string;
  messageId: string;
  existing?: AgentMessageFeedback;
  compact?: boolean;
  onSubmitted?: (fb: AgentMessageFeedback) => void;
}

const REASON_TAGS: Array<{ id: string; labelKey: string }> = [
  { id: "HALLUCINATION", labelKey: "feedbackFlywheel.tagHallucination" },
  { id: "WRONG_TOOL", labelKey: "feedbackFlywheel.tagWrongTool" },
  { id: "INCOMPLETE", labelKey: "feedbackFlywheel.tagIncomplete" },
  { id: "POLICY_ISSUE", labelKey: "feedbackFlywheel.tagPolicyIssue" },
];

export function AgentMessageFeedbackBar({
  session,
  sessionId,
  messageId,
  existing,
  compact = false,
  onSubmitted,
}: Props) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [saved, setSaved] = useState<AgentMessageFeedback | undefined>(existing);
  const [openDown, setOpenDown] = useState(false);
  const [tags, setTags] = useState<string[]>(existing?.reasonTags ?? []);
  const [golden, setGolden] = useState<string>(existing?.goldenCorrection ?? "");
  const [comment, setComment] = useState<string>(existing?.comment ?? "");
  const [busy, setBusy] = useState(false);

  const current = saved ?? existing;
  const isPromoted = current?.status === "PROMOTED";

  const toggleTag = (id: string) => {
    setTags((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  };

  const handleSubmit = async (rating: "UP" | "DOWN") => {
    if (!sessionId || !messageId || isPromoted) return;
    setBusy(true);
    try {
      const res = await submitAgentMessageFeedback(session, sessionId, messageId, {
        rating,
        reasonTags: rating === "DOWN" ? tags : [],
        goldenCorrection: rating === "DOWN" ? golden.trim() : "",
        comment: rating === "DOWN" ? comment.trim() : "",
      });
      setSaved(res);
      setOpenDown(false);
      onSubmitted?.(res);
      const masked = res.piiSummary?.totalReplaced ?? 0;
      toast(
        masked > 0
          ? t("feedbackFlywheel.toastSaved", { count: masked })
          : t("feedbackFlywheel.toastSavedClean"),
        { tone: "success" },
      );
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    } finally {
      setBusy(false);
    }
  };

  if (!sessionId || !messageId) return null;

  return (
    <div
      className={`flex flex-col gap-2 ${compact ? "mt-1.5 pt-1.5" : "mt-1 pt-2"} border-t`}
      style={{ borderColor: "var(--border-subtle)" }}
      data-testid={`message-feedback-bar-${messageId}`}
    >
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="flex items-center gap-1.5">
          <button
            type="button"
            disabled={busy || isPromoted}
            title={t("feedbackFlywheel.thumbsUpTitle")}
            onClick={() => void handleSubmit("UP")}
            data-testid={`feedback-up-${messageId}`}
            className="inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] transition-colors cursor-pointer disabled:opacity-50"
            style={{
              borderColor: current?.rating === "UP" ? "var(--success)" : "var(--border-subtle)",
              background: current?.rating === "UP" ? "var(--success-soft)" : "transparent",
              color: current?.rating === "UP" ? "var(--success)" : "var(--text-muted)",
            }}
          >
            <ThumbsUp size={11} />
            {!compact && <span>{t("feedbackFlywheel.ratedUpBadge")}</span>}
          </button>
          <button
            type="button"
            disabled={busy || isPromoted}
            title={t("feedbackFlywheel.thumbsDownTitle")}
            onClick={() => setOpenDown((v) => !v)}
            data-testid={`feedback-down-${messageId}`}
            className="inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] transition-colors cursor-pointer disabled:opacity-50"
            style={{
              borderColor:
                current?.rating === "DOWN" || openDown ? "var(--danger)" : "var(--border-subtle)",
              background:
                current?.rating === "DOWN" || openDown ? "var(--danger-soft)" : "transparent",
              color:
                current?.rating === "DOWN" || openDown ? "var(--danger)" : "var(--text-muted)",
            }}
          >
            <ThumbsDown size={11} />
            {!compact && <span>{t("feedbackFlywheel.ratedDownBadge")}</span>}
          </button>
        </div>

        <div className="flex items-center gap-1.5">
          {current && (current.piiSummary?.totalReplaced ?? 0) > 0 && (
            <Badge tone="blue" className="text-[10px]">
              <ShieldCheck size={10} className="inline mr-0.5" />
              {t("feedbackFlywheel.piiMaskedBadge", { count: current.piiSummary.totalReplaced })}
            </Badge>
          )}
          {isPromoted && (
            <Badge tone="green" className="text-[10px]">
              <CheckCircle2 size={10} className="inline mr-0.5" />
              {t("feedbackFlywheel.promotedBadge")}
            </Badge>
          )}
        </div>
      </div>

      {openDown && !isPromoted && (
        <div
          className="rounded-lg border p-2.5 flex flex-col gap-2 text-[11.5px]"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
          data-testid={`feedback-composer-${messageId}`}
        >
          <div className="flex items-center justify-between gap-2">
            <span className="font-semibold">{t("feedbackFlywheel.formTitle")}</span>
            <button
              type="button"
              onClick={() => setOpenDown(false)}
              className="p-0.5 rounded hover:opacity-80 cursor-pointer"
              style={{ color: "var(--text-muted)" }}
            >
              <X size={12} />
            </button>
          </div>
          <div className="text-[10.5px] flex items-center gap-1" style={{ color: "var(--text-muted)" }}>
            <ShieldCheck size={11} style={{ color: "var(--accent)" }} />
            <span>{t("feedbackFlywheel.piiNotice")}</span>
          </div>
          <div className="flex flex-wrap gap-1.5">
            {REASON_TAGS.map((tag) => {
              const active = tags.includes(tag.id);
              return (
                <button
                  key={tag.id}
                  type="button"
                  onClick={() => toggleTag(tag.id)}
                  data-testid={`feedback-tag-${tag.id}`}
                  className="px-2 py-0.5 rounded-full border text-[10.5px] transition-colors cursor-pointer"
                  style={{
                    borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                    background: active ? "var(--accent-soft)" : "var(--bg-surface)",
                    color: active ? "var(--accent-text)" : "var(--text-secondary)",
                  }}
                >
                  {t(tag.labelKey)}
                </button>
              );
            })}
          </div>
          <div className="flex flex-col gap-1">
            <label className="text-[11px] font-medium" style={{ color: "var(--text-secondary)" }}>
              {t("feedbackFlywheel.goldenLabel")}
            </label>
            <Textarea
              rows={2}
              className="w-full text-[11.5px]"
              value={golden}
              onChange={(e) => setGolden(e.target.value)}
              placeholder={t("feedbackFlywheel.goldenPlaceholder")}
              data-testid={`feedback-golden-${messageId}`}
            />
          </div>
          {!compact && (
            <div className="flex flex-col gap-1">
              <label className="text-[11px] font-medium" style={{ color: "var(--text-secondary)" }}>
                {t("feedbackFlywheel.commentLabel")}
              </label>
              <Textarea
                rows={1}
                className="w-full text-[11.5px]"
                value={comment}
                onChange={(e) => setComment(e.target.value)}
                placeholder={t("feedbackFlywheel.commentPlaceholder")}
              />
            </div>
          )}
          <div className="flex items-center justify-end gap-1.5">
            <Button size="xs" onClick={() => setOpenDown(false)}>
              {t("feedbackFlywheel.cancelBtn")}
            </Button>
            <Button
              size="xs"
              variant="primary"
              loading={busy}
              onClick={() => void handleSubmit("DOWN")}
              data-testid={`feedback-submit-${messageId}`}
            >
              {t("feedbackFlywheel.submitBtn")}
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}
