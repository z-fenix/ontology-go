import { CheckCircle2, Clock, Eye, EyeOff, Grid3X3, Layers, UserCheck, UserPlus, X } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { aggregateInterface, aggregateObjects, type SessionConfig } from "../api";
import { GeoMapCanvas, type GeoMapMarker, type GeoMapShape, type GeoSpatialQuery } from "../components/GeoMapCanvas";
import { Badge, Button, Card, CardBody, CardHeader, EmptyState, Input, Select, useToast, type BadgeTone } from "../design-system";
import { getCurrentLocale, type AppLocale } from "../i18n";
import { resolveLabel, translateApiError } from "../i18n/ontology";
import type {
  CompiledOntology,
  ObjectType,
  ObjectView,
  Property,
  WorkshopEventActionSpec,
  WorkshopQueueActionSpec,
  WorkshopWidgetSpec,
} from "../types";
import { bindRowToAction } from "../utils/objectReferences";
import { useRepeatableApply } from "../utils/repeatableApply";

export interface SpatialObjectSetBucket {
  objectType: string;
  interfaceType?: string;
  rows: ObjectView[];
  spatial?: GeoSpatialQuery | null;
  spatialField?: string;
}

const LAYER_PALETTE = ["#2563eb", "#0284c7", "#059669", "#d97706", "#7c3aed", "#dc2626"];

function toneToHex(tone: string | undefined): string | null {
  switch ((tone || "").toLowerCase()) {
    case "danger":
    case "red":
    case "error":
      return "#dc2626";
    case "warning":
    case "amber":
      return "#d97706";
    case "success":
    case "green":
      return "#059669";
    case "info":
    case "blue":
    case "accent":
      return "#0284c7";
    default:
      return null;
  }
}

function evalCondFormatColor(propSpec: Property | undefined, rawVal: unknown, fallback: string): string {
  const rules = propSpec?.renderHints?.conditionalFormatting ?? [];
  for (const r of rules) {
    const numVal = typeof rawVal === "number" ? rawVal : Number(rawVal);
    const numTarget = typeof r.value === "number" ? r.value : Number(r.value);
    const strVal = rawVal == null ? "" : String(rawVal);
    let matched = false;
    switch (r.op) {
      case "eq":
        matched = strVal === String(r.value);
        break;
      case "ne":
        matched = strVal !== String(r.value);
        break;
      case "gt":
        matched = !Number.isNaN(numVal) && !Number.isNaN(numTarget) && numVal > numTarget;
        break;
      case "gte":
        matched = !Number.isNaN(numVal) && !Number.isNaN(numTarget) && numVal >= numTarget;
        break;
      case "lt":
        matched = !Number.isNaN(numVal) && !Number.isNaN(numTarget) && numVal < numTarget;
        break;
      case "lte":
        matched = !Number.isNaN(numVal) && !Number.isNaN(numTarget) && numVal <= numTarget;
        break;
      case "in":
        matched = Array.isArray(r.value) && r.value.map(String).includes(strVal);
        break;
      case "contains":
        matched = strVal.toLowerCase().includes(String(r.value ?? "").toLowerCase());
        break;
    }
    if (matched) {
      const hex = toneToHex(r.tone);
      if (hex) return hex;
    }
  }
  const upper = String(rawVal ?? "").toUpperCase();
  if (upper === "DELAYED" || upper === "CRITICAL" || upper === "OVERDUE" || upper === "DEGRADED" || upper === "OFFLINE") {
    return "#dc2626";
  }
  if (upper === "AT_RISK" || upper === "WARNING" || upper === "CONGESTED" || upper === "HOLD") {
    return "#d97706";
  }
  if (upper === "ACTIVE" || upper === "OPERATIONAL" || upper === "DELIVERED" || upper === "ON_TRACK") {
    return "#059669";
  }
  return fallback;
}

interface WorkshopSpatialMapWidgetProps {
  ontology: CompiledOntology;
  session?: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  objectSets: Record<string, SpatialObjectSetBucket>;
  onSelectObject?: (row: ObjectView) => void;
  onExecuteEvents?: (events: WorkshopEventActionSpec[] | undefined, ctx: { row?: ObjectView }) => void | Promise<void>;
  onSpatialFilter?: (varName: string, q: GeoSpatialQuery | null, spatialField?: string) => void;
}

interface GeohashClusterCell {
  layerId: string;
  objectType: string;
  geohash: string;
  count: number;
  centroid: { lat: number; lon: number };
  bbox?: { minLat: number; minLon: number; maxLat: number; maxLon: number };
  color: string;
  layerLabel: string;
}

function spatialQueryToWhere(q: GeoSpatialQuery | null | undefined, field: string | undefined): Record<string, unknown> | undefined {
  if (!q || !field) return undefined;
  if (q.kind === "radius" && q.center && q.radiusKm) {
    return { withinDistance: { field, center: q.center, distanceMeters: q.radiusKm * 1000 } };
  }
  if (q.kind === "bbox" && q.topLeft && q.bottomRight) {
    return { withinBoundingBox: { field, topLeft: q.topLeft, bottomRight: q.bottomRight } };
  }
  if (q.kind === "polygon" && q.polygon) {
    return { withinPolygon: { field, shape: q.polygon } };
  }
  return undefined;
}

export function WorkshopSpatialMapWidget({
  ontology,
  session,
  widget,
  title,
  objectSets,
  onSelectObject,
  onExecuteEvents,
  onSpatialFilter,
}: WorkshopSpatialMapWidgetProps) {
  const { t, i18n } = useTranslation();
  const locale = (i18n.language || getCurrentLocale()) as AppLocale;
  const layers = widget.layers ?? [];
  const [hiddenLayers, setHiddenLayers] = useState<Record<string, boolean>>({});
  const defaultClusterLayer = layers.find((l) => l.clusterMode === "geohash" || (l.geohashPrecision ?? 0) > 0);
  const [clusterEnabled, setClusterEnabled] = useState<boolean>(() => Boolean(defaultClusterLayer));
  const [clusterPrecision, setClusterPrecision] = useState<number>(() => {
    const p = defaultClusterLayer?.geohashPrecision;
    return p && p >= 1 && p <= 8 ? p : 5;
  });
  const [clusterCells, setClusterCells] = useState<GeohashClusterCell[]>([]);
  const [clusterLoading, setClusterLoading] = useState(false);
  const [clusterTruncated, setClusterTruncated] = useState(false);

  const toggleLayer = (id: string) => {
    setHiddenLayers((prev) => ({ ...prev, [id]: !prev[id] }));
  };

  useEffect(() => {
    if (!clusterEnabled || !session) {
      setClusterCells([]);
      setClusterTruncated(false);
      return;
    }
    let cancelled = false;
    setClusterLoading(true);
    const loadClusters = async () => {
      const cells: GeohashClusterCell[] = [];
      let truncated = false;
      await Promise.all(
        layers.map(async (layer, idx) => {
          if (hiddenLayers[layer.id]) return;
          const setState = objectSets[layer.inputVariable];
          if (!setState || (!setState.objectType && !setState.interfaceType)) return;
          const ot = setState.objectType ? ontology.objectTypes[setState.objectType] : undefined;
          const it = setState.interfaceType ? ontology.interfaceTypes?.[setState.interfaceType] : undefined;
          const propsMap = ot?.properties ?? it?.properties ?? {};
          const propOrder = ot?.propertyOrder ?? it?.propertyOrder ?? Object.keys(propsMap);
          const geoField =
            layer.geoProperty ||
            propOrder.find(
              (p) => propsMap[p]?.type?.base === "geopoint" || propsMap[p]?.type?.base === "geoshape",
            );
          if (!geoField) return;
          const baseColor = layer.color || LAYER_PALETTE[idx % LAYER_PALETTE.length];
          const layerLabel =
            layer.i18n?.[locale]?.displayName ||
            layer.label ||
            (ot ? resolveLabel(ot, locale, ot.apiName) : it ? resolveLabel(it, locale, it.apiName) : layer.id);
          const body: Record<string, unknown> = {
            groupByBuckets: [{ field: geoField, kind: "geohash", name: "geohash", precision: clusterPrecision }],
            metrics: [{ op: "count", name: "count" }],
            limit: 10000,
          };
          const where = spatialQueryToWhere(setState.spatial, setState.spatialField || geoField);
          if (where) body.where = where;
          try {
            const res = setState.interfaceType
              ? await aggregateInterface(session, setState.interfaceType, body)
              : await aggregateObjects(session, setState.objectType, body);
            if (res.truncated) truncated = true;
            for (const g of res.groups ?? []) {
              const hash = String(g.group?.geohash ?? "");
              const count = Number(g.metrics?.count ?? 0);
              if (!hash || !g.centroid || count <= 0) continue;
              cells.push({
                layerId: layer.id,
                objectType: setState.objectType || `@${setState.interfaceType ?? ""}`,
                geohash: hash,
                count,
                centroid: g.centroid,
                bbox: g.bbox,
                color: baseColor,
                layerLabel,
              });
            }
          } catch {
            // Keep individual layer failure isolated so remaining layers still render.
          }
        }),
      );
      if (!cancelled) {
        setClusterCells(cells);
        setClusterTruncated(truncated);
        setClusterLoading(false);
      }
    };
    void loadClusters();
    return () => {
      cancelled = true;
    };
  }, [clusterEnabled, clusterPrecision, session, layers, hiddenLayers, objectSets, ontology.objectTypes, ontology.interfaceTypes, locale]);

  const { markers, shapes, rowByKey, layerStats } = useMemo(() => {
    const outMarkers: GeoMapMarker[] = [];
    const outShapes: GeoMapShape[] = [];
    const lookup = new Map<string, { row: ObjectView; events?: WorkshopEventActionSpec[] }>();
    const stats: Array<{ id: string; label: string; color: string; count: number; hidden: boolean }> = [];

    layers.forEach((layer, idx) => {
      const hidden = Boolean(hiddenLayers[layer.id]);
      const baseColor = layer.color || LAYER_PALETTE[idx % LAYER_PALETTE.length];
      const setState = objectSets[layer.inputVariable];
      const ot: ObjectType | undefined = setState?.objectType ? ontology.objectTypes[setState.objectType] : undefined;
      const it = setState?.interfaceType ? ontology.interfaceTypes?.[setState.interfaceType] : undefined;
      const propsMap = ot?.properties ?? it?.properties ?? {};
      const propOrder = ot?.propertyOrder ?? it?.propertyOrder ?? Object.keys(propsMap);
      const layerLabel =
        layer.i18n?.[locale]?.displayName ||
        layer.label ||
        (ot ? resolveLabel(ot, locale, ot.apiName) : it ? resolveLabel(it, locale, it.apiName) : layer.id);

      let geoField = layer.geoProperty;
      if (!geoField) {
        geoField = propOrder.find(
          (p) => propsMap[p]?.type?.base === "geopoint" || propsMap[p]?.type?.base === "geoshape",
        );
      }
      const geoBase = geoField ? propsMap[geoField]?.type?.base : undefined;
      const colorPropSpec = layer.colorProperty ? propsMap[layer.colorProperty] : undefined;

      let count = 0;
      if (setState && geoField) {
        for (const r of setState.rows ?? []) {
          const rowOT = ontology.objectTypes[r.type] ?? ot;
          const val = r.properties?.[geoField];
          const colorVal = layer.colorProperty ? r.properties?.[layer.colorProperty] : r.properties?.status;
          const color = evalCondFormatColor(colorPropSpec, colorVal, baseColor);
          const featureKey = setState.interfaceType ? `${layer.id}:${r.type}:${r.pk}` : `${layer.id}:${r.pk}`;
          const labelText = rowOT?.titleProperty ? String(r.properties?.[rowOT.titleProperty] ?? r.pk) : r.pk;
          const subText = `${layerLabel} · ${resolveLabel(rowOT, locale, r.type)} · ${String(colorVal ?? "")}`;

          if (geoBase === "geopoint" || (val && typeof val === "object" && typeof (val as { lat?: unknown }).lat === "number")) {
            const g = val as { lat?: number; lon?: number } | undefined;
            if (!g || typeof g.lat !== "number" || typeof g.lon !== "number") continue;
            count++;
            if (!hidden) {
              lookup.set(featureKey, { row: r, events: layer.events?.onRowClick });
              outMarkers.push({
                id: featureKey,
                objectType: r.type,
                label: labelText,
                sublabel: subText,
                lat: g.lat,
                lon: g.lon,
                color,
                status: String(colorVal ?? ""),
              });
            }
          } else if (geoBase === "geoshape" || (val && typeof val === "object" && typeof (val as { type?: unknown }).type === "string")) {
            const geom = val as Record<string, unknown> | undefined;
            if (!geom || typeof geom !== "object" || typeof geom.type !== "string") continue;
            count++;
            if (!hidden) {
              lookup.set(featureKey, { row: r, events: layer.events?.onRowClick });
              outShapes.push({
                id: featureKey,
                objectType: r.type,
                label: labelText,
                sublabel: subText,
                geometry: geom,
                color,
                status: String(colorVal ?? ""),
              });
            }
          }
        }
      }
      stats.push({ id: layer.id, label: layerLabel, color: baseColor, count, hidden });
    });

    return { markers: outMarkers, shapes: outShapes, rowByKey: lookup, layerStats: stats };
  }, [layers, hiddenLayers, objectSets, ontology.objectTypes, locale]);

  const fenceTargetVar = widget.geofenceTargetVariable || widget.inputVariable || layers[0]?.inputVariable || "";
  const fenceTargetLayer = layers.find((l) => l.inputVariable === fenceTargetVar);
  const fenceTargetSet = fenceTargetVar ? objectSets[fenceTargetVar] : undefined;
  const fenceTargetOT = fenceTargetSet?.objectType ? ontology.objectTypes[fenceTargetSet.objectType] : undefined;
  const fenceTargetIT = fenceTargetSet?.interfaceType ? ontology.interfaceTypes?.[fenceTargetSet.interfaceType] : undefined;
  const fenceTargetProps = fenceTargetOT?.properties ?? fenceTargetIT?.properties ?? {};
  const fenceTargetOrder = fenceTargetOT?.propertyOrder ?? fenceTargetIT?.propertyOrder ?? Object.keys(fenceTargetProps);
  const fenceGeoField =
    fenceTargetLayer?.geoProperty ||
    widget.geoProperty ||
    fenceTargetOrder.find(
      (p) => fenceTargetProps[p]?.type?.base === "geopoint" || fenceTargetProps[p]?.type?.base === "geoshape",
    );

  const activeFenceLabel = fenceTargetSet?.spatial
    ? fenceTargetSet.spatial.kind === "polygon"
      ? t("geo.activeFencePolygon")
      : fenceTargetSet.spatial.kind === "radius"
        ? `${fenceTargetSet.spatial.radiusKm} km`
        : t("geo.bboxBtn")
    : undefined;

  const handleFeatureSelect = (featureKey: string) => {
    const feature = rowByKey.get(featureKey);
    if (!feature) return;
    const { row, events } = feature;
    onSelectObject?.(row);
    void onExecuteEvents?.(events?.length ? events : widget.events?.onRowClick, { row });
  };

  const { displayMarkers, displayShapes, clusterTotalCount } = useMemo(() => {
    if (!clusterEnabled || !session) {
      return { displayMarkers: markers, displayShapes: shapes, clusterTotalCount: 0 };
    }
    const cMarkers: GeoMapMarker[] = [];
    const cShapes: GeoMapShape[] = [];
    let total = 0;
    for (const c of clusterCells) {
      total += c.count;
      const cid = `cluster:${c.layerId}:${c.geohash}`;
      cMarkers.push({
        id: cid,
        objectType: c.objectType,
        label: `${c.layerLabel} · ${c.geohash}`,
        sublabel: `${c.count} · (${c.centroid.lat.toFixed(3)}, ${c.centroid.lon.toFixed(3)})`,
        lat: c.centroid.lat,
        lon: c.centroid.lon,
        color: c.color,
        badge: c.count > 999 ? `${Math.round(c.count / 100) / 10}k` : String(c.count),
      });
      if (c.bbox) {
        cShapes.push({
          id: `${cid}:cell`,
          objectType: c.objectType,
          label: `${c.geohash} (${c.count})`,
          sublabel: c.layerLabel,
          color: c.color,
          geometry: {
            type: "Polygon",
            coordinates: [[
              [c.bbox.minLon, c.bbox.minLat],
              [c.bbox.maxLon, c.bbox.minLat],
              [c.bbox.maxLon, c.bbox.maxLat],
              [c.bbox.minLon, c.bbox.maxLat],
              [c.bbox.minLon, c.bbox.minLat],
            ]],
          },
        });
      }
    }
    return { displayMarkers: cMarkers, displayShapes: cShapes, clusterTotalCount: total };
  }, [clusterEnabled, session, markers, shapes, clusterCells]);

  return (
    <Card data-testid={`workshop-spatial-map-${widget.id}`}>
      <CardHeader
        title={title}
        action={
          <div className="flex flex-wrap items-center gap-1.5">
            {clusterEnabled && session ? (
              <Badge tone="blue" mono data-testid={`spatial-map-cluster-summary-${widget.id}`}>
                {clusterLoading
                  ? t("workshopSpatial.clusterLoading")
                  : `${t("workshopSpatial.clusterSummary", { cells: clusterCells.length, total: clusterTotalCount })}${clusterTruncated ? ` ${t("workshopSpatial.clusterTruncated")}` : ""}`}
              </Badge>
            ) : (
              <Badge mono>{t("workshopSpatial.featuresCount", { count: markers.length + shapes.length })}</Badge>
            )}
            {session && (
              <>
                <Button
                  size="xs"
                  variant={clusterEnabled ? "primary" : "default"}
                  icon={<Grid3X3 size={11} />}
                  onClick={() => setClusterEnabled((v) => !v)}
                  data-testid={`spatial-map-cluster-toggle-${widget.id}`}
                >
                  {clusterEnabled ? t("workshopSpatial.clusterModeActive") : t("workshopSpatial.clusterToggle")}
                </Button>
                {clusterEnabled && (
                  <Select
                    aria-label={t("workshopSpatial.clusterPrecision")}
                    value={String(clusterPrecision)}
                    onChange={(e) => setClusterPrecision(Number(e.target.value))}
                    className="!h-6 !py-0 !text-[11px] font-mono-num"
                    data-testid={`spatial-map-cluster-precision-${widget.id}`}
                  >
                    {[1, 2, 3, 4, 5, 6, 7, 8].map((p) => (
                      <option key={p} value={p}>
                        {t("workshopSpatial.clusterPrecision")} P{p}
                      </option>
                    ))}
                  </Select>
                )}
              </>
            )}
            {fenceTargetVar && (
              <Badge tone="ai" mono>
                {t("workshopSpatial.lassoTarget", { target: fenceTargetVar })}
              </Badge>
            )}
            {fenceTargetSet?.spatial && onSpatialFilter && fenceTargetVar && (
              <Button
                size="xs"
                variant="ghost"
                icon={<X size={11} />}
                onClick={() => onSpatialFilter(fenceTargetVar, null, fenceGeoField)}
                data-testid={`spatial-map-clear-lasso-${widget.id}`}
              >
                {t("workshopSpatial.clearLasso")}
              </Button>
            )}
          </div>
        }
      />
      <CardBody className="space-y-3">
        {layerStats.length > 0 && (
          <div
            className="flex flex-wrap items-center gap-2 rounded-lg border px-2.5 py-2"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-2)" }}
            data-testid={`spatial-map-layers-${widget.id}`}
          >
            <span className="flex items-center gap-1 text-[11.5px] font-medium" style={{ color: "var(--text-muted)" }}>
              <Layers size={12} />
              {t("workshopSpatial.layersLabel")}:
            </span>
            {layerStats.map((ls) => (
              <button
                key={ls.id}
                type="button"
                onClick={() => toggleLayer(ls.id)}
                data-testid={`spatial-layer-toggle-${ls.id}`}
                className="flex items-center gap-1.5 rounded-md border px-2 py-1 text-[11.5px] transition"
                style={{
                  borderColor: ls.hidden ? "var(--border-subtle)" : ls.color,
                  background: ls.hidden ? "transparent" : "var(--bg-surface)",
                  color: ls.hidden ? "var(--text-muted)" : "var(--text-primary)",
                  opacity: ls.hidden ? 0.65 : 1,
                }}
              >
                <span className="inline-block h-2.5 w-2.5 rounded-full" style={{ background: ls.color }} />
                <span>{ls.label}</span>
                <span className="font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
                  ({ls.count})
                </span>
                {ls.hidden ? <EyeOff size={11} /> : <Eye size={11} />}
              </button>
            ))}
          </div>
        )}

        <GeoMapCanvas
          markers={displayMarkers}
          shapes={displayShapes}
          onSelectMarker={(m) => handleFeatureSelect(m.id)}
          onSelectShape={(s) => handleFeatureSelect(s.id)}
          onSpatialFilter={
            fenceTargetVar && onSpatialFilter
              ? (q) => onSpatialFilter(fenceTargetVar, q, fenceGeoField)
              : undefined
          }
          activeSpatialLabel={activeFenceLabel}
        />
      </CardBody>
    </Card>
  );
}

// ---------- Operational Queue (SLA Triage Inbox) Widget ----------

type QueueLane = "ALL" | "OVERDUE" | "AT_RISK" | "ON_TRACK" | "UNASSIGNED" | "MINE";
type SLAState = "OVERDUE" | "AT_RISK" | "ON_TRACK" | "COMPLETED" | "NO_DUE";

function formatDurationCompact(msAbs: number): string {
  const totalMin = Math.max(1, Math.round(msAbs / 60000));
  const days = Math.floor(totalMin / 1440);
  const hours = Math.floor((totalMin % 1440) / 60);
  const mins = totalMin % 60;
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${mins}m`;
}

function classifySLA(
  dueRaw: unknown,
  statusRaw: unknown,
  completedValues: Set<string>,
  atRiskMinutes: number,
  nowMs: number,
): { state: SLAState; duration: string } {
  const statusStr = String(statusRaw ?? "").toUpperCase();
  if (statusStr && completedValues.has(statusStr)) {
    return { state: "COMPLETED", duration: "" };
  }
  if (!dueRaw) return { state: "NO_DUE", duration: "" };
  const dueMs = Date.parse(String(dueRaw));
  if (Number.isNaN(dueMs)) return { state: "NO_DUE", duration: "" };
  const diff = dueMs - nowMs;
  if (diff < 0) return { state: "OVERDUE", duration: formatDurationCompact(-diff) };
  if (diff <= atRiskMinutes * 60000) return { state: "AT_RISK", duration: formatDurationCompact(diff) };
  return { state: "ON_TRACK", duration: formatDurationCompact(diff) };
}

function slaBadgeTone(state: SLAState): BadgeTone {
  switch (state) {
    case "OVERDUE":
      return "red";
    case "AT_RISK":
      return "amber";
    case "ON_TRACK":
      return "green";
    case "COMPLETED":
      return "neutral";
    default:
      return "blue";
  }
}

interface WorkshopOperationalQueueWidgetProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  objectType: ObjectType | undefined;
  interfaceType?: string;
  rows: ObjectView[];
  selectedPk?: string;
  onSelectRow?: (row: ObjectView) => void;
  onRefresh?: () => void;
  onExecuteEvents?: (events: WorkshopEventActionSpec[] | undefined, ctx: { row?: ObjectView }) => void | Promise<void>;
}

export function WorkshopOperationalQueueWidget({
  ontology,
  session,
  widget,
  title,
  objectType,
  interfaceType,
  rows,
  selectedPk,
  onSelectRow,
  onRefresh,
  onExecuteEvents,
}: WorkshopOperationalQueueWidgetProps) {
  const { t, i18n } = useTranslation();
  const locale = (i18n.language || getCurrentLocale()) as AppLocale;
  const { toast } = useToast();
  const cfg = widget.queue;
  const distinctTypes = useMemo(() => new Set(rows.map((r) => r.type).filter(Boolean)), [rows]);
  const isPolymorphic = Boolean(interfaceType) || distinctTypes.size > 1;

  const [lane, setLane] = useState<QueueLane>("ALL");
  const [nowMs, setNowMs] = useState<number>(() => Date.now());
  const [focusedIdx, setFocusedIdx] = useState<number>(0);
  const [busyKey, setBusyKey] = useState<string>("");
  const submitAction = useRepeatableApply();
  const [reassignRowPk, setReassignRowPk] = useState<string>("");
  const [reassignTarget, setReassignTarget] = useState<string>("");

  useEffect(() => {
    const timer = window.setInterval(() => setNowMs(Date.now()), 30000);
    return () => window.clearInterval(timer);
  }, []);

  const completedSet = useMemo(() => {
    const s = new Set<string>((cfg?.completedValues ?? []).map((v) => v.toUpperCase()));
    for (const term of objectType?.stateMachine?.terminalStates ?? []) {
      s.add(term.toUpperCase());
    }
    return s;
  }, [cfg?.completedValues, objectType?.stateMachine?.terminalStates]);

  const atRiskMinutes = cfg?.atRiskMinutes && cfg.atRiskMinutes > 0 ? cfg.atRiskMinutes : 240;

  const enriched = useMemo(() => {
    return rows.map((row) => {
      const rowOT = ontology.objectTypes[row.type] ?? objectType;
      const dueRaw = cfg?.slaDueProperty ? row.properties?.[cfg.slaDueProperty] : undefined;
      const statusRaw = cfg?.statusProperty ? row.properties?.[cfg.statusProperty] : row.properties?.status;
      const priorityRaw = cfg?.priorityProperty ? row.properties?.[cfg.priorityProperty] : undefined;
      const assigneeRaw = cfg?.assigneeProperty ? row.properties?.[cfg.assigneeProperty] : undefined;
      const assignee = assigneeRaw == null ? "" : String(assigneeRaw).trim();
      const sla = classifySLA(dueRaw, statusRaw, completedSet, atRiskMinutes, nowMs);
      return {
        row,
        titleText: rowOT?.titleProperty ? String(row.properties?.[rowOT.titleProperty] ?? row.pk) : row.pk,
        status: statusRaw == null ? "" : String(statusRaw),
        priority: priorityRaw == null ? "" : String(priorityRaw),
        assignee,
        sla,
      };
    });
  }, [rows, cfg, completedSet, atRiskMinutes, nowMs, objectType, ontology.objectTypes]);

  const counts = useMemo(() => {
    const c = { ALL: enriched.length, OVERDUE: 0, AT_RISK: 0, ON_TRACK: 0, UNASSIGNED: 0, MINE: 0 };
    const me = (session.actor || "").trim().toLowerCase();
    for (const item of enriched) {
      if (item.sla.state === "OVERDUE") c.OVERDUE++;
      if (item.sla.state === "AT_RISK") c.AT_RISK++;
      if (item.sla.state === "ON_TRACK") c.ON_TRACK++;
      if (!item.assignee && item.sla.state !== "COMPLETED") c.UNASSIGNED++;
      if (me && item.assignee.toLowerCase() === me) c.MINE++;
    }
    return c;
  }, [enriched, session.actor]);

  const filtered = useMemo(() => {
    const me = (session.actor || "").trim().toLowerCase();
    return enriched.filter((item) => {
      switch (lane) {
        case "OVERDUE":
          return item.sla.state === "OVERDUE";
        case "AT_RISK":
          return item.sla.state === "AT_RISK";
        case "ON_TRACK":
          return item.sla.state === "ON_TRACK";
        case "UNASSIGNED":
          return !item.assignee && item.sla.state !== "COMPLETED";
        case "MINE":
          return Boolean(me) && item.assignee.toLowerCase() === me;
        default:
          return true;
      }
    });
  }, [enriched, lane, session.actor]);

  const runQueueAction = useCallback(
    async (kind: "claim" | "reassign" | "resolve", act: WorkshopQueueActionSpec | undefined, row: ObjectView, assigneeOverride?: string) => {
      if (!act) return;
      const bound = bindRowToAction(ontology, ontology.actionTypes?.[act.actionType], act.objectParam, row, t);
      if (bound.rejected) {
        toast(bound.rejected, { tone: "warning" });
        return;
      }
      setBusyKey(`${kind}:${row.pk}`);
      try {
        const params: Record<string, unknown> = { ...bound.params };
        for (const [k, v] of Object.entries(act.paramBindings ?? {})) {
          params[k] = v.replace(/^['"]|['"]$/g, "");
        }
        if (act.assigneeParam) {
          const val = (assigneeOverride ?? session.actor ?? "").trim();
          if (val) params[act.assigneeParam] = val;
        }
        await submitAction(session, act.actionType, params, { objects: [row] });
        const actLabel =
          act.i18n?.[locale]?.displayName ||
          act.label ||
          resolveLabel(ontology.actionTypes[act.actionType], locale, act.actionType);
        toast(t("workshopQueue.actionSuccessToast", { action: actLabel }), { tone: "success" });
        setReassignRowPk("");
        setReassignTarget("");
        onRefresh?.();
        await onExecuteEvents?.(widget.events?.onActionSuccess, { row });
      } catch (err) {
        toast(translateApiError(err, t), { tone: "danger" });
      } finally {
        setBusyKey("");
      }
    },
    [session, submitAction, locale, ontology, toast, t, onRefresh, onExecuteEvents, widget.events?.onActionSuccess],
  );

  const handleKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const tag = (e.target as HTMLElement)?.tagName?.toLowerCase();
    if (tag === "input" || tag === "textarea" || tag === "select") return;
    if (filtered.length === 0) return;
    if (e.key === "ArrowDown" || e.key === "j") {
      e.preventDefault();
      const next = Math.min(filtered.length - 1, focusedIdx + 1);
      setFocusedIdx(next);
      onSelectRow?.(filtered[next].row);
    } else if (e.key === "ArrowUp" || e.key === "k") {
      e.preventDefault();
      const prev = Math.max(0, focusedIdx - 1);
      setFocusedIdx(prev);
      onSelectRow?.(filtered[prev].row);
    } else if (e.key === "c" && cfg?.claimAction) {
      e.preventDefault();
      const item = filtered[focusedIdx];
      if (item) void runQueueAction("claim", cfg.claimAction, item.row, session.actor);
    } else if (e.key === "a" && cfg?.reassignAction) {
      e.preventDefault();
      const item = filtered[focusedIdx];
      if (item) {
        setReassignRowPk(item.row.pk);
        setReassignTarget(item.assignee || session.actor || "");
      }
    } else if (e.key === "r" && cfg?.resolveAction) {
      e.preventDefault();
      const item = filtered[focusedIdx];
      if (item) void runQueueAction("resolve", cfg.resolveAction, item.row);
    }
  };

  const laneButtons: Array<{ id: QueueLane; label: string; count: number; tone: BadgeTone }> = [
    { id: "ALL", label: t("workshopQueue.laneAll"), count: counts.ALL, tone: "neutral" },
    { id: "OVERDUE", label: t("workshopQueue.laneOverdue"), count: counts.OVERDUE, tone: counts.OVERDUE > 0 ? "red" : "neutral" },
    { id: "AT_RISK", label: t("workshopQueue.laneAtRisk"), count: counts.AT_RISK, tone: counts.AT_RISK > 0 ? "amber" : "neutral" },
    { id: "ON_TRACK", label: t("workshopQueue.laneOnTrack"), count: counts.ON_TRACK, tone: "green" },
    { id: "UNASSIGNED", label: t("workshopQueue.laneUnassigned"), count: counts.UNASSIGNED, tone: "blue" },
    { id: "MINE", label: t("workshopQueue.laneMine"), count: counts.MINE, tone: "ai" },
  ];

  const slaText = (sla: { state: SLAState; duration: string }) => {
    switch (sla.state) {
      case "OVERDUE":
        return t("workshopQueue.slaOverdue", { duration: sla.duration });
      case "AT_RISK":
        return t("workshopQueue.slaAtRisk", { duration: sla.duration });
      case "ON_TRACK":
        return t("workshopQueue.slaOnTrack", { duration: sla.duration });
      case "COMPLETED":
        return t("workshopQueue.slaCompleted");
      default:
        return t("workshopQueue.slaNoDue");
    }
  };

  const actionBtnLabel = (act: WorkshopQueueActionSpec | undefined, fallbackKey: string) =>
    act?.i18n?.[locale]?.displayName || act?.label || t(fallbackKey);

  return (
    <Card data-testid={`workshop-operational-queue-${widget.id}`}>
      <CardHeader
        title={title}
        subtitle={t("workshopQueue.shortcutsHint")}
        action={
          <div className="flex flex-wrap items-center gap-1.5">
            {counts.OVERDUE > 0 && (
              <Badge tone="red" data-testid={`queue-overdue-count-${widget.id}`}>
                {t("workshopQueue.laneOverdue")}: {counts.OVERDUE}
              </Badge>
            )}
            {counts.AT_RISK > 0 && (
              <Badge tone="amber">
                {t("workshopQueue.laneAtRisk")}: {counts.AT_RISK}
              </Badge>
            )}
            <Badge tone="blue" mono>
              {filtered.length}/{enriched.length}
            </Badge>
          </div>
        }
      />
      <CardBody>
        <div className="space-y-3 outline-none" tabIndex={0} onKeyDown={handleKeyDown}>
        <div
          className="flex flex-wrap items-center gap-1.5 rounded-lg border p-2"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-2)" }}
          data-testid={`queue-lanes-${widget.id}`}
        >
          {laneButtons.map((lb) => {
            const active = lane === lb.id;
            return (
              <button
                key={lb.id}
                type="button"
                onClick={() => {
                  setLane(lb.id);
                  setFocusedIdx(0);
                }}
                data-testid={`queue-lane-${lb.id.toLowerCase()}`}
                className="flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-xs font-medium transition"
                style={{
                  borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                  background: active ? "var(--accent-soft)" : "var(--bg-surface)",
                  color: "var(--text-primary)",
                }}
              >
                <span>{lb.label}</span>
                <Badge tone={lb.tone}>{lb.count}</Badge>
              </button>
            );
          })}
        </div>

        {filtered.length === 0 ? (
          <EmptyState title={t("workshopQueue.emptyLane")} />
        ) : (
          <div className="space-y-2 max-h-[420px] overflow-y-auto pr-1">
            {filtered.map((item, idx) => {
              const isSelected = selectedPk === item.row.pk || idx === focusedIdx;
              const isReassigning = reassignRowPk === item.row.pk;
              return (
                <div
                  key={`${item.row.type}:${item.row.pk}`}
                  onClick={() => {
                    setFocusedIdx(idx);
                    onSelectRow?.(item.row);
                    void onExecuteEvents?.(widget.events?.onRowClick, { row: item.row });
                  }}
                  data-testid={`queue-item-${item.row.pk}`}
                  className="rounded-lg border px-3 py-2.5 transition cursor-pointer"
                  style={{
                    borderColor: isSelected ? "var(--accent)" : "var(--border-subtle)",
                    background: isSelected ? "var(--accent-soft)" : "var(--bg-surface-2)",
                  }}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex flex-wrap items-center gap-2">
                        {isPolymorphic && (
                          <Badge tone="blue">
                            {resolveLabel(ontology.objectTypes[item.row.type], locale, item.row.type)}
                          </Badge>
                        )}
                        <span className="font-mono text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                          {item.row.pk}
                        </span>
                        <span className="font-semibold text-[13px] truncate" style={{ color: "var(--text-primary)" }}>
                          {item.titleText}
                        </span>
                        {item.priority && (
                          <Badge tone={Number(item.priority) >= 4 || item.priority.toUpperCase() === "CRITICAL" ? "red" : "amber"} mono>
                            P{item.priority}
                          </Badge>
                        )}
                        {item.status && <Badge tone="neutral">{item.status}</Badge>}
                      </div>
                      <div className="flex flex-wrap items-center gap-2 text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                        <Badge tone={slaBadgeTone(item.sla.state)}>
                          <span className="inline-flex items-center gap-1">
                            <Clock size={10} />
                            {slaText(item.sla)}
                          </span>
                        </Badge>
                        <span>
                          {item.assignee ? item.assignee : t("workshopQueue.unassigned")}
                        </span>
                      </div>
                    </div>

                    <div
                      className="flex flex-wrap items-center gap-1.5 shrink-0"
                      onClick={(e) => e.stopPropagation()}
                    >
                      {cfg?.claimAction && item.sla.state !== "COMPLETED" && (
                        <Button
                          size="xs"
                          variant="default"
                          icon={<UserCheck size={11} />}
                          loading={busyKey === `claim:${item.row.pk}`}
                          onClick={() => void runQueueAction("claim", cfg.claimAction, item.row, session.actor)}
                          data-testid={`queue-claim-btn-${item.row.pk}`}
                        >
                          {actionBtnLabel(cfg.claimAction, "workshopQueue.btnClaim")}
                        </Button>
                      )}
                      {cfg?.reassignAction && item.sla.state !== "COMPLETED" && (
                        <Button
                          size="xs"
                          variant="default"
                          icon={<UserPlus size={11} />}
                          onClick={() => {
                            setReassignRowPk(isReassigning ? "" : item.row.pk);
                            setReassignTarget(item.assignee || session.actor || "");
                          }}
                          data-testid={`queue-reassign-btn-${item.row.pk}`}
                        >
                          {actionBtnLabel(cfg.reassignAction, "workshopQueue.btnReassign")}
                        </Button>
                      )}
                      {cfg?.resolveAction && item.sla.state !== "COMPLETED" && (
                        <Button
                          size="xs"
                          variant="primary"
                          icon={<CheckCircle2 size={11} />}
                          loading={busyKey === `resolve:${item.row.pk}`}
                          onClick={() => void runQueueAction("resolve", cfg.resolveAction, item.row)}
                          data-testid={`queue-resolve-btn-${item.row.pk}`}
                        >
                          {actionBtnLabel(cfg.resolveAction, "workshopQueue.btnResolve")}
                        </Button>
                      )}
                    </div>
                  </div>

                  {isReassigning && cfg?.reassignAction && (
                    <div
                      className="mt-2 flex flex-wrap items-center gap-2 border-t pt-2"
                      style={{ borderColor: "var(--border-subtle)" }}
                      onClick={(e) => e.stopPropagation()}
                    >
                      <Input
                        className="flex-1 min-w-[200px]"
                        value={reassignTarget}
                        onChange={(e) => setReassignTarget(e.target.value)}
                        placeholder={t("workshopQueue.reassignPlaceholder")}
                        data-testid={`queue-reassign-input-${item.row.pk}`}
                      />
                      <Button
                        size="xs"
                        variant="primary"
                        disabled={!reassignTarget.trim()}
                        loading={busyKey === `reassign:${item.row.pk}`}
                        onClick={() => void runQueueAction("reassign", cfg.reassignAction, item.row, reassignTarget)}
                        data-testid={`queue-reassign-confirm-${item.row.pk}`}
                      >
                        {t("workshopQueue.reassignConfirm")}
                      </Button>
                      <Button size="xs" variant="ghost" onClick={() => setReassignRowPk("")}>
                        {t("common.cancel")}
                      </Button>
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
        </div>
      </CardBody>
    </Card>
  );
}
