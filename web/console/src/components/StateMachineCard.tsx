import { ArrowRight, CheckCircle2, GitCommitHorizontal, Lock, ShieldAlert } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Badge, Button, Callout, Card, CardBody, CardHeader } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel } from "../i18n/ontology";
import type { CompiledOntology, ObjectType, ObjectView, StateMachineSpec } from "../types";

export function StateMachineContractCard({
  ontology,
  objectType,
  onSelectAction,
}: {
  ontology: CompiledOntology;
  objectType: ObjectType;
  onSelectAction?: (actionApiName: string) => void;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const sm = objectType.stateMachine;
  if (!sm) return null;

  const prop = objectType.properties[sm.property];
  const isBlock = (sm.enforceOnSync || "WARN").toUpperCase() === "BLOCK";
  const states: string[] = [];
  const addState = (s: string) => {
    if (s && !states.includes(s)) states.push(s);
  };
  addState(sm.initial);
  for (const tr of sm.transitions) {
    for (const f of tr.from) addState(f);
    addState(tr.to);
  }
  for (const ts of sm.terminalStates ?? []) addState(ts);
  const terminalSet = new Set(sm.terminalStates ?? []);

  return (
    <Card data-testid="state-machine-contract-card">
      <CardHeader
        title={
          <>
            <GitCommitHorizontal size={14} style={{ color: "var(--accent)" }} />
            {t("stateMachine.cardTitle")}
          </>
        }
        action={
          <Badge tone={isBlock ? "red" : "amber"}>
            {isBlock ? t("stateMachine.syncBlock") : t("stateMachine.syncWarn")}
          </Badge>
        }
      />
      <CardBody className="flex flex-col gap-3">
        <div className="grid grid-cols-1 md:grid-cols-3 gap-2.5 text-[12px]">
          <div className="rounded-lg border px-3 py-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
            <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("stateMachine.propertyLabel")}</div>
            <div className="mt-1 font-mono-num font-semibold">
              {resolveLabel(prop, locale, sm.property)} ({sm.property})
            </div>
          </div>
          <div className="rounded-lg border px-3 py-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
            <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("stateMachine.initialLabel")}</div>
            <div className="mt-1">
              <Badge tone="blue" mono>{resolveEnumLabel(sm.initial, prop, ontology, locale).label}</Badge>
            </div>
          </div>
          <div className="rounded-lg border px-3 py-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
            <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("stateMachine.terminalLabel")}</div>
            <div className="mt-1 flex flex-wrap gap-1">
              {(sm.terminalStates ?? []).length > 0 ? (
                (sm.terminalStates ?? []).map((ts) => (
                  <Badge key={ts} tone="neutral" mono>
                    <Lock size={10} className="mr-0.5 inline" />
                    {resolveEnumLabel(ts, prop, ontology, locale).label}
                  </Badge>
                ))
              ) : (
                <span className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>—</span>
              )}
            </div>
          </div>
        </div>

        {/* Visual state pills overview */}
        <div className="flex flex-wrap items-center gap-1.5 rounded-lg border px-3 py-2" style={{ borderColor: "var(--border-subtle)" }}>
          {states.map((st, idx) => (
            <span key={st} className="inline-flex items-center gap-1.5">
              <Badge tone={st === sm.initial ? "blue" : terminalSet.has(st) ? "green" : "amber"} mono>
                {resolveEnumLabel(st, prop, ontology, locale).label}
              </Badge>
              {idx < states.length - 1 && <ArrowRight size={11} style={{ color: "var(--text-muted)" }} />}
            </span>
          ))}
        </div>

        {/* Transitions matrix */}
        <div className="overflow-x-auto">
          <div className="text-[11.5px] font-semibold mb-1.5" style={{ color: "var(--text-secondary)" }}>
            {t("stateMachine.transitionsHeading")}
          </div>
          <table className="w-full text-left text-[12px] border-collapse">
            <thead>
              <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                <th className="py-1.5 pr-3 font-medium">{t("stateMachine.fromCol")}</th>
                <th className="py-1.5 pr-3 font-medium">{t("stateMachine.toCol")}</th>
                <th className="py-1.5 font-medium">{t("stateMachine.actionsCol")}</th>
              </tr>
            </thead>
            <tbody>
              {sm.transitions.map((tr, i) => (
                <tr key={i} className="border-b last:border-b-0" style={{ borderColor: "var(--border-subtle)" }}>
                  <td className="py-2 pr-3">
                    <div className="flex flex-wrap gap-1">
                      {tr.from.map((f) => (
                        <Badge key={f} tone="neutral" mono>
                          {resolveEnumLabel(f, prop, ontology, locale).label}
                        </Badge>
                      ))}
                    </div>
                  </td>
                  <td className="py-2 pr-3">
                    <Badge tone={terminalSet.has(tr.to) ? "green" : "blue"} mono>
                      {resolveEnumLabel(tr.to, prop, ontology, locale).label}
                    </Badge>
                  </td>
                  <td className="py-2">
                    {tr.allowedActions && tr.allowedActions.length > 0 ? (
                      <div className="flex flex-wrap gap-1">
                        {tr.allowedActions.map((actName) => {
                          const act = ontology.actionTypes?.[actName];
                          const label = resolveLabel(act, locale, actName);
                          return onSelectAction ? (
                            <button
                              key={actName}
                              type="button"
                              onClick={() => onSelectAction(actName)}
                              className="inline-flex items-center bg-transparent border-0 p-0 cursor-pointer"
                            >
                              <Badge tone="blue" mono>{label}</Badge>
                            </button>
                          ) : (
                            <Badge key={actName} tone="blue" mono>{label}</Badge>
                          );
                        })}
                      </div>
                    ) : (
                      <span className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                        {t("stateMachine.anyAction")}
                      </span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </CardBody>
    </Card>
  );
}

export function ObjectLifecycleStateBar({
  ontology,
  objectType,
  object,
  onTriggerTransitionAction,
}: {
  ontology: CompiledOntology;
  objectType: ObjectType;
  object: ObjectView;
  onTriggerTransitionAction: (actionApiName: string, targetState: string) => void;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const sm: StateMachineSpec | undefined = objectType.stateMachine;
  if (!sm) return null;

  const prop = objectType.properties[sm.property];
  const curState = String(object.properties?.[sm.property] ?? "");
  const isTerminal = (sm.terminalStates ?? []).includes(curState);

  const outgoing: Array<{ target: string; actionName: string; actionLabel: string }> = [];
  const seen = new Set<string>();
  if (!isTerminal) {
    for (const tr of sm.transitions) {
      if (!tr.from.includes(curState)) continue;
      const acts = tr.allowedActions && tr.allowedActions.length > 0 ? tr.allowedActions : [];
      for (const actName of acts) {
        const key = `${actName}->${tr.to}`;
        if (seen.has(key)) continue;
        seen.add(key);
        const act = ontology.actionTypes?.[actName];
        outgoing.push({
          target: tr.to,
          actionName: actName,
          actionLabel: resolveLabel(act, locale, actName),
        });
      }
    }
  }

  return (
    <div
      className="rounded-lg border p-3 flex flex-col gap-2"
      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
      data-testid="object-lifecycle-state-bar"
    >
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="flex items-center gap-1.5 text-[12px] font-semibold">
          <GitCommitHorizontal size={13} style={{ color: "var(--accent)" }} />
          <span>{t("stateMachine.currentStateTitle")}</span>
        </div>
        <Badge tone={isTerminal ? "green" : "blue"} mono>
          {isTerminal ? <CheckCircle2 size={11} className="mr-1 inline" /> : null}
          {curState ? resolveEnumLabel(curState, prop, ontology, locale).label : "—"}
        </Badge>
      </div>

      {isTerminal ? (
        <Callout tone="info">
          <span className="inline-flex items-center gap-1.5 text-[12px]">
            <ShieldAlert size={13} />
            {t("stateMachine.terminalNotice")}
          </span>
        </Callout>
      ) : outgoing.length > 0 ? (
        <div className="flex flex-col gap-1.5">
          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
            {t("stateMachine.allowedTransitionsLabel")}
          </div>
          <div className="flex flex-wrap gap-1.5">
            {outgoing.map((item) => (
              <Button
                key={`${item.actionName}-${item.target}`}
                size="xs"
                variant="primary"
                icon={<ArrowRight size={11} />}
                onClick={() => onTriggerTransitionAction(item.actionName, item.target)}
                data-testid={`state-transition-btn-${item.target}`}
              >
                {item.actionLabel} · {t("stateMachine.quickActionBtn", { target: resolveEnumLabel(item.target, prop, ontology, locale).label })}
              </Button>
            ))}
          </div>
        </div>
      ) : (
        <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
          {t("stateMachine.noTransitionsAvailable")}
        </div>
      )}
    </div>
  );
}
