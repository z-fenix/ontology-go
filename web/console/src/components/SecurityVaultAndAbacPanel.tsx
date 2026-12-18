import {
  CheckCircle2,
  Code2,
  GlobeLock,
  KeyRound,
  Lock,
  Play,
  Plus,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  Trash2,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  checkEgressUrl,
  deleteSecret,
  getEgressPolicy,
  isForbidden,
  listSecretAudit,
  listSecrets,
  simulateRestrictedView,
  updateEgressPolicy,
  upsertSecret,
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
  Switch,
  Textarea,
  useToast,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { translateApiError } from "../i18n/ontology";
import { OwnerOnlyNotice } from "./OwnerOnlyNotice";
import type {
  CompiledOntology,
  EgressCheckResult,
  EgressPolicy,
  RestrictedViewSimulateResult,
  SecretAuditEntry,
  SecretMeta,
} from "../types";

export type SecurityPanelMode = "secrets-vault" | "egress-policy" | "restricted-views";

export interface SecurityVaultAndAbacPanelProps {
  mode: SecurityPanelMode;
  session: SessionConfig;
  ontology?: CompiledOntology | null;
}

export function SecurityVaultAndAbacPanel({ mode, session, ontology }: SecurityVaultAndAbacPanelProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  // ---- Secrets Vault State ----
  const [vaultEnabled, setVaultEnabled] = useState(true);
  const [secretsList, setSecretsList] = useState<SecretMeta[]>([]);
  const [secretAudit, setSecretAudit] = useState<SecretAuditEntry[]>([]);
  const [vaultLoading, setVaultLoading] = useState(false);
  const [vaultForbidden, setVaultForbidden] = useState(false);
  const [secretModalOpen, setSecretModalOpen] = useState(false);
  const [secretForm, setSecretForm] = useState({ name: "", value: "", scope: "WEBHOOK", description: "" });
  const [savingSecret, setSavingSecret] = useState(false);

  // ---- Egress Policy State ----
  const [egress, setEgress] = useState<EgressPolicy>({
    mode: "ALLOW_LIST",
    allowedHosts: [],
    blockPrivateIps: false,
    requireHttps: false,
  });
  const [hostsText, setHostsText] = useState("");
  const [egressLoading, setEgressLoading] = useState(false);
  const [savingEgress, setSavingEgress] = useState(false);
  const [testUrl, setTestUrl] = useState("https://api.erp.example.com/v1/orders");
  const [checkRes, setCheckRes] = useState<EgressCheckResult | null>(null);

  // ---- Restricted View ABAC Simulator State ----
  const objectTypes = useMemo(() => {
    const ots = ontology?.objectTypes || {};
    return Object.values(ots)
      .filter((o) => !o.virtual)
      .sort((a, b) => {
        const aHas = a.restrictedView?.rules?.length ? 0 : 1;
        const bHas = b.restrictedView?.rules?.length ? 0 : 1;
        if (aHas !== bHas) return aHas - bHas;
        return a.apiName.localeCompare(b.apiName);
      });
  }, [ontology]);

  const [selectedOT, setSelectedOT] = useState("");
  const [simActorId, setSimActorId] = useState("plant_sz_operator");
  const [simDept, setSimDept] = useState("supply_ops");
  const [simGroups, setSimGroups] = useState("PLANT-SZ");
  const [simRoles, setSimRoles] = useState("operator");
  const [simAttrsJson, setSimAttrsJson] = useState('{"plantId": "PLANT-SZ"}');
  const [customRuleExpr, setCustomRuleExpr] = useState("");
  const [simulating, setSimulating] = useState(false);
  const [simErr, setSimErr] = useState("");
  const [simResult, setSimResult] = useState<RestrictedViewSimulateResult | null>(null);

  useEffect(() => {
    if (objectTypes.length > 0 && (!selectedOT || !objectTypes.some((o) => o.apiName === selectedOT))) {
      setSelectedOT(objectTypes[0].apiName);
    }
  }, [objectTypes, selectedOT]);

  const loadVault = useCallback(async () => {
    setVaultLoading(true);
    try {
      const [secRes, audRes] = await Promise.all([listSecrets(session), listSecretAudit(session, 50)]);
      setVaultEnabled(secRes.enabled);
      setSecretsList(secRes.secrets);
      setSecretAudit(audRes);
      setVaultForbidden(false);
    } catch (e) {
      if (isForbidden(e)) {
        setSecretsList([]);
        setSecretAudit([]);
        setVaultForbidden(true);
        return;
      }
      toast(isEn ? "Failed to load Secrets Vault" : "加载加密凭据库失败", { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setVaultLoading(false);
    }
  }, [session, isEn, toast, t]);

  const loadEgress = useCallback(async () => {
    setEgressLoading(true);
    try {
      const pol = await getEgressPolicy(session);
      setEgress(pol);
      setHostsText((pol.allowedHosts || []).join("\n"));
    } catch (e) {
      toast(isEn ? "Failed to load Egress Policy" : "加载出站白名单策略失败", { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setEgressLoading(false);
    }
  }, [session, isEn, toast, t]);

  useEffect(() => {
    if (mode === "secrets-vault") void loadVault();
    if (mode === "egress-policy") void loadEgress();
  }, [mode, loadVault, loadEgress]);

  const handleSaveSecret = async () => {
    if (!secretForm.name.trim() || !secretForm.value) return;
    setSavingSecret(true);
    try {
      const saved = await upsertSecret(session, secretForm.name.trim(), {
        value: secretForm.value,
        scope: secretForm.scope,
        description: secretForm.description.trim(),
      });
      setSecretModalOpen(false);
      setSecretForm({ name: "", value: "", scope: "WEBHOOK", description: "" });
      toast(
        isEn
          ? `Encrypted vault://${saved.name} (v${saved.keyVersion})`
          : `已通过 AES-256-GCM 加密写入 vault://${saved.name}（v${saved.keyVersion}）`,
        { tone: "success" },
      );
      await loadVault();
    } catch (e) {
      toast(isEn ? "Failed to store secret" : "保存凭据失败", { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setSavingSecret(false);
    }
  };

  const handleDeleteSecret = async (name: string) => {
    try {
      await deleteSecret(session, name);
      toast(isEn ? `Deleted vault://${name}` : `已删除凭据 vault://${name}`, { tone: "success" });
      await loadVault();
    } catch (e) {
      toast(isEn ? "Delete failed" : "删除凭据失败", { tone: "danger", detail: translateApiError(e, t) });
    }
  };

  const handleSaveEgress = async () => {
    setSavingEgress(true);
    try {
      const hosts = hostsText
        .split(/[\n,]/)
        .map((s) => s.trim())
        .filter(Boolean);
      const saved = await updateEgressPolicy(session, {
        ...egress,
        allowedHosts: hosts,
      });
      setEgress(saved);
      setHostsText((saved.allowedHosts || []).join("\n"));
      toast(isEn ? "Saved tenant egress policy" : "已更新租户出站域名白名单策略", { tone: "success" });
    } catch (e) {
      toast(isEn ? "Save failed" : "保存策略失败", { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setSavingEgress(false);
    }
  };

  const handleCheckUrl = async () => {
    if (!testUrl.trim()) return;
    try {
      const res = await checkEgressUrl(session, testUrl.trim());
      setCheckRes(res);
    } catch (e) {
      toast(isEn ? "Check failed" : "校验失败", { tone: "danger", detail: translateApiError(e, t) });
    }
  };

  const handleSimulateRV = async () => {
    if (!selectedOT) return;
    setSimulating(true);
    setSimErr("");
    try {
      let attrs: Record<string, unknown> = {};
      if (simAttrsJson.trim()) {
        attrs = JSON.parse(simAttrsJson);
      }
      const res = await simulateRestrictedView(session, {
        objectType: selectedOT,
        actor: {
          id: simActorId.trim() || session.actor,
          department: simDept.trim() || undefined,
          groups: simGroups
            .split(",")
            .map((s) => s.trim())
            .filter(Boolean),
          roles: simRoles
            .split(",")
            .map((s) => s.trim())
            .filter(Boolean),
          attributes: attrs,
        },
        customPolicy: customRuleExpr.trim()
          ? {
              combine: "ALL",
              bypassRoles: ["sys_admin", "platform_admin"],
              rules: [{ expr: customRuleExpr.trim(), description: "Ad-hoc simulated rule" }],
            }
          : undefined,
        limit: 10,
      });
      setSimResult(res);
    } catch (e) {
      setSimErr(translateApiError(e, t));
      setSimResult(null);
    } finally {
      setSimulating(false);
    }
  };

  // ==================== 1. SECRETS VAULT ====================
  if (mode === "secrets-vault") {
    return (
      <div className="flex flex-col gap-4">
        <div className="flex items-end justify-between gap-4 flex-wrap">
          <div>
            <div className="flex items-center gap-2">
              <h1 className="text-[17px] font-bold m-0">{isEn ? "Encrypted Secrets Vault" : "内置加密凭据托管库 (Secrets Vault)"}</h1>
              <Badge tone="green">AES-256-GCM</Badge>
              <Badge tone="blue">vault://</Badge>
            </div>
            <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
              {isEn
                ? "Tenant-isolated encrypted secrets referenced by Connectors, Webhooks (HMAC/Bearer), and LLM Providers via vault://<name>. Plaintext is never echoed."
                : "租户隔离 AES-256-GCM 随机 Nonce 加密存储，供连接器、Webhook（含 HMAC-SHA256 签名）及 LLM Provider 通过 vault://<name> 实时解析；API 永不回显明文。"}
            </p>
          </div>
          <div className="flex items-center gap-2">
            <Button icon={<RefreshCw size={13} className={vaultLoading ? "animate-spin" : ""} />} onClick={() => void loadVault()}>
              {isEn ? "Refresh" : "刷新"}
            </Button>
            <Button
              variant="primary"
              icon={<Plus size={14} />}
              disabled={vaultForbidden}
              onClick={() => {
                setSecretForm({ name: "", value: "", scope: "WEBHOOK", description: "" });
                setSecretModalOpen(true);
              }}
            >
              {isEn ? "Store Secret" : "新增 / 轮换凭据"}
            </Button>
          </div>
        </div>

        {!vaultEnabled && (
          <Callout tone="warning">
            {isEn
              ? "ONTO_SECRETS_MASTER_KEY is not configured on OMS. Configure a 32-byte hex/base64 master key to enable encryption."
              : "OMS 尚未配置 ONTO_SECRETS_MASTER_KEY（32 字节 Hex/Base64 主密钥），当前加密写入已禁用。"}
          </Callout>
        )}

        <Card>
          <CardHeader title={isEn ? "Tenant Secrets (Masked Only)" : "当前租户加密凭据清单（仅掩码预览）"} />
          <CardBody className="p-0">
            {vaultLoading && secretsList.length === 0 ? (
              <div className="py-10 text-center">
                <Spinner />
              </div>
            ) : vaultForbidden ? (
              <OwnerOnlyNotice />
            ) : secretsList.length === 0 ? (
              <div className="p-6 text-center text-[13px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "No secrets stored yet." : "当前租户暂无托管凭据，点击右上角“新增 / 轮换凭据”添加。"}
              </div>
            ) : (
              <table className="w-full border-collapse text-[12.5px]">
                <thead>
                  <tr className="text-left" style={{ borderBottom: "1px solid var(--border-subtle)", color: "var(--text-muted)" }}>
                    <th className="py-2.5 px-4 font-semibold">{isEn ? "Reference" : "引用 URI"}</th>
                    <th className="py-2.5 px-3 font-semibold">{isEn ? "Scope" : "作用域"}</th>
                    <th className="py-2.5 px-3 font-semibold">{isEn ? "Masked Preview" : "掩码摘要"}</th>
                    <th className="py-2.5 px-3 font-semibold">{isEn ? "Version" : "密钥版本"}</th>
                    <th className="py-2.5 px-3 font-semibold">{isEn ? "Updated By" : "维护人"}</th>
                    <th className="py-2.5 px-4 text-right font-semibold">{isEn ? "Actions" : "操作"}</th>
                  </tr>
                </thead>
                <tbody>
                  {secretsList.map((s) => (
                    <tr key={s.id} style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                      <td className="py-2.5 px-4">
                        <div className="inline-flex items-center gap-1.5 font-mono-num font-semibold">
                          <KeyRound size={13} style={{ color: "var(--accent)" }} />
                          <span>vault://{s.name}</span>
                        </div>
                        {s.description && (
                          <div className="text-[11.5px] mt-0.5" style={{ color: "var(--text-muted)" }}>
                            {s.description}
                          </div>
                        )}
                      </td>
                      <td className="py-2.5 px-3">
                        <Badge tone="blue">{s.scope}</Badge>
                      </td>
                      <td className="py-2.5 px-3 font-mono-num">{s.maskedPreview}</td>
                      <td className="py-2.5 px-3 font-mono-num">v{s.keyVersion}</td>
                      <td className="py-2.5 px-3 text-[12px]" style={{ color: "var(--text-secondary)" }}>
                        {s.updatedBy || s.createdBy || "—"}
                      </td>
                      <td className="py-2.5 px-4 text-right">
                        <div className="inline-flex items-center gap-1.5">
                          <Button
                            size="xs"
                            onClick={() => {
                              setSecretForm({ name: s.name, value: "", scope: s.scope, description: s.description || "" });
                              setSecretModalOpen(true);
                            }}
                          >
                            {isEn ? "Rotate" : "轮换"}
                          </Button>
                          <Button size="xs" variant="danger" icon={<Trash2 size={12} />} onClick={() => void handleDeleteSecret(s.name)} />
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </CardBody>
        </Card>

        <Card>
          <CardHeader title={isEn ? "Secret Access & Rotation Audit Log" : "凭据写入 / 轮换 / 运行时解析审计日志"} />
          <CardBody className="p-0 max-h-[260px] overflow-y-auto">
            {vaultForbidden ? (
              <OwnerOnlyNotice />
            ) : secretAudit.length === 0 ? (
              <div className="p-5 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "No audit entries recorded yet." : "暂无凭据操作审计记录。"}
              </div>
            ) : (
              <table className="w-full border-collapse text-[12px]">
                <thead>
                  <tr className="text-left" style={{ borderBottom: "1px solid var(--border-subtle)", color: "var(--text-muted)" }}>
                    <th className="py-2 px-4">Action</th>
                    <th className="py-2 px-3">Secret</th>
                    <th className="py-2 px-3">Actor / Consumer</th>
                    <th className="py-2 px-3">Detail</th>
                    <th className="py-2 px-4 text-right">Time</th>
                  </tr>
                </thead>
                <tbody>
                  {secretAudit.map((a) => (
                    <tr key={a.id} style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                      <td className="py-2 px-4">
                        <Badge tone={a.action === "DELETE" ? "red" : a.action === "RESOLVE" ? "blue" : "green"}>{a.action}</Badge>
                      </td>
                      <td className="py-2 px-3 font-mono-num">vault://{a.secretName}</td>
                      <td className="py-2 px-3">{a.actor} ({a.consumer})</td>
                      <td className="py-2 px-3" style={{ color: "var(--text-muted)" }}>{a.detail || "—"}</td>
                      <td className="py-2 px-4 text-right font-mono-num" style={{ color: "var(--text-faint)" }}>
                        {new Date(a.recordedAt).toLocaleString()}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </CardBody>
        </Card>

        <Modal
          open={secretModalOpen}
          onClose={() => setSecretModalOpen(false)}
          title={isEn ? "Store / Rotate Encrypted Secret" : "写入 / 轮换 AES-256-GCM 加密凭据"}
          footer={
            <div className="flex justify-end gap-2">
              <Button onClick={() => setSecretModalOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
              <Button variant="primary" disabled={savingSecret || !secretForm.name.trim() || !secretForm.value} onClick={() => void handleSaveSecret()}>
                {savingSecret ? (isEn ? "Encrypting..." : "加密保存中...") : isEn ? "Encrypt & Save" : "加密保存"}
              </Button>
            </div>
          }
        >
          <div className="flex flex-col gap-3">
            <div>
              <FieldLabel required>{isEn ? "Secret Name (vault://<name>)" : "凭据名称（通过 vault://<name> 引用）"}</FieldLabel>
              <Input
                value={secretForm.name}
                onChange={(e) => setSecretForm((f) => ({ ...f, name: e.target.value }))}
                placeholder="e.g. erp_webhook_hmac"
              />
            </div>
            <div>
              <FieldLabel>{isEn ? "Scope" : "作用域"}</FieldLabel>
              <Select value={secretForm.scope} onChange={(e) => setSecretForm((f) => ({ ...f, scope: e.target.value }))}>
                <option value="WEBHOOK">WEBHOOK (出站 Webhook / HMAC 签名)</option>
                <option value="CONNECTOR">CONNECTOR (外部数据源连接器)</option>
                <option value="LLM">LLM (大模型与 Embedding API Key)</option>
                <option value="GLOBAL">GLOBAL (租户通用凭据)</option>
              </Select>
            </div>
            <div>
              <FieldLabel required>{isEn ? "Plaintext Secret Value (never shown again)" : "凭据明文值（保存后立即加密，永不再回显）"}</FieldLabel>
              <Input
                type="password"
                value={secretForm.value}
                onChange={(e) => setSecretForm((f) => ({ ...f, value: e.target.value }))}
                placeholder="sk-... or whsec_... or JSON {clientId, clientSecret, tokenUrl}"
              />
            </div>
            <div>
              <FieldLabel>{isEn ? "Description" : "用途说明"}</FieldLabel>
              <Input
                value={secretForm.description}
                onChange={(e) => setSecretForm((f) => ({ ...f, description: e.target.value }))}
                placeholder={isEn ? "ERP writeback webhook signing key" : "ERP 回写 Webhook HMAC-SHA256 签名密钥"}
              />
            </div>
          </div>
        </Modal>
      </div>
    );
  }

  // ==================== 2. EGRESS ALLOWLIST POLICY ====================
  if (mode === "egress-policy") {
    return (
      <div className="flex flex-col gap-4">
        <div className="flex items-end justify-between gap-4 flex-wrap">
          <div>
            <div className="flex items-center gap-2">
              <h1 className="text-[17px] font-bold m-0">{isEn ? "Outbound Egress Allowlist" : "租户出站域名白名单 (Egress Policy)"}</h1>
              <Badge tone={egress.mode === "ALLOW_LIST" ? "green" : "amber"}>{egress.mode}</Badge>
            </div>
            <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
              {isEn
                ? "Control which external hosts Webhooks, Connectors, and LLM providers may call, with HTTPS enforcement and RFC1918/metadata SSRF blocking."
                : "治理当前租户 Webhook、外部连接器与大模型出站目标域名，支持精确域名、通配符 (*.example.com)、HTTPS 强制与私网/元数据 IP 防 SSRF 拦截。"}
            </p>
          </div>
          <Button variant="primary" icon={<Lock size={13} />} disabled={savingEgress} onClick={() => void handleSaveEgress()}>
            {savingEgress ? (isEn ? "Saving..." : "保存中...") : isEn ? "Save Policy" : "保存出站策略"}
          </Button>
        </div>

        {egressLoading ? (
          <div className="py-10 text-center">
            <Spinner />
          </div>
        ) : (
          <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
            <Card className="lg:col-span-7">
              <CardHeader title={isEn ? "Policy Configuration" : "白名单与安全开关配置"} />
              <CardBody className="p-4 flex flex-col gap-3.5">
                <div>
                  <FieldLabel>{isEn ? "Enforcement Mode" : "执行模式"}</FieldLabel>
                  <Select value={egress.mode} onChange={(e) => setEgress((p) => ({ ...p, mode: e.target.value }))}>
                    <option value="ALLOW_LIST">{isEn ? "ALLOW_LIST (default: only listed hosts)" : "ALLOW_LIST（默认，仅放行白名单内域名）"}</option>
                    <option value="PERMISSIVE">{isEn ? "PERMISSIVE (any public address; internal hosts must be listed)" : "PERMISSIVE（放行所有公网地址，内网主机仍需列入白名单）"}</option>
                  </Select>
                </div>

                <div className="flex items-center justify-between rounded-[8px] border px-3 py-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                  <div>
                    <div className="text-[13px] font-medium">{isEn ? "Require HTTPS Only" : "强制仅允许 HTTPS 协议"}</div>
                    <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                      {isEn ? "Block cleartext http:// outbound calls." : "拒绝所有明文 http:// 外呼请求。"}
                    </div>
                  </div>
                  <Switch checked={egress.requireHttps} onChange={(v) => setEgress((p) => ({ ...p, requireHttps: v }))} />
                </div>

                <div className="flex items-center justify-between rounded-[8px] border px-3 py-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                  <div>
                    <div className="text-[13px] font-medium">{isEn ? "Block Private / Loopback / Metadata IPs (SSRF)" : "拦截私网 / 回环 / 云元数据 IP（防 SSRF）"}</div>
                    <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                      {isEn
                        ? "Also refuse listed hosts that resolve to 10.x, 192.168.x or loopback. Metadata and link-local addresses are always refused."
                        : "白名单内的主机解析到 10.x、192.168.x 或回环地址时也拒绝。云元数据和链路本地地址始终拒绝。"}
                    </div>
                  </div>
                  <Switch checked={egress.blockPrivateIps} onChange={(v) => setEgress((p) => ({ ...p, blockPrivateIps: v }))} />
                </div>

                <div>
                  <FieldLabel>{isEn ? "Allowed Hosts (one per line: exact, *.domain.com, or host:port)" : "允许外呼的域名白名单（每行一条，支持精确域名、*.domain.com 或 host:port）"}</FieldLabel>
                  <Textarea
                    rows={5}
                    value={hostsText}
                    onChange={(e) => setHostsText(e.target.value)}
                    placeholder={"api.erp.example.com\n*.sap.internal\nmock-mro:9090"}
                  />
                  <div className="text-[11.5px] mt-1.5" style={{ color: "var(--text-muted)" }}>
                    {isEn ? "Always allowed by the deployment, besides the model service: " : "部署配置始终放行（另有模型服务地址）："}
                    {egress.operatorHosts?.join(", ") || (isEn ? "none" : "无")}
                  </div>
                </div>
              </CardBody>
            </Card>

            <Card className="lg:col-span-5">
              <CardHeader title={isEn ? "Live URL Policy Tester" : "出站 URL 实时模拟校验器"} />
              <CardBody className="p-4 flex flex-col gap-3">
                <div>
                  <FieldLabel>{isEn ? "Target URL to Test" : "待校验目标 URL"}</FieldLabel>
                  <Input
                    value={testUrl}
                    onChange={(e) => setTestUrl(e.target.value)}
                    placeholder="https://api.erp.example.com/v1/orders"
                  />
                </div>
                <Button variant="primary" icon={<GlobeLock size={13} />} onClick={() => void handleCheckUrl()}>
                  {isEn ? "Test Against Active Policy" : "校验是否放行"}
                </Button>
                {checkRes && (
                  <div
                    className="rounded-[10px] border p-3.5 flex flex-col gap-2"
                    style={{
                      borderColor: checkRes.allowed ? "var(--success)" : "var(--danger)",
                      background: "var(--bg-surface-muted)",
                    }}
                  >
                    <div className="flex items-center gap-2 font-semibold text-[13px]">
                      {checkRes.allowed ? (
                        <CheckCircle2 size={16} style={{ color: "var(--success)" }} />
                      ) : (
                        <XCircle size={16} style={{ color: "var(--danger)" }} />
                      )}
                      <span>{checkRes.allowed ? (isEn ? "ALLOWED" : "放行通过 (ALLOWED)") : isEn ? "BLOCKED" : "拦截拒绝 (BLOCKED)"}</span>
                      <Badge tone="neutral">{checkRes.mode}</Badge>
                    </div>
                    <div className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
                      {checkRes.reason}
                    </div>
                    {checkRes.matchedRule && (
                      <div className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                        matchedRule: {checkRes.matchedRule}
                      </div>
                    )}
                  </div>
                )}
              </CardBody>
            </Card>
          </div>
        )}
      </div>
    );
  }

  // ==================== 3. RESTRICTED VIEW ABAC SIMULATOR ====================
  const activeOTMeta = objectTypes.find((o) => o.apiName === selectedOT) || null;

  return (
    <div className="flex flex-col gap-4">
      <div className="flex items-end justify-between gap-4 flex-wrap">
        <div>
          <div className="flex items-center gap-2">
            <h1 className="text-[17px] font-bold m-0">{isEn ? "Restricted View ABAC Simulator" : "Restricted View 行级 ABAC 策略模拟调试器"}</h1>
            <Badge tone="blue">SQL WHERE Pushdown</Badge>
            <Badge tone="green">AND Tenant RLS · OpenFGA · Markings</Badge>
          </div>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
            {isEn
              ? "Simulate declarative ObjectType Restricted Views for any actor persona or custom attribute payload, and inspect the exact parameterized PostgreSQL WHERE predicate."
              : "模拟任意用户主体或自定义 ABAC 属性在目标对象类型上的行级可见性，实时查看编译后的参数化 PostgreSQL WHERE 下推谓词与放行/隐藏样本行。"}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            size="sm"
            onClick={() => {
              setSimActorId("alice");
              setSimGroups("sys_admin");
              setSimRoles("platform_admin");
              setSimAttrsJson("{}");
            }}
          >
            {isEn ? "Preset: Alice (Bypass)" : "预设：Alice（管理员 Bypass）"}
          </Button>
          <Button
            size="sm"
            onClick={() => {
              setSimActorId("plant_sz_operator");
              setSimGroups("PLANT-SZ");
              setSimRoles("operator");
              setSimAttrsJson('{"plantId": "PLANT-SZ"}');
            }}
          >
            {isEn ? "Preset: Regional Operator" : "预设：区域工厂运营（PLANT-SZ）"}
          </Button>
        </div>
      </div>

      <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 items-start">
        <Card className="lg:col-span-5">
          <CardHeader
            title={isEn ? "Simulation Inputs" : "模拟主体与策略配置"}
            subtitle={isEn ? `Active ontology: ${session.ontology}` : `当前本体：${session.ontology}`}
          />
          <CardBody className="p-4 flex flex-col gap-3">
            <div>
              <FieldLabel required>{isEn ? "Target ObjectType" : "目标对象类型"}</FieldLabel>
              <Select value={selectedOT} onChange={(e) => setSelectedOT(e.target.value)}>
                {objectTypes.map((o) => (
                  <option key={o.apiName} value={o.apiName}>
                    {o.apiName} {o.restrictedView?.rules?.length ? `(${o.restrictedView.rules.length} RV rules)` : "(no RV policy)"}
                  </option>
                ))}
              </Select>
            </div>

            {activeOTMeta?.restrictedView && (
              <div className="rounded-[8px] border p-2.5 text-[12px] flex flex-col gap-1" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="font-semibold flex items-center gap-1.5">
                  <ShieldCheck size={13} style={{ color: "var(--accent)" }} />
                  <span>{isEn ? "Declared Policy" : "本体已声明策略"} ({activeOTMeta.restrictedView.combine || "ALL"})</span>
                </div>
                {activeOTMeta.restrictedView.rules.map((r, i) => (
                  <div key={i} className="font-mono-num text-[11.5px] break-all">
                    • {r.expr}
                  </div>
                ))}
                {(activeOTMeta.restrictedView.bypassRoles || []).length > 0 && (
                  <div className="text-[11px] mt-1" style={{ color: "var(--text-muted)" }}>
                    bypassRoles: {activeOTMeta.restrictedView.bypassRoles!.join(", ")}
                  </div>
                )}
              </div>
            )}

            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <FieldLabel>actor.id</FieldLabel>
                <Input value={simActorId} onChange={(e) => setSimActorId(e.target.value)} />
              </div>
              <div>
                <FieldLabel>actor.department</FieldLabel>
                <Input value={simDept} onChange={(e) => setSimDept(e.target.value)} />
              </div>
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <FieldLabel>actor.groups (comma)</FieldLabel>
                <Input value={simGroups} onChange={(e) => setSimGroups(e.target.value)} />
              </div>
              <div>
                <FieldLabel>actor.roles (comma)</FieldLabel>
                <Input value={simRoles} onChange={(e) => setSimRoles(e.target.value)} />
              </div>
            </div>
            <div>
              <FieldLabel>actor.attributes (JSON)</FieldLabel>
              <Textarea rows={2} value={simAttrsJson} onChange={(e) => setSimAttrsJson(e.target.value)} />
            </div>
            <div>
              <FieldLabel>{isEn ? "Override Rule Expr (optional ad-hoc test)" : "临时自定义测试表达式（留空则使用本体声明规则）"}</FieldLabel>
              <Input
                value={customRuleExpr}
                onChange={(e) => setCustomRuleExpr(e.target.value)}
                placeholder="e.g. shortageRiskScore >= 50 AND priority == 'CRITICAL'"
              />
            </div>

            {simErr && <Callout tone="danger">{simErr}</Callout>}

            <Button variant="primary" icon={<Play size={13} />} disabled={simulating || !selectedOT} onClick={() => void handleSimulateRV()}>
              {simulating ? (isEn ? "Simulating..." : "编译并模拟中...") : isEn ? "Compile SQL & Simulate" : "执行模拟与 SQL 下推编译"}
            </Button>
          </CardBody>
        </Card>

        <Card className="lg:col-span-7">
          <CardHeader title={isEn ? "Compiled SQL Predicate & Row Impact" : "编译后的参数化 SQL 下推谓词与行级命中预览"} />
          <CardBody className="p-4 flex flex-col gap-3.5">
            {!simResult ? (
              <div className="py-12 text-center text-[13px]" style={{ color: "var(--text-muted)" }}>
                {isEn
                  ? "Configure an actor on the left and click 'Compile SQL & Simulate' to inspect the pushed-down SQL predicate and matching rows."
                  : "请在左侧选择对象类型与测试主体，点击“执行模拟与 SQL 下推编译”查看下推结果。"}
              </div>
            ) : (
              <>
                <div className="flex items-center gap-2 flex-wrap">
                  <Badge tone={simResult.bypassed ? "amber" : simResult.hasPolicy ? "blue" : "neutral"}>
                    {simResult.bypassed
                      ? `BYPASSED (${simResult.matchedBypassRole})`
                      : simResult.hasPolicy
                        ? `ENFORCED (${simResult.combine || "ALL"})`
                        : "NO POLICY"}
                  </Badge>
                  <Badge tone="neutral">{isEn ? `Evaluated: ${simResult.totalEvaluated}` : `评估样本：${simResult.totalEvaluated} 行`}</Badge>
                  <Badge tone="green">{isEn ? `Visible: ${simResult.visibleCount}` : `可见放行：${simResult.visibleCount} 行`}</Badge>
                  <Badge tone="red">{isEn ? `Hidden: ${simResult.hiddenCount}` : `行级屏蔽：${simResult.hiddenCount} 行`}</Badge>
                </div>

                <div className="rounded-[8px] border p-3 flex flex-col gap-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                  <div className="flex items-center gap-1.5 text-[12px] font-semibold">
                    <Code2 size={14} style={{ color: "var(--accent)" }} />
                    <span>{isEn ? "Parameterized PostgreSQL WHERE Pushdown" : "参数化 PostgreSQL WHERE 下推子句"}</span>
                  </div>
                  <pre className="m-0 text-[12px] font-mono-num whitespace-pre-wrap break-all">
                    WHERE {simResult.compiledSql}
                  </pre>
                  <div className="text-[11.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                    Args: {JSON.stringify(simResult.sqlArgs)}
                  </div>
                </div>

                <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                  <div className="rounded-[8px] border p-3" style={{ borderColor: "var(--border-subtle)" }}>
                    <div className="text-[12px] font-semibold mb-2 flex items-center gap-1.5" style={{ color: "var(--success)" }}>
                      <CheckCircle2 size={13} />
                      <span>{isEn ? `Visible Sample (${simResult.sampleVisible.length})` : `可见放行样本 (${simResult.sampleVisible.length})`}</span>
                    </div>
                    {simResult.sampleVisible.length === 0 ? (
                      <div className="text-[12px]" style={{ color: "var(--text-faint)" }}>—</div>
                    ) : (
                      <div className="flex flex-col gap-1.5 max-h-[220px] overflow-y-auto">
                        {simResult.sampleVisible.map((row) => (
                          <div key={row.pk} className="text-[12px] rounded px-2 py-1" style={{ background: "var(--bg-surface-muted)" }}>
                            <span className="font-mono-num font-semibold">{row.pk}</span>
                            {row.title && row.title !== row.pk ? ` · ${row.title}` : ""}
                          </div>
                        ))}
                      </div>
                    )}
                  </div>

                  <div className="rounded-[8px] border p-3" style={{ borderColor: "var(--border-subtle)" }}>
                    <div className="text-[12px] font-semibold mb-2 flex items-center gap-1.5" style={{ color: "var(--danger)" }}>
                      <ShieldAlert size={13} />
                      <span>{isEn ? `Hidden Sample (${simResult.sampleHidden.length})` : `策略屏蔽样本 (${simResult.sampleHidden.length})`}</span>
                    </div>
                    {simResult.sampleHidden.length === 0 ? (
                      <div className="text-[12px]" style={{ color: "var(--text-faint)" }}>—</div>
                    ) : (
                      <div className="flex flex-col gap-1.5 max-h-[220px] overflow-y-auto">
                        {simResult.sampleHidden.map((row) => (
                          <div key={row.pk} className="text-[12px] rounded px-2 py-1" style={{ background: "var(--bg-surface-muted)" }}>
                            <span className="font-mono-num font-semibold">{row.pk}</span>
                            {row.title && row.title !== row.pk ? ` · ${row.title}` : ""}
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                </div>
              </>
            )}
          </CardBody>
        </Card>
      </div>
    </div>
  );
}
