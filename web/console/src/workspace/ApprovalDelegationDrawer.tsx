import { Plus, Trash2 } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createApprovalDelegation,
  listApprovalDelegations,
  listIAMUsersBrief,
  revokeApprovalDelegation,
  type SessionConfig,
} from "../api";
import { translateApiError } from "../i18n/ontology";
import type { ApprovalDelegation, OntologySummary } from "../types";
import {
  EmptyStateView,
  ModernButton,
  NoticeBanner,
  OverlayDrawer,
  SelectField,
  StatusIndicator,
  TextField,
  useModernToast,
} from "../primitives";

export interface ApprovalDelegationDrawerProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  ontologies: OntologySummary[];
  onChanged?: () => void;
}

const MAX_DELEGATION_MS = 90 * 24 * 60 * 60 * 1000;

function toLocalDateTimeInput(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

export function ApprovalDelegationDrawer({
  open,
  onClose,
  session,
  ontologies,
  onChanged,
}: ApprovalDelegationDrawerProps) {
  const { t } = useTranslation();
  const { pushToast } = useModernToast();

  const [delegations, setDelegations] = useState<ApprovalDelegation[]>([]);
  const [users, setUsers] = useState<Array<{ id: string; username: string; displayName?: string }>>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  const [delegateId, setDelegateId] = useState("");
  const [ontologyScope, setOntologyScope] = useState("__ALL__");
  const [startsAt, setStartsAt] = useState(() => toLocalDateTimeInput(new Date()));
  const [endsAt, setEndsAt] = useState(() => toLocalDateTimeInput(new Date(Date.now() + 7 * 24 * 3600 * 1000)));
  const [reason, setReason] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [revokingId, setRevokingId] = useState("");

  const hasUnsaved = Boolean(delegateId || reason.trim());

  const load = useCallback(async () => {
    if (!open) return;
    setLoading(true);
    setError("");
    try {
      const [delList, userList] = await Promise.all([
        listApprovalDelegations(session),
        listIAMUsersBrief(session).catch(() => []),
      ]);
      setDelegations(delList);
      setUsers(userList.filter((u) => u.username !== session.actor));
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [open, session, t]);

  useEffect(() => {
    if (open) void load();
  }, [open, load]);

  const handleCreate = async () => {
    setError("");
    const targetDelegate = delegateId.trim();
    if (!targetDelegate) {
      setError(t("workspace.delegation.delegateRequiredError"));
      return;
    }
    const startMs = Date.parse(startsAt);
    const endMs = Date.parse(endsAt);
    if (Number.isNaN(startMs) || Number.isNaN(endMs) || endMs <= startMs) {
      setError(t("workspace.delegation.invalidRangeError"));
      return;
    }
    if (endMs - startMs > MAX_DELEGATION_MS) {
      setError(t("workspace.delegation.maxDaysError"));
      return;
    }

    setSubmitting(true);
    try {
      await createApprovalDelegation(session, {
        delegateId: targetDelegate,
        ontologies: ontologyScope === "__ALL__" ? [] : [ontologyScope],
        startsAt: new Date(startMs).toISOString(),
        endsAt: new Date(endMs).toISOString(),
        reason: reason.trim() || undefined,
      });
      setDelegateId("");
      setReason("");
      pushToast(t("workspace.delegation.createdToast"), { tone: "success" });
      await load();
      onChanged?.();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setSubmitting(false);
    }
  };

  const handleRevoke = async (id: string) => {
    setRevokingId(id);
    setError("");
    try {
      await revokeApprovalDelegation(session, id);
      pushToast(t("workspace.delegation.revokedToast"), { tone: "success" });
      await load();
      onChanged?.();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setRevokingId("");
    }
  };

  const effectiveStatusLabel = (d: ApprovalDelegation): { tone: "ok" | "warn" | "neutral"; label: string } => {
    const eff = d.effectiveStatus || d.status;
    switch (eff) {
      case "ACTIVE":
        return { tone: "ok", label: t("workspace.delegation.statusActive") };
      case "UPCOMING":
        return { tone: "warn", label: t("workspace.delegation.statusUpcoming") };
      case "EXPIRED":
        return { tone: "neutral", label: t("workspace.delegation.statusExpired") };
      default:
        return { tone: "neutral", label: t("workspace.delegation.statusRevoked") };
    }
  };

  return (
    <OverlayDrawer
      open={open}
      onClose={onClose}
      title={t("workspace.delegation.title")}
      subtitle={t("workspace.delegation.subtitle")}
      hasUnsavedChanges={hasUnsaved}
      data-testid="approval-delegation-drawer"
    >
      <div className="flex flex-col gap-5">
        {error && (
          <NoticeBanner tone="danger" data-testid="delegation-error-banner">
            {error}
          </NoticeBanner>
        )}

        {/* Create Delegation Form */}
        <section className="flex flex-col gap-3 pb-4 border-b" style={{ borderColor: "var(--er-line)" }}>
          <h3 className="text-[14px] font-semibold m-0">{t("workspace.delegation.createTitle")}</h3>

          {users.length > 0 ? (
            <SelectField
              label={t("workspace.delegation.delegateLabel")}
              required
              value={delegateId}
              onChange={setDelegateId}
              options={users.map((u) => ({
                value: u.username,
                label: `${u.displayName || u.username} (${u.username})`,
              }))}
              data-testid="delegation-delegate-select"
            />
          ) : (
            <TextField
              label={t("workspace.delegation.delegateLabel")}
              required
              value={delegateId}
              onChange={setDelegateId}
              placeholder="bob"
              data-testid="delegation-delegate-input"
            />
          )}

          <SelectField
            label={t("workspace.delegation.scopeLabel")}
            value={ontologyScope}
            onChange={setOntologyScope}
            options={[
              { value: "__ALL__", label: t("workspace.delegation.scopeAll") },
              ...ontologies.map((o) => ({ value: o.apiName, label: `${o.displayName || o.apiName} (${o.apiName})` })),
            ]}
            data-testid="delegation-scope-select"
          />

          <div className="grid grid-cols-2 gap-3">
            <TextField
              label={t("workspace.delegation.startsAtLabel")}
              required
              type="datetime-local"
              value={startsAt}
              onChange={setStartsAt}
              data-testid="delegation-starts-input"
            />
            <TextField
              label={t("workspace.delegation.endsAtLabel")}
              required
              type="datetime-local"
              value={endsAt}
              onChange={setEndsAt}
              data-testid="delegation-ends-input"
            />
          </div>

          <TextField
            label={t("workspace.delegation.reasonLabel")}
            value={reason}
            onChange={setReason}
            placeholder="例如：年假期间由同事代批"
            data-testid="delegation-reason-input"
          />

          <div className="flex justify-end">
            <ModernButton
              variant="primary"
              icon={<Plus size={14} />}
              loading={submitting}
              onPress={() => void handleCreate()}
              data-testid="delegation-submit-btn"
            >
              {t("workspace.delegation.submitBtn")}
            </ModernButton>
          </div>
        </section>

        {/* Delegations List */}
        <section className="flex flex-col gap-2.5">
          {!loading && delegations.length === 0 ? (
            <EmptyStateView
              kind="empty"
              title={t("workspace.delegation.emptyTitle")}
              description={t("workspace.delegation.emptyDesc")}
            />
          ) : (
            delegations.map((d) => {
              const st = effectiveStatusLabel(d);
              const canRevoke = (d.effectiveStatus || d.status) === "ACTIVE" || (d.effectiveStatus || d.status) === "UPCOMING";
              return (
                <div
                  key={d.id}
                  data-testid={`delegation-item-${d.id}`}
                  className="p-3 rounded-[6px] border flex flex-col gap-1.5"
                  style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="text-[13px] font-medium er-mono">
                      {d.delegatorId} → {d.delegateId}
                    </div>
                    <StatusIndicator tone={st.tone} label={st.label} />
                  </div>
                  <div className="text-[12px] er-mono" style={{ color: "var(--er-text-2)" }}>
                    {new Date(d.startsAt).toLocaleString()} ~ {new Date(d.endsAt).toLocaleString()}
                  </div>
                  <div className="text-[12px]" style={{ color: "var(--er-text-2)" }}>
                    {d.ontologies && d.ontologies.length > 0 ? d.ontologies.join(", ") : t("workspace.delegation.scopeAll")}
                    {d.reason ? ` · ${d.reason}` : ""}
                  </div>
                  {canRevoke && (
                    <div className="flex justify-end pt-1">
                      <ModernButton
                        size="sm"
                        variant="secondary"
                        icon={<Trash2 size={12} />}
                        loading={revokingId === d.id}
                        onPress={() => void handleRevoke(d.id)}
                        data-testid={`delegation-revoke-${d.id}`}
                      >
                        {t("workspace.delegation.revokeBtn")}
                      </ModernButton>
                    </div>
                  )}
                </div>
              );
            })
          )}
        </section>
      </div>
    </OverlayDrawer>
  );
}
