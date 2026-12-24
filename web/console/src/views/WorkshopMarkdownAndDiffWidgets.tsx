import { FileText, GitCompare, Lock, ShieldCheck } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { getObject, searchObjects, type SessionConfig } from "../api";
import { MarkdownContent } from "../components/MarkdownContent";
import {
  Badge,
  Callout,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  Select,
  Spinner,
  Switch,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveLabel } from "../i18n/ontology";
import type { CompiledOntology, ObjectView, WorkshopWidgetSpec } from "../types";
import type { ObjectSetState } from "./ViewEngine";

const MUSTACHE_RE = /\{\{([^}]*)\}\}/g;
const SAFE_PATH_RE = /^(?:vars?\.)?([a-zA-Z_][a-zA-Z0-9_]*)(?:\.([a-zA-Z_][a-zA-Z0-9_]*))?$/;

function escapeInterpolatedValue(raw: string): string {
  // Neutralize HTML tags inside dynamic data values so untrusted object values cannot inject markup.
  return raw.replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

function formatDiffScalar(val: unknown): string {
  if (val === null || val === undefined || val === "") return "—";
  if (typeof val === "object") {
    const rec = val as Record<string, unknown>;
    if (typeof rec.lat === "number" && typeof rec.lon === "number") {
      return `${rec.lat.toFixed(4)}, ${rec.lon.toFixed(4)}`;
    }
    return JSON.stringify(val);
  }
  return String(val);
}

/**
 * Pure zero-eval declarative template interpolator for Workshop markdown_card widgets.
 * Supports {{scalarVar}}, {{aggVar}}, {{objectSet.count}}, {{selectedObj.pk}}, {{selectedObj.prop}}.
 * Preserves __redacted masks and escapes angle brackets in dynamic values.
 */
export function interpolateWorkshopTemplate(
  template: string,
  variables: Record<string, unknown>,
  objectSets: Record<string, ObjectSetState>,
  redactedLabel = "[REDACTED]",
): { rendered: string; referencedVars: string[] } {
  const seen = new Set<string>();
  const rendered = template.replace(MUSTACHE_RE, (_, inner: string) => {
    const trimmed = inner.trim();
    const match = SAFE_PATH_RE.exec(trimmed);
    if (!match) {
      return "—";
    }
    const varName = match[1];
    const propName = match[2];
    seen.add(varName);

    if (objectSets[varName]) {
      const os = objectSets[varName];
      if (!propName || propName === "count") {
        return String(os.rows.length);
      }
      return "—";
    }

    const val = variables[varName];
    if (val === null || val === undefined) {
      return "—";
    }

    if (typeof val === "object" && "pk" in (val as Record<string, unknown>)) {
      const obj = val as ObjectView;
      if (!propName || propName === "pk") {
        return escapeInterpolatedValue(String(obj.pk || "—"));
      }
      if (propName === "rid") {
        return escapeInterpolatedValue(String(obj.rid || "—"));
      }
      if (propName === "type") {
        return escapeInterpolatedValue(String(obj.type || "—"));
      }
      if ((obj.__redacted ?? []).includes(propName)) {
        return `[${redactedLabel}]`;
      }
      const rawProp = obj.properties?.[propName];
      return escapeInterpolatedValue(formatDiffScalar(rawProp));
    }

    if (propName && typeof val === "object") {
      const nested = (val as Record<string, unknown>)[propName];
      return escapeInterpolatedValue(formatDiffScalar(nested));
    }

    return escapeInterpolatedValue(formatDiffScalar(val));
  });

  return { rendered, referencedVars: Array.from(seen) };
}

export function WorkshopMarkdownCardWidget({
  widget,
  title,
  variables,
  objectSets,
}: {
  widget: WorkshopWidgetSpec;
  title: string;
  variables: Record<string, unknown>;
  objectSets: Record<string, ObjectSetState>;
}) {
  const { t } = useTranslation();
  const template = widget.markdownTemplate || "";
  const { rendered, referencedVars } = useMemo(
    () => interpolateWorkshopTemplate(template, variables, objectSets, t("workshopWidgets.diffRedactedMask")),
    [template, variables, objectSets, t],
  );

  return (
    <Card className="h-full" data-testid={`workshop-markdown-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <FileText size={14} style={{ color: "var(--accent)" }} />
            {title || t("workshopWidgets.markdownTitle")}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5 flex-wrap">
            {referencedVars.length > 0 && (
              <Badge tone="blue" mono>
                {t("workshopWidgets.markdownVarsCount", { count: referencedVars.length })}
              </Badge>
            )}
            <Badge tone="green">
              <ShieldCheck size={10} /> {t("workshopWidgets.markdownSafeBadge")}
            </Badge>
          </div>
        }
      />
      <CardBody>
        {template.trim() ? (
          <MarkdownContent content={rendered} />
        ) : (
          <EmptyState title={t("workshopWidgets.markdownEmpty")} />
        )}
      </CardBody>
    </Card>
  );
}

export function WorkshopObjectDiffWidget({
  ontology,
  session,
  widget,
  title,
  variables,
  refreshTick,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  variables: Record<string, unknown>;
  refreshTick: number;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const mode: "objects" | "scenario" =
    widget.diffMode === "objects" || (!widget.diffMode && widget.compareVariable) ? "objects" : "scenario";

  const primaryObj = (widget.inputVariable ? variables[widget.inputVariable] : null) as ObjectView | null;
  const boundCompareObj = (widget.compareVariable ? variables[widget.compareVariable] : null) as ObjectView | null;

  const [onlyChanged, setOnlyChanged] = useState(false);
  const [baselineMainObj, setBaselineMainObj] = useState<ObjectView | null>(null);
  const [loadingBaseline, setLoadingBaseline] = useState(false);
  const [baselineError, setBaselineError] = useState("");

  // Optional peer picker when in objects mode without an explicit compareVariable selection yet.
  const [peerOptions, setPeerOptions] = useState<ObjectView[]>([]);
  const [pickedPeerPk, setPickedPeerPk] = useState("");

  useEffect(() => {
    if (mode !== "scenario" || !primaryObj || !session.scenarioId) {
      setBaselineMainObj(null);
      setBaselineError("");
      setLoadingBaseline(false);
      return;
    }
    let cancelled = false;
    setLoadingBaseline(true);
    setBaselineError("");
    getObject({ ...session, scenarioId: "" }, primaryObj.type, primaryObj.pk, false)
      .then((res) => {
        if (!cancelled) setBaselineMainObj(res);
      })
      .catch((e) => {
        if (!cancelled) {
          setBaselineMainObj(null);
          setBaselineError((e as Error).message);
        }
      })
      .finally(() => {
        if (!cancelled) setLoadingBaseline(false);
      });
    return () => {
      cancelled = true;
    };
  }, [mode, primaryObj?.type, primaryObj?.pk, session.ontology, session.branch, session.scenarioId, session.token, refreshTick]);

  useEffect(() => {
    if (mode !== "objects" || boundCompareObj || !primaryObj) {
      setPeerOptions([]);
      return;
    }
    let cancelled = false;
    searchObjects(session, primaryObj.type, { pageSize: 20 })
      .then((page) => {
        if (!cancelled) {
          setPeerOptions((page.data ?? []).filter((r) => r.pk !== primaryObj.pk));
        }
      })
      .catch(() => {
        if (!cancelled) setPeerOptions([]);
      });
    return () => {
      cancelled = true;
    };
  }, [mode, boundCompareObj, primaryObj?.type, primaryObj?.pk, session.ontology, session.branch, session.scenarioId, session.token]);

  const leftObj: ObjectView | null = mode === "scenario" ? baselineMainObj : primaryObj;
  const rightObj: ObjectView | null =
    mode === "scenario"
      ? primaryObj
      : boundCompareObj ?? peerOptions.find((p) => p.pk === pickedPeerPk) ?? null;

  const otName = primaryObj?.type || widget.objectType || "";
  const ot = otName ? ontology.objectTypes?.[otName] : undefined;

  const diffRows = useMemo(() => {
    if (!primaryObj) return [];
    const propNames =
      widget.diffProperties && widget.diffProperties.length > 0
        ? widget.diffProperties
        : ot?.propertyOrder?.filter((p) => ot.properties?.[p]?.type?.base !== "vector") ??
          Array.from(
            new Set([
              ...Object.keys(leftObj?.properties ?? {}),
              ...Object.keys(rightObj?.properties ?? {}),
            ]),
          );

    const leftRedacted = new Set(leftObj?.__redacted ?? []);
    const rightRedacted = new Set(rightObj?.__redacted ?? []);

    return propNames.map((propName) => {
      const propMeta = ot?.properties?.[propName];
      const isLeftRedacted = leftRedacted.has(propName);
      const isRightRedacted = rightRedacted.has(propName);
      const isRedacted = isLeftRedacted || isRightRedacted;

      const rawLeft =
        leftObj && !isLeftRedacted
          ? propName === ot?.primaryKey
            ? leftObj.pk
            : leftObj.properties?.[propName]
          : undefined;
      const rawRight =
        rightObj && !isRightRedacted
          ? propName === ot?.primaryKey
            ? rightObj.pk
            : rightObj.properties?.[propName]
          : undefined;

      const leftText = isLeftRedacted ? "" : formatDiffScalar(rawLeft);
      const rightText = isRightRedacted ? "" : formatDiffScalar(rawRight);
      const changed = !isRedacted && Boolean(leftObj && rightObj) && leftText !== rightText;

      return {
        propName,
        label: resolveLabel(propMeta, locale, propName),
        isLeftRedacted,
        isRightRedacted,
        isRedacted,
        leftText,
        rightText,
        changed,
      };
    });
  }, [primaryObj, leftObj, rightObj, widget.diffProperties, ot, locale]);

  const changedCount = diffRows.filter((r) => r.changed).length;
  const redactedCount = diffRows.filter((r) => r.isRedacted).length;
  const visibleRows = onlyChanged ? diffRows.filter((r) => r.changed) : diffRows;

  return (
    <Card className="h-full" data-testid={`workshop-object-diff-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <GitCompare size={14} style={{ color: "var(--accent)" }} />
            {title || t("workshopWidgets.diffTitle")}
          </span>
        }
        action={
          <div className="flex items-center gap-2 flex-wrap">
            <Badge tone={mode === "scenario" ? "amber" : "blue"}>
              {mode === "scenario" ? t("workshopWidgets.diffModeScenario") : t("workshopWidgets.diffModeObjects")}
            </Badge>
            {primaryObj && (
              <label className="inline-flex items-center gap-1.5 text-[11.5px] cursor-pointer" style={{ color: "var(--text-secondary)" }}>
                <Switch checked={onlyChanged} onChange={setOnlyChanged} />
                <span>{t("workshopWidgets.diffOnlyChanged")}</span>
              </label>
            )}
          </div>
        }
      />
      <CardBody className="flex flex-col gap-3">
        {!primaryObj ? (
          <EmptyState title={t("workshopWidgets.diffSelectPrompt")} />
        ) : mode === "scenario" && !session.scenarioId ? (
          <Callout tone="info">{t("workshopWidgets.diffNoScenarioHint")}</Callout>
        ) : loadingBaseline ? (
          <div className="py-6 text-center">
            <Spinner label={t("workshopWidgets.diffLoadingBaseline")} />
          </div>
        ) : baselineError ? (
          <Callout tone="warning">{baselineError}</Callout>
        ) : (
          <>
            {mode === "objects" && !boundCompareObj && (
              <div className="flex items-center gap-2 flex-wrap">
                <span className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
                  {t("workshopWidgets.diffSelectPeerPrompt")}
                </span>
                <Select
                  value={pickedPeerPk}
                  onChange={(e) => setPickedPeerPk(e.target.value)}
                  className="h-8 text-[12px] min-w-[200px]"
                  data-testid={`object-diff-peer-select-${widget.id}`}
                >
                  <option value="">{t("workshopWidgets.diffSelectPeerPlaceholder")}</option>
                  {peerOptions.map((p) => (
                    <option key={p.pk} value={p.pk}>
                      {p.pk}
                      {ot?.titleProperty && p.properties?.[ot.titleProperty]
                        ? ` · ${String(p.properties[ot.titleProperty])}`
                        : ""}
                    </option>
                  ))}
                </Select>
              </div>
            )}

            <div className="flex items-center justify-between gap-2 flex-wrap text-[11.5px]" style={{ color: "var(--text-muted)" }}>
              <span>
                {t("workshopWidgets.diffSummary", {
                  total: diffRows.length,
                  changed: changedCount,
                  redacted: redactedCount,
                })}
              </span>
              <div className="flex items-center gap-1.5 font-mono-num">
                {leftObj && <Badge tone="neutral" mono>{leftObj.pk}</Badge>}
                <span>→</span>
                {rightObj && <Badge tone="blue" mono>{rightObj.pk}</Badge>}
              </div>
            </div>

            {visibleRows.length === 0 ? (
              <Callout tone="info">{t("workshopWidgets.diffNoChanges")}</Callout>
            ) : (
              <div className="overflow-x-auto rounded-lg border" style={{ borderColor: "var(--border-subtle)" }}>
                <table className="console-table compact">
                  <thead>
                    <tr>
                      <th>{t("workshopWidgets.diffColProperty")}</th>
                      <th>
                        {mode === "scenario"
                          ? t("workshopWidgets.diffColBaseline")
                          : t("workshopWidgets.diffColLeft")}
                      </th>
                      <th>
                        {mode === "scenario"
                          ? t("workshopWidgets.diffColCurrent")
                          : t("workshopWidgets.diffColRight")}
                      </th>
                      <th>{t("workshopWidgets.diffColStatus")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {visibleRows.map((row) => (
                      <tr
                        key={row.propName}
                        style={
                          row.changed
                            ? { background: "var(--warning-soft)" }
                            : undefined
                        }
                      >
                        <td className="font-medium text-[12px]">
                          <div>{row.label}</div>
                          <div className="text-[10.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                            {row.propName}
                          </div>
                        </td>
                        <td className="font-mono-num text-[12px]">
                          {row.isLeftRedacted ? (
                            <Badge tone="amber" data-testid={`diff-redacted-left-${row.propName}`}>
                              <Lock size={9} /> {t("workshopWidgets.diffRedactedMask")}
                            </Badge>
                          ) : (
                            <span>{row.leftText}</span>
                          )}
                        </td>
                        <td className="font-mono-num text-[12px]">
                          {row.isRightRedacted ? (
                            <Badge tone="amber" data-testid={`diff-redacted-right-${row.propName}`}>
                              <Lock size={9} /> {t("workshopWidgets.diffRedactedMask")}
                            </Badge>
                          ) : (
                            <span className={row.changed ? "font-semibold" : ""}>{row.rightText}</span>
                          )}
                        </td>
                        <td>
                          {row.isRedacted ? (
                            <Badge tone="amber">
                              <Lock size={9} /> {t("workshopWidgets.diffStatusRedacted")}
                            </Badge>
                          ) : row.changed ? (
                            <Badge tone="amber">{t("workshopWidgets.diffStatusChanged")}</Badge>
                          ) : (
                            <Badge tone="green">{t("workshopWidgets.diffStatusSame")}</Badge>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </>
        )}
      </CardBody>
    </Card>
  );
}
