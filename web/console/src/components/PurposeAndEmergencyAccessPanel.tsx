import {
  AlertTriangle,
  CheckCircle2,
  KeyRound,
  Plus,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  Trash2,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  activateEmergencyAccess,
  createPurposeGrant,
  deleteAccessPurpose,
  getEmergencySession,
  listAccessPurposes,
  listEmergencySessions,
  listPurposeGrants,
  reviewEmergencyAccess,
  revokeEmergencyAccess,
  revokePurposeGrant,
  upsertAccessPurpose,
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
  Select,
  Spinner,
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolvePurposeName, translateApiError } from "../i18n/ontology";
import type {
  AccessPurpose,
  EmergencyAccessSession,
  EmergencySessionAuditSummary,
  OntologySummary,
  PurposeGrant,
} from "../types";

interface PurposeAndEmergencyAccessPanelProps {
  session: SessionConfig;
  ontologies?: OntologySummary[];
  onRefreshGlobalContext?: () => void;
}

function parseCSV(raw: string): string[] {
  return raw
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
}

function emergencyStatusTone(status: string): BadgeTone {
  switch (status.toUpperCase()) {
    case "ACTIVE":
      return "red";
    case "REVIEWED":
      return "green";
    case "REVOKED":
    case "EXPIRED":
      return "amber";
    default:
      return "neutral";
  }
}

export function PurposeAndEmergencyAccessPanel({
  session,
  ontologies = [],
  onRefreshGlobalContext,
}: PurposeAndEmergencyAccessPanelProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [purposes, setPurposes] = useState<AccessPurpose[]>([]);
  const [grants, setGrants] = useState<PurposeGrant[]>([]);
  const [sessions, setSessions] = useState<EmergencyAccessSession[]>([]);

  // PBAC Purpose form
  const [purposeCode, setPurposeCode] = useState("");
  const [purposeName, setPurposeName] = useState("");
  const [purposeOntologies, setPurposeOntologies] = useState("");
  const [purposeMarkings, setPurposeMarkings] = useState("");
  const [savingPurpose, setSavingPurpose] = useState(false);

  // PBAC Grant form
  const [grantPurposeCode, setGrantPurposeCode] = useState("");
  const [grantSubjectType, setGrantSubjectType] = useState<"user" | "group">("user");
  const [grantSubjectId, setGrantSubjectId] = useState("");
  const [grantExpiresAt, setGrantExpiresAt] = useState("");
  const [grantApprovalRef, setGrantApprovalRef] = useState("");
  const [savingGrant, setSavingGrant] = useState(false);

  // Break-Glass activation form
  const [ticket, setTicket] = useState("");
  const [durationMinutes, setDurationMinutes] = useState("30");
  const [mfaCode, setMfaCode] = useState("");
  const [justification, setJustification] = useState("");
  const [grantRoles, setGrantRoles] = useState("");
  const [grantMarkings, setGrantMarkings] = useState("");
  const [grantPurposes, setGrantPurposes] = useState("");
  const [activating, setActivating] = useState(false);

  // Review Modal state
  const [reviewTarget, setReviewTarget] = useState<EmergencyAccessSession | null>(null);
  const [reviewAudit, setReviewAudit] = useState<EmergencySessionAuditSummary | null>(null);
  const [reviewLoadingAudit, setReviewLoadingAudit] = useState(false);
  const [reviewNote, setReviewNote] = useState("");
  const [submittingReview, setSubmittingReview] = useState(false);

  const loadAll = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [pList, gList, sList] = await Promise.all([
        listAccessPurposes(session).catch(() => []),
        listPurposeGrants(session).catch(() => []),
        listEmergencySessions(session).catch(() => []),
      ]);
      setPurposes(pList);
      setGrants(gList);
      setSessions(sList);
      setGrantPurposeCode((prev) => prev || pList[0]?.code || "");
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, t]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const handleSavePurpose = async () => {
    if (!purposeCode.trim()) return;
    setSavingPurpose(true);
    setError("");
    try {
      await upsertAccessPurpose(session, {
        code: purposeCode.trim(),
        displayName: purposeName.trim() || purposeCode.trim(),
        allowedOntologies: parseCSV(purposeOntologies),
        allowedMarkings: parseCSV(purposeMarkings),
        status: "ACTIVE",
      });
      toast(t("securityGovernance.pbacToastSaved"), { tone: "success" });
      setPurposeCode("");
      setPurposeName("");
      setPurposeOntologies("");
      setPurposeMarkings("");
      await loadAll();
      onRefreshGlobalContext?.();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setSavingPurpose(false);
    }
  };

  const handleDeletePurpose = async (code: string) => {
    setError("");
    try {
      await deleteAccessPurpose(session, code);
      toast(t("securityGovernance.pbacToastDeleted"), { tone: "success" });
      await loadAll();
      onRefreshGlobalContext?.();
    } catch (e) {
      setError(translateApiError(e, t));
    }
  };

  const handleGrantPurpose = async () => {
    if (!grantPurposeCode.trim() || !grantSubjectId.trim()) return;
    setSavingGrant(true);
    setError("");
    try {
      await createPurposeGrant(session, {
        purposeCode: grantPurposeCode.trim(),
        subjectType: grantSubjectType,
        subjectId: grantSubjectId.trim(),
        expiresAt: grantExpiresAt.trim() || undefined,
        approvalRef: grantApprovalRef.trim() || undefined,
      });
      toast(t("securityGovernance.pbacToastGranted"), { tone: "success" });
      setGrantSubjectId("");
      setGrantExpiresAt("");
      setGrantApprovalRef("");
      await loadAll();
      onRefreshGlobalContext?.();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setSavingGrant(false);
    }
  };

  const handleRevokeGrant = async (id: string) => {
    setError("");
    try {
      await revokePurposeGrant(session, id);
      toast(t("securityGovernance.pbacToastRevoked"), { tone: "success" });
      await loadAll();
      onRefreshGlobalContext?.();
    } catch (e) {
      setError(translateApiError(e, t));
    }
  };

  const handleActivateBreakGlass = async () => {
    setActivating(true);
    setError("");
    try {
      await activateEmergencyAccess(session, {
        incidentTicket: ticket.trim(),
        justification: justification.trim(),
        mfaCode: mfaCode.trim(),
        durationMinutes: Number(durationMinutes) || 30,
        grantedRoles: parseCSV(grantRoles),
        grantedMarkings: parseCSV(grantMarkings),
        grantedPurposes: parseCSV(grantPurposes),
      });
      toast(t("securityGovernance.breakGlassToastActivated"), { tone: "success" });
      setTicket("");
      setMfaCode("");
      setJustification("");
      setGrantRoles("");
      setGrantMarkings("");
      setGrantPurposes("");
      await loadAll();
      onRefreshGlobalContext?.();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setActivating(false);
    }
  };

  const handleKillSwitchRevoke = async (id: string) => {
    setError("");
    try {
      await revokeEmergencyAccess(session, id, "Revoked via console kill-switch");
      toast(t("securityGovernance.breakGlassToastRevoked"), { tone: "success" });
      await loadAll();
      onRefreshGlobalContext?.();
    } catch (e) {
      setError(translateApiError(e, t));
    }
  };

  const handleOpenReview = async (sess: EmergencyAccessSession) => {
    setReviewTarget(sess);
    setReviewNote("");
    setReviewAudit(null);
    setReviewLoadingAudit(true);
    try {
      const detail = await getEmergencySession(session, sess.id);
      setReviewAudit(detail.audit);
    } catch {
      setReviewAudit({ readEventCount: 0, actionEventCount: 0 });
    } finally {
      setReviewLoadingAudit(false);
    }
  };

  const handleSubmitReview = async () => {
    if (!reviewTarget) return;
    setSubmittingReview(true);
    setError("");
    try {
      await reviewEmergencyAccess(session, reviewTarget.id, reviewNote.trim());
      toast(t("securityGovernance.breakGlassToastReviewed"), { tone: "success" });
      setReviewTarget(null);
      setReviewNote("");
      await loadAll();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setSubmittingReview(false);
    }
  };

  const isCurrentUserResponder = Boolean(
    reviewTarget &&
      session.actor &&
      (reviewTarget.responderUsername.toLowerCase() === session.actor.toLowerCase() ||
        reviewTarget.responderId.toLowerCase() === session.actor.toLowerCase()),
  );

  return (
    <div className="flex flex-col gap-5" data-testid="purpose-breakglass-panel">
      {error && <Callout tone="danger">{error}</Callout>}

      {/* Section 1: Purpose-Based Access Control (PBAC) */}
      <Card>
        <CardHeader
          title={
            <div className="flex items-center gap-2">
              <ShieldCheck size={15} />
              <span>{t("securityGovernance.pbacTitle")}</span>
            </div>
          }
          subtitle={t("securityGovernance.pbacSubtitle")}
          action={
            <Button
              size="sm"
              variant="default"
              icon={<RefreshCw size={12} />}
              onClick={() => void loadAll()}
              data-testid="pbac-refresh-btn"
            >
              {t("workspace.env.manualRefresh")}
            </Button>
          }
        />
        <CardBody className="flex flex-col gap-5">
          {loading ? (
            <div className="py-6 flex justify-center">
              <Spinner />
            </div>
          ) : (
            <>
              {/* Catalog Form + Table */}
              <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
                <div
                  className="rounded-xl border p-4 flex flex-col gap-3"
                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                >
                  <div className="text-[13px] font-semibold" style={{ color: "var(--text-primary)" }}>
                    {t("securityGovernance.pbacCatalogTitle")}
                  </div>
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                    <div>
                      <FieldLabel required>{t("securityGovernance.pbacFieldCode")}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={purposeCode}
                        onChange={(e) => setPurposeCode(e.target.value)}
                        placeholder="CLINICAL_CARE"
                        data-testid="pbac-input-code"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("securityGovernance.pbacFieldName")}</FieldLabel>
                      <Input
                        className="w-full"
                        value={purposeName}
                        onChange={(e) => setPurposeName(e.target.value)}
                        placeholder="Clinical Care"
                        data-testid="pbac-input-name"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("securityGovernance.pbacFieldOntologies")}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={purposeOntologies}
                        onChange={(e) => setPurposeOntologies(e.target.value)}
                        placeholder={ontologies.map((o) => o.apiName).slice(0, 2).join(", ") || "mro"}
                        data-testid="pbac-input-ontologies"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("securityGovernance.pbacFieldMarkings")}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={purposeMarkings}
                        onChange={(e) => setPurposeMarkings(e.target.value)}
                        placeholder="COMPARTMENT:HEALTH"
                        data-testid="pbac-input-markings"
                      />
                    </div>
                  </div>
                  <div className="flex justify-end">
                    <Button
                      size="sm"
                      variant="primary"
                      icon={<Plus size={12} />}
                      loading={savingPurpose}
                      disabled={!purposeCode.trim()}
                      onClick={() => void handleSavePurpose()}
                      data-testid="pbac-btn-save-purpose"
                    >
                      {t("securityGovernance.pbacBtnCreatePurpose")}
                    </Button>
                  </div>

                  {purposes.length === 0 ? (
                    <EmptyState title={t("securityGovernance.pbacEmptyPurposes")} />
                  ) : (
                    <div className="overflow-x-auto">
                      <table className="w-full text-left border-collapse text-[12px]" data-testid="pbac-purposes-table">
                        <thead>
                          <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                            <th className="py-1.5 px-2">{t("securityGovernance.pbacFieldCode")}</th>
                            <th className="py-1.5 px-2">{t("securityGovernance.pbacFieldName")}</th>
                            <th className="py-1.5 px-2">{t("securityGovernance.fieldOntology")}</th>
                            <th className="py-1.5 px-2 text-right" />
                          </tr>
                        </thead>
                        <tbody>
                          {purposes.map((p) => (
                            <tr key={p.code} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                              <td className="py-2 px-2 font-mono font-medium">
                                <Badge tone={p.status === "ACTIVE" ? "blue" : "neutral"} mono>
                                  {p.code}
                                </Badge>
                              </td>
                              <td className="py-2 px-2">{resolvePurposeName(p.code, p.displayName, locale)}</td>
                              <td className="py-2 px-2 font-mono text-[11px]" style={{ color: "var(--text-secondary)" }}>
                                {p.allowedOntologies.length > 0 ? p.allowedOntologies.join(", ") : "*"}
                              </td>
                              <td className="py-2 px-2 text-right">
                                <Button
                                  size="sm"
                                  variant="ghost"
                                  icon={<Trash2 size={12} />}
                                  onClick={() => void handleDeletePurpose(p.code)}
                                  data-testid={`pbac-delete-${p.code}`}
                                >
                                  {t("securityGovernance.pbacBtnDelete")}
                                </Button>
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>

                {/* Time-Bounded Purpose Grants */}
                <div
                  className="rounded-xl border p-4 flex flex-col gap-3"
                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                >
                  <div className="text-[13px] font-semibold" style={{ color: "var(--text-primary)" }}>
                    {t("securityGovernance.pbacGrantsTitle")}
                  </div>
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                    <div>
                      <FieldLabel required>{t("securityGovernance.pbacFieldCode")}</FieldLabel>
                      <Select
                        className="w-full font-mono"
                        value={grantPurposeCode}
                        onChange={(e) => setGrantPurposeCode(e.target.value)}
                        data-testid="pbac-grant-select-code"
                      >
                        {purposes.map((p) => (
                          <option key={p.code} value={p.code}>
                            {p.code}
                          </option>
                        ))}
                      </Select>
                    </div>
                    <div>
                      <FieldLabel required>{t("securityGovernance.pbacFieldSubjectType")}</FieldLabel>
                      <Select
                        className="w-full"
                        value={grantSubjectType}
                        onChange={(e) => setGrantSubjectType(e.target.value as "user" | "group")}
                        data-testid="pbac-grant-subject-type"
                      >
                        <option value="user">user</option>
                        <option value="group">group</option>
                      </Select>
                    </div>
                    <div>
                      <FieldLabel required>{t("securityGovernance.pbacFieldSubjectId")}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={grantSubjectId}
                        onChange={(e) => setGrantSubjectId(e.target.value)}
                        placeholder="bob"
                        data-testid="pbac-grant-subject-id"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("securityGovernance.pbacFieldApprovalRef")}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={grantApprovalRef}
                        onChange={(e) => setGrantApprovalRef(e.target.value)}
                        placeholder="CHG-2026-042"
                        data-testid="pbac-grant-approval-ref"
                      />
                    </div>
                    <div className="sm:col-span-2">
                      <FieldLabel>{t("securityGovernance.pbacFieldExpiresAt")}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={grantExpiresAt}
                        onChange={(e) => setGrantExpiresAt(e.target.value)}
                        placeholder="2027-01-15T00:00:00Z"
                        data-testid="pbac-grant-expires-at"
                      />
                    </div>
                  </div>
                  <div className="flex justify-end">
                    <Button
                      size="sm"
                      variant="primary"
                      icon={<KeyRound size={12} />}
                      loading={savingGrant}
                      disabled={!grantPurposeCode.trim() || !grantSubjectId.trim()}
                      onClick={() => void handleGrantPurpose()}
                      data-testid="pbac-btn-grant"
                    >
                      {t("securityGovernance.pbacBtnGrantPurpose")}
                    </Button>
                  </div>

                  {grants.length === 0 ? (
                    <EmptyState title={t("securityGovernance.pbacEmptyGrants")} />
                  ) : (
                    <div className="overflow-x-auto">
                      <table className="w-full text-left border-collapse text-[12px]" data-testid="pbac-grants-table">
                        <thead>
                          <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                            <th className="py-1.5 px-2">{t("securityGovernance.pbacFieldCode")}</th>
                            <th className="py-1.5 px-2">{t("securityGovernance.pbacFieldSubjectId")}</th>
                            <th className="py-1.5 px-2">{t("securityGovernance.cipherColExpires")}</th>
                            <th className="py-1.5 px-2 text-right" />
                          </tr>
                        </thead>
                        <tbody>
                          {grants.map((g) => (
                            <tr key={g.id} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                              <td className="py-2 px-2">
                                <Badge tone="blue" mono>
                                  {g.purposeCode}
                                </Badge>
                              </td>
                              <td className="py-2 px-2 font-mono text-[11.5px]">
                                {g.subjectType}:{g.subjectName || g.subjectId}
                              </td>
                              <td className="py-2 px-2 font-mono text-[11px]" style={{ color: "var(--text-secondary)" }}>
                                {g.expiresAt ? new Date(g.expiresAt).toLocaleString() : t("securityGovernance.cipherNeverExpires")}
                              </td>
                              <td className="py-2 px-2 text-right">
                                <Button
                                  size="sm"
                                  variant="ghost"
                                  onClick={() => void handleRevokeGrant(g.id)}
                                  data-testid={`pbac-revoke-grant-${g.id}`}
                                >
                                  {t("securityGovernance.pbacBtnRevoke")}
                                </Button>
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>
              </div>
            </>
          )}
        </CardBody>
      </Card>

      {/* Section 2: Break-Glass Emergency Access */}
      <Card>
        <CardHeader
          title={
            <div className="flex items-center gap-2 flex-wrap">
              <ShieldAlert size={15} style={{ color: "var(--er-danger)" }} />
              <span>{t("securityGovernance.breakGlassTitle")}</span>
              <Badge tone="red">15–120m Hard Cap</Badge>
            </div>
          }
          subtitle={t("securityGovernance.breakGlassSubtitle")}
        />
        <CardBody className="flex flex-col gap-4">
          <Callout tone="warning">
            <div className="flex items-center gap-2 text-[12px]">
              <AlertTriangle size={14} className="shrink-0" />
              <span>{t("securityGovernance.breakGlassNoCipherNotice")}</span>
            </div>
          </Callout>

          {/* Activation Form */}
          <div
            className="rounded-xl border p-4 flex flex-col gap-3"
            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            data-testid="breakglass-activate-form"
          >
            <div className="text-[13px] font-semibold" style={{ color: "var(--text-primary)" }}>
              {t("securityGovernance.breakGlassActivateTitle")}
            </div>
            <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
              <div>
                <FieldLabel required>{t("securityGovernance.breakGlassFieldTicket")}</FieldLabel>
                <Input
                  className="w-full font-mono"
                  value={ticket}
                  onChange={(e) => setTicket(e.target.value)}
                  placeholder="INC-2026-9001"
                  data-testid="breakglass-input-ticket"
                />
              </div>
              <div>
                <FieldLabel required>{t("securityGovernance.breakGlassFieldDuration")}</FieldLabel>
                <Input
                  className="w-full font-mono"
                  type="number"
                  min={15}
                  max={120}
                  value={durationMinutes}
                  onChange={(e) => setDurationMinutes(e.target.value)}
                  data-testid="breakglass-input-duration"
                />
              </div>
              <div>
                <FieldLabel required>{t("securityGovernance.breakGlassFieldMfa")}</FieldLabel>
                <Input
                  className="w-full font-mono"
                  value={mfaCode}
                  onChange={(e) => setMfaCode(e.target.value)}
                  placeholder="123456"
                  data-testid="breakglass-input-mfa"
                />
              </div>
              <div>
                <FieldLabel>{t("securityGovernance.breakGlassFieldPurposes")}</FieldLabel>
                <Input
                  className="w-full font-mono"
                  value={grantPurposes}
                  onChange={(e) => setGrantPurposes(e.target.value)}
                  placeholder="INCIDENT_RESPONSE"
                  data-testid="breakglass-input-purposes"
                />
              </div>
              <div>
                <FieldLabel>{t("securityGovernance.breakGlassFieldRoles")}</FieldLabel>
                <Input
                  className="w-full font-mono"
                  value={grantRoles}
                  onChange={(e) => setGrantRoles(e.target.value)}
                  placeholder="privacy_officer"
                  data-testid="breakglass-input-roles"
                />
              </div>
              <div>
                <FieldLabel>{t("securityGovernance.breakGlassFieldMarkings")}</FieldLabel>
                <Input
                  className="w-full font-mono"
                  value={grantMarkings}
                  onChange={(e) => setGrantMarkings(e.target.value)}
                  placeholder="COMPARTMENT:SECURITY_OPS"
                  data-testid="breakglass-input-markings"
                />
              </div>
            </div>
            <div>
              <FieldLabel required>{t("securityGovernance.breakGlassFieldJustification")}</FieldLabel>
              <Textarea
                rows={2}
                className="w-full"
                value={justification}
                onChange={(e) => setJustification(e.target.value)}
                placeholder="P1 production outage requires audited emergency remediation..."
                data-testid="breakglass-input-justification"
              />
            </div>
            <div className="flex justify-end">
              <Button
                variant="danger"
                icon={<ShieldAlert size={13} />}
                loading={activating}
                disabled={!ticket.trim() || !mfaCode.trim() || justification.trim().length < 12}
                onClick={() => void handleActivateBreakGlass()}
                data-testid="breakglass-btn-activate"
              >
                {t("securityGovernance.breakGlassBtnActivate")}
              </Button>
            </div>
          </div>

          {/* Sessions Ledger & Post-Incident Review */}
          <div className="flex flex-col gap-2">
            <div className="text-[13px] font-semibold" style={{ color: "var(--text-primary)" }}>
              {t("securityGovernance.breakGlassSessionsTitle")}
            </div>
            {sessions.length === 0 ? (
              <EmptyState title={t("securityGovernance.breakGlassEmptySessions")} />
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full text-left border-collapse text-[12px]" data-testid="breakglass-sessions-table">
                  <thead>
                    <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                      <th className="py-2 px-3">{t("securityGovernance.breakGlassFieldTicket")}</th>
                      <th className="py-2 px-3">{t("securityGovernance.fieldUser")}</th>
                      <th className="py-2 px-3">{t("securityGovernance.debuggerColPropStatus")}</th>
                      <th className="py-2 px-3">{t("securityGovernance.purposesLabel")} / {t("securityGovernance.rolesLabel")}</th>
                      <th className="py-2 px-3">{t("securityGovernance.cipherColExpires")}</th>
                      <th className="py-2 px-3 text-right" />
                    </tr>
                  </thead>
                  <tbody>
                    {sessions.map((s) => (
                      <tr
                        key={s.id}
                        className="border-b"
                        style={{ borderColor: "var(--border-subtle)" }}
                        data-testid={`breakglass-session-${s.id}`}
                      >
                        <td className="py-2 px-3 font-mono font-medium">
                          <div>{s.incidentTicket}</div>
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                            {s.id}
                          </div>
                        </td>
                        <td className="py-2 px-3 font-mono">{s.responderUsername}</td>
                        <td className="py-2 px-3">
                          <Badge tone={emergencyStatusTone(s.status)}>{s.status}</Badge>
                        </td>
                        <td className="py-2 px-3">
                          <div className="flex flex-wrap gap-1">
                            {(s.grantedPurposes ?? []).map((p) => (
                              <Badge key={`p-${p}`} tone="blue" mono>
                                {p}
                              </Badge>
                            ))}
                            {(s.grantedRoles ?? []).map((r) => (
                              <Badge key={`r-${r}`} tone="amber" mono>
                                {r}
                              </Badge>
                            ))}
                            {(s.grantedMarkings ?? []).map((m) => (
                              <Badge key={`m-${m}`} tone="ai" mono>
                                {m}
                              </Badge>
                            ))}
                          </div>
                        </td>
                        <td className="py-2 px-3 font-mono text-[11px]" style={{ color: "var(--text-secondary)" }}>
                          {new Date(s.expiresAt).toLocaleString()}
                        </td>
                        <td className="py-2 px-3 text-right">
                          <div className="flex items-center justify-end gap-1.5">
                            {s.status === "ACTIVE" && (
                              <Button
                                size="sm"
                                variant="danger"
                                icon={<XCircle size={12} />}
                                onClick={() => void handleKillSwitchRevoke(s.id)}
                                data-testid={`breakglass-revoke-${s.id}`}
                              >
                                {t("securityGovernance.breakGlassBtnKillSwitch")}
                              </Button>
                            )}
                            {(s.status === "REVOKED" || s.status === "EXPIRED") && (
                              <Button
                                size="sm"
                                variant="primary"
                                icon={<CheckCircle2 size={12} />}
                                onClick={() => void handleOpenReview(s)}
                                data-testid={`breakglass-review-open-${s.id}`}
                              >
                                {t("securityGovernance.breakGlassBtnReview")}
                              </Button>
                            )}
                            {s.status === "REVIEWED" && s.reviewerUsername && (
                              <span className="text-[11px] font-mono" style={{ color: "var(--text-muted)" }}>
                                ✓ {s.reviewerUsername}
                              </span>
                            )}
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </CardBody>
      </Card>

      {/* Post-Incident Second-Admin Review Modal */}
      <Modal
        open={Boolean(reviewTarget)}
        onClose={() => setReviewTarget(null)}
        title={t("securityGovernance.breakGlassReviewModalTitle")}
      >
        {reviewTarget && (
          <div className="flex flex-col gap-3.5" data-testid="breakglass-review-modal">
            <div
              className="rounded-lg border p-3 text-[12px] flex flex-col gap-1.5"
              style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            >
              <div>
                <strong>{reviewTarget.incidentTicket}</strong> ·{" "}
                <span className="font-mono">{reviewTarget.responderUsername}</span>
              </div>
              <div style={{ color: "var(--text-secondary)" }}>{reviewTarget.justification}</div>
              {reviewLoadingAudit ? (
                <Spinner />
              ) : (
                <div className="flex items-center gap-2 pt-1">
                  <Badge tone="blue" data-testid="breakglass-review-reads">
                    {t("securityGovernance.breakGlassAuditReads")}: {reviewAudit?.readEventCount ?? 0}
                  </Badge>
                  <Badge tone="amber" data-testid="breakglass-review-actions">
                    {t("securityGovernance.breakGlassAuditActions")}: {reviewAudit?.actionEventCount ?? 0}
                  </Badge>
                </div>
              )}
            </div>

            {isCurrentUserResponder && (
              <Callout tone="warning">
                {t("securityGovernance.breakGlassSelfReviewHint")}
              </Callout>
            )}

            <div>
              <FieldLabel required>{t("securityGovernance.breakGlassFieldReviewNote")}</FieldLabel>
              <Textarea
                rows={3}
                className="w-full"
                value={reviewNote}
                onChange={(e) => setReviewNote(e.target.value)}
                placeholder="Verified all stamped read/action audit logs against incident ticket..."
                data-testid="breakglass-review-note"
              />
            </div>

            <div className="flex justify-end gap-2">
              <Button variant="default" onClick={() => setReviewTarget(null)}>
                {t("common.cancel")}
              </Button>
              <Button
                variant="primary"
                loading={submittingReview}
                disabled={reviewNote.trim().length < 12}
                onClick={() => void handleSubmitReview()}
                data-testid="breakglass-review-submit"
              >
                {t("securityGovernance.breakGlassBtnSignOff")}
              </Button>
            </div>
          </div>
        )}
      </Modal>
    </div>
  );
}
