import { Check, Copy, KeyRound, Plus, RefreshCw, ShieldCheck, Trash2 } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { createSCIMToken, listSCIMTokens, revokeSCIMToken, type SessionConfig } from "../api";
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
  Spinner,
  Textarea,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { SCIMToken } from "../types";

interface ScimDirectorySyncPanelProps {
  session: SessionConfig;
  orgId?: string;
  onTokensChanged?: (activeCount: number) => void;
}

export function ScimDirectorySyncPanel({ session, orgId, onTokensChanged }: ScimDirectorySyncPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [loading, setLoading] = useState(true);
  const [endpoint, setEndpoint] = useState("");
  const [tokens, setTokens] = useState<SCIMToken[]>([]);
  const [error, setError] = useState("");

  const [createOpen, setCreateOpen] = useState(false);
  const [nameInput, setNameInput] = useState("");
  const [descInput, setDescInput] = useState("");
  const [expiresInput, setExpiresInput] = useState("365");
  const [creating, setCreating] = useState(false);

  const [issuedSecret, setIssuedSecret] = useState<string>("");
  const [issuedName, setIssuedName] = useState<string>("");
  const [copiedKey, setCopiedKey] = useState<string>("");
  const [revokingId, setRevokingId] = useState<string>("");

  const loadTokens = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await listSCIMTokens(session, orgId);
      setEndpoint(res.endpoint || `${window.location.origin}/iam/scim/v2`);
      const list = res.tokens ?? [];
      setTokens(list);
      onTokensChanged?.(list.filter((tk) => tk.status === "ACTIVE").length);
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, orgId, onTokensChanged, t]);

  useEffect(() => {
    void loadTokens();
  }, [loadTokens]);

  const copyText = async (key: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      toast(t("scimDirectory.copiedToast"), { tone: "success" });
      window.setTimeout(() => setCopiedKey((prev) => (prev === key ? "" : prev)), 1800);
    } catch {
      toast(text, { tone: "info" });
    }
  };

  const handleCreate = async () => {
    if (!nameInput.trim()) return;
    setCreating(true);
    try {
      const days = Number(expiresInput);
      const res = await createSCIMToken(session, {
        orgId,
        name: nameInput.trim(),
        description: descInput.trim() || undefined,
        expiresInDays: Number.isFinite(days) && days > 0 ? Math.floor(days) : undefined,
      });
      setCreateOpen(false);
      setNameInput("");
      setDescInput("");
      setIssuedSecret(res.secret);
      setIssuedName(res.token.name);
      toast(t("scimDirectory.toastCreated"), { tone: "success" });
      await loadTokens();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setCreating(false);
    }
  };

  const handleRevoke = async (tok: SCIMToken) => {
    setRevokingId(tok.id);
    try {
      await revokeSCIMToken(session, tok.id, tok.orgId);
      toast(t("scimDirectory.toastRevoked"), { tone: "warning" });
      await loadTokens();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setRevokingId("");
    }
  };

  return (
    <div className="flex flex-col gap-4" data-testid="iam-scim-panel">
      <div className="flex items-end justify-between gap-4 flex-wrap">
        <div>
          <h1 className="text-[17px] font-bold m-0">{t("scimDirectory.title")}</h1>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
            {t("scimDirectory.subtitle")}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />} onClick={() => void loadTokens()}>
            {t("common.refresh")}
          </Button>
          <Button variant="primary" icon={<Plus size={13} />} onClick={() => setCreateOpen(true)} data-testid="btn-open-issue-scim">
            {t("scimDirectory.btnIssueToken")}
          </Button>
        </div>
      </div>

      {error && <Callout tone="danger">{error}</Callout>}

      {/* One-time Secret Banner after Creation */}
      {issuedSecret && (
        <div data-testid="scim-secret-banner">
          <Callout tone="warning" title={t("scimDirectory.secretBannerTitle")}>
            <div className="flex flex-col gap-2 mt-1">
              <p className="text-[12px] m-0">{t("scimDirectory.secretBannerDesc")}</p>
              <div className="flex items-center gap-2 flex-wrap">
                <code
                  className="px-2.5 py-1.5 rounded text-[12px] font-mono break-all flex-1"
                  style={{ background: "var(--bg-surface)", border: "1px solid var(--border-subtle)" }}
                  data-testid="scim-issued-secret"
                >
                  {issuedSecret}
                </code>
                <Button
                  size="sm"
                  variant="primary"
                  icon={copiedKey === "secret" ? <Check size={12} /> : <Copy size={12} />}
                  onClick={() => void copyText("secret", issuedSecret)}
                >
                  {t("scimDirectory.btnCopy")}
                </Button>
                <Button
                  size="sm"
                  onClick={() => {
                    setIssuedSecret("");
                    setIssuedName("");
                  }}
                >
                  {t("scimDirectory.btnCloseSecret")} ({issuedName})
                </Button>
              </div>
            </div>
          </Callout>
        </div>
      )}

      {/* Protocol Endpoint & Integration Guide */}
      <Card>
        <CardHeader
          title={
            <span className="flex items-center gap-1.5">
              <ShieldCheck size={14} style={{ color: "var(--accent)" }} />
              {t("scimDirectory.guideTitle")}
            </span>
          }
        />
        <CardBody className="grid grid-cols-1 lg:grid-cols-2 gap-3 text-[12px]">
          <div className="flex flex-col gap-1">
            <span className="text-[11px] font-semibold" style={{ color: "var(--text-muted)" }}>
              {t("scimDirectory.baseUrlLabel")}
            </span>
            <div className="flex items-center gap-2">
              <code
                className="px-2 py-1 rounded font-mono text-[11.5px] truncate flex-1"
                style={{ background: "var(--bg-subtle)", border: "1px solid var(--border-subtle)" }}
                data-testid="scim-endpoint-url"
              >
                {endpoint || "/scim/v2"}
              </code>
              <Button
                size="xs"
                icon={copiedKey === "endpoint" ? <Check size={11} /> : <Copy size={11} />}
                onClick={() => void copyText("endpoint", endpoint || "/scim/v2")}
              >
                {t("scimDirectory.btnCopy")}
              </Button>
            </div>
          </div>

          <div className="flex flex-col gap-1">
            <span className="text-[11px] font-semibold" style={{ color: "var(--text-muted)" }}>
              {t("scimDirectory.discoveryLabel")}
            </span>
            <code
              className="px-2 py-1 rounded font-mono text-[11.5px] break-all"
              style={{ background: "var(--bg-subtle)", border: "1px solid var(--border-subtle)" }}
            >
              /scim/v2/ServiceProviderConfig · /Schemas · /ResourceTypes · /Users · /Groups
            </code>
          </div>

          <div className="flex flex-col gap-0.5">
            <span className="text-[11px] font-semibold" style={{ color: "var(--text-muted)" }}>
              {t("scimDirectory.authSchemeLabel")}
            </span>
            <span>{t("scimDirectory.authSchemeValue")}</span>
          </div>

          <div className="flex flex-col gap-0.5">
            <span className="text-[11px] font-semibold" style={{ color: "var(--text-muted)" }}>
              {t("scimDirectory.capabilitiesLabel")}
            </span>
            <span>{t("scimDirectory.capabilitiesValue")}</span>
          </div>
        </CardBody>
      </Card>

      {/* Token Ledger Table */}
      <Card className="overflow-hidden">
        <CardHeader
          title={
            <span className="flex items-center gap-1.5">
              <KeyRound size={14} style={{ color: "var(--accent)" }} />
              {t("scimDirectory.tokensCardTitle", { count: tokens.length })}
            </span>
          }
          subtitle={t("scimDirectory.tokensCardSubtitle")}
        />
        <CardBody className="p-0 overflow-x-auto">
          {loading && tokens.length === 0 ? (
            <div className="py-10 text-center">
              <Spinner />
            </div>
          ) : tokens.length === 0 ? (
            <div className="p-6">
              <EmptyState title={t("scimDirectory.emptyTitle")} description={t("scimDirectory.emptyDesc")} />
            </div>
          ) : (
            <table className="w-full text-left border-collapse text-[12px]" data-testid="scim-tokens-table">
              <thead>
                <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                  <th className="py-2 px-3">{t("scimDirectory.colName")}</th>
                  <th className="py-2 px-3">{t("scimDirectory.colPrefix")}</th>
                  <th className="py-2 px-3">{t("scimDirectory.colStatus")}</th>
                  <th className="py-2 px-3">{t("scimDirectory.colLastUsed")}</th>
                  <th className="py-2 px-3">{t("scimDirectory.colExpires")}</th>
                  <th className="py-2 px-3">{t("scimDirectory.colCreated")}</th>
                  <th className="py-2 px-3 text-right">{t("scimDirectory.colActions")}</th>
                </tr>
              </thead>
              <tbody>
                {tokens.map((tok) => (
                  <tr key={tok.id} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                    <td className="py-2 px-3">
                      <div className="font-medium">{tok.name}</div>
                      {tok.description && (
                        <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                          {tok.description}
                        </div>
                      )}
                    </td>
                    <td className="py-2 px-3 font-mono text-[11.5px]">{tok.tokenPrefix}…</td>
                    <td className="py-2 px-3">
                      <Badge tone={tok.status === "ACTIVE" ? "green" : "red"}>
                        {tok.status === "ACTIVE" ? t("scimDirectory.statusActive") : t("scimDirectory.statusRevoked")}
                      </Badge>
                    </td>
                    <td className="py-2 px-3 font-mono text-[11px] whitespace-nowrap">
                      {tok.lastUsedAt ? new Date(tok.lastUsedAt).toLocaleString() : t("scimDirectory.neverUsed")}
                    </td>
                    <td className="py-2 px-3 font-mono text-[11px] whitespace-nowrap">
                      {tok.expiresAt ? new Date(tok.expiresAt).toLocaleDateString() : t("scimDirectory.neverExpires")}
                    </td>
                    <td className="py-2 px-3 text-[11.5px]">
                      <span className="font-mono">{tok.createdBy || "-"}</span>
                      <div className="font-mono text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                        {new Date(tok.createdAt).toLocaleString()}
                      </div>
                    </td>
                    <td className="py-2 px-3 text-right">
                      {tok.status === "ACTIVE" && (
                        <Button
                          size="xs"
                          variant="danger"
                          icon={<Trash2 size={11} />}
                          loading={revokingId === tok.id}
                          onClick={() => void handleRevoke(tok)}
                          data-testid={`btn-revoke-scim-${tok.id}`}
                        >
                          {t("scimDirectory.btnRevoke")}
                        </Button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </CardBody>
      </Card>

      {/* Issue Token Modal */}
      <Modal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        title={t("scimDirectory.modalTitle")}
        footer={
          <div className="flex justify-end gap-2">
            <Button onClick={() => setCreateOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              loading={creating}
              disabled={!nameInput.trim()}
              onClick={() => void handleCreate()}
              data-testid="btn-confirm-issue-scim"
            >
              {t("scimDirectory.btnConfirmIssue")}
            </Button>
          </div>
        }
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel required>{t("scimDirectory.nameLabel")}</FieldLabel>
            <Input
              className="w-full"
              value={nameInput}
              onChange={(e) => setNameInput(e.target.value)}
              placeholder={t("scimDirectory.namePlaceholder")}
              data-testid="input-scim-token-name"
            />
          </div>
          <div>
            <FieldLabel>{t("scimDirectory.descLabel")}</FieldLabel>
            <Textarea
              rows={2}
              className="w-full"
              value={descInput}
              onChange={(e) => setDescInput(e.target.value)}
              placeholder={t("scimDirectory.descPlaceholder")}
            />
          </div>
          <div>
            <FieldLabel>{t("scimDirectory.expiresLabel")}</FieldLabel>
            <Input
              className="w-full font-mono"
              type="number"
              min={0}
              value={expiresInput}
              onChange={(e) => setExpiresInput(e.target.value)}
            />
          </div>
        </div>
      </Modal>
    </div>
  );
}
