import { ArrowRight, Play, ShieldCheck, Sparkles } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { listIAMUsersBrief, simulateAccessImpact, type SessionConfig } from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  FieldLabel,
  Input,
  Select,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { AccessSimulateResult, OntologySummary } from "../types";

interface AccessWhatIfSimulatorPanelProps {
  session: SessionConfig;
  ontologies?: OntologySummary[];
}

function parseCSVList(raw: string): string[] {
  return raw
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
}

export function AccessWhatIfSimulatorPanel({
  session,
  ontologies = [],
}: AccessWhatIfSimulatorPanelProps) {
  const { t } = useTranslation();

  const [users, setUsers] = useState<
    Array<{ id: string; username: string; displayName?: string }>
  >([]);
  const [userId, setUserId] = useState<string>("");
  const [ontology, setOntology] = useState<string>(
    session.ontology || ontologies[0]?.apiName || "supply_chain",
  );
  const [addGroups, setAddGroups] = useState("");
  const [removeGroups, setRemoveGroups] = useState("");
  const [addRoles, setAddRoles] = useState("");
  const [removeRoles, setRemoveRoles] = useState("");
  const [addMarkings, setAddMarkings] = useState("");
  const [removeMarkings, setRemoveMarkings] = useState("");

  const [running, setRunning] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<AccessSimulateResult | null>(null);

  useEffect(() => {
    let active = true;
    listIAMUsersBrief(session)
      .then((list) => {
        if (!active) return;
        setUsers(list);
        if (!userId && list.length > 0) {
          const nonAdmin = list.find((u) => u.username !== "alice") ?? list[0];
          setUserId(nonAdmin.id);
        }
      })
      .catch(() => {
        // user can still type username manually
      });
    return () => {
      active = false;
    };
  }, [session]);

  const handleRun = async () => {
    if (!userId.trim() || !ontology.trim()) return;
    setRunning(true);
    setError("");
    try {
      const res = await simulateAccessImpact(session, {
        userId: userId.trim(),
        ontology: ontology.trim(),
        addGroups: parseCSVList(addGroups),
        removeGroups: parseCSVList(removeGroups),
        addRoles: parseCSVList(addRoles),
        removeRoles: parseCSVList(removeRoles),
        addMarkings: parseCSVList(addMarkings),
        removeMarkings: parseCSVList(removeMarkings),
      });
      setResult(res);
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setRunning(false);
    }
  };

  const renderDeltaList = (title: string, gained: string[], lost: string[], testId: string) => (
    <div
      className="rounded-xl border p-3.5 flex flex-col gap-2"
      style={{ borderColor: "var(--border-subtle)" }}
      data-testid={testId}
    >
      <div className="text-[12px] font-semibold">{title}</div>
      {gained.length === 0 && lost.length === 0 ? (
        <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
          {t("securityGovernance.noDelta")}
        </div>
      ) : (
        <div className="flex flex-col gap-2">
          {gained.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-[11px] font-medium" style={{ color: "var(--green)" }}>
                + {t("securityGovernance.gainedLabel")}:
              </span>
              {gained.map((item) => (
                <Badge key={`g-${item}`} tone="green" mono>
                  +{item}
                </Badge>
              ))}
            </div>
          )}
          {lost.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-[11px] font-medium" style={{ color: "var(--red)" }}>
                - {t("securityGovernance.lostLabel")}:
              </span>
              {lost.map((item) => (
                <Badge key={`l-${item}`} tone="red" mono>
                  -{item}
                </Badge>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );

  return (
    <div className="flex flex-col gap-4" data-testid="access-whatif-panel">
      {error && (
        <Callout tone="danger">
          {error}
        </Callout>
      )}

      <Card>
        <CardHeader
          title={
            <div className="flex items-center gap-2 flex-wrap">
              <Sparkles size={15} />
              <span>{t("securityGovernance.whatIfTitle")}</span>
              <Badge tone="blue">{t("securityGovernance.zeroSideEffectsBadge")}</Badge>
            </div>
          }
          subtitle={t("securityGovernance.whatIfSubtitle")}
        />
        <CardBody className="flex flex-col gap-3.5">
          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <div>
              <FieldLabel required>{t("securityGovernance.fieldUser")}</FieldLabel>
              {users.length > 0 ? (
                <Select
                  className="w-full"
                  value={userId}
                  onChange={(e) => setUserId(e.target.value)}
                  data-testid="whatif-select-user"
                >
                  {users.map((u) => (
                    <option key={u.id} value={u.id}>
                      {u.username}
                      {u.displayName ? ` (${u.displayName})` : ""}
                    </option>
                  ))}
                </Select>
              ) : (
                <Input
                  className="w-full font-mono"
                  value={userId}
                  onChange={(e) => setUserId(e.target.value)}
                  placeholder="bob"
                  data-testid="whatif-select-user"
                />
              )}
            </div>
            <div>
              <FieldLabel required>{t("securityGovernance.fieldOntology")}</FieldLabel>
              {ontologies.length > 0 ? (
                <Select
                  className="w-full font-mono"
                  value={ontology}
                  onChange={(e) => setOntology(e.target.value)}
                  data-testid="whatif-select-ontology"
                >
                  {ontologies.map((o) => (
                    <option key={o.apiName} value={o.apiName}>
                      {o.apiName}
                    </option>
                  ))}
                </Select>
              ) : (
                <Input
                  className="w-full font-mono"
                  value={ontology}
                  onChange={(e) => setOntology(e.target.value)}
                  data-testid="whatif-select-ontology"
                />
              )}
            </div>
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <div>
              <FieldLabel>{t("securityGovernance.fieldAddGroups")}</FieldLabel>
              <Input
                className="w-full font-mono"
                value={addGroups}
                onChange={(e) => setAddGroups(e.target.value)}
                placeholder="sys_admin, ops_managers"
                data-testid="whatif-add-groups"
              />
            </div>
            <div>
              <FieldLabel>{t("securityGovernance.fieldRemoveGroups")}</FieldLabel>
              <Input
                className="w-full font-mono"
                value={removeGroups}
                onChange={(e) => setRemoveGroups(e.target.value)}
                placeholder="maintenance_crew"
                data-testid="whatif-remove-groups"
              />
            </div>
            <div>
              <FieldLabel>{t("securityGovernance.fieldAddRoles")}</FieldLabel>
              <Input
                className="w-full font-mono"
                value={addRoles}
                onChange={(e) => setAddRoles(e.target.value)}
                placeholder="platform_admin"
                data-testid="whatif-add-roles"
              />
            </div>
            <div>
              <FieldLabel>{t("securityGovernance.fieldRemoveRoles")}</FieldLabel>
              <Input
                className="w-full font-mono"
                value={removeRoles}
                onChange={(e) => setRemoveRoles(e.target.value)}
                placeholder="workbench_operator"
                data-testid="whatif-remove-roles"
              />
            </div>
            <div>
              <FieldLabel>{t("securityGovernance.fieldAddMarkings")}</FieldLabel>
              <Input
                className="w-full font-mono"
                value={addMarkings}
                onChange={(e) => setAddMarkings(e.target.value)}
                placeholder="COMPARTMENT:FINANCE, CLASSIFICATION:TOP_SECRET"
                data-testid="whatif-add-markings"
              />
            </div>
            <div>
              <FieldLabel>{t("securityGovernance.fieldRemoveMarkings")}</FieldLabel>
              <Input
                className="w-full font-mono"
                value={removeMarkings}
                onChange={(e) => setRemoveMarkings(e.target.value)}
                placeholder="COMPARTMENT:DEFENSE"
                data-testid="whatif-remove-markings"
              />
            </div>
          </div>

          <div className="flex justify-end">
            <Button
              variant="primary"
              icon={<Play size={13} />}
              loading={running}
              onClick={() => void handleRun()}
              data-testid="btn-run-whatif"
            >
              {t("securityGovernance.btnRunSim")}
            </Button>
          </div>
        </CardBody>
      </Card>

      {result && (
        <div className="flex flex-col gap-4" data-testid="whatif-result">
          {/* Before / After Identity Comparison */}
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            {[
              { title: t("securityGovernance.beforeHeading"), snap: result.before, tone: "neutral" as const },
              { title: t("securityGovernance.afterHeading"), snap: result.after, tone: "blue" as const },
            ].map(({ title, snap, tone }) => (
              <Card key={title}>
                <CardHeader
                  title={
                    <div className="flex items-center gap-2">
                      <ShieldCheck size={14} />
                      <span>{title}</span>
                      <Badge tone={tone} mono>
                        {snap.username}
                      </Badge>
                    </div>
                  }
                />
                <CardBody className="flex flex-col gap-2 text-[12px]">
                  <div className="flex items-center gap-2">
                    <span style={{ color: "var(--text-muted)" }}>
                      {t("securityGovernance.clearanceLabel")}:
                    </span>
                    <Badge tone="amber" mono>
                      {snap.clearance}
                    </Badge>
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span style={{ color: "var(--text-muted)" }}>
                      {t("securityGovernance.groupsLabel")}:
                    </span>
                    {snap.groups.length === 0 ? (
                      <span>—</span>
                    ) : (
                      snap.groups.map((g) => (
                        <Badge key={g} tone="neutral" mono>
                          {g}
                        </Badge>
                      ))
                    )}
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span style={{ color: "var(--text-muted)" }}>
                      {t("securityGovernance.rolesLabel")}:
                    </span>
                    {snap.roles.length === 0 ? (
                      <span>—</span>
                    ) : (
                      snap.roles.map((r) => (
                        <Badge key={r} tone="blue" mono>
                          {r}
                        </Badge>
                      ))
                    )}
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span style={{ color: "var(--text-muted)" }}>
                      {t("securityGovernance.markingsLabel")}:
                    </span>
                    {snap.markings.length === 0 ? (
                      <span>—</span>
                    ) : (
                      snap.markings.map((m) => (
                        <Badge key={m} tone="ai" mono>
                          {m}
                        </Badge>
                      ))
                    )}
                  </div>
                </CardBody>
              </Card>
            ))}
          </div>

          {/* 4 Impact Diff Grids */}
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            {renderDeltaList(
              t("securityGovernance.sectionObjectTypes"),
              result.gainedObjectTypes,
              result.lostObjectTypes,
              "whatif-delta-objecttypes",
            )}
            {renderDeltaList(
              t("securityGovernance.sectionProperties"),
              result.unlockedProperties,
              result.newlyRedactedProperties,
              "whatif-delta-properties",
            )}
            {renderDeltaList(
              t("securityGovernance.sectionWorkshop"),
              [...result.gainedWorkshopApps, ...result.gainedWorkshopPages],
              [...result.lostWorkshopApps, ...result.lostWorkshopPages],
              "whatif-delta-workshop",
            )}
            {renderDeltaList(
              t("securityGovernance.sectionActions"),
              result.gainedActions,
              result.lostActions,
              "whatif-delta-actions",
            )}
          </div>

          {/* Restricted View & Sample Visible Row Counts */}
          {result.restrictedViewDeltas.length > 0 && (
            <Card>
              <CardHeader title={t("securityGovernance.sectionRestrictedViews")} />
              <CardBody className="p-0 overflow-x-auto">
                <table className="w-full text-left border-collapse text-[12px]">
                  <thead>
                    <tr
                      className="border-b"
                      style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
                    >
                      <th className="py-2 px-3">{t("securityGovernance.colObjectType")}</th>
                      <th className="py-2 px-3">{t("securityGovernance.colBeforeAccess")}</th>
                      <th className="py-2 px-3">{t("securityGovernance.colAfterAccess")}</th>
                      <th className="py-2 px-3">{t("securityGovernance.colBypass")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {result.restrictedViewDeltas.map((d) => (
                      <tr
                        key={d.objectType}
                        className="border-b"
                        style={{ borderColor: "var(--border-subtle)" }}
                      >
                        <td className="py-2 px-3 font-mono font-medium">{d.objectType}</td>
                        <td className="py-2 px-3">
                          <Badge tone={d.beforeAccessible ? "green" : "red"}>
                            {d.beforeAccessible
                              ? t("securityGovernance.accessible")
                              : t("securityGovernance.denied")}
                          </Badge>
                          {d.beforeVisibleCount != null && (
                            <span className="ml-2 font-mono text-[11px]">
                              {d.beforeVisibleCount} {t("securityGovernance.rowsUnit")}
                            </span>
                          )}
                        </td>
                        <td className="py-2 px-3">
                          <Badge tone={d.afterAccessible ? "green" : "red"}>
                            {d.afterAccessible
                              ? t("securityGovernance.accessible")
                              : t("securityGovernance.denied")}
                          </Badge>
                          {d.afterVisibleCount != null && (
                            <span className="ml-2 font-mono text-[11px]">
                              {d.afterVisibleCount} {t("securityGovernance.rowsUnit")}
                            </span>
                          )}
                        </td>
                        <td className="py-2 px-3">
                          <div className="flex items-center gap-1.5 text-[11px]">
                            <span>
                              {d.beforeBypassed
                                ? t("securityGovernance.bypassed")
                                : t("securityGovernance.filtered")}
                            </span>
                            <ArrowRight size={12} />
                            <span className="font-semibold">
                              {d.afterBypassed
                                ? t("securityGovernance.bypassed")
                                : t("securityGovernance.filtered")}
                            </span>
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </CardBody>
            </Card>
          )}
        </div>
      )}
    </div>
  );
}
