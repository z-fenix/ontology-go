import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { listActionApprovals, type SessionConfig } from "../api";
import { ActionApprovalCenter } from "../components/ActionApprovalCenter";
import { AgentApprovalCenter, listAgentItems } from "../components/AgentApprovalCenter";
import { SegmentedControl, Select, Spinner } from "../design-system";
import type { OntologySummary } from "../types";
import type { ApprovalTarget } from "../utils/portalLink";

type ApprovalKind = ApprovalTarget["kind"];
/**
 * How many approvals the user can do something about; a number that is missing could not be determined. listed counts
 * the pending ones that they can see, also those that wait for others.
 */
type PendingCounts = Partial<Record<ApprovalKind, number>> & { listed: number };

async function countPending(cfg: SessionConfig): Promise<PendingCounts> {
  const [actions, agents] = await Promise.allSettled([
    listActionApprovals(cfg, "PENDING_APPROVAL"),
    listAgentItems(cfg, "pending").then((list) => list.length),
  ]);
  return {
    actions: actions.status === "fulfilled" ? actions.value.filter((r) => r.canDecide).length : undefined,
    agents: agents.status === "fulfilled" ? agents.value : undefined,
    listed: (actions.status === "fulfilled" ? actions.value.length : 0) + (agents.status === "fulfilled" ? agents.value : 0),
  };
}

const total = (c: PendingCounts | undefined) => (c?.actions ?? 0) + (c?.agents ?? 0);

/** The approvals of the portal, one ontology at a time: opened at a linked one, or where something is pending. */
export function PortalApprovalsView({
  session,
  ontologies,
  target,
}: {
  session: SessionConfig;
  ontologies: OntologySummary[];
  target?: ApprovalTarget;
}) {
  const { t } = useTranslation();
  const [selected, setSelected] = useState<{ ontology: string; kind: ApprovalKind } | null>(target ?? null);
  const [pending, setPending] = useState<Record<string, PendingCounts>>({});

  const names = useMemo(() => {
    const known = ontologies.length > 0 ? ontologies.map((o) => o.apiName) : [session.ontology];
    return target && !known.includes(target.ontology) ? [target.ontology, ...known] : known;
  }, [ontologies, session.ontology, target]);

  useEffect(() => {
    let cancelled = false;
    void Promise.all(
      names.map(async (name) => [name, await countPending({ ...session, ontology: name, branch: "main", scenarioId: "" })] as const),
    ).then((counted) => {
      if (cancelled) return;
      const counts = Object.fromEntries(counted);
      setPending(counts);
      setSelected((prev) => {
        if (prev && names.includes(prev.ontology)) return prev;
        const ontology =
          names.find((name) => total(counts[name]) > 0) ??
          names.find((name) => counts[name].listed > 0) ??
          (names.includes(session.ontology) ? session.ontology : names[0]);
        return { ontology, kind: !counts[ontology].actions && counts[ontology].agents ? "agents" : "actions" };
      });
    });
    return () => {
      cancelled = true;
    };
  }, [names, session]);

  const ontology = selected?.ontology ?? "";
  const scoped = useMemo<SessionConfig>(() => ({ ...session, ontology, branch: "main", scenarioId: "" }), [session, ontology]);
  const recount = useCallback(() => {
    void countPending(scoped).then((counts) => setPending((prev) => ({ ...prev, [scoped.ontology]: counts })));
  }, [scoped]);

  if (!selected) {
    return (
      <div className="py-16 text-center">
        <Spinner />
      </div>
    );
  }

  const withCount = (label: string, count: number) => (count > 0 ? t("portal.approvalsPendingCount", { label, count }) : label);
  const linkedId = target && target.ontology === ontology && target.kind === selected.kind ? target.id : undefined;

  return (
    <div className="max-w-[1100px] mx-auto flex flex-col gap-4" data-testid="portal-stage-approvals">
      <div className="flex items-center justify-between gap-3 flex-wrap">
        <SegmentedControl
          value={selected.kind}
          onChange={(kind) => setSelected({ ontology, kind })}
          options={[
            { value: "actions", label: withCount(t("portal.approvalsKindActions"), pending[ontology]?.actions ?? 0) },
            { value: "agents", label: withCount(t("portal.approvalsKindAgents"), pending[ontology]?.agents ?? 0) },
          ]}
        />
        <Select
          aria-label={t("portal.approvalsOntology")}
          value={ontology}
          onChange={(e) => setSelected({ ontology: e.target.value, kind: selected.kind })}
        >
          {names.map((name) => (
            <option key={name} value={name}>
              {withCount(ontologies.find((o) => o.apiName === name)?.displayName || name, total(pending[name]))}
            </option>
          ))}
        </Select>
      </div>
      {selected.kind === "actions" ? (
        <ActionApprovalCenter session={scoped} linkedId={linkedId} onApprovalsChanged={recount} />
      ) : (
        <AgentApprovalCenter session={scoped} linkedId={linkedId} onApprovalsChanged={recount} />
      )}
    </div>
  );
}
