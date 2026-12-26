import { CheckCircle2, HelpCircle, ShieldAlert } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { explainObjectSecurity, type SessionConfig } from "../api";
import { Badge, Button, Callout, Modal, Spinner } from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { SecurityExplainAction } from "../types";

export interface ActionWhyDisabledPopoverProps {
  session: SessionConfig;
  objectType: string;
  pk: string;
  actionType: string;
}

export function ActionWhyDisabledPopover({
  session,
  objectType,
  pk,
  actionType,
}: ActionWhyDisabledPopoverProps) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [diag, setDiag] = useState<SecurityExplainAction | null>(null);

  const handleOpen = async () => {
    setOpen(true);
    setLoading(true);
    setError("");
    setDiag(null);
    try {
      const res = await explainObjectSecurity(session, { objectType, pk, actionType });
      setDiag(res.actions?.[0] ?? null);
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  };

  return (
    <>
      <Button
        size="xs"
        icon={<HelpCircle size={11} />}
        onClick={() => void handleOpen()}
        data-testid={`btn-why-disabled-${actionType}`}
      >
        {t("securityGovernance.debuggerWhyDisabledBtn")}
      </Button>

      <Modal
        open={open}
        onClose={() => setOpen(false)}
        title={
          <span className="inline-flex items-center gap-2">
            <ShieldAlert size={15} />
            {t("securityGovernance.debuggerWhyDisabledTitle")} · {actionType}
          </span>
        }
        subtitle={`${objectType}/${pk}`}
        footer={
          <div className="flex justify-end">
            <Button size="sm" onClick={() => setOpen(false)}>
              {t("common.close")}
            </Button>
          </div>
        }
      >
        <div className="flex flex-col gap-3" data-testid="action-why-disabled-modal">
          {loading ? (
            <div className="py-6 flex justify-center">
              <Spinner />
            </div>
          ) : error ? (
            <Callout tone="danger">{error}</Callout>
          ) : diag ? (
            <>
              <div className="flex items-center gap-1.5 flex-wrap">
                <Badge tone={diag.allowed ? "green" : "red"}>
                  {diag.allowed ? (
                    <>
                      <CheckCircle2 size={11} /> {t("securityGovernance.debuggerStatusAllow")}
                    </>
                  ) : (
                    <>
                      <ShieldAlert size={11} /> {t("securityGovernance.debuggerStatusDeny")}
                    </>
                  )}
                </Badge>
                <Badge tone={diag.permissionOk ? "green" : "red"}>
                  {t("securityGovernance.debuggerCheckPerm")}
                </Badge>
                <Badge tone={diag.writePolicyOk ? "green" : "red"}>
                  {t("securityGovernance.debuggerCheckWritePolicy")}
                </Badge>
                <Badge tone={diag.stateMachineOk ? "green" : "red"}>
                  {t("securityGovernance.debuggerCheckStateMachine")}
                </Badge>
                <Badge tone={diag.cipherEncryptOk ? "green" : "red"}>
                  {t("securityGovernance.debuggerCheckCipher")}
                </Badge>
              </div>

              {diag.allowed ? (
                <Callout tone="success">{t("securityGovernance.debuggerWhyDisabledAllowed")}</Callout>
              ) : (
                <div
                  className="rounded-lg border p-3 flex flex-col gap-2 text-[12px]"
                  style={{
                    background: "var(--bg-surface-muted)",
                    borderColor: "var(--border-subtle)",
                    color: "var(--text-secondary)",
                  }}
                >
                  <div className="font-medium" style={{ color: "var(--text-primary)" }}>
                    {t("securityGovernance.debuggerWhyDisabledDenied")}
                  </div>
                  <ul className="list-disc pl-4 space-y-1">
                    {(diag.reasons ?? []).map((r, idx) => (
                      <li key={idx}>{r}</li>
                    ))}
                  </ul>
                  {diag.remediation && (
                    <div
                      className="rounded px-2.5 py-1.5 border text-[11.5px]"
                      style={{
                        background: "var(--bg-surface)",
                        borderColor: "var(--border-subtle)",
                        color: "var(--accent-text)",
                      }}
                    >
                      <strong>{t("securityGovernance.debuggerRemediationLabel")}:</strong> {diag.remediation}
                    </div>
                  )}
                </div>
              )}
            </>
          ) : null}
        </div>
      </Modal>
    </>
  );
}
