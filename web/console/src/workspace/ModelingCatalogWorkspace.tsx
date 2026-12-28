import { Suspense, lazy, useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { diffVersions, listVersions, type SessionConfig } from "../api";
import { Spinner } from "../design-system";
import type { CompiledOntology, VersionDiffResult, VersionRecord } from "../types";
import {
  DiffViewer,
  LayeredLineage,
  StateMachineBar,
  ViewSwitch,
  type DiffLineItem,
  type LayeredLineageNode,
} from "../primitives";

const OntologyManagerView = lazy(() =>
  import("../modules/OntologyManagerView").then((m) => ({ default: m.OntologyManagerView })),
);

export interface ModelingCatalogWorkspaceProps {
  session: SessionConfig;
  ontology: CompiledOntology;
  onExploreType: (objectType: string) => void;
}

export function ModelingCatalogWorkspace({
  session,
  ontology,
  onExploreType,
}: ModelingCatalogWorkspaceProps) {
  const { i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");
  const [surface, setSurface] = useState<"catalog" | "lineage" | "diff">("catalog");
  const [focusedLineageId, setFocusedLineageId] = useState<string>("");
  const [versions, setVersions] = useState<VersionRecord[]>([]);
  const [diffResult, setDiffResult] = useState<VersionDiffResult | null>(null);

  const loadVersionDiff = useCallback(async () => {
    try {
      const list = await listVersions(session);
      setVersions(list);
      if (list.length >= 2) {
        const res = await diffVersions(session, list[0].version, list[1].version);
        setDiffResult(res);
      } else {
        setDiffResult(null);
      }
    } catch {
      setDiffResult(null);
    }
  }, [session]);

  useEffect(() => {
    if (surface === "diff") {
      void loadVersionDiff();
    }
  }, [surface, loadVersionDiff]);

  const lineageNodes = useMemo<LayeredLineageNode[]>(() => {
    const out: LayeredLineageNode[] = [];
    for (const ot of Object.values(ontology.objectTypes ?? {})) {
      out.push({
        id: `ot:${ot.apiName}`,
        layer: "object",
        label: ot.displayName || ot.apiName,
        fieldLabel: ot.primaryKey,
      });
    }
    for (const iface of Object.values(ontology.interfaceTypes ?? {})) {
      out.push({
        id: `if:${iface.apiName}`,
        layer: "interface",
        label: iface.displayName || iface.apiName,
      });
    }
    for (const act of Object.values(ontology.actionTypes ?? {})) {
      out.push({
        id: `act:${act.apiName}`,
        layer: "action",
        label: act.displayName || act.apiName,
      });
    }
    for (const fn of Object.values(ontology.functionTypes ?? {})) {
      out.push({
        id: `fn:${fn.apiName}`,
        layer: "action",
        label: fn.displayName || fn.apiName,
      });
    }
    for (const app of Object.values(ontology.workshopApps ?? {})) {
      out.push({
        id: `app:${app.apiName}`,
        layer: "consumer",
        label: app.displayName || app.apiName,
      });
    }
    return out;
  }, [ontology]);

  const diffLines = useMemo<DiffLineItem[]>(() => {
    const changes = diffResult?.changeset?.changes ?? [];
    return changes.map((c, idx) => ({
      id: `chg-${idx}`,
      kind: c.breaking
        ? "breaking"
        : c.kind === "ADDED"
          ? "added"
          : c.kind === "REMOVED" || c.kind === "DELETED"
            ? "removed"
            : "modified",
      path: c.path,
      before: c.detail || c.kind,
      after: c.detail || c.kind,
      breakingReason: c.breaking ? (isEn ? "Breaking schema change" : "破坏性结构变更") : undefined,
    }));
  }, [diffResult, isEn]);

  const statefulPreview = useMemo(() => {
    const ot = Object.values(ontology.objectTypes ?? {}).find((item) => item.stateMachine);
    if (!ot?.stateMachine) return null;
    const initial = ot.stateMachine.initial || "OPEN";
    const transitions = (ot.stateMachine.transitions ?? [])
      .filter((tr) => tr.from.includes(initial))
      .map((tr) => ({
        actionType: tr.allowedActions?.[0] || tr.to,
        label: tr.allowedActions?.[0] || tr.to,
        targetState: tr.to,
        allowed: true,
      }));
    return { objectType: ot.displayName || ot.apiName, initial, transitions };
  }, [ontology]);

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="modeling-catalog-workspace">
      <div
        className="h-14 px-5 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <div className="flex items-center gap-3 min-w-0">
          <h1 className="text-[20px] leading-[28px] font-semibold m-0 truncate">
            {isEn ? "Asset Catalog" : "资产目录"}
          </h1>
          <span className="text-[12px] er-mono" style={{ color: "var(--er-text-3)" }}>
            {ontology.apiName} · v{ontology.version}
          </span>
        </div>
        <ViewSwitch
          aria-label="Catalog view"
          value={surface}
          onChange={(v) => setSurface(v as "catalog" | "lineage" | "diff")}
          options={[
            { value: "catalog", label: isEn ? "Catalog" : "资产目录" },
            { value: "lineage", label: isEn ? "Layered Lineage" : "分层血缘" },
            { value: "diff", label: isEn ? "Version Diff" : "版本差异" },
          ]}
        />
      </div>

      {surface === "lineage" ? (
        <div className="flex-1 min-h-0 overflow-y-auto p-5 flex flex-col gap-4">
          {statefulPreview && (
            <div className="flex flex-col gap-1.5">
              <div className="text-[12px] font-medium" style={{ color: "var(--er-text-2)" }}>
                {isEn ? "Object State Machine Preview" : "对象状态机预览"} · {statefulPreview.objectType}
              </div>
              <StateMachineBar
                currentState={statefulPreview.initial}
                transitions={statefulPreview.transitions}
              />
            </div>
          )}
          <LayeredLineage
            data-testid="catalog-layered-lineage"
            nodes={lineageNodes}
            focusedId={focusedLineageId}
            onFocusNode={(n) => setFocusedLineageId(n.id)}
          />
        </div>
      ) : surface === "diff" ? (
        <div className="flex-1 min-h-0 overflow-y-auto p-5 flex flex-col gap-3">
          <DiffViewer
            data-testid="catalog-version-diff"
            title={
              versions.length >= 2
                ? `v${versions[1].version} → v${versions[0].version}`
                : isEn
                  ? "Published Version Comparison"
                  : "已发布版本差异对比"
            }
            lines={diffLines}
            emptyLabel={isEn ? "No schema differences between recent versions" : "最近版本之间没有差异"}
          />
        </div>
      ) : (
        <div className="flex-1 min-h-0 overflow-y-auto">
          <Suspense
            fallback={
              <div className="flex-1 flex items-center justify-center p-8">
                <Spinner label={isEn ? "Loading catalog..." : "正在加载资产目录..."} />
              </div>
            }
          >
            <OntologyManagerView
              ontology={ontology}
              session={session}
              onExploreType={onExploreType}
            />
          </Suspense>
        </div>
      )}
    </div>
  );
}
