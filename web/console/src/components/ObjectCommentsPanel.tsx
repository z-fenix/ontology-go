import { AtSign, CornerDownRight, MessageSquare, Pencil, Send, Trash2 } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createObjectComment,
  deleteObjectComment,
  listObjectComments,
  updateObjectComment,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Card, EmptyState, Spinner, Textarea, useToast } from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { ObjectComment } from "../types";

export interface ObjectCommentsPanelProps {
  session: SessionConfig;
  objectType: string;
  objectPk: string;
}

export function ObjectCommentsPanel({ session, objectType, objectPk }: ObjectCommentsPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [comments, setComments] = useState<ObjectComment[]>([]);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");
  const [body, setBody] = useState("");
  const [replyTo, setReplyTo] = useState<ObjectComment | null>(null);
  const [posting, setPosting] = useState(false);
  const [editingId, setEditingId] = useState<string>("");
  const [editBody, setEditBody] = useState<string>("");
  const [savingEdit, setSavingEdit] = useState(false);

  const loadComments = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      const list = await listObjectComments(session, objectType, objectPk);
      setComments(list);
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, objectType, objectPk, t]);

  useEffect(() => {
    void loadComments();
  }, [loadComments]);

  const threaded = useMemo(() => {
    const byParent = new Map<string, ObjectComment[]>();
    const roots: ObjectComment[] = [];
    const ids = new Set(comments.map((c) => c.id));
    for (const c of comments) {
      if (c.parentId && ids.has(c.parentId)) {
        const list = byParent.get(c.parentId) ?? [];
        list.push(c);
        byParent.set(c.parentId, list);
      } else {
        roots.push(c);
      }
    }
    return { roots, byParent };
  }, [comments]);

  const handlePost = async () => {
    const text = body.trim();
    if (!text) return;
    setPosting(true);
    setErr("");
    try {
      const res = await createObjectComment(session, objectType, objectPk, {
        body: text,
        parentId: replyTo?.id,
      });
      setBody("");
      setReplyTo(null);
      if (res.notifiedCount > 0) {
        toast(t("comments.notifiedToast", { count: res.notifiedCount }), { tone: "success" });
      } else {
        toast(t("comments.postedToast"), { tone: "success" });
      }
      await loadComments();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setPosting(false);
    }
  };

  const handleSaveEdit = async (commentId: string) => {
    const text = editBody.trim();
    if (!text) return;
    setSavingEdit(true);
    setErr("");
    try {
      await updateObjectComment(session, objectType, objectPk, commentId, { body: text });
      setEditingId("");
      setEditBody("");
      toast(t("comments.updatedToast"), { tone: "success" });
      await loadComments();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setSavingEdit(false);
    }
  };

  const handleDelete = async (commentId: string) => {
    setErr("");
    try {
      await deleteObjectComment(session, objectType, objectPk, commentId);
      toast(t("comments.deletedToast"), { tone: "success" });
      await loadComments();
    } catch (e) {
      setErr(translateApiError(e, t));
    }
  };

  const renderComment = (c: ObjectComment, isReply = false) => {
    const isAuthor = c.authorId === session.actor;
    const isEditing = editingId === c.id;
    const replies = threaded.byParent.get(c.id) ?? [];
    return (
      <div key={c.id} className={isReply ? "ml-5 border-l-2 pl-3" : ""} style={isReply ? { borderColor: "var(--border-subtle)" } : undefined}>
        <Card className="p-3 flex flex-col gap-2">
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <div className="flex items-center gap-2 text-[12px]">
              {isReply && <CornerDownRight size={12} style={{ color: "var(--text-faint)" }} />}
              <span className="font-semibold">{c.authorName || c.authorId}</span>
              <span className="font-mono text-[11px]" style={{ color: "var(--text-faint)" }}>
                {new Date(c.createdAt).toLocaleString()}
              </span>
              {c.editedAt && <Badge tone="neutral">{t("comments.editedTag")}</Badge>}
            </div>
            <div className="flex items-center gap-1">
              {!isReply && (
                <Button size="xs" onClick={() => setReplyTo(c)}>
                  {t("comments.replyBtn")}
                </Button>
              )}
              {isAuthor && !isEditing && (
                <Button
                  size="xs"
                  icon={<Pencil size={11} />}
                  onClick={() => {
                    setEditingId(c.id);
                    setEditBody(c.body);
                  }}
                >
                  {t("comments.editBtn")}
                </Button>
              )}
              <Button
                size="xs"
                variant="danger"
                icon={<Trash2 size={11} />}
                onClick={() => void handleDelete(c.id)}
              >
                {t("comments.deleteBtn")}
              </Button>
            </div>
          </div>

          {isEditing ? (
            <div className="flex flex-col gap-2">
              <Textarea rows={2} value={editBody} onChange={(e) => setEditBody(e.target.value)} />
              <div className="flex justify-end gap-2">
                <Button size="xs" onClick={() => setEditingId("")}>
                  {t("comments.cancelBtn")}
                </Button>
                <Button size="xs" variant="primary" disabled={savingEdit} onClick={() => void handleSaveEdit(c.id)}>
                  {t("comments.saveBtn")}
                </Button>
              </div>
            </div>
          ) : (
            <div className="text-[13px] whitespace-pre-wrap leading-relaxed" style={{ color: "var(--text-primary)" }}>
              {c.body}
            </div>
          )}

          {c.mentions && c.mentions.length > 0 && (
            <div className="flex items-center gap-1.5 flex-wrap">
              {c.mentions.map((m) => (
                <Badge key={m} tone="blue" mono>
                  @{m}
                </Badge>
              ))}
            </div>
          )}
        </Card>
        {replies.length > 0 && (
          <div className="mt-2 flex flex-col gap-2">
            {replies.map((r) => renderComment(r, true))}
          </div>
        )}
      </div>
    );
  };

  return (
    <div className="flex flex-col gap-3" data-testid="object-comments-panel">
      <div>
        <div className="flex items-center gap-2 text-[13px] font-semibold">
          <MessageSquare size={14} style={{ color: "var(--accent)" }} />
          <span>{t("comments.title")}</span>
          <Badge tone="neutral">{comments.length}</Badge>
        </div>
        <p className="text-[12px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
          {t("comments.subtitle")}
        </p>
      </div>

      {err && <Callout tone="danger">{err}</Callout>}

      <div className="rounded-lg border p-3 flex flex-col gap-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
        {replyTo && (
          <div className="flex items-center justify-between text-[12px]">
            <Badge tone="blue">{t("comments.replyingTo", { author: replyTo.authorName || replyTo.authorId })}</Badge>
            <Button size="xs" onClick={() => setReplyTo(null)}>
              {t("comments.cancelBtn")}
            </Button>
          </div>
        )}
        <Textarea
          rows={3}
          value={body}
          onChange={(e) => setBody(e.target.value)}
          placeholder={replyTo ? t("comments.replyPlaceholder") : t("comments.placeholder")}
          data-testid="object-comment-input"
        />
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <span className="inline-flex items-center gap-1 text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            <AtSign size={12} />
            {t("comments.mentionHint")}
          </span>
          <Button
            size="sm"
            variant="primary"
            icon={<Send size={13} />}
            disabled={!body.trim() || posting}
            onClick={() => void handlePost()}
            data-testid="object-comment-submit-btn"
          >
            {t("comments.postBtn")}
          </Button>
        </div>
      </div>

      {loading ? (
        <div className="py-6 flex justify-center">
          <Spinner />
        </div>
      ) : threaded.roots.length === 0 ? (
        <EmptyState title={t("comments.empty")} />
      ) : (
        <div className="flex flex-col gap-2.5">
          {threaded.roots.map((c) => renderComment(c, false))}
        </div>
      )}
    </div>
  );
}
