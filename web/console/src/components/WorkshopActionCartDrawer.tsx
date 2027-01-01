import { CheckCircle2, Layers, Play, RefreshCw, ShoppingCart, Trash2, Users, XCircle } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  applyHeterogeneousActionBatch,
  createScenario,
  transitionScenario,
  validateAction,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Drawer, FieldLabel, Input, Select, useToast } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveLabel, translateApiError } from "../i18n/ontology";
import type { CompiledOntology, WorkshopActionCartRecord, WorkshopCartSummary } from "../types";

export interface StagedActionCartItem {
  id: string;
  actionType: string;
  label?: string;
  parameters: Record<string, unknown>;
  validationStatus: "VALIDATING" | "VALID" | "INVALID";
  validationError?: string;
  addedBy?: string;
}

/** A scenario that took some of the staged actions, but not all of them. */
export interface PartialStaging {
  scenarioId: string;
  scenarioName: string;
  /** The cart made the scenario, which therefore holds nothing else. */
  createdByCart: boolean;
  /** The actions that are in the scenario and no longer in the cart. */
  written: StagedActionCartItem[];
  /** IDs of all submitted actions in the order of the cart. */
  order: string[];
}

type StagingTarget = Pick<PartialStaging, "scenarioId" | "scenarioName" | "createdByCart">;

const toBatchRequests = (items: StagedActionCartItem[]) =>
  items.map((it, idx) => ({
    actionType: it.actionType,
    stepId: `cart_${idx + 1}`,
    parameters: it.parameters,
  }));

/** Puts the written actions back where they were before the scenario took them. */
function restoreWritten(cart: StagedActionCartItem[], partial: PartialStaging): StagedActionCartItem[] {
  const known = new Map([...cart, ...partial.written].map((it) => [it.id, it]));
  const submitted = partial.order.flatMap((id) => known.get(id) ?? []);
  return [...submitted, ...cart.filter((it) => !partial.order.includes(it.id))];
}

interface WorkshopActionCartDrawerProps {
  open: boolean;
  onClose: () => void;
  ontology: CompiledOntology;
  session: SessionConfig;
  items: StagedActionCartItem[];
  onUpdateItems: (updater: (prev: StagedActionCartItem[]) => StagedActionCartItem[]) => void;
  partialStaging: PartialStaging | null;
  onPartialStaging: (partial: PartialStaging | null) => void;
  cartMeta?: WorkshopActionCartRecord | null;
  sharedCarts?: WorkshopCartSummary[];
  versionConflict?: boolean;
  onSelectCart?: (cartId: string) => void;
  onSaveCollaborators?: (collaborators: string[]) => Promise<void>;
  onReloadCart?: () => Promise<void>;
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
  partialStaging,
  onPartialStaging,
  cartMeta,
  sharedCarts = [],
  versionConflict = false,
  onSelectCart,
  onSaveCollaborators,
  onReloadCart,
  onCommitted,
  onScenarioStaged,
}: WorkshopActionCartDrawerProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const [scenarioName, setScenarioName] = useState("");
  const [collabInput, setCollabInput] = useState("");
  const [busy, setBusy] = useState<"" | "revalidate" | "commit" | "scenario" | "discard" | "collab">("");
  const [lastError, setLastError] = useState("");

  useEffect(() => {
    setCollabInput((cartMeta?.collaborators ?? []).join(", "));
  }, [cartMeta?.id, cartMeta?.collaborators]);

  const invalidCount = items.filter((i) => i.validationStatus === "INVALID").length;
  const validatingCount = items.filter((i) => i.validationStatus === "VALIDATING").length;
  const blocked = busy !== "" || invalidCount > 0 || validatingCount > 0 || versionConflict;
  const unfinished = partialStaging?.createdByCart ? partialStaging : null;
  const isOwner = !cartMeta || !session.actor || cartMeta.ownerId === session.actor;

  const run = async (kind: Exclude<typeof busy, "">, task: () => Promise<void>) => {
    setBusy(kind);
    setLastError("");
    try {
      await task();
    } catch (e) {
      setLastError(translateApiError(e, t));
    } finally {
      setBusy("");
    }
  };

  const validateItems = async (list: StagedActionCartItem[], scenarioId: string) => {
    const ids = new Set(list.map((it) => it.id));
    onUpdateItems((prev) =>
      prev.map((it) => (ids.has(it.id) ? { ...it, validationStatus: "VALIDATING", validationError: undefined } : it)),
    );
    const cfg = { ...session, scenarioId };
    const errors = new Map<string, string>();
    await Promise.all(
      list.map(async (it) => {
        try {
          await validateAction(cfg, it.actionType, it.parameters);
        } catch (e) {
          errors.set(it.id, translateApiError(e, t));
        }
      }),
    );
    onUpdateItems((prev) =>
      prev.map((it) =>
        ids.has(it.id)
          ? { ...it, validationStatus: errors.has(it.id) ? "INVALID" : "VALID", validationError: errors.get(it.id) }
          : it,
      ),
    );
  };

  const revalidateAll = () =>
    run("revalidate", () => validateItems(items, unfinished?.scenarioId ?? session.scenarioId));

  const commitAtomicBatch = async () => {
    const batch = items;
    const res = await applyHeterogeneousActionBatch(session, toBatchRequests(batch), { atomic: true, returnEdits: true });
    if (res.failed > 0) {
      const firstErr = res.results.find((r) => r.errorCode || r.message);
      setLastError(firstErr?.message || firstErr?.errorCode || "Batch commit failed");
      return;
    }
    toast(t("viewsDossiersWorkshop.actionCartCommitSuccess", { count: batch.length }), { tone: "success" });
    onUpdateItems(() => []);
    onCommitted?.();
    onClose();
  };

  /**
   * Writes the cart to a CoW Scenario atomically via applyBatch(atomic: true) using PostgreSQL
   * SAVEPOINT rollback so any failing step leaves zero partial edits in the scenario.
   */
  const writeToScenario = async (target: StagingTarget): Promise<number> => {
    const batch = items;
    const earlier = partialStaging?.scenarioId === target.scenarioId ? partialStaging : null;
    const errors = new Map<string, string>();
    if (batch.length > 0) {
      const res = await applyHeterogeneousActionBatch(session, toBatchRequests(batch), {
        atomic: true,
        scenarioId: target.scenarioId,
      });
      batch.forEach((it, idx) => {
        const result = res.results.find((r) => r.index === idx);
        if (result?.errorCode || result?.message) {
          errors.set(it.id, result.message || translateApiError({ errorCode: result.errorCode }, t));
        } else if (!result?.status && !result?.actionRid) {
          errors.set(it.id, t("viewsDossiersWorkshop.actionCartNoResult"));
        }
      });
    }
    const newlyWritten = batch.filter((it) => !errors.has(it.id));
    const written = [...(earlier?.written ?? []), ...newlyWritten];
    const writtenIds = new Set(newlyWritten.map((it) => it.id));
    onUpdateItems((prev) =>
      prev
        .filter((it) => !writtenIds.has(it.id))
        .map((it) =>
          errors.has(it.id) ? { ...it, validationStatus: "INVALID", validationError: errors.get(it.id) } : it,
        ),
    );
    if (errors.size > 0) {
      if (newlyWritten.length === 0) setLastError(t("viewsDossiersWorkshop.actionCartNothingWritten"));
      if (written.length > 0) {
        const submitted = batch.map((it) => it.id);
        const order = [...(earlier?.order ?? []), ...submitted.filter((id) => !earlier?.order.includes(id))];
        onPartialStaging({ ...target, written, order });
      }
      if (newlyWritten.length > 0) onCommitted?.();
      return written.length;
    }

    onPartialStaging(null);
    toast(
      t(
        target.createdByCart
          ? "viewsDossiersWorkshop.actionCartStageSuccess"
          : "viewsDossiersWorkshop.actionCartScenarioApplied",
        { count: written.length, scenario: target.scenarioName },
      ),
      { tone: "success" },
    );
    if (target.createdByCart) {
      setScenarioName("");
      onScenarioStaged?.(target.scenarioId);
    }
    onCommitted?.();
    onClose();
    return written.length;
  };

  const commitCart = () =>
    run("commit", async () => {
      if (!session.scenarioId) {
        await commitAtomicBatch();
        return;
      }
      await writeToScenario({
        scenarioId: session.scenarioId,
        scenarioName: session.scenarioId,
        createdByCart: false,
      });
    });

  const stageIntoNewScenario = () =>
    run("scenario", async () => {
      const name = scenarioName.trim() || `Workshop Plan ${new Date().toISOString().slice(11, 19)}`;
      const sc = await createScenario(session, name, "Staged atomically from Workshop Action Cart");
      const target = { scenarioId: sc.scenarioId, scenarioName: sc.name || sc.scenarioId, createdByCart: true };
      let failure: unknown;
      let written = 0;
      try {
        written = await writeToScenario(target);
      } catch (e) {
        failure = e;
      }
      if (written > 0) return;
      try {
        await transitionScenario(session, target.scenarioId, "discard");
      } catch (e) {
        setLastError(
          t("viewsDossiersWorkshop.actionCartDiscardFailed", {
            scenario: `${target.scenarioName} (${target.scenarioId})`,
            reason: translateApiError(e, t),
          }),
        );
        return;
      }
      if (failure) throw failure;
    });

  const continueInScenario = (partial: PartialStaging) =>
    run("scenario", async () => {
      await writeToScenario({
        scenarioId: partial.scenarioId,
        scenarioName: partial.scenarioName,
        createdByCart: partial.createdByCart,
      });
    });

  const discardScenario = (partial: PartialStaging) =>
    run("discard", async () => {
      try {
        await transitionScenario(session, partial.scenarioId, "discard");
      } catch (e) {
        if (e instanceof ApiError && (e.status === 404 || e.status === 409)) onPartialStaging(null);
        setLastError(
          t("viewsDossiersWorkshop.actionCartDiscardFailed", {
            scenario: `${partial.scenarioName} (${partial.scenarioId})`,
            reason: translateApiError(e, t),
          }),
        );
        return;
      }
      onPartialStaging(null);
      onUpdateItems((prev) => restoreWritten(prev, partial));
      await validateItems(restoreWritten(items, partial), session.scenarioId);
    });

  const handleSaveCollaborators = () =>
    run("collab", async () => {
      if (!onSaveCollaborators) return;
      const list = collabInput
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);
      await onSaveCollaborators(list);
      toast(t("viewsDossiersWorkshop.actionCartCollaboratorsSaved"), { tone: "success" });
    });

  return (
    <Drawer
      open={open}
      onClose={onClose}
      title={t("viewsDossiersWorkshop.actionCartDrawerTitle")}
      subtitle={t("viewsDossiersWorkshop.actionCartDrawerSubtitle")}
      width={620}
    >
      <div className="flex flex-col gap-3.5" data-testid="workshop-action-cart-drawer">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="flex items-center gap-1.5 flex-wrap">
            <Badge tone="blue" mono data-testid="action-cart-capacity-badge">
              <ShoppingCart size={11} /> {t("kineticFederationAndParams.cartCapacityBadge", { count: items.length })}
            </Badge>
            {cartMeta && cartMeta.version > 0 && (
              <Badge tone="neutral" mono data-testid="action-cart-version-badge">
                {t("viewsDossiersWorkshop.actionCartVersionBadge", { version: cartMeta.version })}
              </Badge>
            )}
            {cartMeta && cartMeta.collaborators.length > 0 && (
              <Badge tone="ai">
                <Users size={11} /> {t("viewsDossiersWorkshop.actionCartSharedBadge")} ({cartMeta.collaborators.length})
              </Badge>
            )}
            {invalidCount > 0 && (
              <Badge tone="red">
                <XCircle size={11} /> {invalidCount}
              </Badge>
            )}
          </div>
          <div className="flex items-center gap-1.5">
            {onReloadCart && (
              <Button
                size="xs"
                variant="default"
                icon={<RefreshCw size={11} />}
                disabled={busy !== ""}
                onClick={() => void onReloadCart()}
                data-testid="action-cart-sync-btn"
              >
                {t("viewsDossiersWorkshop.actionCartReloadLatest")}
              </Button>
            )}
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

        {sharedCarts.length > 1 && onSelectCart && (
          <div className="flex items-center gap-2">
            <FieldLabel>{t("viewsDossiersWorkshop.actionCartSwitchLabel")}</FieldLabel>
            <Select
              className="flex-1"
              value={cartMeta?.id || ""}
              onChange={(e) => onSelectCart(e.target.value)}
              data-testid="action-cart-switcher"
            >
              {sharedCarts.map((sc) => (
                <option key={sc.id} value={sc.id}>
                  {sc.ownerId === session.actor
                    ? t("viewsDossiersWorkshop.actionCartOwnLabel")
                    : t("viewsDossiersWorkshop.actionCartSharedByLabel", { owner: sc.ownerId })}{" "}
                  (v{sc.version} · {sc.itemCount})
                </option>
              ))}
            </Select>
          </div>
        )}

        {versionConflict && (
          <Callout tone="warning" title={t("viewsDossiersWorkshop.actionCartConflictTitle")}>
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <span>{t("errors.CART_VERSION_CONFLICT")}</span>
              {onReloadCart && (
                <Button size="xs" variant="primary" onClick={() => void onReloadCart()} data-testid="action-cart-reload-conflict">
                  {t("viewsDossiersWorkshop.actionCartReloadLatest")}
                </Button>
              )}
            </div>
          </Callout>
        )}

        {lastError && <Callout tone="danger">{lastError}</Callout>}

        {onSaveCollaborators && isOwner && (
          <div
            className="rounded-lg border p-2.5 flex flex-col gap-1.5"
            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            data-testid="action-cart-collaborators-panel"
          >
            <FieldLabel>{t("viewsDossiersWorkshop.actionCartCollaboratorsLabel")}</FieldLabel>
            <div className="flex items-center gap-2">
              <Input
                className="flex-1"
                value={collabInput}
                onChange={(e) => setCollabInput(e.target.value)}
                placeholder={t("viewsDossiersWorkshop.actionCartCollaboratorsPlaceholder")}
                data-testid="action-cart-collaborators-input"
              />
              <Button
                size="xs"
                variant="default"
                icon={<Users size={11} />}
                disabled={busy !== ""}
                onClick={() => void handleSaveCollaborators()}
                data-testid="action-cart-collaborators-save"
              >
                {t("viewsDossiersWorkshop.actionCartSaveCollaborators")}
              </Button>
            </div>
          </div>
        )}

        {partialStaging && (
          <div data-testid="action-cart-partial-staging">
            <Callout
              tone="warning"
              title={t("viewsDossiersWorkshop.actionCartPartialTitle", {
                scenario: partialStaging.scenarioName,
                count: partialStaging.written.length,
              })}
            >
              <div className="flex flex-col gap-2">
                <ul className="list-disc pl-4 max-h-[160px] overflow-y-auto text-[12px]">
                  {partialStaging.written.map((it) => (
                    <li key={it.id}>
                      {it.label || resolveLabel(ontology.actionTypes?.[it.actionType], locale, it.actionType)}{" "}
                      <span className="font-mono-num text-[11px] break-all">{JSON.stringify(it.parameters)}</span>
                    </li>
                  ))}
                </ul>
                <div>
                  {t(
                    unfinished
                      ? "viewsDossiersWorkshop.actionCartPartialHintNew"
                      : "viewsDossiersWorkshop.actionCartPartialHintSelected",
                  )}
                </div>
                {unfinished && (
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      variant="primary"
                      size="sm"
                      icon={<Layers size={12} />}
                      disabled={blocked}
                      onClick={() => void continueInScenario(unfinished)}
                      data-testid="action-cart-continue-scenario"
                    >
                      {t(
                        items.length > 0
                          ? "viewsDossiersWorkshop.actionCartContinueScenario"
                          : "viewsDossiersWorkshop.actionCartKeepScenario",
                      )}
                    </Button>
                    <Button
                      variant="default"
                      size="sm"
                      icon={<Trash2 size={12} />}
                      disabled={busy !== ""}
                      onClick={() => void discardScenario(unfinished)}
                      data-testid="action-cart-discard-scenario"
                    >
                      {t("viewsDossiersWorkshop.actionCartDiscardScenario")}
                    </Button>
                  </div>
                )}
              </div>
            </Callout>
          </div>
        )}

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
                      {item.addedBy && (
                        <span className="text-[10.5px]" style={{ color: "var(--text-faint)" }}>
                          · {item.addedBy}
                        </span>
                      )}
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

        {items.length > 0 && !unfinished && (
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
            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
              {t("viewsDossiersWorkshop.actionCartAtomicScenarioHint")}
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <Button
                variant="primary"
                size="sm"
                icon={<Play size={12} />}
                disabled={blocked}
                onClick={() => void commitCart()}
                data-testid="action-cart-commit-batch"
              >
                {t(
                  session.scenarioId
                    ? "viewsDossiersWorkshop.actionCartCommitToScenario"
                    : "viewsDossiersWorkshop.actionCartCommitBatch",
                )}
              </Button>
              <Button
                variant="default"
                size="sm"
                icon={<Layers size={12} />}
                disabled={blocked}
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
