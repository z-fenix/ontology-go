import { CheckCircle2, Edit3, Plus, Radio, RefreshCw, Send, Trash2, XCircle } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createAuditSIEMSink,
  deleteAuditSIEMSink,
  listAuditSIEMSinks,
  testAuditSIEMSink,
  updateAuditSIEMSink,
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
  Switch,
  Textarea,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { AuditSIEMFailureKind, AuditSIEMSink, AuditSIEMTestResult } from "../types";

const DEFAULT_AUDIT_TABLES = [
  "iam.audit_log",
  "oms.secret_audit",
  "iam.checkpoint_event",
  "audit.read_log",
];

interface AuditSiemPanelProps {
  session: SessionConfig;
}

export function AuditSiemPanel({ session }: AuditSiemPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [sinks, setSinks] = useState<AuditSIEMSink[]>([]);
  const [supportedTables, setSupportedTables] = useState<string[]>(DEFAULT_AUDIT_TABLES);
  const [loading, setLoading] = useState(false);
  const [testingId, setTestingId] = useState<string>("");
  const [testResults, setTestResults] = useState<Record<string, AuditSIEMTestResult>>({});

  // Create / Edit modal state
  const [modalOpen, setModalOpen] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [name, setName] = useState("");
  const [kind, setKind] = useState<"SYSLOG_TLS" | "WEBHOOK">("WEBHOOK");
  const [endpoint, setEndpoint] = useState("");
  const [hmacAlg, setHmacAlg] = useState<"SHA256" | "SM3">("SHA256");
  const [authSecretRef, setAuthSecretRef] = useState("");
  const [authType, setAuthType] = useState<"BEARER" | "BASIC">("BEARER");
  const [tlsCaPem, setTlsCaPem] = useState("");
  const [tables, setTables] = useState<string[]>(DEFAULT_AUDIT_TABLES);
  const [enabled, setEnabled] = useState(true);
  const [saving, setSaving] = useState(false);
  const [formErr, setFormErr] = useState("");

  const loadSinks = useCallback(async () => {
    setLoading(true);
    try {
      const res = await listAuditSIEMSinks(session);
      setSinks(res.sinks);
      if (res.supportedTables.length > 0) {
        setSupportedTables(res.supportedTables);
      }
    } catch {
      setSinks([]);
    } finally {
      setLoading(false);
    }
  }, [session]);

  useEffect(() => {
    void loadSinks();
  }, [loadSinks]);

  const openCreate = () => {
    setEditingId(null);
    setName("");
    setKind("WEBHOOK");
    setEndpoint("");
    setHmacAlg("SHA256");
    setAuthSecretRef("");
    setAuthType("BEARER");
    setTlsCaPem("");
    setTables([...supportedTables]);
    setEnabled(true);
    setFormErr("");
    setModalOpen(true);
  };

  const openEdit = (sink: AuditSIEMSink) => {
    setEditingId(sink.id);
    setName(sink.name);
    setKind(sink.kind);
    setEndpoint(sink.endpoint);
    setHmacAlg(sink.hmacAlg);
    setAuthSecretRef(sink.authSecretRef || "");
    setAuthType(sink.authType);
    setTlsCaPem(sink.tlsCaPem || "");
    setTables(sink.tables.length > 0 ? [...sink.tables] : [...supportedTables]);
    setEnabled(sink.enabled);
    setFormErr("");
    setModalOpen(true);
  };

  const failureText = (failure: AuditSIEMFailureKind | undefined, status: number | undefined, fallback: string) =>
    failure ? t(`auditSiem.failure.${failure}`, { status }) : fallback;

  // Syslog neither authenticates nor signs.
  const usedAuthType = kind === "WEBHOOK" ? authType : "BEARER";
  const usedSecretRef = kind === "WEBHOOK" ? authSecretRef.trim() : "";
  const secretMissing = usedAuthType === "BASIC" && !usedSecretRef;

  const toggleTable = (tbl: string) => {
    setTables((prev) => (prev.includes(tbl) ? prev.filter((x) => x !== tbl) : [...prev, tbl]));
  };

  const handleSave = async () => {
    setSaving(true);
    setFormErr("");
    try {
      const payload = {
        name: name.trim(),
        kind,
        endpoint: endpoint.trim(),
        tables,
        hmacAlg,
        authSecretRef: usedSecretRef,
        authType: usedAuthType,
        tlsCaPem: tlsCaPem.trim(),
        enabled,
      };
      if (editingId) {
        await updateAuditSIEMSink(session, editingId, payload);
        toast(t("auditSiem.toastUpdated"), { tone: "success" });
      } else {
        await createAuditSIEMSink(session, payload);
        toast(t("auditSiem.toastCreated"), { tone: "success" });
      }
      setModalOpen(false);
      await loadSinks();
    } catch (e) {
      setFormErr(translateApiError(e, t));
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async (sink: AuditSIEMSink) => {
    try {
      await deleteAuditSIEMSink(session, sink.id);
      toast(t("auditSiem.toastDeleted"), { tone: "success" });
      await loadSinks();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handleTest = async (sink: AuditSIEMSink) => {
    setTestingId(sink.id);
    try {
      const res = await testAuditSIEMSink(session, sink.id);
      setTestResults((prev) => ({ ...prev, [sink.id]: res }));
      if (res.delivered) {
        toast(t("auditSiem.toastTestOk", { ms: res.latencyMs }), { tone: "success" });
      } else {
        toast(t("auditSiem.toastTestFailed", { err: failureText(res.errorKind, res.statusCode, res.error || "unknown") }), { tone: "danger" });
      }
      await loadSinks();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setTestingId("");
    }
  };

  return (
    <Card data-testid="audit-siem-panel">
      <CardHeader
        title={
          <span className="inline-flex items-center gap-1.5">
            <Radio size={14} style={{ color: "var(--accent)" }} />
            {t("auditSiem.cardTitle")}
          </span>
        }
        subtitle={t("auditSiem.cardSubtitle")}
        action={
          <div className="flex items-center gap-2 flex-wrap">
            <Button size="sm" icon={<RefreshCw size={12} />} onClick={() => void loadSinks()}>
              {t("auditSiem.btnRefresh")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              icon={<Plus size={12} />}
              onClick={openCreate}
              data-testid="siem-new-sink-btn"
            >
              {t("auditSiem.btnNewSink")}
            </Button>
          </div>
        }
      />
      <CardBody>
        {loading && sinks.length === 0 ? (
          <div className="py-6 text-center">
            <Spinner />
          </div>
        ) : sinks.length === 0 ? (
          <EmptyState title={t("auditSiem.emptyTitle")} description={t("auditSiem.emptyDesc")} />
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left border-collapse text-[12px]" data-testid="siem-sinks-table">
              <thead>
                <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                  <th className="py-2 pr-3 whitespace-nowrap">{t("auditSiem.colName")}</th>
                  <th className="py-2 pr-3 whitespace-nowrap">{t("auditSiem.colKind")}</th>
                  <th className="py-2 pr-3 whitespace-nowrap">{t("auditSiem.colEndpoint")}</th>
                  <th className="py-2 pr-3 whitespace-nowrap">{t("auditSiem.colTables")}</th>
                  <th className="py-2 pr-3 whitespace-nowrap">{t("auditSiem.colSigning")}</th>
                  <th className="py-2 pr-3 whitespace-nowrap">{t("auditSiem.colDelivered")}</th>
                  <th className="py-2 text-right whitespace-nowrap">{t("auditSiem.colActions")}</th>
                </tr>
              </thead>
              <tbody>
                {sinks.map((sink) => {
                  const totalDelivered = (sink.cursors ?? []).reduce((acc, c) => acc + (c.deliveredCount || 0), 0);
                  const tr = testResults[sink.id];
                  return (
                    <tr key={sink.id} className="border-b last:border-b-0" style={{ borderColor: "var(--border-subtle)" }}>
                      <td className="py-2.5 pr-3">
                        <div className="font-semibold flex items-center gap-1.5 flex-wrap">
                          <span>{sink.name}</span>
                          <Badge tone={sink.enabled ? "green" : "neutral"}>
                            {sink.enabled ? t("auditSiem.statusEnabled") : t("auditSiem.statusDisabled")}
                          </Badge>
                        </div>
                        {sink.disabledReason && (
                          <div
                            className="text-[11px] mt-0.5 max-w-[320px]"
                            style={{ color: "var(--danger)" }}
                            data-testid={`siem-disabled-reason-${sink.id}`}
                          >
                            {t(`auditSiem.disabledReason.${sink.disabledReason}`)}
                          </div>
                        )}
                        {sink.lastError && (
                          <div
                            className="text-[11px] mt-0.5 max-w-[320px]"
                            style={{ color: "var(--danger)" }}
                            title={sink.lastError}
                            data-testid={`siem-last-error-${sink.id}`}
                          >
                            {failureText(sink.lastErrorKind, sink.lastErrorStatusCode, sink.lastError)}
                          </div>
                        )}
                      </td>
                      <td className="py-2.5 pr-3">
                        <Badge tone={sink.kind === "SYSLOG_TLS" ? "blue" : "ai"}>
                          {sink.kind === "SYSLOG_TLS" ? t("auditSiem.kindSyslogTls") : t("auditSiem.kindWebhook")}
                        </Badge>
                      </td>
                      <td className="py-2.5 pr-3 font-mono text-[11.5px] max-w-[200px] truncate" title={sink.endpoint}>
                        {sink.endpoint}
                      </td>
                      <td className="py-2.5 pr-3">
                        <div className="flex flex-wrap gap-1">
                          {sink.tables.map((tbl) => (
                            <Badge key={tbl} tone="neutral" mono>
                              {tbl}
                            </Badge>
                          ))}
                        </div>
                      </td>
                      <td className="py-2.5 pr-3">
                        <Badge tone={sink.hmacAlg === "SM3" ? "blue" : "neutral"} mono>
                          HMAC-{sink.hmacAlg}
                        </Badge>
                      </td>
                      <td className="py-2.5 pr-3 whitespace-nowrap">
                        <div className="flex flex-col gap-0.5">
                          <span className="font-mono-num text-[11.5px] font-medium whitespace-nowrap">
                            {t("auditSiem.deliveredCount", { count: totalDelivered })}
                          </span>
                          <span className="text-[10.5px] whitespace-nowrap" style={{ color: "var(--text-muted)" }}>
                            {sink.lastDeliveredAt
                              ? `${t("auditSiem.lastDeliveredLabel")}: ${new Date(sink.lastDeliveredAt).toLocaleString()}`
                              : t("auditSiem.neverDelivered")}
                          </span>
                          {tr && (
                            <Badge tone={tr.delivered ? "green" : "red"} data-testid={`siem-test-badge-${sink.id}`}>
                              <span className="inline-flex items-center gap-1">
                                {tr.delivered ? <CheckCircle2 size={10} /> : <XCircle size={10} />}
                                {tr.delivered ? t("auditSiem.testOkBadge", { ms: tr.latencyMs }) : t("auditSiem.testFailBadge")}
                              </span>
                            </Badge>
                          )}
                        </div>
                      </td>
                      <td className="py-2.5 text-right">
                        <div className="inline-flex items-center gap-1.5 flex-wrap justify-end">
                          <Button
                            size="xs"
                            icon={<Send size={11} />}
                            loading={testingId === sink.id}
                            onClick={() => void handleTest(sink)}
                            data-testid={`siem-test-btn-${sink.id}`}
                          >
                            {t("auditSiem.btnTest")}
                          </Button>
                          <Button size="xs" icon={<Edit3 size={11} />} onClick={() => openEdit(sink)}>
                            {t("auditSiem.btnEdit")}
                          </Button>
                          <Button
                            size="xs"
                            variant="danger"
                            icon={<Trash2 size={11} />}
                            onClick={() => void handleDelete(sink)}
                            data-testid={`siem-delete-btn-${sink.id}`}
                          >
                            {t("auditSiem.btnDelete")}
                          </Button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </CardBody>

      <Modal
        open={modalOpen}
        onClose={() => setModalOpen(false)}
        title={editingId ? t("auditSiem.modalEditTitle") : t("auditSiem.modalCreateTitle")}
        footer={
          <div className="flex items-center justify-end gap-2">
            <Button size="sm" onClick={() => setModalOpen(false)}>
              {t("auditSiem.btnCancel")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              loading={saving}
              disabled={!name.trim() || !endpoint.trim() || tables.length === 0 || secretMissing}
              onClick={() => void handleSave()}
              data-testid="siem-save-sink-btn"
            >
              {t("auditSiem.btnSave")}
            </Button>
          </div>
        }
      >
        <div className="flex flex-col gap-3">
          {formErr && <Callout tone="danger">{formErr}</Callout>}
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            <div className="min-w-0">
              <FieldLabel required>{t("auditSiem.fieldName")}</FieldLabel>
              <Input
                className="w-full"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="soc-splunk-hec"
                data-testid="siem-input-name"
              />
            </div>
            <div className="min-w-0">
              <FieldLabel required>{t("auditSiem.fieldKind")}</FieldLabel>
              <Select
                className="w-full"
                value={kind}
                onChange={(e) => setKind(e.target.value as "SYSLOG_TLS" | "WEBHOOK")}
                data-testid="siem-select-kind"
              >
                <option value="WEBHOOK">{t("auditSiem.kindWebhook")}</option>
                <option value="SYSLOG_TLS">{t("auditSiem.kindSyslogTls")}</option>
              </Select>
            </div>
          </div>

          <div>
            <FieldLabel required>{t("auditSiem.fieldEndpoint")}</FieldLabel>
            <Input
              className="w-full font-mono"
              value={endpoint}
              onChange={(e) => setEndpoint(e.target.value)}
              placeholder={kind === "SYSLOG_TLS" ? t("auditSiem.hintSyslogEndpoint") : t("auditSiem.hintWebhookEndpoint")}
              data-testid="siem-input-endpoint"
            />
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            <div className="min-w-0">
              <FieldLabel>{t("auditSiem.fieldHmacAlg")}</FieldLabel>
              <Select
                className="w-full"
                value={hmacAlg}
                onChange={(e) => setHmacAlg(e.target.value as "SHA256" | "SM3")}
                data-testid="siem-select-hmac"
              >
                <option value="SHA256">HMAC-SHA256</option>
                <option value="SM3">HMAC-SM3</option>
              </Select>
            </div>
            {kind === "WEBHOOK" && (
              <div className="min-w-0">
                <FieldLabel>{t("auditSiem.fieldAuthType")}</FieldLabel>
                <Select
                  className="w-full"
                  value={authType}
                  onChange={(e) => setAuthType(e.target.value as "BEARER" | "BASIC")}
                  data-testid="siem-select-auth-type"
                >
                  <option value="BEARER">{t("auditSiem.authTypeBearer")}</option>
                  <option value="BASIC">{t("auditSiem.authTypeBasic")}</option>
                </Select>
              </div>
            )}
            {kind === "WEBHOOK" && (
              <div className="min-w-0 sm:col-span-2">
                <FieldLabel required={usedAuthType === "BASIC"}>{t("auditSiem.fieldSecretRef")}</FieldLabel>
                <Input
                  className="w-full font-mono"
                  value={authSecretRef}
                  onChange={(e) => setAuthSecretRef(e.target.value)}
                  placeholder="vault://soc/hec-token"
                  data-testid="siem-input-secret-ref"
                />
                <p className="mt-1 text-[11px]" style={{ color: "var(--text-muted)" }} data-testid="siem-secret-ref-hint">
                  {t("auditSiem.hintSecretRef")}
                  {usedAuthType === "BASIC" && ` ${t("auditSiem.hintBasicSecret")}`}
                </p>
              </div>
            )}
          </div>

          <div>
            <FieldLabel required>{t("auditSiem.fieldTables")}</FieldLabel>
            <div className="flex flex-wrap gap-2">
              {supportedTables.map((tbl) => {
                const checked = tables.includes(tbl);
                return (
                  <label
                    key={tbl}
                    className="inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-[11.5px] font-mono cursor-pointer"
                    style={{
                      borderColor: checked ? "var(--accent)" : "var(--border-subtle)",
                      background: checked ? "var(--accent-soft)" : "var(--bg-surface)",
                    }}
                  >
                    <input type="checkbox" checked={checked} onChange={() => toggleTable(tbl)} />
                    <span>{tbl}</span>
                  </label>
                );
              })}
            </div>
          </div>

          <div>
            <FieldLabel>{t("auditSiem.fieldTlsCa")}</FieldLabel>
            <Textarea
              className="w-full font-mono text-[11.5px]"
              rows={3}
              value={tlsCaPem}
              onChange={(e) => setTlsCaPem(e.target.value)}
              placeholder="-----BEGIN CERTIFICATE-----"
            />
          </div>

          <Switch checked={enabled} onChange={setEnabled} label={t("auditSiem.fieldEnabled")} />
        </div>
      </Modal>
    </Card>
  );
}
