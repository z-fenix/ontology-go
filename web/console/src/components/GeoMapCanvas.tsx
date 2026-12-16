import { Button, ButtonGroup, HTMLSelect, Icon, Intent, NumericInput, Tag } from "@blueprintjs/core";
import L from "leaflet";
import { useEffect, useRef, useState } from "react";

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
  const ring = isSelected ? `0 0 0 4px ${m.color}44, 0 2px 6px rgba(0,0,0,.35)` : `0 1px 4px rgba(0,0,0,.3)`;
  return L.divIcon({
    className: "leaflet-div-icon",
    iconSize: [size, size],
    iconAnchor: [size / 2, size / 2],
    html: `<div style="width:${size}px;height:${size}px;border-radius:50%;background:${m.color};border:2px solid #ffffff;box-shadow:${ring};"></div>`,
  });
}

// Offline vector graticule grid layer so the map renders cleanly even without external tile network access.
class OfflineGridLayer extends L.GridLayer {
  createTile(coords: L.Coords): HTMLElement {
    const tile = document.createElement("canvas");
    const size = this.getTileSize();
    tile.width = size.x;
    tile.height = size.y;
    const ctx = tile.getContext("2d");
    if (ctx) {
      ctx.fillStyle = "#182026";
      ctx.fillRect(0, 0, size.x, size.y);
      ctx.strokeStyle = "rgba(138, 187, 255, 0.14)";
      ctx.lineWidth = 1;
      ctx.strokeRect(0, 0, size.x, size.y);
      ctx.strokeStyle = "rgba(138, 187, 255, 0.06)";
      ctx.beginPath();
      ctx.moveTo(size.x / 2, 0);
      ctx.lineTo(size.x / 2, size.y);
      ctx.moveTo(0, size.y / 2);
      ctx.lineTo(size.x, size.y / 2);
      ctx.stroke();
      ctx.fillStyle = "rgba(143, 153, 168, 0.35)";
      ctx.font = "10px monospace";
      ctx.fillText(`z${coords.z}/${coords.x}/${coords.y}`, 6, 14);
    }
    return tile;
  }
}

export function GeoMapCanvas({
  markers,
  routes = [],
  height = 420,
  selectedId,
  onSelectMarker,
  onSpatialFilter,
  activeSpatialLabel,
}: GeoMapCanvasProps) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const mapRef = useRef<L.Map | null>(null);
  const tileLayerRef = useRef<L.Layer | null>(null);
  const overlayGroupRef = useRef<L.LayerGroup | null>(null);
  const radiusCircleRef = useRef<L.Circle | null>(null);

  const [tileMode, setTileMode] = useState<TileMode>("positron");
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

  // Initialize Leaflet map once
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
      if (radiusCircleRef.current) {
        radiusCircleRef.current.remove();
      }
      radiusCircleRef.current = L.circle([center.lat, center.lon], {
        radius: km * 1000,
        color: "#2d72d2",
        weight: 1.5,
        fillColor: "#2d72d2",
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

  // Switch tile / offline grid layer
  useEffect(() => {
    const map = mapRef.current;
    if (!map) return;
    if (tileLayerRef.current) {
      map.removeLayer(tileLayerRef.current);
      tileLayerRef.current = null;
    }
    let layer: L.Layer;
    if (tileMode === "offline-grid") {
      layer = new OfflineGridLayer();
    } else if (tileMode === "dark") {
      layer = L.tileLayer("https://server.arcgisonline.com/ArcGIS/rest/services/Canvas/World_Dark_Gray_Base/MapServer/tile/{z}/{y}/{x}", {
        attribution: "Tiles &copy; Esri",
        maxZoom: 16,
      });
    } else {
      layer = L.tileLayer("https://server.arcgisonline.com/ArcGIS/rest/services/Canvas/World_Light_Gray_Base/MapServer/tile/{z}/{y}/{x}", {
        attribution: "Tiles &copy; Esri",
        maxZoom: 16,
      });
    }
    layer.addTo(map);
    tileLayerRef.current = layer;
  }, [tileMode]);

  // Render markers and routes
  useEffect(() => {
    const map = mapRef.current;
    const group = overlayGroupRef.current;
    if (!map || !group) return;
    group.clearLayers();

    for (const rt of routes) {
      const line = L.polyline([rt.from, rt.to], {
        color: rt.color,
        weight: rt.dashed ? 2 : 2.5,
        opacity: 0.8,
        dashArray: rt.dashed ? "6 6" : undefined,
      });
      if (rt.label) {
        line.bindTooltip(rt.label, { sticky: true });
      }
      line.addTo(group);
    }

    const bounds: L.LatLngExpression[] = [];
    for (const m of markers) {
      if (!Number.isFinite(m.lat) || !Number.isFinite(m.lon)) continue;
      bounds.push([m.lat, m.lon]);
      const isSelected = m.id === selectedId || Boolean(m.selected);
      const lm = L.marker([m.lat, m.lon], { icon: makeMarkerIcon(m, isSelected) });
      lm.bindTooltip(
        `<div style="font-size:11.5px;"><strong>${m.label}</strong><br/><span style="color:#5f6b7c;">${m.objectType} · ${m.id}${m.status ? ` · ${m.status}` : ""}</span>${m.sublabel ? `<br/>${m.sublabel}` : ""}</div>`,
        { direction: "top", offset: [0, -6] },
      );
      lm.on("click", () => {
        if (!radiusModeRef.current && onSelectMarker) {
          onSelectMarker(m);
        }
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
    <div className="geo-map-shell">
      <div className="geo-map-toolbar">
        <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
          <Icon icon="map-marker" size={14} color="#2d72d2" />
          <strong style={{ fontSize: 12 }}>PostGIS Geospatial Layer</strong>
          <Tag minimal style={{ fontSize: 11 }}>
            {markers.length} plotted
          </Tag>
          {activeSpatialLabel && (
            <Tag intent={Intent.PRIMARY} onRemove={handleClearSpatial} style={{ fontSize: 11 }}>
              {activeSpatialLabel}
            </Tag>
          )}
        </div>

        <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
          {onSpatialFilter && (
            <>
              <ButtonGroup>
                <Button
                  small
                  icon="locate"
                  intent={radiusMode ? Intent.PRIMARY : Intent.NONE}
                  onClick={() => setRadiusMode((v) => !v)}
                  title="Click any point on the map to execute a PostGIS ST_DWithin radius query"
                >
                  {radiusMode ? "Click map center…" : "Radius Query"}
                </Button>
                <Button
                  small
                  icon="maximize"
                  onClick={handleFilterViewportBbox}
                  title="Execute PostGIS ST_MakeEnvelope bounding-box filter for current viewport"
                >
                  Filter Viewport
                </Button>
              </ButtonGroup>
              <div style={{ display: "flex", alignItems: "center", gap: 4 }}>
                <NumericInput
                  size="small"
                  style={{ width: 72 }}
                  min={50}
                  max={15000}
                  stepSize={250}
                  majorStepSize={1000}
                  value={radiusKm}
                  onValueChange={(v) => Number.isFinite(v) && setRadiusKm(v)}
                />
                <span className="f-muted" style={{ fontSize: 11 }}>
                  km
                </span>
              </div>
            </>
          )}

          <HTMLSelect
            minimal
            value={tileMode}
            onChange={(e) => setTileMode(e.target.value as TileMode)}
            style={{ fontSize: 11.5 }}
          >
            <option value="positron">Map: Foundry Light</option>
            <option value="dark">Map: Foundry Dark</option>
            <option value="offline-grid">Map: Tactical Grid (Offline)</option>
          </HTMLSelect>
        </div>
      </div>

      <div ref={containerRef} style={{ height, width: "100%", cursor: radiusMode ? "crosshair" : "grab" }} />
    </div>
  );
}
