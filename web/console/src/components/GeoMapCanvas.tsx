import L from "leaflet";
import { Crosshair, MapPin, Maximize2, X } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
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

export interface GeoMapRoute {
  id: string;
  from: [number, number];
  to: [number, number];
  color: string;
  dashed?: boolean;
  label?: string;
}

export interface GeoSpatialQuery {
  kind: "radius" | "bbox";
  center?: { lat: number; lon: number };
  radiusKm?: number;
  topLeft?: { lat: number; lon: number };
  bottomRight?: { lat: number; lon: number };
}

interface GeoMapCanvasProps {
  markers: GeoMapMarker[];
  routes?: GeoMapRoute[];
  height?: number;
  selectedId?: string;
  onSelectMarker?: (marker: GeoMapMarker) => void;
  onSpatialFilter?: (q: GeoSpatialQuery | null) => void;
  activeSpatialLabel?: string;
}

type TileMode = "positron" | "dark" | "offline-grid";

function makeMarkerIcon(m: GeoMapMarker, isSelected: boolean): L.DivIcon {
  const size = isSelected ? 18 : 13;
  const ring = isSelected ? `0 0 0 4px ${m.color}44, 0 2px 6px rgba(15,23,42,.35)` : `0 1px 4px rgba(15,23,42,.28)`;
  return L.divIcon({
    className: "leaflet-div-icon",
    iconSize: [size, size],
    iconAnchor: [size / 2, size / 2],
    html: `<div style="width:${size}px;height:${size}px;border-radius:50%;background:${m.color};border:2px solid #ffffff;box-shadow:${ring};"></div>`,
  });
}

class OfflineGridLayer extends L.GridLayer {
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
      ctx.strokeStyle = this.dark ? "rgba(148, 163, 184, 0.16)" : "rgba(148, 163, 184, 0.28)";
      ctx.lineWidth = 1;
      ctx.strokeRect(0, 0, size.x, size.y);
      ctx.strokeStyle = this.dark ? "rgba(148, 163, 184, 0.08)" : "rgba(148, 163, 184, 0.14)";
      ctx.beginPath();
      ctx.moveTo(size.x / 2, 0);
      ctx.lineTo(size.x / 2, size.y);
      ctx.moveTo(0, size.y / 2);
      ctx.lineTo(size.x, size.y / 2);
      ctx.stroke();
      ctx.fillStyle = this.dark ? "rgba(148, 163, 184, 0.4)" : "rgba(100, 116, 139, 0.45)";
      ctx.font = "10px monospace";
      ctx.fillText(`z${coords.z}/${coords.x}/${coords.y}`, 6, 14);
    }
    return tile;
  }
}

export function GeoMapCanvas({
  markers,
  routes = [],
  height = 440,
  selectedId,
  onSelectMarker,
  onSpatialFilter,
  activeSpatialLabel,
}: GeoMapCanvasProps) {
  const { t } = useTranslation();
  const { theme } = useTheme();
  const containerRef = useRef<HTMLDivElement | null>(null);
  const mapRef = useRef<L.Map | null>(null);
  const tileLayerRef = useRef<L.Layer | null>(null);
  const overlayGroupRef = useRef<L.LayerGroup | null>(null);
  const radiusCircleRef = useRef<L.Circle | null>(null);

  const [tileMode, setTileMode] = useState<TileMode>(theme === "dark" ? "dark" : "positron");
  const [radiusMode, setRadiusMode] = useState(false);
  const [radiusKm, setRadiusKm] = useState(2500);
  const radiusModeRef = useRef(false);
  const radiusKmRef = useRef(2500);

  useEffect(() => {
    radiusModeRef.current = radiusMode;
  }, [radiusMode]);

  useEffect(() => {
    radiusKmRef.current = radiusKm;
  }, [radiusKm]);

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
    mapRef.current = map;
    overlayGroupRef.current = overlays;

    map.on("click", (ev: L.LeafletMouseEvent) => {
      if (!radiusModeRef.current || !onSpatialFilter) return;
      const center = { lat: Number(ev.latlng.lat.toFixed(4)), lon: Number(ev.latlng.lng.toFixed(4)) };
      const km = radiusKmRef.current;
      if (radiusCircleRef.current) radiusCircleRef.current.remove();
      radiusCircleRef.current = L.circle([center.lat, center.lon], {
        radius: km * 1000,
        color: "#2563eb",
        weight: 1.5,
        fillColor: "#2563eb",
        fillOpacity: 0.12,
        dashArray: "4 4",
      }).addTo(map);
      onSpatialFilter({ kind: "radius", center, radiusKm: km });
      setRadiusMode(false);
    });

    return () => {
      map.remove();
      mapRef.current = null;
      overlayGroupRef.current = null;
      tileLayerRef.current = null;
      radiusCircleRef.current = null;
    };
  }, [onSpatialFilter]);

  useEffect(() => {
    const map = mapRef.current;
    if (!map) return;
    if (tileLayerRef.current) {
      map.removeLayer(tileLayerRef.current);
      tileLayerRef.current = null;
    }
    let layer: L.Layer;
    if (tileMode === "offline-grid") {
      layer = new OfflineGridLayer(theme === "dark");
    } else if (tileMode === "dark") {
      layer = L.tileLayer(
        "https://server.arcgisonline.com/ArcGIS/rest/services/Canvas/World_Dark_Gray_Base/MapServer/tile/{z}/{y}/{x}",
        { attribution: "Tiles &copy; Esri", maxZoom: 16 },
      );
    } else {
      layer = L.tileLayer(
        "https://server.arcgisonline.com/ArcGIS/rest/services/Canvas/World_Light_Gray_Base/MapServer/tile/{z}/{y}/{x}",
        { attribution: "Tiles &copy; Esri", maxZoom: 16 },
      );
    }
    layer.addTo(map);
    tileLayerRef.current = layer;
  }, [tileMode, theme]);

  useEffect(() => {
    const map = mapRef.current;
    const group = overlayGroupRef.current;
    if (!map || !group) return;
    group.clearLayers();

    for (const rt of routes) {
      const line = L.polyline([rt.from, rt.to], {
        color: rt.color,
        weight: rt.dashed ? 2 : 2.5,
        opacity: 0.85,
        dashArray: rt.dashed ? "6 6" : undefined,
      });
      if (rt.label) line.bindTooltip(rt.label, { sticky: true });
      line.addTo(group);
    }

    const bounds: L.LatLngExpression[] = [];
    for (const m of markers) {
      if (!Number.isFinite(m.lat) || !Number.isFinite(m.lon)) continue;
      bounds.push([m.lat, m.lon]);
      const isSelected = m.id === selectedId || Boolean(m.selected);
      const lm = L.marker([m.lat, m.lon], { icon: makeMarkerIcon(m, isSelected) });
      lm.bindTooltip(
        `<div style="font-size:11.5px;"><strong>${m.label}</strong><br/><span style="color:#64748b;">${m.objectType} · ${m.id}${m.status ? ` · ${m.status}` : ""}</span>${m.sublabel ? `<br/>${m.sublabel}` : ""}</div>`,
        { direction: "top", offset: [0, -6] },
      );
      lm.on("click", () => {
        if (!radiusModeRef.current && onSelectMarker) onSelectMarker(m);
      });
      lm.addTo(group);
    }

    if (bounds.length > 1 && !selectedId && !activeSpatialLabel) {
      map.fitBounds(L.latLngBounds(bounds), { padding: [36, 36], maxZoom: 6 });
    } else if (bounds.length === 1 && !activeSpatialLabel) {
      map.setView(bounds[0], 5);
    }
  }, [markers, routes, selectedId, onSelectMarker, activeSpatialLabel]);

  const handleFilterViewportBbox = () => {
    const map = mapRef.current;
    if (!map || !onSpatialFilter) return;
    const b = map.getBounds();
    if (radiusCircleRef.current) {
      radiusCircleRef.current.remove();
      radiusCircleRef.current = null;
    }
    onSpatialFilter({
      kind: "bbox",
      topLeft: { lat: Number(b.getNorth().toFixed(4)), lon: Number(b.getWest().toFixed(4)) },
      bottomRight: { lat: Number(b.getSouth().toFixed(4)), lon: Number(b.getEast().toFixed(4)) },
    });
  };

  const handleClearSpatial = () => {
    if (radiusCircleRef.current) {
      radiusCircleRef.current.remove();
      radiusCircleRef.current = null;
    }
    setRadiusMode(false);
    onSpatialFilter?.(null);
  };

  return (
    <div
      className="rounded-[10px] border overflow-hidden"
      style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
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
          {activeSpatialLabel && (
            <Badge tone="amber" mono className="gap-1.5">
              <span>{activeSpatialLabel}</span>
              <button type="button" onClick={handleClearSpatial} className="cursor-pointer hover:opacity-80">
                <X size={11} />
              </button>
            </Badge>
          )}
        </div>

        <div className="flex items-center gap-2 flex-wrap">
          {onSpatialFilter && (
            <>
              <Button
                size="xs"
                variant={radiusMode ? "primary" : "default"}
                icon={<Crosshair size={12} />}
                onClick={() => setRadiusMode((v) => !v)}
                title={t("geo.radiusTip")}
              >
                {radiusMode ? t("geo.radiusPicking") : t("geo.radiusBtn")}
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
                  className="w-[74px] h-6 text-[11.5px] font-mono-num"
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

          <Select
            value={tileMode}
            onChange={(e) => setTileMode(e.target.value as TileMode)}
            className="h-6 text-[11.5px] px-2"
          >
            <option value="positron">{t("geo.tileLight")}</option>
            <option value="dark">{t("geo.tileDark")}</option>
            <option value="offline-grid">{t("geo.tileGrid")}</option>
          </Select>
        </div>
      </div>

      <div ref={containerRef} style={{ height, width: "100%", cursor: radiusMode ? "crosshair" : "grab" }} />
    </div>
  );
}
