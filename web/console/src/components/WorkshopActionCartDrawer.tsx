import { CheckCircle2, Layers, Play, RefreshCw, ShoppingCart, Trash2, XCircle } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import {
  applyHeterogeneousActionBatch,
  createScenario,
  validateAction,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Drawer, FieldLabel, Input, useToast } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveLabel, translateApiError } from "../i18n/ontology";
import type { CompiledOntology } from "../types";

export interface StagedActionCartItem {
  id: string;
  actionType: string;
  label?: string;
  parameters: Record<string, unknown>;
  validationStatus: "VALIDATING" | "VALID" | "INVALID";
  validationError?: string;
}

interface WorkshopActionCartDrawerProps {
  open: boolean;
  onClose: () => void;
  ontology: CompiledOntology;
  session: SessionConfig;
  items: StagedActionCartItem[];
  onUpdateItems: (updater: (prev: StagedActionCartItem[]) => StagedActionCartItem[]) => void;
  onCommitted?: () => void;
  onScenarioStaged?: (scenarioId: string) => void;
}

export function WorkshopActionCartDrawer({
  open,
  onClose,
  ontology,
  session,
  items,
  onUpdateItems,
  onCommitted,
  onScenarioStaged,
}: WorkshopActionCartDrawerProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const [scenarioName, setScenarioName] = useState("");
  const [busy, setBusy] = useState<"" | "revalidate" | "commit" | "scenario">("");
  const [lastError, setLastError] = useState("");

  const invalidCount = items.filter((i) => i.validationStatus === "INVALID").length;
  const validatingCount = items.filter((i) => i.validationStatus === "VALIDATING").length;

  const revalidateAll = async () => {
    if (items.length === 0) return;
    setBusy("revalidate");
    setLastError("");
    onUpdateItems((prev) => prev.map((it) => ({ ...it, validationStatus: "VALIDATING", validationError: undefined })));
    try {
      const results = await Promise.all(
        items.map(async (it) => {
          try {
            await validateAction(session, it.actionType, it.parameters);
            return { id: it.id, ok: true as const };
          } catch (e) {
            return { id: it.id, ok: false as const, err: translateApiError(e, t) };
          }
        }),
      );
      const map = new Map(results.map((r) => [r.id, r]));
      onUpdateItems((prev) =>
        prev.map((it) => {
          const r = map.get(it.id);
          if (!r) return it;
          return r.ok
            ? { ...it, validationStatus: "VALID", validationError: undefined }
            : { ...it, validationStatus: "INVALID", validationError: r.err };
        }),
      );
    } finally {
      setBusy("");
    }
  };

  const commitAtomicBatch = async () => {
    if (items.length === 0 || invalidCount > 0) return;
    setBusy("commit");
    setLastError("");
    try {
      const res = await applyHeterogeneousActionBatch(
        session,
        items.map((it, idx) => ({
          actionType: it.actionType,
          stepId: `cart_${idx + 1}`,
          parameters: it.parameters,
        })),
        { atomic: true, returnEdits: true },
      );
      if (res.failed > 0) {
        const firstErr = res.results.find((r) => r.errorCode || r.message);
        setLastError(firstErr?.message || firstErr?.errorCode || "Batch commit failed");
        return;
      }
      toast(t("viewsDossiersWorkshop.actionCartCommitSuccess", { count: items.length }), { tone: "success" });
      onUpdateItems(() => []);
      onCommitted?.();
      onClose();
    } catch (e) {
      setLastError(translateApiError(e, t));
    } finally {
      setBusy("");
    }
  };

  const stageIntoNewScenario = async () => {
    if (items.length === 0 || invalidCount > 0) return;
    setBusy("scenario");
    setLastError("");
    try {
      const name = scenarioName.trim() || `Workshop Plan ${new Date().toISOString().slice(11, 19)}`;
      const sc = await createScenario(session, name, "Staged from Workshop Action Cart");
      const res = await applyHeterogeneousActionBatch(
        session,
        items.map((it, idx) => ({
          actionType: it.actionType,
          stepId: `cart_${idx + 1}`,
          parameters: it.parameters,
        })),
        { atomic: false, scenarioId: sc.scenarioId },
      );
      if (res.failed > 0) {
        const firstErr = res.results.find((r) => r.errorCode || r.message);
        setLastError(firstErr?.message || firstErr?.errorCode || "Scenario staging failed");
        return;
      }
      toast(t("viewsDossiersWorkshop.actionCartStageSuccess", { count: items.length, scenario: sc.name || sc.scenarioId }), {
        tone: "success",
      });
      onUpdateItems(() => []);
      setScenarioName("");
      onScenarioStaged?.(sc.scenarioId);
      onCommitted?.();
      onClose();
    } catch (e) {
      setLastError(translateApiError(e, t));
    } finally {
      setBusy("");
    }
  };

  return (
    <Drawer
      open={open}
      onClose={onClose}
      title={t("viewsDossiersWorkshop.actionCartDrawerTitle")}
      subtitle={t("viewsDossiersWorkshop.actionCartDrawerSubtitle")}
      width={600}
    >
      <div className="flex flex-col gap-3.5" data-testid="workshop-action-cart-drawer">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="flex items-center gap-1.5">
            <Badge tone="blue" mono>
              <ShoppingCart size={11} /> {items.length}
            </Badge>
            {invalidCount > 0 && (
              <Badge tone="red">
                <XCircle size={11} /> {invalidCount}
              </Badge>
            )}
          </div>
          <div className="flex items-center gap-1.5">
            <Button
              size="xs"
              variant="default"
              icon={<RefreshCw size={11} />}
              disabled={items.length === 0 || busy !== ""}
              onClick={() => void revalidateAll()}
            >
              {t("viewsDossiersWorkshop.actionCartRevalidate")}
            </Button>
            <Button
              size="xs"
              variant="ghost"
              icon={<Trash2 size={11} />}
              disabled={items.length === 0 || busy !== ""}
              onClick={() => onUpdateItems(() => [])}
            >
              {t("viewsDossiersWorkshop.actionCartClear")}
            </Button>
          </div>
        </div>

        {lastError && <Callout tone="danger">{lastError}</Callout>}

        {items.length === 0 ? (
          <div
            className="rounded-xl border border-dashed p-6 text-center text-[12.5px]"
            style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
          >
            {t("viewsDossiersWorkshop.actionCartEmpty")}
          </div>
        ) : (
          <div className="flex flex-col gap-2">
            {items.map((item, idx) => {
              const actSpec = ontology.actionTypes?.[item.actionType];
              const actLabel = item.label || resolveLabel(actSpec, locale, item.actionType);
              return (
                <div
                  key={item.id}
                  className="rounded-lg border p-3 flex flex-col gap-1.5"
                  style={{
                    background: "var(--bg-surface-muted)",
                    borderColor: item.validationStatus === "INVALID" ? "var(--danger)" : "var(--border-subtle)",
                  }}
                  data-testid={`action-cart-item-${idx}`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex items-center gap-2 min-w-0">
                      <Badge tone="neutral" mono>
                        #{idx + 1}
                      </Badge>
                      <span className="font-medium text-[12.5px] truncate" style={{ color: "var(--text-primary)" }}>
                        {actLabel}
                      </span>
                      <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                        {item.actionType}
                      </span>
                    </div>
                    <div className="flex items-center gap-1.5 shrink-0">
                      {item.validationStatus === "VALID" ? (
                        <Badge tone="green">
                          <CheckCircle2 size={10} /> {t("viewsDossiersWorkshop.actionCartValid")}
                        </Badge>
                      ) : item.validationStatus === "INVALID" ? (
                        <Badge tone="red">
                          <XCircle size={10} /> {t("viewsDossiersWorkshop.actionCartInvalid")}
                        </Badge>
                      ) : (
                        <Badge tone="amber">{t("viewsDossiersWorkshop.actionCartValidating")}</Badge>
                      )}
                      <Button
                        size="xs"
                        variant="ghost"
                        icon={<Trash2 size={11} />}
                        onClick={() => onUpdateItems((prev) => prev.filter((x) => x.id !== item.id))}
                      />
                    </div>
                  </div>
                  <pre
                    className="rounded-md px-2.5 py-1.5 text-[11px] font-mono-num overflow-x-auto"
                    style={{ background: "var(--bg-surface)", color: "var(--text-secondary)" }}
                  >
                    {JSON.stringify(item.parameters)}
                  </pre>
                  {item.validationError && (
                    <div className="text-[11px]" style={{ color: "var(--danger)" }}>
                      {item.validationError}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}

        {items.length > 0 && (
          <div
            className="rounded-xl border p-3.5 flex flex-col gap-3"
            style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
          >
            <div>
              <FieldLabel>{t("viewsDossiersWorkshop.actionCartScenarioName")}</FieldLabel>
              <Input
                value={scenarioName}
                onChange={(e) => setScenarioName(e.target.value)}
                placeholder="what-if-plan-01"
              />
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <Button
                variant="primary"
                size="sm"
                icon={<Play size={12} />}
                disabled={busy !== "" || invalidCount > 0 || validatingCount > 0}
                onClick={() => void commitAtomicBatch()}
                data-testid="action-cart-commit-batch"
              >
                {t("viewsDossiersWorkshop.actionCartCommitBatch")}
              </Button>
              <Button
                variant="default"
                size="sm"
                icon={<Layers size={12} />}
                disabled={busy !== "" || invalidCount > 0 || validatingCount > 0}
                onClick={() => void stageIntoNewScenario()}
                data-testid="action-cart-stage-scenario"
              >
                {t("viewsDossiersWorkshop.actionCartStageScenario")}
              </Button>
            </div>
          </div>
        )}
      </div>
    </Drawer>
  );
}
