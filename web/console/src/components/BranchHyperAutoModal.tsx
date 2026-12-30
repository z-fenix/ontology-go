import {
  AlertTriangle,
  CheckCircle2,
  Database,
  FileDiff,
  GitBranch,
  KeyRound,
  Link2,
  Search,
  ShieldCheck,
  Sparkles,
} from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  bootstrapBranchHyperAuto,
  discoverConnectorMetadata,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  FieldLabel,
  Input,
  Modal,
  Select,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  CompiledOntology,
  HyperAutoBootstrapResponse,
  HyperAutoDiscoveredTable,
  HyperAutoDiscoveryReport,
  HyperAutoTableSelection,
  SourceFile,
} from "../types";

interface Props {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  ontology: CompiledOntology;
  branch: string;
  branchFiles: SourceFile[];
  onBootstrapped: (resp: HyperAutoBootstrapResponse) => void;
}

const DISCOVERABLE_KINDS = new Set(["", "postgres", "mysql", "mssql", "clickhouse", "s3_parquet"]);

interface ConnectorOption {
  name: string;
  kind: string;
}

function extractDiscoverableConnectors(ontology: CompiledOntology, branchFiles: SourceFile[]): ConnectorOption[] {
  const byName = new Map<string, string>();
  for (const [name, conn] of Object.entries(ontology.connectors ?? {})) {
    const kind = (conn?.kind || "postgres").trim().toLowerCase();
    if (DISCOVERABLE_KINDS.has(kind)) {
      byName.set(name, kind || "postgres");
    }
  }
  // Also parse connectors declared on the draft branch's ontology.yaml before merge to main.
  const ontFile = branchFiles.find((f) => f.path === "ontology.yaml" || f.path.endsWith("/ontology.yaml"));
  if (ontFile?.content) {
    const lines = ontFile.content.split(/\r?\n/);
    let inConnectors = false;
    let connIndent = -1;
    let curName = "";
    let curIndent = -1;
    for (const line of lines) {
      if (/^\s*#/.test(line) || !line.trim()) continue;
      const indent = line.search(/\S/);
      if (!inConnectors) {
        if (/^\s*connectors:\s*$/.test(line)) {
          inConnectors = true;
          connIndent = indent;
        }
        continue;
      }
      if (indent <= connIndent) {
        inConnectors = false;
        continue;
      }
      if (curName && indent > curIndent) {
        const km = line.match(/^\s*kind:\s*['"]?([A-Za-z0-9_-]+)['"]?/);
        if (km) {
          const kind = km[1].trim().toLowerCase();
          if (DISCOVERABLE_KINDS.has(kind)) {
            byName.set(curName, kind);
          } else {
            byName.delete(curName);
          }
        }
        continue;
      }
      const nm = line.match(/^\s*([A-Za-z0-9_-]+):\s*$/);
      if (nm) {
        curName = nm[1];
        curIndent = indent;
        if (!byName.has(curName)) {
          byName.set(curName, "postgres");
        }
      }
    }
  }
  return Array.from(byName.entries())
    .sort((a, b) => a[0].localeCompare(b[0]))
    .map(([name, kind]) => ({ name, kind }));
}

function tableNeedsKeyResolution(tbl: HyperAutoDiscoveredTable): boolean {
  return !tbl.existingObjectType && tbl.status === "COMPOSITE_PK_REQUIRES_KEY_SELECTION";
}

function statusBadgeTone(tbl: HyperAutoDiscoveredTable): BadgeTone {
  if (tbl.existingObjectType) return "blue";
  if (tbl.status === "READY") return "green";
  return "amber";
}

export function BranchHyperAutoModal({
  open,
  onClose,
  session,
  ontology,
  branch,
  branchFiles,
  onBootstrapped,
}: Props) {
  const { t } = useTranslation();

  const connectorOptions = useMemo(
    () => extractDiscoverableConnectors(ontology, branchFiles),
    [ontology, branchFiles],
  );

  const [connector, setConnector] = useState<string>(() => connectorOptions[0]?.name || "");
  const [schemaFilter, setSchemaFilter] = useState("");
  const [prefixFilter, setPrefixFilter] = useState("");
  const [maxTables, setMaxTables] = useState("200");

  const [discovering, setDiscovering] = useState(false);
  const [report, setReport] = useState<HyperAutoDiscoveryReport | null>(null);
  const [tableState, setTableState] = useState<
    Record<string, { included: boolean; selectedPrimaryKey: string }>
  >({});
  const [includeLinks, setIncludeLinks] = useState(true);
  const [inferHeuristicLinks, setInferHeuristicLinks] = useState(false);
  const [polishLabels, setPolishLabels] = useState(false);

  const [previewing, setPreviewing] = useState(false);
  const [applying, setApplying] = useState(false);
  const [preview, setPreview] = useState<HyperAutoBootstrapResponse | null>(null);
  const [err, setErr] = useState("");

  useEffect(() => {
    if (!connector && connectorOptions.length > 0) {
      setConnector(connectorOptions[0].name);
    }
  }, [connector, connectorOptions]);

  const selectedConnectorMeta = useMemo(
    () => connectorOptions.find((c) => c.name === connector),
    [connectorOptions, connector],
  );

  const unresolvedCount = useMemo(() => {
    if (!report) return 0;
    let count = 0;
    for (const tbl of report.tables) {
      const st = tableState[tbl.table];
      if (!st?.included) continue;
      if (tableNeedsKeyResolution(tbl) && !st.selectedPrimaryKey.trim()) {
        count++;
      }
    }
    return count;
  }, [report, tableState]);

  const includedCount = useMemo(() => {
    if (!report) return 0;
    return report.tables.filter((tbl) => tableState[tbl.table]?.included).length;
  }, [report, tableState]);

  const handleDiscover = async () => {
    if (!connector.trim()) return;
    setDiscovering(true);
    setErr("");
    setPreview(null);
    try {
      const parsedMax = Number.parseInt(maxTables, 10);
      const res = await discoverConnectorMetadata(session, connector.trim(), {
        branch,
        schema: schemaFilter.trim() || undefined,
        prefix: prefixFilter.trim() || undefined,
        maxTables: Number.isFinite(parsedMax) && parsedMax > 0 ? Math.min(parsedMax, 200) : 200,
        inferHeuristicLinks,
      });
      setReport(res);
      const init: Record<string, { included: boolean; selectedPrimaryKey: string }> = {};
      for (const tbl of res.tables ?? []) {
        init[tbl.table] = {
          included: true,
          selectedPrimaryKey: tbl.suggestedPrimaryKeyColumn || "",
        };
      }
      setTableState(init);
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setDiscovering(false);
    }
  };

  const buildSelections = (): HyperAutoTableSelection[] => {
    if (!report) return [];
    return report.tables.map((tbl) => {
      const st = tableState[tbl.table];
      const skip = !st?.included;
      return {
        table: tbl.table,
        skip,
        selectedPrimaryKey: !skip && tableNeedsKeyResolution(tbl) ? st?.selectedPrimaryKey || undefined : undefined,
      };
    });
  };

  const handleRunBootstrap = async (dryRun: boolean) => {
    if (!report || !connector.trim()) return;
    if (dryRun) {
      setPreviewing(true);
    } else {
      setApplying(true);
    }
    setErr("");
    try {
      const parsedMax = Number.parseInt(maxTables, 10);
      const res = await bootstrapBranchHyperAuto(session, branch, {
        connector: connector.trim(),
        schema: schemaFilter.trim() || undefined,
        prefix: prefixFilter.trim() || undefined,
        maxTables: Number.isFinite(parsedMax) && parsedMax > 0 ? Math.min(parsedMax, 200) : 200,
        tables: buildSelections(),
        includeLinks,
        inferHeuristicLinks,
        polishLabels,
        dryRun,
      });
      setPreview(res);
      if (!dryRun) {
        onBootstrapped(res);
        onClose();
      }
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setPreviewing(false);
      setApplying(false);
    }
  };

  const isParquet = selectedConnectorMeta?.kind === "s3_parquet";

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t("hyperAuto.modalTitle")}
      width={860}
      footer={
        <div className="flex items-center justify-between gap-2 w-full">
          <Button variant="ghost" onClick={onClose}>
            {t("hyperAuto.btnClose")}
          </Button>
          <div className="flex items-center gap-2">
            {report && report.tables.length > 0 && (
              <Button
                variant={preview ? "default" : "primary"}
                icon={<FileDiff size={13} />}
                loading={previewing}
                disabled={unresolvedCount > 0 || includedCount === 0 || applying}
                onClick={() => void handleRunBootstrap(true)}
                data-testid="hyperauto-preview-btn"
              >
                {previewing ? t("hyperAuto.previewing") : t("hyperAuto.btnPreviewDiff")}
              </Button>
            )}
            {preview && preview.valid && preview.changedFiles.length > 0 && (
              <Button
                variant="primary"
                icon={<CheckCircle2 size={13} />}
                loading={applying}
                disabled={unresolvedCount > 0 || previewing}
                onClick={() => void handleRunBootstrap(false)}
                data-testid="hyperauto-apply-btn"
              >
                {applying ? t("hyperAuto.applying") : t("hyperAuto.btnApplyToBranch")}
              </Button>
            )}
          </div>
        </div>
      }
    >
      <div className="flex flex-col gap-4" data-testid="studio-hyperauto-modal">
        <p className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
          {t("hyperAuto.modalSubtitle")}
        </p>

        <div className="flex items-center gap-2 flex-wrap">
          <Badge tone="blue" mono>
            <GitBranch size={11} />
            {t("hyperAuto.targetBranchLabel")}: {branch}
          </Badge>
          <Badge tone="green">
            <ShieldCheck size={11} />
            {t("hyperAuto.zeroRowBadge")}
          </Badge>
        </div>

        {/* Step 1: Connector & Scope */}
        <div
          className="rounded-lg border p-3.5 flex flex-col gap-3"
          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
        >
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
              <Database size={13} style={{ color: "var(--accent)" }} />
              {t("hyperAuto.stepScope")}
            </span>
          </div>

          {connectorOptions.length === 0 ? (
            <Callout tone="warning" title={t("hyperAuto.noDiscoverableConnectors")} />
          ) : (
            <div className="grid grid-cols-12 gap-3 items-end">
              <div className="col-span-12 md:col-span-4">
                <FieldLabel>{t("hyperAuto.connectorLabel")}</FieldLabel>
                <Select
                  className="w-full"
                  value={connector}
                  onChange={(e) => {
                    setConnector(e.target.value);
                    setReport(null);
                    setPreview(null);
                    setErr("");
                  }}
                  data-testid="hyperauto-connector-select"
                >
                  {connectorOptions.map((opt) => (
                    <option key={opt.name} value={opt.name}>
                      {opt.name} ({opt.kind})
                    </option>
                  ))}
                </Select>
              </div>
              <div className="col-span-12 md:col-span-3">
                <FieldLabel>{isParquet ? t("hyperAuto.prefixLabel") : t("hyperAuto.schemaLabel")}</FieldLabel>
                <Input
                  className="w-full"
                  value={isParquet ? prefixFilter : schemaFilter}
                  onChange={(e) => (isParquet ? setPrefixFilter(e.target.value) : setSchemaFilter(e.target.value))}
                  placeholder={isParquet ? t("hyperAuto.prefixPlaceholder") : t("hyperAuto.schemaPlaceholder")}
                  data-testid="hyperauto-scope-input"
                />
              </div>
              <div className="col-span-6 md:col-span-2">
                <FieldLabel>{t("hyperAuto.maxTablesLabel")}</FieldLabel>
                <Input
                  className="w-full font-mono-num"
                  type="number"
                  min={1}
                  max={200}
                  value={maxTables}
                  onChange={(e) => setMaxTables(e.target.value)}
                  data-testid="hyperauto-max-tables-input"
                />
              </div>
              <div className="col-span-6 md:col-span-3">
                <Button
                  variant="primary"
                  className="w-full"
                  icon={<Search size={13} />}
                  loading={discovering}
                  disabled={!connector.trim()}
                  onClick={() => void handleDiscover()}
                  data-testid="hyperauto-discover-btn"
                >
                  {discovering ? t("hyperAuto.discovering") : t("hyperAuto.btnDiscover")}
                </Button>
              </div>
              <div className="col-span-12">
                <label className="inline-flex items-center gap-1.5 text-[12px] cursor-pointer" style={{ color: "var(--text-secondary)" }}>
                  <input
                    type="checkbox"
                    checked={inferHeuristicLinks}
                    onChange={(e) => {
                      setInferHeuristicLinks(e.target.checked);
                      setPreview(null);
                    }}
                    data-testid="hyperauto-infer-heuristic-checkbox"
                  />
                  <span>{t("lakehouseDagDriftBacktest.hyperAutoHeuristicToggle")}</span>
                </label>
              </div>
            </div>
          )}
        </div>

        {err && <Callout tone="danger" title={err} />}

        {/* Step 2: Discovered Tables & Composite PK Resolution */}
        {report && (
          <div className="flex flex-col gap-3">
            <div className="flex items-center justify-between flex-wrap gap-2">
              <span className="text-[12px] font-semibold" style={{ color: "var(--text-primary)" }}>
                {t("hyperAuto.stepTables")} —{" "}
                {t("hyperAuto.discoveredSummary", {
                  count: report.tables.length,
                  links: report.suggestedLinks?.length ?? 0,
                })}
              </span>
              <Badge tone="neutral" mono>
                {report.connector} ({report.connectorKind})
              </Badge>
            </div>

            {report.truncated && (
              <Callout tone="warning" title={t("hyperAuto.truncatedHint", { max: report.maxTables })} />
            )}

            {unresolvedCount > 0 && (
              <Callout tone="warning" title={t("hyperAuto.unresolvedPkBanner", { count: unresolvedCount })} />
            )}

            {report.tables.length === 0 ? (
              <Callout tone="info" title={t("hyperAuto.emptyTables")} />
            ) : (
              <div className="flex flex-col gap-2 max-h-[300px] overflow-auto pr-1">
                {report.tables.map((tbl) => {
                  const st = tableState[tbl.table] || { included: true, selectedPrimaryKey: "" };
                  const needsKey = tableNeedsKeyResolution(tbl);
                  const candidates = tbl.columns.filter((c) => c.validKeyCandidate);
                  return (
                    <div
                      key={tbl.table}
                      className="rounded-lg border p-3 flex flex-col gap-2"
                      style={{
                        background: "var(--bg-surface)",
                        borderColor:
                          st.included && needsKey && !st.selectedPrimaryKey
                            ? "var(--status-amber, #d97706)"
                            : "var(--border-subtle)",
                        opacity: st.included ? 1 : 0.65,
                      }}
                      data-testid={`hyperauto-table-row-${tbl.table}`}
                    >
                      <div className="flex items-center justify-between gap-2 flex-wrap">
                        <div className="flex items-center gap-2 flex-wrap">
                          <label className="inline-flex items-center gap-1.5 text-[12px] cursor-pointer">
                            <input
                              type="checkbox"
                              checked={st.included}
                              onChange={(e) => {
                                const nextIncluded = e.target.checked;
                                setTableState((prev) => ({
                                  ...prev,
                                  [tbl.table]: { ...st, included: nextIncluded },
                                }));
                                setPreview(null);
                              }}
                              data-testid={`hyperauto-include-${tbl.table}`}
                            />
                            <span className="font-mono-num font-semibold" style={{ color: "var(--text-primary)" }}>
                              {tbl.table}
                            </span>
                          </label>
                          <Badge tone={statusBadgeTone(tbl)}>
                            {tbl.existingObjectType
                              ? t("hyperAuto.existingTypeBadge", { type: tbl.existingObjectType })
                              : tbl.status === "READY"
                                ? t("hyperAuto.statusReady")
                                : t("hyperAuto.statusNeedsKey")}
                          </Badge>
                          <Badge tone="neutral" mono>
                            {tbl.existingObjectType || tbl.suggestedObjectType}
                          </Badge>
                          <Badge tone="neutral">{t("hyperAuto.columnsCount", { count: tbl.columns.length })}</Badge>
                          {tbl.suggestedTimestampColumn && (
                            <Badge tone="blue" mono>
                              {t("hyperAuto.watermarkBadge", { col: tbl.suggestedTimestampColumn })}
                            </Badge>
                          )}
                        </div>
                        <Button
                          size="xs"
                          variant="ghost"
                          onClick={() => {
                            setTableState((prev) => ({
                              ...prev,
                              [tbl.table]: { ...st, included: !st.included },
                            }));
                            setPreview(null);
                          }}
                          data-testid={`hyperauto-skip-${tbl.table}`}
                        >
                          {st.included ? t("hyperAuto.skipTableLabel") : t("hyperAuto.includeTableLabel")}
                        </Button>
                      </div>

                      {st.included && needsKey && (
                        <div
                          className="rounded-md border p-2.5 flex flex-col gap-2"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                        >
                          <div className="flex items-start gap-1.5 text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                            <AlertTriangle size={13} className="shrink-0 mt-0.5" style={{ color: "var(--status-amber, #f59e0b)" }} />
                            <span>{t("hyperAuto.compositePkWarning")}</span>
                          </div>
                          {candidates.length === 0 ? (
                            <span className="text-[11.5px]" style={{ color: "var(--status-red, #ef4444)" }}>
                              {t("hyperAuto.noValidKeyCandidates")}
                            </span>
                          ) : (
                            <div>
                              <FieldLabel>
                                <span className="inline-flex items-center gap-1">
                                  <KeyRound size={11} />
                                  {t("hyperAuto.selectPkLabel")}
                                </span>
                              </FieldLabel>
                              <Select
                                className="w-full"
                                value={st.selectedPrimaryKey}
                                onChange={(e) => {
                                  const pkVal = e.target.value;
                                  setTableState((prev) => ({
                                    ...prev,
                                    [tbl.table]: { ...st, selectedPrimaryKey: pkVal },
                                  }));
                                  setPreview(null);
                                }}
                                data-testid={`hyperauto-pk-select-${tbl.table}`}
                              >
                                <option value="">{t("hyperAuto.selectPkPlaceholder")}</option>
                                {candidates.map((c) => (
                                  <option key={c.name} value={c.name}>
                                    {c.name} ({c.sourceType} → {c.ontologyType})
                                  </option>
                                ))}
                              </Select>
                            </div>
                          )}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}

            {report.suggestedLinks && report.suggestedLinks.length > 0 && (
              <div
                className="rounded-lg border p-2.5 flex flex-col gap-1.5"
                style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
              >
                <span className="text-[11.5px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                  <Link2 size={12} style={{ color: "var(--accent)" }} />
                  {t("hyperAuto.suggestedLinksTitle", { count: report.suggestedLinks.length })}
                </span>
                <div className="flex flex-wrap gap-1.5">
                  {report.suggestedLinks.map((lk) => (
                    <Badge
                      key={lk.apiName}
                      tone={lk.inferenceSource === "HEURISTIC_NAMING" ? "amber" : "blue"}
                      mono
                      data-testid={`hyperauto-suggested-link-${lk.apiName}`}
                    >
                      {lk.fromObjectType}.{lk.fromApiName} → {lk.toObjectType} ({lk.foreignKeyColumn}) ·{" "}
                      {lk.inferenceSource === "HEURISTIC_NAMING"
                        ? `${t("lakehouseDagDriftBacktest.hyperAutoHeuristicBadge")}${lk.confidence ? ` ${Math.round(lk.confidence * 100)}%` : ""}`
                        : t("lakehouseDagDriftBacktest.hyperAutoDeclaredFkBadge")}
                    </Badge>
                  ))}
                </div>
              </div>
            )}

            <div className="flex flex-wrap items-center gap-4 text-[12px]" style={{ color: "var(--text-secondary)" }}>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input
                  type="checkbox"
                  checked={includeLinks}
                  onChange={(e) => {
                    setIncludeLinks(e.target.checked);
                    setPreview(null);
                  }}
                  data-testid="hyperauto-include-links-toggle"
                />
                <span>{t("hyperAuto.includeLinksToggle")}</span>
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input
                  type="checkbox"
                  checked={polishLabels}
                  onChange={(e) => {
                    setPolishLabels(e.target.checked);
                    setPreview(null);
                  }}
                  data-testid="hyperauto-polish-labels-toggle"
                />
                <span className="inline-flex items-center gap-1">
                  <Sparkles size={12} style={{ color: "var(--accent)" }} />
                  {t("hyperAuto.polishLabelsToggle")}
                </span>
              </label>
            </div>
          </div>
        )}

        {/* Step 3: Dry-Run Unified Diff Preview */}
        {preview && (
          <div className="flex flex-col gap-2.5" data-testid="hyperauto-preview-section">
            <div className="flex items-center justify-between flex-wrap gap-2">
              <span className="text-[12px] font-semibold" style={{ color: "var(--text-primary)" }}>
                {t("hyperAuto.previewTitle")}
              </span>
              <div className="flex items-center gap-1.5 flex-wrap">
                {preview.valid && <Badge tone="green">{t("hyperAuto.validBadge")}</Badge>}
                <Badge tone="blue" mono>
                  {t("hyperAuto.addedTypesLabel")}: {preview.addedObjectTypes.length}
                </Badge>
                <Badge tone="neutral" mono>
                  {t("hyperAuto.updatedTypesLabel")}: {preview.updatedObjectTypes.length}
                </Badge>
                <Badge tone="neutral" mono>
                  {t("hyperAuto.addedPropsLabel")}: {preview.addedProperties.length}
                </Badge>
                <Badge tone="blue" mono>
                  {t("hyperAuto.addedLinksLabel")}: {preview.addedLinkTypes.length}
                </Badge>
              </div>
            </div>

            {preview.changedFiles.length === 0 ? (
              <Callout tone="info" title={t("hyperAuto.noDiffChanges")} />
            ) : (
              <>
                <div className="flex items-center gap-1.5 flex-wrap text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                  <span>{t("hyperAuto.changedFilesLabel")}:</span>
                  {preview.changedFiles.map((f) => (
                    <Badge key={f} tone="neutral" mono>
                      {f}
                    </Badge>
                  ))}
                </div>
                <pre
                  className="rounded-lg border p-3 font-mono-num text-[11px] overflow-auto max-h-[260px] whitespace-pre"
                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)", color: "var(--text-primary)" }}
                  data-testid="hyperauto-diff-preview"
                >
                  {preview.unifiedDiff}
                </pre>
              </>
            )}
          </div>
        )}
      </div>
    </Modal>
  );
}
