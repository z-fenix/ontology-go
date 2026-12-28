import L from "leaflet";
import { Check, Crosshair, MapPin, Maximize2, Pentagon, Square, X } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { deployment } from "../deployment";
import { Badge, Button, Input, Select, useTheme } from "../design-system";

export interface GeoMapMarker {
  id: string;
  objectType: string;
  label: string;
  sublabel?: string;
  lat: number;
  lon: number;
  color: string;
  badge?: string;
  status?: string;
  selected?: boolean;
}

export interface GeoMapShape {
  id: string;
  objectType: string;
  label: string;
  sublabel?: string;
  geometry: Record<string, unknown>;
  color: string;
  status?: string;
  selected?: boolean;
}

export interface GeoMapRoute {
  id: string;
  from: [number, number];
  to: [number, number];
  color: string;
  dashed?: boolean;
  label?: string;
}

export interface GeoPolygonGeoJSON {
  type: "Polygon";
  coordinates: number[][][];
}

export interface GeoSpatialQuery {
  kind: "radius" | "bbox" | "polygon";
  center?: { lat: number; lon: number };
  radiusKm?: number;
  topLeft?: { lat: number; lon: number };
  bottomRight?: { lat: number; lon: number };
  polygon?: GeoPolygonGeoJSON;
}

interface GeoMapCanvasProps {
  markers: GeoMapMarker[];
  shapes?: GeoMapShape[];
  routes?: GeoMapRoute[];
  height?: number;
  selectedId?: string;
  onSelectMarker?: (marker: GeoMapMarker) => void;
  onSelectShape?: (shape: GeoMapShape) => void;
  onSpatialFilter?: (q: GeoSpatialQuery | null) => void;
  activeSpatialLabel?: string;
}

type TileMode = "offline-grid" | "intranet";
type DrawMode = "none" | "radius" | "rect" | "polygon";

function makeMarkerIcon(m: GeoMapMarker, isSelected: boolean): L.DivIcon {
  if (m.badge) {
    const size = isSelected ? 32 : 28;
    const ring = isSelected ? `0 0 0 4px ${m.color}55, 0 2px 8px rgba(15,23,42,.55)` : `0 2px 6px rgba(15,23,42,.45)`;
    return L.divIcon({
      className: "leaflet-div-icon",
      iconSize: [size, size],
      iconAnchor: [size / 2, size / 2],
      html: `<div style="width:${size}px;height:${size}px;border-radius:9999px;background:${m.color};color:#f8fafc;border:2px solid #e2e8f0;box-shadow:${ring};display:flex;align-items:center;justify-content:center;font-size:11px;font-weight:700;font-family:ui-monospace,SFMono-Regular,monospace;">${m.badge}</div>`,
    });
  }
  const size = isSelected ? 18 : 13;
  const ring = isSelected ? `0 0 0 4px ${m.color}44, 0 2px 6px rgba(15,23,42,.35)` : `0 1px 4px rgba(15,23,42,.28)`;
  return L.divIcon({
    className: "leaflet-div-icon",
    iconSize: [size, size],
    iconAnchor: [size / 2, size / 2],
    html: `<div style="width:${size}px;height:${size}px;border-radius:50%;background:${m.color};border:2px solid #ffffff;box-shadow:${ring};"></div>`,
  });
}

class OfflineVectorGridLayer extends L.GridLayer {
  private dark: boolean;
  constructor(dark: boolean) {
    super();
    this.dark = dark;
  }
  createTile(coords: L.Coords): HTMLElement {
    const tile = document.createElement("canvas");
    const size = this.getTileSize();
    tile.width = size.x;
    tile.height = size.y;
    const ctx = tile.getContext("2d");
    if (ctx) {
      ctx.fillStyle = this.dark ? "#0f172a" : "#f8fafc";
      ctx.fillRect(0, 0, size.x, size.y);

      // Primary coordinate graticule
      ctx.strokeStyle = this.dark ? "rgba(148, 163, 184, 0.18)" : "rgba(100, 116, 139, 0.24)";
      ctx.lineWidth = 1;
      ctx.strokeRect(0, 0, size.x, size.y);

      // Sub-grid meridians & parallels
      ctx.strokeStyle = this.dark ? "rgba(148, 163, 184, 0.08)" : "rgba(148, 163, 184, 0.14)";
      ctx.beginPath();
      ctx.moveTo(size.x / 2, 0);
      ctx.lineTo(size.x / 2, size.y);
      ctx.moveTo(0, size.y / 2);
      ctx.lineTo(size.x, size.y / 2);
      ctx.stroke();

      // Compute approximate WGS84 lon/lat label for top-left of tile
      const n = Math.pow(2, coords.z);
      const lonDeg = ((coords.x / n) * 360 - 180).toFixed(1);
      const latRad = Math.atan(Math.sinh(Math.PI * (1 - (2 * coords.y) / n)));
      const latDeg = ((latRad * 180) / Math.PI).toFixed(1);
      ctx.fillStyle = this.dark ? "rgba(148, 163, 184, 0.48)" : "rgba(100, 116, 139, 0.52)";
      ctx.font = "10px monospace";
      ctx.fillText(`${latDeg}°, ${lonDeg}°`, 6, 14);
    }
    return tile;
  }
}

function pointsToClosedGeoJSON(pts: Array<[number, number]>): GeoPolygonGeoJSON {
  // GeoJSON uses [lon, lat] rings with first == last vertex.
  const ring = pts.map(([lat, lon]) => [Number(lon.toFixed(5)), Number(lat.toFixed(5))]);
  if (ring.length > 0) {
    const first = ring[0];
    const last = ring[ring.length - 1];
    if (first[0] !== last[0] || first[1] !== last[1]) {
      ring.push([first[0], first[1]]);
    }
  }
  return { type: "Polygon", coordinates: [ring] };
}

export function GeoMapCanvas({
  markers,
  shapes = [],
  routes = [],
  height = 440,
  selectedId,
  onSelectMarker,
  onSelectShape,
  onSpatialFilter,
  activeSpatialLabel,
}: GeoMapCanvasProps) {
  const { t } = useTranslation();
  const { theme } = useTheme();
  const containerRef = useRef<HTMLDivElement | null>(null);
  const mapRef = useRef<L.Map | null>(null);
  const tileLayerRef = useRef<L.Layer | null>(null);
  const overlayGroupRef = useRef<L.LayerGroup | null>(null);
  const drawGroupRef = useRef<L.LayerGroup | null>(null);

  const intranetTileUrl = useMemo(
    () => (deployment.mapTileUrl || import.meta.env.VITE_MAP_TILE_URL || "").trim(),
    [],
  );

  // Air-gapped offline vector coordinate grid is strictly the default (zero external public tile CDN calls).
  const [tileMode, setTileMode] = useState<TileMode>(() => (intranetTileUrl ? "intranet" : "offline-grid"));
  const [drawMode, setDrawMode] = useState<DrawMode>("none");
  const [radiusKm, setRadiusKm] = useState(2500);
  const [draftPoints, setDraftPoints] = useState<Array<[number, number]>>([]);

  const drawModeRef = useRef<DrawMode>("none");
  const radiusKmRef = useRef(2500);
  const draftPointsRef = useRef<Array<[number, number]>>([]);
  const onSpatialFilterRef = useRef(onSpatialFilter);

  useEffect(() => {
    drawModeRef.current = drawMode;
  }, [drawMode]);

  useEffect(() => {
    radiusKmRef.current = radiusKm;
  }, [radiusKm]);

  useEffect(() => {
    draftPointsRef.current = draftPoints;
  }, [draftPoints]);

  useEffect(() => {
    onSpatialFilterRef.current = onSpatialFilter;
  }, [onSpatialFilter]);

  const redrawFencePreview = (pts: Array<[number, number]>, mode: DrawMode) => {
    const drawGroup = drawGroupRef.current;
    if (!drawGroup) return;
    drawGroup.clearLayers();
    if (pts.length === 0) return;
    if (mode === "rect" && pts.length >= 2) {
      const [[lat1, lon1], [lat2, lon2]] = [pts[0], pts[1]];
      L.rectangle(
        [
          [lat1, lon1],
          [lat2, lon2],
        ],
        { color: "#d97706", weight: 2, fillColor: "#f59e0b", fillOpacity: 0.18, dashArray: "5 4" },
      ).addTo(drawGroup);
      return;
    }
    for (const pt of pts) {
      L.circleMarker(pt, { radius: 4, color: "#d97706", fillColor: "#f59e0b", fillOpacity: 1 }).addTo(drawGroup);
    }
    if (pts.length >= 3) {
      L.polygon(pts, {
        color: "#d97706",
        weight: 2,
        fillColor: "#f59e0b",
        fillOpacity: 0.18,
        dashArray: "5 4",
      }).addTo(drawGroup);
    } else if (pts.length === 2) {
      L.polyline(pts, { color: "#d97706", weight: 2, dashArray: "5 4" }).addTo(drawGroup);
    }
  };

  useEffect(() => {
    if (!containerRef.current || mapRef.current) return;
    const map = L.map(containerRef.current, {
      center: [28, 25],
      zoom: 2,
      minZoom: 2,
      maxZoom: 16,
      worldCopyJump: true,
    });
    const overlays = L.layerGroup().addTo(map);
    const drawGroup = L.layerGroup().addTo(map);
    mapRef.current = map;
    overlayGroupRef.current = overlays;
    drawGroupRef.current = drawGroup;

    map.on("click", (ev: L.LeafletMouseEvent) => {
      const filterCb = onSpatialFilterRef.current;
      if (!filterCb) return;
      const mode = drawModeRef.current;
      const lat = Number(ev.latlng.lat.toFixed(4));
      const lon = Number(ev.latlng.lng.toFixed(4));

      if (mode === "radius") {
        const center = { lat, lon };
        const km = radiusKmRef.current;
        drawGroup.clearLayers();
        L.circle([center.lat, center.lon], {
          radius: km * 1000,
          color: "#2563eb",
          weight: 1.5,
          fillColor: "#2563eb",
          fillOpacity: 0.12,
          dashArray: "4 4",
        }).addTo(drawGroup);
        filterCb({ kind: "radius", center, radiusKm: km });
        setDrawMode("none");
        setDraftPoints([]);
        return;
      }

      if (mode === "rect") {
        const cur = draftPointsRef.current;
        if (cur.length === 0) {
          const next: Array<[number, number]> = [[lat, lon]];
          setDraftPoints(next);
          redrawFencePreview(next, "rect");
        } else {
          const [lat1, lon1] = cur[0];
          const north = Math.max(lat1, lat);
          const south = Math.min(lat1, lat);
          const west = Math.min(lon1, lon);
          const east = Math.max(lon1, lon);
          const rectCorners: Array<[number, number]> = [
            [north, west],
            [north, east],
            [south, east],
            [south, west],
          ];
          redrawFencePreview([cur[0], [lat, lon]], "rect");
          filterCb({ kind: "polygon", polygon: pointsToClosedGeoJSON(rectCorners) });
          setDrawMode("none");
          setDraftPoints([]);
        }
        return;
      }

      if (mode === "polygon") {
        const next: Array<[number, number]> = [...draftPointsRef.current, [lat, lon]];
        setDraftPoints(next);
        redrawFencePreview(next, "polygon");
      }
    });

    return () => {
      map.remove();
      mapRef.current = null;
      overlayGroupRef.current = null;
      drawGroupRef.current = null;
      tileLayerRef.current = null;
    };
  }, []);

  useEffect(() => {
    const map = mapRef.current;
    if (!map) return;
    if (tileLayerRef.current) {
      map.removeLayer(tileLayerRef.current);
      tileLayerRef.current = null;
    }
    let layer: L.Layer;
    if (tileMode === "intranet" && intranetTileUrl) {
      layer = L.tileLayer(intranetTileUrl, { maxZoom: 18 });
    } else {
      layer = new OfflineVectorGridLayer(theme === "dark");
    }
    layer.addTo(map);
    tileLayerRef.current = layer;
  }, [tileMode, intranetTileUrl, theme]);

  useEffect(() => {
    const map = mapRef.current;
    const group = overlayGroupRef.current;
    if (!map || !group) return;
    group.clearLayers();

    const bounds = L.latLngBounds([]);

    // Render PostGIS geoshape polygons / lines first so point markers remain cleanly clickable above them.
    for (const sh of shapes) {
      if (!sh.geometry || typeof sh.geometry !== "object") continue;
      const isSelected = sh.id === selectedId || Boolean(sh.selected);
      try {
        const geoLayer = L.geoJSON(sh.geometry as unknown as GeoJSON.GeoJsonObject, {
          style: {
            color: sh.color || "#2563eb",
            weight: isSelected ? 3 : 2,
            fillColor: sh.color || "#2563eb",
            fillOpacity: isSelected ? 0.28 : 0.14,
          },
        });
        geoLayer.bindTooltip(
          `<div style="font-size:11.5px;"><strong>${sh.label}</strong><br/><span style="color:#64748b;">${sh.objectType} · ${sh.id}${sh.status ? ` · ${sh.status}` : ""}</span>${sh.sublabel ? `<br/>${sh.sublabel}` : ""}</div>`,
          { sticky: true },
        );
        geoLayer.on("click", () => {
          if (drawModeRef.current === "none" && onSelectShape) onSelectShape(sh);
        });
        geoLayer.addTo(group);
        const lb = geoLayer.getBounds();
        if (lb.isValid()) bounds.extend(lb);
      } catch {
        // Ignore malformed geometry fragments without breaking the map canvas.
      }
    }

    for (const rt of routes) {
      const line = L.polyline([rt.from, rt.to], {
        color: rt.color,
        weight: rt.dashed ? 2 : 2.5,
        opacity: 0.85,
        dashArray: rt.dashed ? "6 6" : undefined,
      });
      if (rt.label) line.bindTooltip(rt.label, { sticky: true });
      line.addTo(group);
      bounds.extend(rt.from);
      bounds.extend(rt.to);
    }

    for (const m of markers) {
      if (!Number.isFinite(m.lat) || !Number.isFinite(m.lon)) continue;
      bounds.extend([m.lat, m.lon]);
      const isSelected = m.id === selectedId || Boolean(m.selected);
      const lm = L.marker([m.lat, m.lon], { icon: makeMarkerIcon(m, isSelected) });
      lm.bindTooltip(
        `<div style="font-size:11.5px;"><strong>${m.label}</strong><br/><span style="color:#64748b;">${m.objectType} · ${m.id}${m.status ? ` · ${m.status}` : ""}</span>${m.sublabel ? `<br/>${m.sublabel}` : ""}</div>`,
        { direction: "top", offset: [0, -6] },
      );
      lm.on("click", () => {
        if (drawModeRef.current === "none" && onSelectMarker) onSelectMarker(m);
      });
      lm.addTo(group);
    }

    if (bounds.isValid() && !selectedId && !activeSpatialLabel) {
      if (bounds.getNorthEast().equals(bounds.getSouthWest())) {
        map.setView(bounds.getCenter(), 5);
      } else {
        map.fitBounds(bounds, { padding: [36, 36], maxZoom: 7 });
      }
    }
  }, [markers, shapes, routes, selectedId, onSelectMarker, onSelectShape, activeSpatialLabel]);

  const handleFilterViewportBbox = () => {
    const map = mapRef.current;
    if (!map || !onSpatialFilter) return;
    const b = map.getBounds();
    drawGroupRef.current?.clearLayers();
    setDrawMode("none");
    setDraftPoints([]);
    onSpatialFilter({
      kind: "bbox",
      topLeft: { lat: Number(b.getNorth().toFixed(4)), lon: Number(b.getWest().toFixed(4)) },
      bottomRight: { lat: Number(b.getSouth().toFixed(4)), lon: Number(b.getEast().toFixed(4)) },
    });
  };

  const handleCommitPolygonFence = () => {
    if (!onSpatialFilter || draftPoints.length < 3) return;
    const poly = pointsToClosedGeoJSON(draftPoints);
    redrawFencePreview(draftPoints, "polygon");
    onSpatialFilter({ kind: "polygon", polygon: poly });
    setDrawMode("none");
    setDraftPoints([]);
  };

  const handleClearSpatial = () => {
    drawGroupRef.current?.clearLayers();
    setDrawMode("none");
    setDraftPoints([]);
    onSpatialFilter?.(null);
  };

  const toggleMode = (target: DrawMode) => {
    setDraftPoints([]);
    if (drawMode === target) {
      drawGroupRef.current?.clearLayers();
      setDrawMode("none");
    } else {
      drawGroupRef.current?.clearLayers();
      setDrawMode(target);
    }
  };

  return (
    <div
      className="rounded-[10px] border overflow-hidden"
      style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
      data-testid="geo-map-canvas"
    >
      <div
        className="flex items-center justify-between gap-3 px-3.5 py-2.5 flex-wrap"
        style={{ background: "var(--bg-surface-muted)", borderBottom: "1px solid var(--border-subtle)" }}
      >
        <div className="flex items-center gap-2 flex-wrap">
          <MapPin size={14} style={{ color: "var(--accent)" }} />
          <strong className="text-[12.5px]">{t("geo.layerTitle")}</strong>
          <Badge tone="blue" mono>
            {t("geo.pointsCount", { count: markers.length })}
          </Badge>
          {shapes.length > 0 && (
            <Badge tone="ai" mono>
              {t("geo.shapesCount", { count: shapes.length })}
            </Badge>
          )}
          <Badge tone="green" mono data-testid="geo-offline-badge">
            {tileMode === "intranet" && intranetTileUrl ? t("geo.tileIntranet") : t("geo.tileGrid")}
          </Badge>
          {activeSpatialLabel && (
            <Badge tone="amber" mono className="gap-1.5" data-testid="geo-active-spatial-badge">
              <span>{activeSpatialLabel}</span>
              <button type="button" onClick={handleClearSpatial} className="cursor-pointer hover:opacity-80">
                <X size={11} />
              </button>
            </Badge>
          )}
        </div>

        <div className="flex items-center gap-1.5 flex-wrap">
          {onSpatialFilter && (
            <>
              <Button
                size="xs"
                variant={drawMode === "rect" ? "primary" : "default"}
                icon={<Square size={11} />}
                onClick={() => toggleMode("rect")}
                title={t("geo.rectFenceTip")}
                data-testid="geo-rect-fence-btn"
              >
                {drawMode === "rect"
                  ? draftPoints.length === 0
                    ? t("geo.rectPickingFirst")
                    : t("geo.rectPickingSecond")
                  : t("geo.rectFenceBtn")}
              </Button>
              <Button
                size="xs"
                variant={drawMode === "polygon" ? "primary" : "default"}
                icon={<Pentagon size={11} />}
                onClick={() => toggleMode("polygon")}
                title={t("geo.polyFenceTip")}
                data-testid="geo-poly-fence-btn"
              >
                {drawMode === "polygon"
                  ? t("geo.polyPickingCount", { count: draftPoints.length })
                  : t("geo.polyFenceBtn")}
              </Button>
              {drawMode === "polygon" && draftPoints.length >= 3 && (
                <Button
                  size="xs"
                  variant="primary"
                  icon={<Check size={11} />}
                  onClick={handleCommitPolygonFence}
                  data-testid="geo-poly-apply-btn"
                >
                  {t("geo.polyApplyBtn")}
                </Button>
              )}
              <Button
                size="xs"
                variant={drawMode === "radius" ? "primary" : "default"}
                icon={<Crosshair size={12} />}
                onClick={() => toggleMode("radius")}
                title={t("geo.radiusTip")}
              >
                {drawMode === "radius" ? t("geo.radiusPicking") : t("geo.radiusBtn")}
              </Button>
              <div className="flex items-center gap-1">
                <Input
                  type="number"
                  min={50}
                  max={15000}
                  step={250}
                  value={radiusKm}
                  onChange={(e) => {
                    const n = Number(e.target.value);
                    if (Number.isFinite(n)) setRadiusKm(n);
                  }}
                  className="w-[68px] h-6 text-[11.5px] font-mono-num"
                />
                <span className="text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                  km
                </span>
              </div>
              <Button
                size="xs"
                icon={<Maximize2 size={12} />}
                onClick={handleFilterViewportBbox}
                title={t("geo.bboxTip")}
              >
                {t("geo.bboxBtn")}
              </Button>
            </>
          )}

          {intranetTileUrl && (
            <Select
              value={tileMode}
              onChange={(e) => setTileMode(e.target.value as TileMode)}
              className="h-6 text-[11.5px] px-2"
            >
              <option value="offline-grid">{t("geo.tileGrid")}</option>
              <option value="intranet">{t("geo.tileIntranet")}</option>
            </Select>
          )}
        </div>
      </div>

      <div
        ref={containerRef}
        style={{ height, width: "100%", cursor: drawMode !== "none" ? "crosshair" : "grab" }}
      />
    </div>
  );
}
