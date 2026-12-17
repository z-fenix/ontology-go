import { Copy, Hash, Play, RefreshCw, Sparkles, Tag } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { allocateCodeRule, previewCodeRule, type SessionConfig } from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, Input, useToast } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveDescription, resolveLabel, translateApiError } from "../i18n/ontology";
import type { CodeAllocateResult, CodeRuleView, CodeSegment } from "../types";

interface CodeRuleInspectorProps {
  rule: CodeRuleView;
  session: SessionConfig;
  onRefreshRules: () => void;
  onSelectObjectType?: (apiName: string) => void;
}

function segmentTone(kind: string): "blue" | "green" | "amber" | "ai" | "neutral" {
  switch (kind) {
    case "const":
      return "neutral";
    case "field":
      return "blue";
    case "date":
      return "green";
    case "seq":
      return "amber";
    case "rand":
    case "checksum":
      return "ai";
    default:
      return "neutral";
  }
}

function describeSegment(seg: CodeSegment, isEn: boolean): string {
  switch (seg.kind) {
    case "const":
      return `"${seg.value ?? ""}"`;
    case "field":
      return `${seg.field ?? "?"}${seg.upper ? " · UPPER" : ""}${seg.default ? ` (${isEn ? "default" : "默认"} ${seg.default})` : ""}`;
    case "date":
      return seg.format || "YYYYMMDD";
    case "seq":
      return isEn
        ? `${seg.width || 4}-digit (step ${seg.step || 1}, start ${seg.start || 1})`
        : `${seg.width || 4}位补零 (步长 ${seg.step || 1}, 起始 ${seg.start || 1})`;
    case "rand":
      return isEn ? `${seg.width || 4} random chars` : `${seg.width || 4}位随机码`;
    case "checksum":
      return seg.format || "mod36";
    default:
      return seg.kind;
  }
}

export function CodeRuleInspector({ rule, session, onRefreshRules, onSelectObjectType }: CodeRuleInspectorProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  // Collect all unique field variables referenced by field segments or scopeFields
  const varFields = useMemo(() => {
    const out: Array<{ name: string; defaultVal: string }> = [];
    const seen = new Set<string>();
    for (const seg of rule.segments ?? []) {
      if (seg.kind === "field" && seg.field && !seen.has(seg.field)) {
        seen.add(seg.field);
        out.push({ name: seg.field, defaultVal: seg.default || "" });
      }
    }
    for (const sf of rule.scopeFields ?? []) {
      if (sf && !seen.has(sf)) {
        seen.add(sf);
        out.push({ name: sf, defaultVal: "" });
      }
    }
    return out;
  }, [rule]);

  const [vars, setVars] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState<"preview" | "allocate" | null>(null);
  const [result, setResult] = useState<CodeAllocateResult | null>(null);
  const [err, setErr] = useState<string>("");

  useEffect(() => {
    const defaults: Record<string, string> = {};
    for (const vf of varFields) {
      defaults[vf.name] = vf.defaultVal || (vf.name.toLowerCase().includes("warehouse") ? "WH-SG" : vf.name.toLowerCase().includes("dept") || vf.name.toLowerCase().includes("department") ? "FIN" : "HQ");
    }
    setVars(defaults);
    setResult(null);
    setErr("");
  }, [rule.apiName, varFields]);

  const runPreview = async () => {
    setBusy("preview");
    setErr("");
    try {
      const res = await previewCodeRule(session, rule.apiName, vars);
      setResult(res);
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setBusy(null);
    }
  };

  const runAllocate = async () => {
    setBusy("allocate");
    setErr("");
    try {
      const res = await allocateCodeRule(session, rule.apiName, vars);
      setResult(res);
      toast(isEn ? `Allocated ${res.code}` : `已分配正式编号 ${res.code}`, {
        tone: "success",
        detail: `${res.scopeKey} / ${res.periodKey} · #${res.seqVal ?? 1}`,
      });
      onRefreshRules();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setBusy(null);
    }
  };

  const title = resolveLabel(rule, locale, rule.apiName);
  const desc = resolveDescription(rule, locale);
  const resetKey = `ontology.reset_${(rule.resetPolicy || "NEVER").toUpperCase()}`;

  return (
    <div className="flex flex-col gap-4">
      {/* Summary Header Strip */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <Card className="px-3.5 py-3">
          <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            {t("ontology.resetPolicyLabel")}
          </div>
          <div className="text-[13.5px] font-semibold mt-1">{t(resetKey, { defaultValue: rule.resetPolicy })}</div>
        </Card>
        <Card className="px-3.5 py-3">
          <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            {t("ontology.timezoneLabel")}
          </div>
          <div className="font-mono-num text-[13.5px] font-semibold mt-1">{rule.timezone || "Asia/Shanghai"}</div>
        </Card>
        <Card className="px-3.5 py-3">
          <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            {t("ontology.scopeFieldsLabel")}
          </div>
          <div className="text-[13px] font-semibold mt-1 truncate">
            {rule.scopeFields?.length ? (
              <span className="font-mono-num">{rule.scopeFields.join(", ")}</span>
            ) : (
              t("ontology.scopeDefault")
            )}
          </div>
        </Card>
        <Card className="px-3.5 py-3">
          <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            {isEn ? "Governance Source" : "规则来源 / 状态"}
          </div>
          <div className="mt-1 flex items-center gap-1.5 flex-wrap">
            <Badge tone={rule.source === "console" ? "amber" : "blue"}>
              {rule.source === "console" ? t("ontology.codeRuleSourceConsole") : t("ontology.codeRuleSourceSpec")}
            </Badge>
            <Badge tone={rule.enabled === false ? "red" : "green"}>
              {rule.enabled === false ? t("common.disabled") : t("common.enabled")}
            </Badge>
          </div>
        </Card>
      </div>

      {/* Segment Composition Visual Pipeline */}
      <Card>
        <CardHeader
          title={
            <>
              <Hash size={14} style={{ color: "var(--accent)" }} />
              {title} · {t("ontology.segmentsTitle")}
            </>
          }
          subtitle={desc}
          action={
            <Badge tone="blue" mono>
              {rule.apiName}
            </Badge>
          }
        />
        <CardBody className="flex flex-col gap-3">
          <div className="flex items-center gap-2 flex-wrap">
            {(rule.segments ?? []).map((seg, idx) => (
              <div key={idx} className="flex items-center gap-2">
                <div
                  className="rounded-[8px] border px-3 py-1.5 flex items-center gap-2"
                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                >
                  <Badge tone={segmentTone(seg.kind)}>{t(`ontology.seg_${seg.kind}`, { defaultValue: seg.kind })}</Badge>
                  <span className="font-mono-num text-[12px] font-semibold">{describeSegment(seg, isEn)}</span>
                </div>
                {idx < (rule.segments?.length ?? 0) - 1 && (
                  <span className="text-[12px] font-bold" style={{ color: "var(--text-faint)" }}>
                    +
                  </span>
                )}
              </div>
            ))}
          </div>

          {/* Bound ObjectType properties */}
          <div className="flex items-center gap-2 flex-wrap pt-2" style={{ borderTop: "1px solid var(--border-subtle)" }}>
            <span className="text-[12px] font-medium flex items-center gap-1" style={{ color: "var(--text-muted)" }}>
              <Tag size={12} />
              {t("ontology.usedByTitle")}:
            </span>
            {rule.usedBy?.length ? (
              rule.usedBy.map((u) => (
                <button
                  key={`${u.objectType}.${u.property}`}
                  type="button"
                  onClick={() => onSelectObjectType?.(u.objectType)}
                  className="inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 text-[11.5px] font-mono-num cursor-pointer transition-colors"
                  style={{
                    background: "var(--accent-soft)",
                    borderColor: "var(--accent-border)",
                    color: "var(--accent-text)",
                  }}
                >
                  <span>
                    {u.objectType}.{u.property}
                  </span>
                  {u.primaryKey && <strong className="text-[10px]">(PK)</strong>}
                </button>
              ))
            ) : (
              <span className="text-[12px]" style={{ color: "var(--text-faint)" }}>
                {t("ontology.usedByEmpty")}
              </span>
            )}
          </div>
        </CardBody>
      </Card>

      {/* Interactive Dry-Run Preview & Live Allocate Simulator */}
      <Card>
        <CardHeader
          title={
            <>
              <Sparkles size={14} style={{ color: "var(--ai)" }} />
              {t("ontology.simulatorTitle")}
            </>
          }
          subtitle={t("ontology.simulatorHint")}
        />
        <CardBody className="flex flex-col gap-3">
          {varFields.length > 0 && (
            <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
              {varFields.map((vf) => (
                <div key={vf.name} className="flex flex-col gap-1">
                  <label className="text-[11.5px] font-mono-num font-semibold" style={{ color: "var(--text-secondary)" }}>
                    {vf.name}
                  </label>
                  <Input
                    value={vars[vf.name] ?? ""}
                    onChange={(e) => setVars((prev) => ({ ...prev, [vf.name]: e.target.value }))}
                    placeholder={t("ontology.varPlaceholder", { sample: vf.defaultVal || "HQ" })}
                  />
                </div>
              ))}
            </div>
          )}

          <div className="flex items-center gap-2 flex-wrap">
            <Button
              variant="primary"
              icon={<Play size={13} />}
              disabled={busy !== null}
              onClick={() => void runPreview()}
            >
              {busy === "preview" ? t("common.loading") : t("ontology.btnPreview")}
            </Button>
            <Button
              variant="warning"
              icon={<Hash size={13} />}
              disabled={busy !== null}
              onClick={() => void runAllocate()}
            >
              {busy === "allocate" ? t("common.loading") : t("ontology.btnAllocate")}
            </Button>
            <Button size="sm" icon={<RefreshCw size={12} />} onClick={onRefreshRules}>
              {t("common.refresh")}
            </Button>
          </div>

          {err && <Callout tone="danger">{err}</Callout>}

          {result && (
            <div
              className="rounded-[10px] border px-4 py-3 flex items-center justify-between gap-3 flex-wrap"
              style={
                result.preview
                  ? { background: "var(--accent-soft)", borderColor: "var(--accent-border)" }
                  : { background: "var(--success-soft)", borderColor: "var(--success-border)" }
              }
            >
              <div className="min-w-0">
                <div
                  className="text-[11.5px] font-semibold"
                  style={{ color: result.preview ? "var(--accent-text)" : "var(--success-text)" }}
                >
                  {result.preview ? t("ontology.previewResultLabel") : t("ontology.allocateResultLabel")}
                </div>
                <div className="font-mono-num text-[20px] font-bold tracking-tight mt-0.5 select-all">{result.code}</div>
                <div className="font-mono-num text-[11px] mt-0.5" style={{ color: "var(--text-muted)" }}>
                  scope: {result.scopeKey} · period: {result.periodKey} · seq: #{result.seqVal ?? 1}
                </div>
              </div>
              <Button
                size="sm"
                icon={<Copy size={12} />}
                onClick={() => {
                  void navigator.clipboard?.writeText(result.code);
                  toast(t("common.copied"), { tone: "success", detail: result.code });
                }}
              >
                {t("common.copy")}
              </Button>
            </div>
          )}

          <Callout tone="info">{t("ontology.cowNote")}</Callout>
        </CardBody>
      </Card>

      {/* Live Sequence Watermarks */}
      <Card className="overflow-hidden">
        <CardHeader
          title={t("ontology.watermarksTitle")}
          action={
            <Badge tone="blue" mono>
              {t("common.records", { count: rule.watermarks?.length ?? 0 })}
            </Badge>
          }
        />
        {!rule.watermarks?.length ? (
          <CardBody className="py-6 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
            {t("ontology.watermarksEmpty")}
          </CardBody>
        ) : (
          <div className="overflow-x-auto">
            <table className="console-table">
              <thead>
                <tr>
                  <th>{t("ontology.colScopeKey")}</th>
                  <th>{t("ontology.colPeriodKey")}</th>
                  <th>{t("ontology.colCurrentVal")}</th>
                  <th>{t("ontology.colUpdatedAt")}</th>
                </tr>
              </thead>
              <tbody>
                {rule.watermarks.map((wm) => (
                  <tr key={`${wm.scopeKey}:${wm.periodKey}`}>
                    <td className="font-mono-num font-semibold">{wm.scopeKey}</td>
                    <td className="font-mono-num">{wm.periodKey}</td>
                    <td>
                      <Badge tone="amber" mono>
                        #{wm.currentVal}
                      </Badge>
                    </td>
                    <td className="font-mono-num text-[12px]" style={{ color: "var(--text-muted)" }}>
                      {wm.updatedAt ? new Date(wm.updatedAt).toLocaleString(locale, { hour12: false }) : "—"}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </div>
  );
}
