import { CheckCircle2, Clock, Lock, Plus, RefreshCw, ShieldAlert, ShieldCheck, XCircle } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createAccessReviewCampaign,
  decideAccessReviewItem,
  getAccessReviewCampaign,
  listAccessReviewCampaigns,
  sealAccessReviewCampaign,
  sweepExpiredGrants,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  FieldLabel,
  Input,
  Modal,
  Select,
  Spinner,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  AccessReviewCampaign,
  AccessReviewCampaignDetail,
  AccessReviewScopeKind,
  ExpiringGrantSweepResult,
} from "../types";

export interface AccessRecertificationPanelProps {
  session: SessionConfig;
  onChanged?: () => void;
}

const SCOPE_KINDS: AccessReviewScopeKind[] = [
  "ALL_HIGH_SENSITIVITY",
  "MARKING",
  "ROLE",
  "GROUP",
  "CIPHER_LICENSE",
];

export function AccessRecertificationPanel({ session, onChanged }: AccessRecertificationPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [campaigns, setCampaigns] = useState<AccessReviewCampaign[]>([]);
  const [selectedId, setSelectedId] = useState<string>("");
  const [detail, setDetail] = useState<AccessReviewCampaignDetail | null>(null);
  const [loading, setLoading] = useState(false);
  const [detailLoading, setDetailLoading] = useState(false);
  const [sweeping, setSweeping] = useState(false);
  const [lastSweep, setLastSweep] = useState<ExpiringGrantSweepResult | null>(null);
  const [sealing, setSealing] = useState(false);
  const [decidingItemId, setDecidingItemId] = useState("");
  const [errorBanner, setErrorBanner] = useState("");

  const [createOpen, setCreateOpen] = useState(false);
  const [creating, setCreating] = useState(false);
  const [newName, setNewName] = useState("");
  const [newScopeKind, setNewScopeKind] = useState<AccessReviewScopeKind>("ALL_HIGH_SENSITIVITY");
  const [newScopeTarget, setNewScopeTarget] = useState("");

  const loadCampaigns = useCallback(async () => {
    setLoading(true);
    setErrorBanner("");
    try {
      const list = await listAccessReviewCampaigns(session);
      setCampaigns(list);
      if (list.length > 0 && !selectedId) {
        setSelectedId(list[0].id);
      }
    } catch (e) {
      setErrorBanner(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, selectedId, t]);

  const loadDetail = useCallback(
    async (id: string) => {
      if (!id) {
        setDetail(null);
        return;
      }
      setDetailLoading(true);
      setErrorBanner("");
      try {
        const res = await getAccessReviewCampaign(session, id);
        setDetail(res);
      } catch (e) {
        setErrorBanner(translateApiError(e, t));
      } finally {
        setDetailLoading(false);
      }
    },
    [session, t],
  );

  useEffect(() => {
    void loadCampaigns();
  }, [loadCampaigns]);

  useEffect(() => {
    if (selectedId) {
      void loadDetail(selectedId);
    }
  }, [selectedId, loadDetail]);

  const handleSweepExpired = async () => {
    setSweeping(true);
    setErrorBanner("");
    try {
      const res = await sweepExpiredGrants(session);
      setLastSweep(res);
      toast(
        t("recertification.sweepDoneToast", {
          total: res.totalRevoked,
          groups: res.groupMembersRevoked,
          roles: res.rolesRevoked,
          markings: res.markingsRevoked,
          ciphers: res.cipherLicensesRevoked,
        }),
        { tone: "success" },
      );
      onChanged?.();
    } catch (e) {
      setErrorBanner(translateApiError(e, t));
    } finally {
      setSweeping(false);
    }
  };

  const handleCreateCampaign = async () => {
    if (!newName.trim()) return;
    setCreating(true);
    setErrorBanner("");
    try {
      const created = await createAccessReviewCampaign(session, {
        name: newName.trim(),
        scopeKind: newScopeKind,
        scopeTarget: newScopeTarget.trim() || undefined,
      });
      setCreateOpen(false);
      setNewName("");
      setNewScopeTarget("");
      setSelectedId(created.campaign.id);
      setDetail(created);
      await loadCampaigns();
    } catch (e) {
      setErrorBanner(translateApiError(e, t));
    } finally {
      setCreating(false);
    }
  };

  const handleDecide = async (itemId: string, decision: "KEEP" | "REVOKE") => {
    if (!detail) return;
    setDecidingItemId(itemId);
    setErrorBanner("");
    try {
      await decideAccessReviewItem(session, detail.campaign.id, itemId, decision);
      await Promise.all([loadDetail(detail.campaign.id), loadCampaigns()]);
    } catch (e) {
      const errObj = e as { errorCode?: string; message?: string };
      const rawMsg = errObj?.message || "";
      if (errObj?.errorCode === "SELF_REVIEW_FORBIDDEN" || rawMsg.includes("SELF_REVIEW_FORBIDDEN")) {
        setErrorBanner(t("recertification.selfReviewBlocked"));
      } else {
        setErrorBanner(translateApiError(e, t));
      }
    } finally {
      setDecidingItemId("");
    }
  };

  const handleSeal = async () => {
    if (!detail) return;
    setSealing(true);
    setErrorBanner("");
    try {
      const sealed = await sealAccessReviewCampaign(session, detail.campaign.id);
      setDetail(sealed);
      await loadCampaigns();
      onChanged?.();
    } catch (e) {
      const rawMsg = (e as Error)?.message || "";
      if (rawMsg.includes("CAMPAIGN_HAS_PENDING_ITEMS")) {
        setErrorBanner(
          t("recertification.pendingItemsBlocked", { count: detail.campaign.pendingItems ?? 0 }),
        );
      } else {
        setErrorBanner(translateApiError(e, t));
      }
    } finally {
      setSealing(false);
    }
  };

  const camp = detail?.campaign;

  return (
    <div className="flex flex-col gap-4" data-testid="access-recertification-panel">
      <div className="flex items-start justify-between gap-4 flex-wrap">
        <div>
          <h2 className="text-[16px] font-semibold m-0">{t("recertification.title")}</h2>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
            {t("recertification.subtitle")}
          </p>
        </div>
        <div className="flex items-center gap-2 flex-wrap">
          <Button
            size="sm"
            icon={<Clock size={13} />}
            loading={sweeping}
            onClick={() => void handleSweepExpired()}
            data-testid="iam-sweep-expired-btn"
          >
            {t("recertification.btnSweepExpired")}
          </Button>
          <Button
            size="sm"
            variant="primary"
            icon={<Plus size={13} />}
            onClick={() => setCreateOpen(true)}
            data-testid="recert-create-campaign-btn"
          >
            {t("recertification.btnCreateCampaign")}
          </Button>
          <Button
            size="sm"
            icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />}
            onClick={() => {
              void loadCampaigns();
              if (selectedId) void loadDetail(selectedId);
            }}
          >
            {t("workspace.env.manualRefresh")}
          </Button>
        </div>
      </div>

      {lastSweep && (
        <div data-testid="iam-sweep-result-callout">
          <Callout tone="success">
            {t("recertification.sweepDoneToast", {
              total: lastSweep.totalRevoked,
              groups: lastSweep.groupMembersRevoked,
              roles: lastSweep.rolesRevoked,
              markings: lastSweep.markingsRevoked,
              ciphers: lastSweep.cipherLicensesRevoked,
            })}
          </Callout>
        </div>
      )}

      {errorBanner && (
        <div data-testid="recert-error-banner">
          <Callout tone="danger">{errorBanner}</Callout>
        </div>
      )}

      <div className="grid grid-cols-1 xl:grid-cols-12 gap-4">
        {/* Campaign List */}
        <Card className="xl:col-span-4 overflow-hidden">
          <CardHeader title={t("recertification.navTitle")} />
          <CardBody className="flex flex-col gap-2">
            {loading && campaigns.length === 0 ? (
              <div className="py-6 text-center">
                <Spinner />
              </div>
            ) : campaigns.length === 0 ? (
              <div className="py-6 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                {t("recertification.emptyCampaigns")}
              </div>
            ) : (
              campaigns.map((c) => {
                const active = c.id === selectedId;
                return (
                  <button
                    key={c.id}
                    type="button"
                    data-testid={`recert-campaign-${c.id}`}
                    onClick={() => setSelectedId(c.id)}
                    className="w-full text-left rounded-lg border p-2.5 cursor-pointer transition-colors"
                    style={{
                      borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                      background: active ? "var(--accent-soft)" : "var(--bg-elevated)",
                    }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-[13px] font-semibold truncate">{c.name}</span>
                      <Badge tone={c.status === "SEALED" ? "green" : c.status === "OPEN" ? "amber" : "neutral"}>
                        {t(`recertification.status_${c.status}`, c.status)}
                      </Badge>
                    </div>
                    <div className="mt-1 flex items-center gap-2 text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                      <span>{t(`recertification.scope_${c.scopeKind}`, c.scopeKind)}</span>
                      <span>·</span>
                      <span>
                        {c.totalItems ?? 0} ({c.pendingItems ?? 0} pending)
                      </span>
                    </div>
                  </button>
                );
              })
            )}
          </CardBody>
        </Card>

        {/* Campaign Detail & Items */}
        <Card className="xl:col-span-8 overflow-hidden">
          <CardHeader
            title={camp ? camp.name : t("recertification.title")}
            action={
              camp && camp.status === "OPEN" ? (
                <Button
                  size="sm"
                  variant="primary"
                  icon={<Lock size={13} />}
                  loading={sealing}
                  onClick={() => void handleSeal()}
                  data-testid="recert-seal-btn"
                >
                  {t("recertification.btnSeal")}
                </Button>
              ) : undefined
            }
          />
          <CardBody className="flex flex-col gap-3">
            {detailLoading ? (
              <div className="py-8 text-center">
                <Spinner />
              </div>
            ) : !detail || !camp ? (
              <div className="py-8 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                {t("recertification.emptyCampaigns")}
              </div>
            ) : (
              <>
                {camp.status === "SEALED" && camp.receiptHash && (
                  <div data-testid="recert-receipt-callout">
                    <Callout
                      tone="success"
                      title={t("recertification.receiptBannerTitle", { alg: camp.hashAlgorithm || "SHA-256" })}
                    >
                      <div className="flex flex-col gap-1 text-[12px]">
                        <div>
                          {t("recertification.receiptSummary", {
                            kept: camp.keptCount,
                            revoked: camp.revokedCount,
                            sealedBy: camp.sealedBy || "—",
                          })}
                        </div>
                        <div className="font-mono-num text-[11px] break-all">
                          <strong>{t("recertification.receiptHashLabel")}:</strong> {camp.receiptHash}
                        </div>
                        {camp.prevReceiptHash && (
                          <div className="font-mono-num text-[11px] break-all" style={{ color: "var(--text-muted)" }}>
                            <strong>{t("recertification.prevHashLabel")}:</strong> {camp.prevReceiptHash}
                          </div>
                        )}
                      </div>
                    </Callout>
                  </div>
                )}

                <div className="overflow-x-auto">
                  <table className="w-full border-collapse text-[12.5px]">
                    <thead>
                      <tr className="border-b text-left" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                        <th className="py-2 pr-3">{t("recertification.colGrantKind")}</th>
                        <th className="py-2 pr-3">{t("recertification.colTarget")}</th>
                        <th className="py-2 pr-3">{t("recertification.colSubject")}</th>
                        <th className="py-2 pr-3">{t("recertification.colExpiresAt")}</th>
                        <th className="py-2 pr-3">{t("recertification.colDecision")}</th>
                        <th className="py-2 text-right">{t("recertification.colActions")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {detail.items.map((it) => (
                        <tr
                          key={it.id}
                          data-testid={`recert-item-${it.id}`}
                          className="border-b"
                          style={{ borderColor: "var(--border-subtle)" }}
                        >
                          <td className="py-2 pr-3 font-mono-num text-[11.5px]">{it.grantKind}</td>
                          <td className="py-2 pr-3">
                            <span className="font-medium">{it.targetLabel || it.targetId}</span>
                            {it.ontology && (
                              <span className="ml-1.5 font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                                ({it.ontology})
                              </span>
                            )}
                          </td>
                          <td className="py-2 pr-3 font-mono-num text-[11.5px]">
                            {it.subjectType}:{it.subjectId}
                          </td>
                          <td className="py-2 pr-3 font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                            {it.expiresAt ? new Date(it.expiresAt).toLocaleString() : t("recertification.permanentLabel")}
                          </td>
                          <td className="py-2 pr-3">
                            <Badge
                              tone={
                                it.decision === "KEEP" ? "green" : it.decision === "REVOKE" ? "red" : "amber"
                              }
                            >
                              {it.decision === "KEEP" ? (
                                <ShieldCheck size={11} />
                              ) : it.decision === "REVOKE" ? (
                                <ShieldAlert size={11} />
                              ) : null}
                              {t(`recertification.decision_${it.decision}`, it.decision)}
                            </Badge>
                          </td>
                          <td className="py-2 text-right">
                            {camp.status === "OPEN" ? (
                              <div className="inline-flex items-center gap-1.5">
                                <Button
                                  size="xs"
                                  variant={it.decision === "KEEP" ? "primary" : "ghost"}
                                  icon={<CheckCircle2 size={12} />}
                                  loading={decidingItemId === it.id}
                                  onClick={() => void handleDecide(it.id, "KEEP")}
                                  data-testid={`recert-keep-${it.id}`}
                                >
                                  {t("recertification.btnKeep")}
                                </Button>
                                <Button
                                  size="xs"
                                  variant={it.decision === "REVOKE" ? "danger" : "ghost"}
                                  icon={<XCircle size={12} />}
                                  loading={decidingItemId === it.id}
                                  onClick={() => void handleDecide(it.id, "REVOKE")}
                                  data-testid={`recert-revoke-${it.id}`}
                                >
                                  {t("recertification.btnRevoke")}
                                </Button>
                              </div>
                            ) : (
                              <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                                {it.decidedBy || "—"}
                              </span>
                            )}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </>
            )}
          </CardBody>
        </Card>
      </div>

      {/* Create Campaign Modal */}
      <Modal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        title={t("recertification.btnCreateCampaign")}
        width={480}
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel>{t("recertification.campaignNameLabel")}</FieldLabel>
            <Input
              value={newName}
              onChange={(e) => setNewName(e.target.value)}
              placeholder={t("recertification.campaignNamePlaceholder")}
              className="w-full"
              data-testid="recert-name-input"
            />
          </div>
          <div>
            <FieldLabel>{t("recertification.scopeKindLabel")}</FieldLabel>
            <Select
              value={newScopeKind}
              onChange={(e) => setNewScopeKind(e.target.value as AccessReviewScopeKind)}
              className="w-full"
              data-testid="recert-scope-select"
            >
              {SCOPE_KINDS.map((sk) => (
                <option key={sk} value={sk}>
                  {t(`recertification.scope_${sk}`, sk)}
                </option>
              ))}
            </Select>
          </div>
          <div>
            <FieldLabel>{t("recertification.scopeTargetLabel")}</FieldLabel>
            <Input
              value={newScopeTarget}
              onChange={(e) => setNewScopeTarget(e.target.value)}
              placeholder={t("recertification.scopeTargetPlaceholder")}
              className="w-full"
              data-testid="recert-target-input"
            />
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setCreateOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              loading={creating}
              disabled={!newName.trim()}
              onClick={() => void handleCreateCampaign()}
              data-testid="recert-submit-campaign-btn"
            >
              {t("recertification.btnCreateCampaign")}
            </Button>
          </div>
        </div>
      </Modal>
    </div>
  );
}
