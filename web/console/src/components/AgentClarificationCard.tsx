import { AlertCircle, CheckCircle2, HelpCircle, Send } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { ApiError } from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, FieldLabel, Input, Select, Switch } from "../design-system";
import type { ClarificationField, PendingClarification } from "../types";

export interface AgentClarificationCardProps {
  clarification: PendingClarification;
  busy?: boolean;
  onSubmit: (clarificationId: string, answers: Record<string, unknown>) => Promise<void>;
}

function initialValues(fields: ClarificationField[]): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const f of fields) {
    if (f.default !== undefined && f.default !== null) {
      out[f.name] = f.default;
    } else if (f.type === "boolean") {
      out[f.name] = false;
    } else if (f.type === "enum" && f.enum && f.enum.length > 0) {
      out[f.name] = "";
    } else if (f.type === "objectRef" && f.options && f.options.length > 0) {
      out[f.name] = "";
    } else {
      out[f.name] = "";
    }
  }
  return out;
}

function coerceFieldValue(f: ClarificationField, raw: unknown): unknown {
  if (f.type === "boolean") return Boolean(raw);
  const str = raw == null ? "" : String(raw).trim();
  if (str === "") return "";
  if (f.type === "integer") {
    const n = Number(str);
    return Number.isFinite(n) ? Math.trunc(n) : str;
  }
  if (f.type === "number") {
    const n = Number(str);
    return Number.isFinite(n) ? n : str;
  }
  return str;
}

export function AgentClarificationCard({ clarification, busy = false, onSubmit }: AgentClarificationCardProps) {
  const { t } = useTranslation();
  const [values, setValues] = useState<Record<string, unknown>>(() => initialValues(clarification.fields ?? []));
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  const [submitErr, setSubmitErr] = useState<string>("");
  const [submitting, setSubmitting] = useState<boolean>(false);

  useEffect(() => {
    setValues(initialValues(clarification.fields ?? []));
    setFieldErrors({});
    setSubmitErr("");
  }, [clarification.clarificationId, clarification.fields]);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const errs: Record<string, string> = {};
    const payload: Record<string, unknown> = {};
    for (const f of clarification.fields ?? []) {
      const coerced = coerceFieldValue(f, values[f.name]);
      if (f.required && (coerced === "" || coerced === null || coerced === undefined)) {
        errs[f.name] = t("aipSubgraphMatrix.clarificationRequired");
      } else if (coerced !== "") {
        payload[f.name] = coerced;
      }
    }
    if (Object.keys(errs).length > 0) {
      setFieldErrors(errs);
      return;
    }
    setFieldErrors({});
    setSubmitErr("");
    setSubmitting(true);
    try {
      await onSubmit(clarification.clarificationId, payload);
    } catch (err) {
      if (err instanceof ApiError && err.details && typeof err.details.fieldErrors === "object" && err.details.fieldErrors) {
        const nextErrs: Record<string, string> = {};
        for (const [k, v] of Object.entries(err.details.fieldErrors as Record<string, unknown>)) {
          nextErrs[k] = String(v);
        }
        setFieldErrors(nextErrs);
      }
      setSubmitErr(err instanceof Error ? err.message : String(err));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Card
      data-testid="agent-clarification-card"
      style={{
        border: "1px solid var(--warning-border, var(--border-strong))",
        background: "var(--bg-surface-muted)",
      }}
    >
      <CardHeader
        title={
          <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
            <HelpCircle size={15} style={{ color: "var(--warning-text, var(--accent))" }} />
            <span>{t("aipSubgraphMatrix.clarificationTitle")}</span>
            <Badge tone="amber">WAITING_CLARIFICATION</Badge>
            {clarification.targetActionType && <Badge tone="blue">{clarification.targetActionType}</Badge>}
          </div>
        }
        subtitle={clarification.question || t("aipSubgraphMatrix.clarificationSubtitle")}
      />
      <CardBody>
        <form onSubmit={handleSubmit} style={{ display: "flex", flexDirection: "column", gap: 12 }}>
          {submitErr && (
            <Callout tone="danger" title={submitErr}>
              <div style={{ display: "flex", alignItems: "center", gap: 6, fontSize: 12 }}>
                <AlertCircle size={13} />
                <span>{submitErr}</span>
              </div>
            </Callout>
          )}
          <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(220px, 1fr))", gap: 12 }}>
            {(clarification.fields ?? []).map((f) => {
              const val = values[f.name];
              const ferr = fieldErrors[f.name];
              return (
                <div key={f.name} style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                  <FieldLabel required={f.required}>{f.label || f.name}</FieldLabel>
                  {f.type === "boolean" ? (
                    <Switch
                      checked={Boolean(val)}
                      onChange={(checked) => setValues((prev) => ({ ...prev, [f.name]: checked }))}
                      label={Boolean(val) ? "true" : "false"}
                    />
                  ) : f.type === "enum" && (f.enum?.length ?? 0) > 0 ? (
                    <Select
                      aria-label={f.label || f.name}
                      value={String(val ?? "")}
                      onChange={(e) => setValues((prev) => ({ ...prev, [f.name]: e.target.value }))}
                    >
                      <option value="">--</option>
                      {(f.enum ?? []).map((opt) => (
                        <option key={opt} value={opt}>
                          {opt}
                        </option>
                      ))}
                    </Select>
                  ) : (f.type === "objectRef" || (f.options?.length ?? 0) > 0) && (f.options?.length ?? 0) > 0 ? (
                    <Select
                      aria-label={f.label || f.name}
                      value={String(val ?? "")}
                      onChange={(e) => setValues((prev) => ({ ...prev, [f.name]: e.target.value }))}
                    >
                      <option value="">--</option>
                      {(f.options ?? []).map((opt) => (
                        <option key={opt.value} value={opt.value}>
                          {opt.label}
                        </option>
                      ))}
                    </Select>
                  ) : (
                    <Input
                      aria-label={f.label || f.name}
                      type={f.type === "integer" || f.type === "number" ? "number" : f.type === "date" ? "date" : "text"}
                      step={f.type === "number" ? "any" : undefined}
                      value={String(val ?? "")}
                      placeholder={f.description || f.name}
                      onChange={(e) => setValues((prev) => ({ ...prev, [f.name]: e.target.value }))}
                    />
                  )}
                  {f.description && !ferr && (
                    <span style={{ fontSize: 11, color: "var(--text-muted)" }}>{f.description}</span>
                  )}
                  {ferr && (
                    <span data-testid={`clarify-err-${f.name}`} style={{ fontSize: 11, color: "var(--danger-text, #f87171)" }}>
                      {ferr}
                    </span>
                  )}
                </div>
              );
            })}
          </div>
          <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
            <Button
              type="submit"
              variant="primary"
              size="sm"
              loading={submitting || busy}
              icon={submitting ? <CheckCircle2 size={13} /> : <Send size={13} />}
            >
              {submitting ? t("aipSubgraphMatrix.clarificationSubmitting") : t("aipSubgraphMatrix.clarificationSubmit")}
            </Button>
          </div>
        </form>
      </CardBody>
    </Card>
  );
}
