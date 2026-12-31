import { CheckCircle2, HelpCircle, ShieldAlert, ShieldCheck, XCircle } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { explainObjectSecurity, listIAMUsersBrief, type SessionConfig } from "../api";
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
  Select,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  CompiledOntology,
  OntologySummary,
  SecurityExplainLayer,
  SecurityExplainResult,
} from "../types";

interface SecurityAccessDebuggerPanelProps {
  session: SessionConfig;
  ontology: CompiledOntology | null;
  ontologies: OntologySummary[];
}

function layerStatusTone(status: string): BadgeTone {
  switch (status) {
    case "ALLOW":
      return "green";
    case "DENY":
      return "red";
    case "PARTIAL":
      return "amber";
    default:
      return "neutral";
  }
}

function propStatusTone(status: string): BadgeTone {
  switch (status) {
    case "READABLE":
      return "green";
    case "MASKED_CIPHER":
      return "blue";
    case "MASKED_ABAC":
      return "amber";
    case "REDACTED_SENSITIVITY":
    case "REDACTED_MARKINGS":
    case "REDACTED_PURPOSE":
      return "amber";
    default:
      return "neutral";
  }
}

export function SecurityAccessDebuggerPanel({
  session,
  ontology,
  ontologies,
}: SecurityAccessDebuggerPanelProps) {
  const { t } = useTranslation();

  const [users, setUsers] = useState<Array<{ id: string; username: string; displayName?: string }>>([]);
  const [targetOnt, setTargetOnt] = useState(session.ontology || ontologies[0]?.apiName || "mro");
  const [userId, setUserId] = useState("");
  const [objectType, setObjectType] = useState(() => {
    const names = Object.keys(ontology?.objectTypes ?? {});
    return names[0] || "WorkOrder";
  });
  const [pk, setPk] = useState("");
  const [actionType, setActionType] = useState("");
  const [purposeCode, setPurposeCode] = useState(session.purpose || "");
  const [running, setRunning] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<SecurityExplainResult | null>(null);

  useEffect(() => {
    let active = true;
    listIAMUsersBrief(session)
      .then((list) => {
        if (active) setUsers(list);
      })
      .catch(() => undefined);
    return () => {
      active = false;
    };
  }, [session.token, session.ontology]);

  useEffect(() => {
    if (ontology && ontology.apiName === targetOnt) {
      const names = Object.keys(ontology.objectTypes ?? {});
      if (names.length > 0 && !names.includes(objectType)) {
        setObjectType(names[0]);
      }
    }
  }, [ontology, targetOnt, objectType]);

  const layerTitle = (layer: SecurityExplainLayer): string => {
    switch (layer.layer) {
      case "L1_TENANT_ORG":
        return t("securityGovernance.debuggerLayerL1");
      case "L2_COMPASS_SPACE":
        return t("securityGovernance.debuggerLayerL2");
      case "L3_OPENFGA_RELATION":
        return t("securityGovernance.debuggerLayerL3");
      case "L4_RESTRICTED_VIEW":
        return t("securityGovernance.debuggerLayerL4");
      case "L5_CBAC_MARKINGS":
        return t("securityGovernance.debuggerLayerL5");
      case "L6_PROPERTY_ACCESS_AND_CIPHER":
        return t("securityGovernance.debuggerLayerL6");
      case "L7_KINETIC_ACTION_ELIGIBILITY":
        return t("securityGovernance.debuggerLayerL7");
      case "L8_CELL_MASKING":
        return t("securityGovernance.debuggerLayerL8");
      case "L9_PURPOSE_BINDING":
        return t("securityGovernance.debuggerLayerL9");
      default:
        return layer.name || layer.layer;
    }
  };

  const layerStatusLabel = (status: string): string => {
    switch (status) {
      case "ALLOW":
        return t("securityGovernance.debuggerStatusAllow");
      case "DENY":
        return t("securityGovernance.debuggerStatusDeny");
      case "PARTIAL":
        return t("securityGovernance.debuggerStatusPartial");
      default:
        return t("securityGovernance.debuggerStatusNA");
    }
  };

  const propStatusLabel = (status: string): string => {
    switch (status) {
      case "READABLE":
        return t("securityGovernance.debuggerPropReadable");
      case "MASKED_CIPHER":
        return t("securityGovernance.debuggerPropCipher");
      case "MASKED_ABAC":
        return t("securityGovernance.debuggerPropMaskedAbac");
      case "REDACTED_SENSITIVITY":
        return t("securityGovernance.debuggerPropRedactedSens");
      case "REDACTED_MARKINGS":
        return t("securityGovernance.debuggerPropRedactedMark");
      case "REDACTED_PURPOSE":
        return t("securityGovernance.debuggerPropRedactedPurpose");
      default:
        return status;
    }
  };

  const handleExplain = async () => {
    if (!objectType.trim() || !pk.trim()) return;
    setRunning(true);
    setError("");
    try {
      const res = await explainObjectSecurity(
        session,
        {
          userId: userId.trim() || undefined,
          objectType: objectType.trim(),
          pk: pk.trim(),
          actionType: actionType.trim() || undefined,
          purpose: purposeCode.trim() || undefined,
        },
        targetOnt.trim() || session.ontology,
      );
      setResult(res);
    } catch (e) {
      setResult(null);
      setError(translateApiError(e, t));
    } finally {
      setRunning(false);
    }
  };

  const otOptions =
    ontology && ontology.apiName === targetOnt
      ? Object.keys(ontology.objectTypes ?? {}).sort()
      : [];
  const actionOptions =
    ontology && ontology.apiName === targetOnt
      ? Object.keys(ontology.actionTypes ?? {}).sort()
      : [];

  return (
    <div className="flex flex-col gap-4" data-testid="security-access-debugger-panel">
      <Card>
        <CardHeader
          title={
            <div className="flex items-center gap-2 flex-wrap">
              <ShieldCheck size={15} />
              <span>{t("securityGovernance.debuggerTitle")}</span>
              <Badge tone="blue">{t("securityGovernance.debuggerZeroSideEffect")}</Badge>
            </div>
          }
          subtitle={t("securityGovernance.debuggerSubtitle")}
        />
        <CardBody className="flex flex-col gap-4">
          <div className="grid grid-cols-1 md:grid-cols-6 gap-3 items-end">
            <div>
              <FieldLabel required>{t("securityGovernance.debuggerFieldOntology")}</FieldLabel>
              {ontologies.length > 0 ? (
                <Select
                  className="w-full"
                  value={targetOnt}
                  onChange={(e) => setTargetOnt(e.target.value)}
                  data-testid="debugger-select-ontology"
                >
                  {ontologies.map((o) => (
                    <option key={o.apiName} value={o.apiName}>
                      {o.apiName}
                    </option>
                  ))}
                </Select>
              ) : (
                <Input
                  className="w-full"
                  value={targetOnt}
                  onChange={(e) => setTargetOnt(e.target.value)}
                  data-testid="debugger-input-ontology"
                />
              )}
            </div>

            <div>
              <FieldLabel>{t("securityGovernance.debuggerFieldUser")}</FieldLabel>
              {users.length > 0 ? (
                <Select
                  className="w-full"
                  value={userId}
                  onChange={(e) => setUserId(e.target.value)}
                  data-testid="debugger-select-user"
                >
                  <option value="">{session.actor || "self"}</option>
                  {users.map((u) => (
                    <option key={u.id} value={u.username || u.id}>
                      {u.username} {u.displayName ? `(${u.displayName})` : ""}
                    </option>
                  ))}
                </Select>
              ) : (
                <Input
                  className="w-full"
                  value={userId}
                  onChange={(e) => setUserId(e.target.value)}
                  placeholder="bob"
                  data-testid="debugger-input-user"
                />
              )}
            </div>

            <div>
              <FieldLabel required>{t("securityGovernance.debuggerFieldObjectType")}</FieldLabel>
              {otOptions.length > 0 ? (
                <Select
                  className="w-full"
                  value={objectType}
                  onChange={(e) => setObjectType(e.target.value)}
                  data-testid="debugger-select-object-type"
                >
                  {otOptions.map((n) => (
                    <option key={n} value={n}>
                      {n}
                    </option>
                  ))}
                </Select>
              ) : (
                <Input
                  className="w-full"
                  value={objectType}
                  onChange={(e) => setObjectType(e.target.value)}
                  placeholder="WorkOrder"
                  data-testid="debugger-input-object-type"
                />
              )}
            </div>

            <div>
              <FieldLabel required>{t("securityGovernance.debuggerFieldPk")}</FieldLabel>
              <Input
                className="w-full"
                value={pk}
                onChange={(e) => setPk(e.target.value)}
                placeholder="WO-1001"
                data-testid="debugger-input-pk"
              />
            </div>

            <div>
              <FieldLabel>{t("securityGovernance.debuggerFieldAction")}</FieldLabel>
              {actionOptions.length > 0 ? (
                <Select
                  className="w-full"
                  value={actionType}
                  onChange={(e) => setActionType(e.target.value)}
                  data-testid="debugger-select-action"
                >
                  <option value="">{t("securityGovernance.debuggerAllActions")}</option>
                  {actionOptions.map((a) => (
                    <option key={a} value={a}>
                      {a}
                    </option>
                  ))}
                </Select>
              ) : (
                <Input
                  className="w-full"
                  value={actionType}
                  onChange={(e) => setActionType(e.target.value)}
                  placeholder="closeWorkOrder"
                  data-testid="debugger-input-action"
                />
              )}
            </div>

            <div>
              <FieldLabel>{t("securityGovernance.debuggerFieldPurpose")}</FieldLabel>
              <Input
                className="w-full font-mono"
                value={purposeCode}
                onChange={(e) => setPurposeCode(e.target.value)}
                placeholder={t("securityGovernance.debuggerPurposePlaceholder")}
                data-testid="debugger-input-purpose"
              />
            </div>
          </div>

          <div className="flex justify-end">
            <Button
              variant="primary"
              loading={running}
              disabled={!objectType.trim() || !pk.trim()}
              icon={<ShieldCheck size={13} />}
              onClick={() => void handleExplain()}
              data-testid="btn-run-security-explain"
            >
              {t("securityGovernance.debuggerBtnRun")}
            </Button>
          </div>

          {error && <Callout tone="danger">{error}</Callout>}
        </CardBody>
      </Card>

      {result && (
        <>
          {/* Summary Banner */}
          <div
            className="rounded-xl border p-3.5 flex items-center justify-between flex-wrap gap-3"
            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            data-testid="debugger-result-summary"
          >
            <div className="flex items-center gap-2 flex-wrap">
              <Badge tone={result.visible ? "green" : "red"} data-testid="debugger-visible-badge">
                {result.visible ? (
                  <>
                    <CheckCircle2 size={11} /> {t("securityGovernance.debuggerVisibleAllow")}
                  </>
                ) : (
                  <>
                    <XCircle size={11} /> {t("securityGovernance.debuggerVisibleDeny")}
                  </>
                )}
              </Badge>
              <Badge tone="blue">
                {result.mode === "ADMIN_TRACE"
                  ? t("securityGovernance.debuggerModeAdmin")
                  : t("securityGovernance.debuggerModeSelf")}
              </Badge>
              <span className="font-mono text-[12px]" style={{ color: "var(--text-primary)" }}>
                {result.subjectUserId} → {result.objectType}/{result.pk}
              </span>
            </div>
            <div className="flex items-center gap-1.5 flex-wrap text-[11px]">
              {result.subjectClearance && <Badge tone="neutral">{result.subjectClearance}</Badge>}
              {(result.subjectMarkings ?? []).map((m) => (
                <Badge key={m} tone="amber">
                  {m}
                </Badge>
              ))}
            </div>
          </div>

          {/* 7-Layer Trace Cards */}
          <Card>
            <CardHeader title={t("securityGovernance.debuggerLayersTitle")} />
            <CardBody className="flex flex-col gap-2.5">
              {result.layers.map((layer) => (
                <div
                  key={layer.layer}
                  className="rounded-lg border p-3 flex flex-col gap-1.5"
                  style={{
                    background: "var(--bg-surface-muted)",
                    borderColor:
                      layer.status === "DENY"
                        ? "var(--danger, #ef4444)"
                        : layer.status === "ALLOW"
                          ? "var(--border-subtle)"
                          : "var(--border-subtle)",
                  }}
                  data-testid={`debugger-layer-${layer.layer}`}
                >
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div className="flex items-center gap-2">
                      {layer.status === "ALLOW" ? (
                        <CheckCircle2 size={14} style={{ color: "#22c55e" }} />
                      ) : layer.status === "DENY" ? (
                        <ShieldAlert size={14} style={{ color: "#ef4444" }} />
                      ) : (
                        <HelpCircle size={14} style={{ color: "var(--text-muted)" }} />
                      )}
                      <span className="text-[13px] font-semibold" style={{ color: "var(--text-primary)" }}>
                        {layerTitle(layer)}
                      </span>
                    </div>
                    <Badge tone={layerStatusTone(layer.status)}>{layerStatusLabel(layer.status)}</Badge>
                  </div>
                  <div className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
                    {layer.summary}
                  </div>
                  {layer.remediation && (
                    <div
                      className="text-[11.5px] rounded px-2.5 py-1.5 border"
                      style={{
                        background: "var(--bg-surface)",
                        borderColor: "var(--border-subtle)",
                        color: "var(--accent-text)",
                      }}
                    >
                      <strong>{t("securityGovernance.debuggerRemediationLabel")}:</strong> {layer.remediation}
                    </div>
                  )}
                </div>
              ))}
            </CardBody>
          </Card>

          {/* Property Readability & Cipher Matrix */}
          <Card>
            <CardHeader
              title={t("securityGovernance.debuggerPropertiesTitle", {
                count: result.properties.length,
              })}
            />
            <CardBody className="p-0 overflow-x-auto">
              <table className="w-full text-left border-collapse text-[12px]">
                <thead>
                  <tr
                    className="border-b"
                    style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
                  >
                    <th className="py-2 px-3">{t("securityGovernance.debuggerColProperty")}</th>
                    <th className="py-2 px-3">{t("securityGovernance.debuggerColPropStatus")}</th>
                    <th className="py-2 px-3">{t("securityGovernance.debuggerColPropDetail")}</th>
                  </tr>
                </thead>
                <tbody>
                  {result.properties.map((p) => (
                    <tr
                      key={p.property}
                      className="border-b"
                      style={{ borderColor: "var(--border-subtle)" }}
                      data-testid={`debugger-prop-${p.property}`}
                    >
                      <td className="py-2 px-3 font-mono text-[11.5px]">{p.property}</td>
                      <td className="py-2 px-3">
                        <Badge tone={propStatusTone(p.status)}>{propStatusLabel(p.status)}</Badge>
                      </td>
                      <td className="py-2 px-3 text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                        <div className="flex items-center gap-1.5 flex-wrap">
                          {p.cipherChannel && (
                            <Badge tone="blue" mono>
                              {p.cipherChannel}
                            </Badge>
                          )}
                          {p.cipherChannel && (
                            <Badge tone={p.canDecrypt ? "green" : "amber"}>
                              {t("securityGovernance.cipherPermDecrypt")}: {p.canDecrypt ? "✓" : "✗"}
                            </Badge>
                          )}
                          {p.maskMode && (
                            <Badge tone="amber" mono data-testid={`debugger-mask-mode-${p.property}`}>
                              {t("securityGovernance.debuggerMaskModeLabel")}: {p.maskMode}
                            </Badge>
                          )}
                          {p.maskedByPolicy && (
                            <Badge tone="neutral" mono>
                              {p.maskedByPolicy}
                            </Badge>
                          )}
                          {p.maskBypassedBy && (
                            <Badge tone="green" mono>
                              {t("securityGovernance.debuggerMaskBypassLabel")}: {p.maskBypassedBy}
                            </Badge>
                          )}
                          {p.reason && <span>{p.reason}</span>}
                        </div>
                        {p.remediation && (
                          <div className="text-[11px] mt-0.5" style={{ color: "var(--accent-text)" }}>
                            {p.remediation}
                          </div>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </CardBody>
          </Card>

          {/* Action Eligibility Table */}
          <Card>
            <CardHeader
              title={t("securityGovernance.debuggerActionsTitle", {
                count: result.actions.length,
              })}
            />
            <CardBody className="p-0 overflow-x-auto">
              {result.actions.length === 0 ? (
                <div className="p-5">
                  <EmptyState title={t("securityGovernance.debuggerNoActions")} />
                </div>
              ) : (
                <table className="w-full text-left border-collapse text-[12px]">
                  <thead>
                    <tr
                      className="border-b"
                      style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
                    >
                      <th className="py-2 px-3">{t("securityGovernance.debuggerColAction")}</th>
                      <th className="py-2 px-3">{t("securityGovernance.debuggerColChecks")}</th>
                      <th className="py-2 px-3">{t("securityGovernance.debuggerColReason")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {result.actions.map((a) => (
                      <tr
                        key={a.actionType}
                        className="border-b"
                        style={{ borderColor: "var(--border-subtle)" }}
                        data-testid={`debugger-action-${a.actionType}`}
                      >
                        <td className="py-2.5 px-3 font-mono text-[11.5px]">
                          <div className="flex items-center gap-1.5">
                            <Badge tone={a.allowed ? "green" : "red"}>
                              {a.allowed
                                ? t("securityGovernance.debuggerStatusAllow")
                                : t("securityGovernance.debuggerStatusDeny")}
                            </Badge>
                            <span>{a.actionType}</span>
                          </div>
                        </td>
                        <td className="py-2.5 px-3">
                          <div className="flex items-center gap-1 flex-wrap">
                            <Badge tone={a.permissionOk ? "green" : "red"}>
                              {t("securityGovernance.debuggerCheckPerm")}
                            </Badge>
                            <Badge tone={a.writePolicyOk ? "green" : "red"}>
                              {t("securityGovernance.debuggerCheckWritePolicy")}
                            </Badge>
                            <Badge tone={a.stateMachineOk ? "green" : "red"}>
                              {t("securityGovernance.debuggerCheckStateMachine")}
                            </Badge>
                            <Badge tone={a.cipherEncryptOk ? "green" : "red"}>
                              {t("securityGovernance.debuggerCheckCipher")}
                            </Badge>
                          </div>
                        </td>
                        <td className="py-2.5 px-3 text-[11.5px]">
                          {(a.reasons ?? []).length > 0 && (
                            <div style={{ color: "var(--text-secondary)" }}>
                              {(a.reasons ?? []).join("；")}
                            </div>
                          )}
                          {a.remediation && (
                            <div className="text-[11px] mt-0.5" style={{ color: "var(--accent-text)" }}>
                              {a.remediation}
                            </div>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </CardBody>
          </Card>
        </>
      )}
    </div>
  );
}
