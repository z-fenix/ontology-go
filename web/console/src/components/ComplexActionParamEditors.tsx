import { Code2, Globe, MapPin, Plus, Trash2, Undo2 } from "lucide-react";
import { useState, type MouseEvent } from "react";
import { useTranslation } from "react-i18next";
import { Badge, Button, FieldLabel, Input, Select, Textarea } from "../design-system";
import type { BaseType, StructField, TypeRef } from "../types";

export function isComplexOrSpatialBase(base: BaseType | string | undefined): boolean {
  return base === "struct" || base === "array" || base === "geopoint" || base === "geoshape";
}

function safeParseJson<T>(raw: string | undefined, fallback: T): T {
  if (!raw || !raw.trim()) return fallback;
  try {
    const parsed = JSON.parse(raw);
    return parsed === null || parsed === undefined ? fallback : (parsed as T);
  } catch {
    return fallback;
  }
}

function coerceScalarValue(raw: string, base: BaseType | string | undefined): unknown {
  if (raw === "") return undefined;
  if (base === "integer" || base === "long") {
    const n = parseInt(raw, 10);
    return Number.isNaN(n) ? raw : n;
  }
  if (base === "double" || base === "decimal") {
    const n = parseFloat(raw);
    return Number.isNaN(n) ? raw : n;
  }
  if (base === "boolean") {
    return raw === "true";
  }
  if (base === "mediaReference") {
    const trimmed = raw.trim();
    if (trimmed.startsWith("{")) {
      try {
        return JSON.parse(trimmed);
      } catch {
        return raw;
      }
    }
  }
  return raw;
}

function defaultForTypeRef(tr: TypeRef, fields?: Record<string, StructField>): unknown {
  switch (tr.base) {
    case "struct": {
      const obj: Record<string, unknown> = {};
      for (const [k, sf] of Object.entries(fields ?? {})) {
        if (sf.required) {
          obj[k] = defaultForTypeRef(sf.type, sf.fields);
        }
      }
      return obj;
    }
    case "array":
      return [];
    case "geopoint":
      return { lat: 0, lon: 0 };
    case "geoshape":
      return { type: "Polygon", coordinates: [] };
    case "integer":
    case "long":
    case "double":
    case "decimal":
      return 0;
    case "boolean":
      return false;
    default:
      return "";
  }
}

function roundCoord(v: number): number {
  return Math.round(v * 1e6) / 1e6;
}

function clamp(v: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, v));
}

function svgClickToLonLat(e: MouseEvent<SVGSVGElement>): { lat: number; lon: number } {
  const rect = e.currentTarget.getBoundingClientRect();
  const w = rect.width > 0 ? rect.width : 360;
  const h = rect.height > 0 ? rect.height : 180;
  const relX = clamp((e.clientX - rect.left) / w, 0, 1);
  const relY = clamp((e.clientY - rect.top) / h, 0, 1);
  const lon = roundCoord(relX * 360 - 180);
  const lat = roundCoord(90 - relY * 180);
  return { lat, lon };
}

function WorldGridLines() {
  return (
    <g stroke="var(--border-subtle)" strokeWidth="0.6" strokeOpacity="0.55">
      {[-120, -60, 0, 60, 120].map((lon) => (
        <line key={`lon-${lon}`} x1={lon + 180} y1={0} x2={lon + 180} y2={180} strokeDasharray={lon === 0 ? undefined : "3 3"} />
      ))}
      {[-60, -30, 0, 30, 60].map((lat) => (
        <line key={`lat-${lat}`} x1={0} y1={90 - lat} x2={360} y2={90 - lat} strokeDasharray={lat === 0 ? undefined : "3 3"} />
      ))}
      <text x={184} y={11} fontSize="8" fill="var(--text-muted)" stroke="none">0°</text>
      <text x={4} y={88} fontSize="8" fill="var(--text-muted)" stroke="none">EQ</text>
    </g>
  );
}

export interface GeoPointParamPickerProps {
  path: string;
  value: { lat?: number; lon?: number } | null;
  onChange: (next: { lat: number; lon: number } | undefined) => void;
  hasError?: boolean;
}

export function GeoPointParamPicker({ path, value, onChange, hasError }: GeoPointParamPickerProps) {
  const { t } = useTranslation();
  const hasLat = typeof value?.lat === "number" && !Number.isNaN(value.lat);
  const hasLon = typeof value?.lon === "number" && !Number.isNaN(value.lon);
  const hasPoint = hasLat && hasLon;

  const updateAxis = (axis: "lat" | "lon", raw: string) => {
    if (raw.trim() === "") {
      if ((axis === "lat" && !hasLon) || (axis === "lon" && !hasLat)) {
        onChange(undefined);
      } else {
        onChange({
          lat: axis === "lat" ? 0 : (value?.lat ?? 0),
          lon: axis === "lon" ? 0 : (value?.lon ?? 0),
        });
      }
      return;
    }
    const parsed = parseFloat(raw);
    if (Number.isNaN(parsed)) return;
    const nextLat = axis === "lat" ? clamp(parsed, -90, 90) : (value?.lat ?? 0);
    const nextLon = axis === "lon" ? clamp(parsed, -180, 180) : (value?.lon ?? 0);
    onChange({ lat: roundCoord(nextLat), lon: roundCoord(nextLon) });
  };

  const pinX = hasPoint ? clamp((value!.lon ?? 0) + 180, 0, 360) : null;
  const pinY = hasPoint ? clamp(90 - (value!.lat ?? 0), 0, 180) : null;

  return (
    <div
      className="rounded-lg border p-2.5 flex flex-col gap-2"
      style={{
        background: "var(--bg-surface-muted)",
        borderColor: hasError ? "var(--danger)" : "var(--border-subtle)",
      }}
      data-testid={`action-param-geopoint-picker-${path}`}
    >
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <span className="inline-flex items-center gap-1 text-[11px]" style={{ color: "var(--text-muted)" }}>
          <MapPin size={11} style={{ color: "var(--accent)" }} />
          {t("kineticFederationAndParams.geopointClickHint")}
        </span>
        {hasPoint && (
          <Button size="xs" variant="ghost" onClick={() => onChange(undefined)}>
            {t("kineticFederationAndParams.geopointClearBtn")}
          </Button>
        )}
      </div>

      <svg
        viewBox="0 0 360 180"
        className="w-full h-[132px] rounded-md border cursor-crosshair select-none"
        style={{ background: "var(--bg-subtle)", borderColor: "var(--border-subtle)" }}
        data-testid={`geopoint-svg-${path}`}
        onClick={(e) => {
          const pt = svgClickToLonLat(e);
          onChange(pt);
        }}
      >
        <WorldGridLines />
        {pinX !== null && pinY !== null && (
          <g>
            <line x1={pinX} y1={0} x2={pinX} y2={180} stroke="var(--accent)" strokeWidth="0.8" strokeOpacity="0.45" />
            <line x1={0} y1={pinY} x2={360} y2={pinY} stroke="var(--accent)" strokeWidth="0.8" strokeOpacity="0.45" />
            <circle cx={pinX} cy={pinY} r={7} fill="var(--accent)" fillOpacity="0.22" />
            <circle cx={pinX} cy={pinY} r={3.5} fill="var(--accent)" stroke="var(--bg-surface)" strokeWidth="1.2" />
          </g>
        )}
      </svg>

      <div className="grid grid-cols-2 gap-2">
        <div className="flex flex-col gap-0.5">
          <span className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
            {t("kineticFederationAndParams.geopointLat")}
          </span>
          <Input
            type="number"
            step="any"
            min={-90}
            max={90}
            value={hasLat ? String(value!.lat) : ""}
            onChange={(e) => updateAxis("lat", e.target.value)}
            placeholder="31.2304"
            className="h-7 text-[11.5px] font-mono-num"
            data-testid={`geopoint-lat-${path}`}
          />
        </div>
        <div className="flex flex-col gap-0.5">
          <span className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
            {t("kineticFederationAndParams.geopointLon")}
          </span>
          <Input
            type="number"
            step="any"
            min={-180}
            max={180}
            value={hasLon ? String(value!.lon) : ""}
            onChange={(e) => updateAxis("lon", e.target.value)}
            placeholder="121.4737"
            className="h-7 text-[11.5px] font-mono-num"
            data-testid={`geopoint-lon-${path}`}
          />
        </div>
      </div>
    </div>
  );
}

interface GeoShapeObject {
  type?: string;
  coordinates?: unknown;
}

function extractPolygonVertices(shape: GeoShapeObject | null): Array<[number, number]> {
  if (!shape || shape.type !== "Polygon" || !Array.isArray(shape.coordinates)) return [];
  const ring = shape.coordinates[0];
  if (!Array.isArray(ring)) return [];
  const pts: Array<[number, number]> = [];
  for (const pair of ring) {
    if (Array.isArray(pair) && pair.length >= 2 && typeof pair[0] === "number" && typeof pair[1] === "number") {
      pts.push([pair[0], pair[1]]);
    }
  }
  if (pts.length >= 4) {
    const first = pts[0];
    const last = pts[pts.length - 1];
    if (first[0] === last[0] && first[1] === last[1]) {
      return pts.slice(0, -1);
    }
  }
  return pts;
}

function buildPolygonFromVertices(verts: Array<[number, number]>): GeoShapeObject | undefined {
  if (verts.length === 0) return undefined;
  const ring = verts.length >= 3 ? [...verts, verts[0]] : [...verts];
  return {
    type: "Polygon",
    coordinates: [ring],
  };
}

export interface GeoShapeParamEditorProps {
  path: string;
  rawValue: string;
  onChangeRaw: (nextRaw: string) => void;
  hasError?: boolean;
}

export function GeoShapeParamEditor({ path, rawValue, onChangeRaw, hasError }: GeoShapeParamEditorProps) {
  const { t } = useTranslation();
  const [mode, setMode] = useState<"canvas" | "json">("canvas");
  const parsed = safeParseJson<GeoShapeObject | null>(rawValue, null);
  const vertices = extractPolygonVertices(parsed);

  const commitVertices = (nextVerts: Array<[number, number]>) => {
    const poly = buildPolygonFromVertices(nextVerts);
    onChangeRaw(poly ? JSON.stringify(poly) : "");
  };

  const svgPoints = vertices.map(([lon, lat]) => `${clamp(lon + 180, 0, 360)},${clamp(90 - lat, 0, 180)}`).join(" ");

  return (
    <div
      className="rounded-lg border p-2.5 flex flex-col gap-2"
      style={{
        background: "var(--bg-surface-muted)",
        borderColor: hasError ? "var(--danger)" : "var(--border-subtle)",
      }}
      data-testid={`action-param-geoshape-editor-${path}`}
    >
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="flex items-center gap-1.5">
          <Button
            size="xs"
            variant={mode === "canvas" ? "primary" : "default"}
            icon={<Globe size={11} />}
            onClick={() => setMode("canvas")}
          >
            {t("kineticFederationAndParams.geoshapePolygonMode")}
          </Button>
          <Button
            size="xs"
            variant={mode === "json" ? "primary" : "default"}
            icon={<Code2 size={11} />}
            onClick={() => setMode("json")}
            data-testid={`geoshape-json-toggle-${path}`}
          >
            {t("kineticFederationAndParams.geoshapeJsonMode")}
          </Button>
        </div>
        <div className="flex items-center gap-1.5">
          <Badge tone="neutral" mono>
            {t("kineticFederationAndParams.geoshapeVerticesCount", { count: vertices.length })}
          </Badge>
          {vertices.length > 0 && (
            <>
              <Button
                size="xs"
                variant="ghost"
                icon={<Undo2 size={11} />}
                onClick={() => commitVertices(vertices.slice(0, -1))}
              >
                {t("kineticFederationAndParams.geoshapeUndoVertexBtn")}
              </Button>
              <Button
                size="xs"
                variant="ghost"
                onClick={() => onChangeRaw("")}
              >
                {t("kineticFederationAndParams.geoshapeClearBtn")}
              </Button>
            </>
          )}
        </div>
      </div>

      {mode === "canvas" ? (
        <>
          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
            {t("kineticFederationAndParams.geoshapeClickHint")}
          </div>
          <svg
            viewBox="0 0 360 180"
            className="w-full h-[142px] rounded-md border cursor-crosshair select-none"
            style={{ background: "var(--bg-subtle)", borderColor: "var(--border-subtle)" }}
            data-testid={`geoshape-svg-${path}`}
            onClick={(e) => {
              const pt = svgClickToLonLat(e);
              commitVertices([...vertices, [pt.lon, pt.lat]]);
            }}
          >
            <WorldGridLines />
            {vertices.length >= 3 && (
              <polygon
                points={svgPoints}
                fill="var(--accent)"
                fillOpacity="0.22"
                stroke="var(--accent)"
                strokeWidth="1.5"
              />
            )}
            {vertices.length === 2 && (
              <polyline
                points={svgPoints}
                fill="none"
                stroke="var(--accent)"
                strokeWidth="1.5"
                strokeDasharray="3 2"
              />
            )}
            {vertices.map(([lon, lat], idx) => (
              <circle
                key={`${idx}-${lon}-${lat}`}
                cx={clamp(lon + 180, 0, 360)}
                cy={clamp(90 - lat, 0, 180)}
                r={3.2}
                fill="var(--accent)"
                stroke="var(--bg-surface)"
                strokeWidth="1"
              />
            ))}
          </svg>
        </>
      ) : (
        <Textarea
          rows={4}
          value={rawValue}
          onChange={(e) => onChangeRaw(e.target.value)}
          className="w-full text-[11.5px] font-mono-num"
          placeholder='{"type":"Polygon","coordinates":[[[121.4,31.2],[121.5,31.2],[121.5,31.3],[121.4,31.2]]]}'
          data-testid={`geoshape-geojson-${path}`}
        />
      )}
    </div>
  );
}

interface StructParamEditorProps {
  path: string;
  fields: Record<string, StructField>;
  fieldOrder?: string[];
  value: Record<string, unknown>;
  onChange: (next: Record<string, unknown>) => void;
  depth?: number;
  hasError?: boolean;
}

export function StructParamEditor({
  path,
  fields,
  fieldOrder,
  value,
  onChange,
  depth = 0,
  hasError,
}: StructParamEditorProps) {
  const { t } = useTranslation();
  const keys = fieldOrder && fieldOrder.length > 0 ? fieldOrder : Object.keys(fields);

  const setField = (fn: string, nextVal: unknown) => {
    const next = { ...value };
    if (nextVal === undefined) {
      delete next[fn];
    } else {
      next[fn] = nextVal;
    }
    onChange(next);
  };

  return (
    <div
      className="rounded-lg border p-3 flex flex-col gap-2.5"
      style={{
        background: depth % 2 === 0 ? "var(--bg-surface-muted)" : "var(--bg-subtle)",
        borderColor: hasError ? "var(--danger)" : "var(--border-subtle)",
      }}
      data-testid={`action-param-struct-editor-${path}`}
    >
      <div className="flex items-center justify-between gap-2">
        <Badge tone="neutral" mono className="text-[10px]">
          {t("kineticFederationAndParams.structBadge")}
        </Badge>
      </div>
      <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
        {keys.map((fn) => {
          const sf = fields[fn];
          if (!sf) return null;
          const fieldPath = `${path}.${fn}`;
          const cur = value[fn];
          const base = sf.type.base;
          const isWide = isComplexOrSpatialBase(base);
          const enumOpts = sf.constraints?.enum;

          return (
            <div key={fn} className={`flex flex-col gap-1 min-w-0 ${isWide ? "md:col-span-2" : ""}`}>
              <FieldLabel required={Boolean(sf.required)}>
                <span>{fn}</span>{" "}
                <span className="font-mono-num font-normal opacity-70 text-[10px]">
                  ({base === "array" && sf.type.elem ? `array<${sf.type.elem.base}>` : base})
                </span>
              </FieldLabel>

              {base === "struct" && sf.fields && Object.keys(sf.fields).length > 0 && depth < 3 ? (
                <StructParamEditor
                  path={fieldPath}
                  fields={sf.fields}
                  fieldOrder={sf.fieldOrder}
                  value={cur && typeof cur === "object" && !Array.isArray(cur) ? (cur as Record<string, unknown>) : {}}
                  onChange={(next) => setField(fn, next)}
                  depth={depth + 1}
                />
              ) : base === "array" ? (
                <ArrayParamEditor
                  path={fieldPath}
                  elemType={sf.type.elem ?? { base: "string" }}
                  elemFields={sf.fields}
                  elemFieldOrder={sf.fieldOrder}
                  value={Array.isArray(cur) ? cur : []}
                  onChange={(next) => setField(fn, next)}
                  depth={depth + 1}
                />
              ) : base === "geopoint" ? (
                <GeoPointParamPicker
                  path={fieldPath}
                  value={cur && typeof cur === "object" ? (cur as { lat?: number; lon?: number }) : null}
                  onChange={(next) => setField(fn, next)}
                />
              ) : base === "geoshape" ? (
                <GeoShapeParamEditor
                  path={fieldPath}
                  rawValue={cur ? JSON.stringify(cur) : ""}
                  onChangeRaw={(raw) => {
                    if (!raw.trim()) {
                      setField(fn, undefined);
                      return;
                    }
                    try {
                      setField(fn, JSON.parse(raw));
                    } catch {
                      setField(fn, raw);
                    }
                  }}
                />
              ) : base === "boolean" ? (
                <Select
                  value={cur === true ? "true" : cur === false ? "false" : ""}
                  onChange={(e) => setField(fn, e.target.value === "" ? undefined : e.target.value === "true")}
                  className="w-full h-8 text-[12px]"
                  data-testid={`struct-field-${fieldPath}`}
                >
                  <option value="">--</option>
                  <option value="true">true</option>
                  <option value="false">false</option>
                </Select>
              ) : enumOpts && enumOpts.length > 0 ? (
                <Select
                  value={cur !== undefined && cur !== null ? String(cur) : ""}
                  onChange={(e) => setField(fn, e.target.value === "" ? undefined : e.target.value)}
                  className="w-full h-8 text-[12px]"
                  data-testid={`struct-field-${fieldPath}`}
                >
                  <option value="">--</option>
                  {enumOpts.map((ev) => (
                    <option key={ev} value={ev}>{ev}</option>
                  ))}
                </Select>
              ) : (
                <Input
                  type={base === "integer" || base === "long" || base === "double" || base === "decimal" ? "number" : "text"}
                  step={base === "double" || base === "decimal" ? "any" : undefined}
                  value={cur !== undefined && cur !== null ? String(cur) : ""}
                  onChange={(e) => setField(fn, coerceScalarValue(e.target.value, base))}
                  className="w-full h-8 text-[12px] font-mono-num"
                  data-testid={`struct-field-${fieldPath}`}
                />
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}

export interface ArrayParamEditorProps {
  path: string;
  elemType: TypeRef;
  elemFields?: Record<string, StructField>;
  elemFieldOrder?: string[];
  value: unknown[];
  onChange: (next: unknown[]) => void;
  depth?: number;
  hasError?: boolean;
}

export function ArrayParamEditor({
  path,
  elemType,
  elemFields,
  elemFieldOrder,
  value,
  onChange,
  depth = 0,
  hasError,
}: ArrayParamEditorProps) {
  const { t } = useTranslation();
  const isStructElem = elemType.base === "struct" && Boolean(elemFields && Object.keys(elemFields).length > 0);
  const isGeoPointElem = elemType.base === "geopoint";
  const isGeoShapeElem = elemType.base === "geoshape";
  const isNumericElem =
    elemType.base === "integer" || elemType.base === "long" || elemType.base === "double" || elemType.base === "decimal";

  const addItem = () => {
    onChange([...value, defaultForTypeRef(elemType, elemFields)]);
  };

  const updateItem = (idx: number, nextItem: unknown) => {
    const next = value.slice();
    next[idx] = nextItem;
    onChange(next);
  };

  const removeItem = (idx: number) => {
    onChange(value.filter((_, i) => i !== idx));
  };

  return (
    <div
      className="rounded-lg border p-2.5 flex flex-col gap-2"
      style={{
        background: "var(--bg-surface-muted)",
        borderColor: hasError ? "var(--danger)" : "var(--border-subtle)",
      }}
      data-testid={`action-param-array-editor-${path}`}
    >
      <div className="flex items-center justify-between gap-2">
        <Badge tone="neutral" mono className="text-[10px]">
          array&lt;{elemType.base}&gt; ({value.length})
        </Badge>
        <Button
          size="xs"
          variant="default"
          icon={<Plus size={11} />}
          onClick={addItem}
          data-testid={`action-param-array-add-${path}`}
        >
          {t("kineticFederationAndParams.addItemBtn")}
        </Button>
      </div>

      {value.length === 0 ? (
        <div className="text-[11px] py-1" style={{ color: "var(--text-muted)" }}>
          {t("kineticFederationAndParams.emptyArrayHint")}
        </div>
      ) : (
        <div className="flex flex-col gap-2">
          {value.map((item, idx) => {
            const itemPath = `${path}[${idx}]`;
            return (
              <div
                key={idx}
                className="rounded-md border p-2 flex flex-col gap-1.5"
                style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                data-testid={`array-item-${itemPath}`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="font-mono-num text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                    #{idx + 1}
                  </span>
                  <Button
                    size="xs"
                    variant="ghost"
                    icon={<Trash2 size={11} />}
                    onClick={() => removeItem(idx)}
                    data-testid={`array-remove-${itemPath}`}
                  >
                    {t("kineticFederationAndParams.removeItemBtn")}
                  </Button>
                </div>

                {isStructElem ? (
                  <StructParamEditor
                    path={itemPath}
                    fields={elemFields!}
                    fieldOrder={elemFieldOrder}
                    value={item && typeof item === "object" && !Array.isArray(item) ? (item as Record<string, unknown>) : {}}
                    onChange={(nextObj) => updateItem(idx, nextObj)}
                    depth={depth + 1}
                  />
                ) : isGeoPointElem ? (
                  <GeoPointParamPicker
                    path={itemPath}
                    value={item && typeof item === "object" ? (item as { lat?: number; lon?: number }) : null}
                    onChange={(nextPt) => updateItem(idx, nextPt ?? { lat: 0, lon: 0 })}
                  />
                ) : isGeoShapeElem ? (
                  <GeoShapeParamEditor
                    path={itemPath}
                    rawValue={item ? JSON.stringify(item) : ""}
                    onChangeRaw={(raw) => {
                      try {
                        updateItem(idx, raw.trim() ? JSON.parse(raw) : undefined);
                      } catch {
                        updateItem(idx, raw);
                      }
                    }}
                  />
                ) : elemType.base === "boolean" ? (
                  <Select
                    value={item === true ? "true" : item === false ? "false" : ""}
                    onChange={(e) => updateItem(idx, e.target.value === "true")}
                    className="w-full h-8 text-[12px]"
                    data-testid={`array-input-${itemPath}`}
                  >
                    <option value="false">false</option>
                    <option value="true">true</option>
                  </Select>
                ) : (
                  <Input
                    type={isNumericElem ? "number" : "text"}
                    step={elemType.base === "double" || elemType.base === "decimal" ? "any" : undefined}
                    value={item !== undefined && item !== null ? String(item) : ""}
                    onChange={(e) => updateItem(idx, coerceScalarValue(e.target.value, elemType.base) ?? "")}
                    className="w-full h-8 text-[12px] font-mono-num"
                    data-testid={`array-input-${itemPath}`}
                  />
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}

export function parseStructuredActionParam(raw: string, base: BaseType | string | undefined): unknown {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  if (isComplexOrSpatialBase(base)) {
    try {
      return JSON.parse(trimmed);
    } catch {
      return raw;
    }
  }
  return undefined;
}
