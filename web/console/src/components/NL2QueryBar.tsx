import { Check, Sparkles, X } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { nl2query, type SessionConfig } from "../api";
import { Badge, Button, Callout, Input, Select } from "../design-system";
import type { NL2QueryFilterChip, NL2QueryResult } from "../types";

export interface NL2QueryBarProps {
  session: SessionConfig;
  objectType?: string;
  compact?: boolean;
  onApply: (plan: NL2QueryResult, chips: NL2QueryFilterChip[], effectiveWhere?: Record<string, unknown>) => void;
  onClear?: () => void;
}

/** Rebuilds a clean server-compatible Where AST from the user's reviewed & retained filter chips. */
export function buildWhereFromNL2Chips(
  chips: NL2QueryFilterChip[],
  originalPlan?: NL2QueryResult | null,
): Record<string, unknown> | undefined {
  if (originalPlan && chips.length === (originalPlan.chips?.length ?? 0) && originalPlan.where) {
    return originalPlan.where;
  }
  const clauses: Record<string, unknown>[] = [];
  for (const ch of chips) {
    switch (ch.op) {
      case "eq":
      case "gt":
      case "gte":
      case "lt":
      case "lte":
      case "contains":
      case "startsWith":
        clauses.push({ [ch.op]: { field: ch.field, value: ch.value } });
        break;
      case "in":
        clauses.push({ in: { field: ch.field, values: Array.isArray(ch.value) ? ch.value : [ch.value] } });
        break;
      case "isNull":
        clauses.push({ isNull: { field: ch.field } });
        break;
      default:
        break;
    }
  }
  if (clauses.length === 0) return undefined;
  if (clauses.length === 1) return clauses[0];
  return { and: clauses };
}

export function NL2QueryBar({ session, objectType, compact = false, onApply, onClear }: NL2QueryBarProps) {
  const { t } = useTranslation();
  const [queryText, setQueryText] = useState("");
  const [mode, setMode] = useState<"live" | "deterministic">("live");
  const [loading, setLoading] = useState(false);
  const [errorMsg, setErrorMsg] = useState("");
  const [plan, setPlan] = useState<NL2QueryResult | null>(null);
  const [reviewedChips, setReviewedChips] = useState<NL2QueryFilterChip[]>([]);

  const handleTranslate = async () => {
    const q = queryText.trim();
    if (!q) return;
    setLoading(true);
    setErrorMsg("");
    try {
      const res = await nl2query(session, {
        ontology: session.ontology,
        objectType: objectType || undefined,
        query: q,
        mode,
      });
      setPlan(res);
      setReviewedChips(res.chips ?? []);
    } catch (e) {
      setPlan(null);
      setReviewedChips([]);
      setErrorMsg((e as Error).message);
    } finally {
      setLoading(false);
    }
  };

  const handleRemoveChip = (chipId: string) => {
    setReviewedChips((prev) => prev.filter((c) => c.id !== chipId));
  };

  const handleConfirmApply = () => {
    if (!plan) return;
    const effectiveWhere = buildWhereFromNL2Chips(reviewedChips, plan);
    onApply(plan, reviewedChips, effectiveWhere);
  };

  const handleReset = () => {
    setQueryText("");
    setPlan(null);
    setReviewedChips([]);
    setErrorMsg("");
    onClear?.();
  };

  return (
    <div
      className={`rounded-[10px] border flex flex-col gap-2 ${compact ? "p-2.5" : "p-3"}`}
      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
      data-testid="nl2query-bar"
    >
      <form
        className="flex flex-wrap items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          void handleTranslate();
        }}
      >
        <div className="inline-flex items-center gap-1.5 text-[12px] font-semibold shrink-0" style={{ color: "var(--accent)" }}>
          <Sparkles size={13} />
          <span>{t("nl2query.title")}</span>
        </div>
        <Input
          className="flex-1 min-w-[220px] h-8 text-[12px]"
          value={queryText}
          onChange={(e) => setQueryText(e.target.value)}
          placeholder={t("nl2query.placeholder")}
          data-testid="nl2query-input"
        />
        <Select
          value={mode}
          onChange={(e) => setMode(e.target.value as "live" | "deterministic")}
          className="h-8 text-[11.5px]"
          data-testid="nl2query-mode-select"
        >
          <option value="live">{t("nl2query.modeLive")}</option>
          <option value="deterministic">{t("nl2query.modeDeterministic")}</option>
        </Select>
        <Button
          type="submit"
          size="xs"
          variant="primary"
          icon={<Sparkles size={12} />}
          loading={loading}
          disabled={!queryText.trim()}
          data-testid="nl2query-translate-btn"
        >
          {t("nl2query.translateBtn")}
        </Button>
        {(plan || errorMsg || queryText) && (
          <Button type="button" size="xs" onClick={handleReset} data-testid="nl2query-clear-btn">
            {t("common.reset")}
          </Button>
        )}
      </form>

      {errorMsg && (
        <Callout tone="danger" title={t("nl2query.errorTitle")}>
          <span data-testid="nl2query-error">{errorMsg}</span>
        </Callout>
      )}

      {plan && (
        <div
          className="rounded-[8px] border p-2.5 flex flex-col gap-2"
          style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
          data-testid="nl2query-review-panel"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-1.5 text-[12px]">
              <Badge tone="blue" mono>
                {plan.objectType}
              </Badge>
              <Badge tone={plan.mode === "live" ? "ai" : "neutral"} mono>
                {plan.mode}
              </Badge>
              <span style={{ color: "var(--text-secondary)" }}>{plan.explanation}</span>
            </div>
            <Button
              size="xs"
              variant="primary"
              icon={<Check size={12} />}
              onClick={handleConfirmApply}
              data-testid="nl2query-apply-btn"
            >
              {t("nl2query.applyBtn")}
            </Button>
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            {reviewedChips.length > 0 ? (
              reviewedChips.map((ch) => (
                <Badge
                  key={ch.id}
                  tone="blue"
                  className="gap-1.5 text-[11.5px]"
                  data-testid={`nl2query-chip-${ch.field}`}
                >
                  <span>{ch.summary}</span>
                  <button
                    type="button"
                    aria-label={t("nl2query.removeChipAria")}
                    onClick={() => handleRemoveChip(ch.id)}
                    className="cursor-pointer hover:opacity-75"
                    data-testid={`nl2query-remove-chip-${ch.field}`}
                  >
                    <X size={11} />
                  </button>
                </Badge>
              ))
            ) : (
              <span className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                {t("nl2query.noChipsHint")}
              </span>
            )}
            {plan.aggregate?.groupBy && plan.aggregate.groupBy.length > 0 && (
              <Badge tone="ai" mono>
                {t("nl2query.groupByBadge", { fields: plan.aggregate.groupBy.join(", ") })}
              </Badge>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
