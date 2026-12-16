import { Button, ButtonGroup, Callout, HTMLSelect, Icon, Intent, NumericInput, Tag } from "@blueprintjs/core";
import L from "leaflet";
import { useEffect, useMemo, useRef, useState } from "react";
import { searchGeoLocatedInterface, type ControlTowerSession } from "../api";
import type { ObjectView, PlantProps, ShipmentProps, WarehouseProps } from "../types";

interface NetworkMapViewProps {
  session: ControlTowerSession;
  regionFilter: string;
  plants: ObjectView<PlantProps>[];
  warehouses: ObjectView<WarehouseProps>[];
  shipments: ObjectView<ShipmentProps>[];
}

type TileMode = "positron" | "dark" | "offline";

class TacticalGridLayer extends L.GridLayer {
  createTile(coords: L.Coords): HTMLElement {
    const c = document.createElement("canvas");
    const sz = this.getTileSize();
    c.width = sz.x;
    c.height = sz.y;
    const ctx = c.getContext("2d");
    if (ctx) {
      ctx.fillStyle = "#182026";
      ctx.fillRect(0, 0, sz.x, sz.y);
      ctx.strokeStyle = "rgba(138, 187, 255, 0.14)";
      ctx.strokeRect(0, 0, sz.x, sz.y);
      ctx.fillStyle = "rgba(143, 153, 168, 0.35)";
      ctx.font = "10px monospace";
      ctx.fillText(`z${coords.z}/${coords.x}/${coords.y}`, 6, 14);
    }
    return c;
  }
}

function pinIcon(bg: string, symbol: string, size = 22): L.DivIcon {
  return L.divIcon({
    className: "leaflet-div-icon",
    iconSize: [size, size],
    iconAnchor: [size / 2, size / 2],
    html: `<div style="width:${size}px;height:${size}px;border-radius:4px;background:${bg};color:#fff;border:2px solid #fff;box-shadow:0 2px 6px rgba(0,0,0,.35);display:flex;align-items:center;justify-content:center;font-weight:700;font-size:10px;">${symbol}</div>`,
  });
}

export function NetworkMapView({ session, regionFilter, plants, warehouses, shipments }: NetworkMapViewProps) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const mapRef = useRef<L.Map | null>(null);
  const tileRef = useRef<L.Layer | null>(null);
  const overlayRef = useRef<L.LayerGroup | null>(null);
  const circleRef = useRef<L.Circle | null>(null);

  const [tileMode, setTileMode] = useState<TileMode>("positron");
  const [radiusMode, setRadiusMode] = useState(false);
  const [radiusKm, setRadiusKm] = useState(2500);
  const radiusModeRef = useRef(false);
  const radiusKmRef = useRef(2500);

  const [spatialResult, setSpatialResult] = useState<{ label: string; hits: ObjectView[] } | null>(null);
  const [spatialErr, setSpatialErr] = useState("");
  const [selectedItem, setSelectedItem] = useState<{ kind: string; title: string; pk: string; details: Record<string, unknown> } | null>(
    null,
  );

  useEffect(() => {
    radiusModeRef.current = radiusMode;
  }, [radiusMode]);
  useEffect(() => {
    radiusKmRef.current = radiusKm;
  }, [radiusKm]);

  const visiblePlants = useMemo(
    () => plants.filter((p) => regionFilter === "ALL" || p.properties.region === regionFilter),
    [plants, regionFilter],
  );
  const visibleWarehouses = useMemo(
    () => warehouses.filter((w) => regionFilter === "ALL" || w.properties.region === regionFilter),
    [warehouses, regionFilter],
  );
  const visibleShipments = useMemo(
    () => shipments.filter((s) => regionFilter === "ALL" || s.properties.region === regionFilter),
    [shipments, regionFilter],
  );

  const spatialHitKeys = useMemo(() => {
    if (!spatialResult) return null;
    return new Set(spatialResult.hits.map((h) => `${h.type}:${h.pk}`));
  }, [spatialResult]);

  useEffect(() => {
    if (!containerRef.current || mapRef.current) return;
    const map = L.map(containerRef.current, { center: [28, 30], zoom: 2, minZoom: 2, maxZoom: 14, worldCopyJump: true });
    overlayRef.current = L.layerGroup().addTo(map);
    mapRef.current = map;

    map.on("click", (ev: L.LeafletMouseEvent) => {
      if (!radiusModeRef.current) return;
      const lat = Number(ev.latlng.lat.toFixed(4));
      const lon = Number(ev.latlng.lng.toFixed(4));
      const km = radiusKmRef.current;
      if (circleRef.current) circleRef.current.remove();
      circleRef.current = L.circle([lat, lon], {
        radius: km * 1000,
        color: "#2d72d2",
        weight: 1.5,
        fillColor: "#2d72d2",
        fillOpacity: 0.12,
        dashArray: "4 4",
      }).addTo(map);
      setRadiusMode(false);
      setSpatialErr("");
      searchGeoLocatedInterface(session, {
        withinDistance: { field: "location", center: { lat, lon }, distanceMeters: km * 1000 },
      })
        .then((hits) => setSpatialResult({ label: `PostGIS ST_DWithin(${lat}, ${lon}, ${km}km)`, hits }))
        .catch((e) => setSpatialErr((e as Error).message));
    });

    return () => {
      map.remove();
      mapRef.current = null;
      overlayRef.current = null;
      tileRef.current = null;
      circleRef.current = null;
    };
  }, [session]);

  useEffect(() => {
    const map = mapRef.current;
    if (!map) return;
    if (tileRef.current) {
      map.removeLayer(tileRef.current);
      tileRef.current = null;
    }
    const layer: L.Layer =
      tileMode === "offline"
        ? new TacticalGridLayer()
        : tileMode === "dark"
          ? L.tileLayer("https://server.arcgisonline.com/ArcGIS/rest/services/Canvas/World_Dark_Gray_Base/MapServer/tile/{z}/{y}/{x}", {
              attribution: "Tiles &copy; Esri",
              maxZoom: 16,
            })
          : L.tileLayer("https://server.arcgisonline.com/ArcGIS/rest/services/Canvas/World_Light_Gray_Base/MapServer/tile/{z}/{y}/{x}", {
              attribution: "Tiles &copy; Esri",
              maxZoom: 16,
            });
    layer.addTo(map);
    tileRef.current = layer;
  }, [tileMode]);

  useEffect(() => {
    const group = overlayRef.current;
    const map = mapRef.current;
    if (!group || !map) return;
    group.clearLayers();

    const whById = new Map(warehouses.map((w) => [w.pk, w]));
    const plById = new Map(plants.map((p) => [p.pk, p]));

    // Draw Origin Warehouse -> Shipment -> Destination Plant arcs
    for (const s of visibleShipments) {
      const origin = whById.get(s.properties.originWarehouseId)?.properties.location;
      const dest = plById.get(s.properties.destinationPlantId)?.properties.location;
      const cur = s.properties.location;
      const color =
        s.properties.status === "DELAYED" || s.properties.status === "CUSTOMS_HOLD"
          ? "#cd4246"
          : s.properties.status === "REROUTED"
            ? "#2d72d2"
            : "#238551";
      const pts: [number, number][] = [];
      if (origin) pts.push([origin.lat, origin.lon]);
      if (cur) pts.push([cur.lat, cur.lon]);
      if (dest) pts.push([dest.lat, dest.lon]);
      if (pts.length >= 2) {
        L.polyline(pts, {
          color,
          weight: s.properties.status === "REROUTED" ? 2.5 : 2,
          dashArray: s.properties.transportMode === "AIR_FREIGHT" ? "5 5" : undefined,
          opacity: 0.78,
        })
          .bindTooltip(`${s.pk} (${s.properties.carrierName}) · ${s.properties.status} · +${s.properties.delayHours ?? 0}h`)
          .addTo(group);
      }
    }

    const addMarker = (
      kind: string,
      pk: string,
      title: string,
      loc: { lat: number; lon: number } | undefined,
      color: string,
      sym: string,
      details: Record<string, unknown>,
    ) => {
      if (!loc) return;
      if (spatialHitKeys && !spatialHitKeys.has(`${kind}:${pk}`)) return;
      const m = L.marker([loc.lat, loc.lon], { icon: pinIcon(color, sym) });
      m.bindTooltip(`<strong>${title}</strong><br/>${kind} · ${pk}`);
      m.on("click", () => {
        if (!radiusModeRef.current) setSelectedItem({ kind, title, pk, details });
      });
      m.addTo(group);
    };

    for (const w of visibleWarehouses) {
      addMarker("Warehouse", w.pk, w.properties.facilityName, w.properties.location, "#238551", "W", w.properties as unknown as Record<string, unknown>);
    }
    for (const p of visiblePlants) {
      const col = p.properties.status === "CONSTRAINED" ? "#c87619" : p.properties.status === "HALTED" ? "#cd4246" : "#2d72d2";
      addMarker("Plant", p.pk, p.properties.facilityName, p.properties.location, col, "P", p.properties as unknown as Record<string, unknown>);
    }
    for (const s of visibleShipments) {
      const col = s.properties.status === "DELAYED" || s.properties.status === "CUSTOMS_HOLD" ? "#cd4246" : "#2d72d2";
      addMarker("Shipment", s.pk, `${s.properties.trackingNumber} (${s.properties.transportMode})`, s.properties.location, col, "S", s.properties as unknown as Record<string, unknown>);
    }
  }, [visiblePlants, visibleWarehouses, visibleShipments, warehouses, plants, spatialHitKeys]);

  const filterViewport = () => {
    const map = mapRef.current;
    if (!map) return;
    const b = map.getBounds();
    if (circleRef.current) {
      circleRef.current.remove();
      circleRef.current = null;
    }
    setSpatialErr("");
    searchGeoLocatedInterface(session, {
      withinBoundingBox: {
        field: "location",
        topLeft: { lat: Number(b.getNorth().toFixed(4)), lon: Number(b.getWest().toFixed(4)) },
        bottomRight: { lat: Number(b.getSouth().toFixed(4)), lon: Number(b.getEast().toFixed(4)) },
      },
    })
      .then((hits) => setSpatialResult({ label: `PostGIS ST_MakeEnvelope (${hits.length} @GeoLocated hits)`, hits }))
      .catch((e) => setSpatialErr((e as Error).message));
  };

  const clearSpatial = () => {
    if (circleRef.current) {
      circleRef.current.remove();
      circleRef.current = null;
    }
    setSpatialResult(null);
    setRadiusMode(false);
  };

  return (
    <div style={{ display: "flex", flex: 1, minHeight: 0, overflow: "hidden" }}>
      <div style={{ flex: 1, display: "flex", flexDirection: "column", minWidth: 0 }}>
        <div
          style={{
            padding: "8px 12px",
            background: "#fff",
            borderBottom: "1px solid #d3d8de",
            display: "flex",
            flexDirection: "column",
            gap: 6,
          }}
        >
          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", flexWrap: "wrap", gap: 6 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
              <Icon icon="globe-network" color="#2d72d2" />
              <strong>Global Network Map</strong>
              <Tag minimal style={{ background: "#2d72d2", color: "#fff" }}>P: {visiblePlants.length}</Tag>
              <Tag minimal style={{ background: "#238551", color: "#fff" }}>W: {visibleWarehouses.length}</Tag>
              <Tag minimal style={{ background: "#cd4246", color: "#fff" }}>S: {visibleShipments.length}</Tag>
            </div>
            <HTMLSelect minimal value={tileMode} onChange={(e) => setTileMode(e.target.value as TileMode)} style={{ fontSize: 11.5 }}>
              <option value="positron">Esri Light Gray</option>
              <option value="dark">Esri Dark Gray</option>
              <option value="offline">Tactical Grid (Offline)</option>
            </HTMLSelect>
          </div>

          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", flexWrap: "wrap", gap: 8 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
              <ButtonGroup>
                <Button
                  small
                  icon="locate"
                  intent={radiusMode ? Intent.PRIMARY : Intent.NONE}
                  onClick={() => setRadiusMode((v) => !v)}
                >
                  {radiusMode ? "Click Map Center…" : "PostGIS Radius"}
                </Button>
                <Button small icon="maximize" onClick={filterViewport}>
                  PostGIS Viewport BBox
                </Button>
              </ButtonGroup>
              <div style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
                <NumericInput
                  size="small"
                  style={{ width: 68 }}
                  min={100}
                  max={15000}
                  stepSize={250}
                  majorStepSize={1000}
                  value={radiusKm}
                  onValueChange={(v) => Number.isFinite(v) && setRadiusKm(v)}
                />
                <span className="ct-muted" style={{ fontSize: 11 }}>km</span>
              </div>
            </div>
            {spatialResult && (
              <Tag intent={Intent.PRIMARY} onRemove={clearSpatial} style={{ maxWidth: "100%", fontSize: 11 }}>
                {spatialResult.label}: {spatialResult.hits.length} assets
              </Tag>
            )}
          </div>
        </div>

        {spatialErr && <Callout intent={Intent.DANGER}>{spatialErr}</Callout>}
        <div ref={containerRef} style={{ flex: 1, width: "100%", cursor: radiusMode ? "crosshair" : "grab" }} />
      </div>

      {/* Right Map Telemetry Inspector */}
      <aside className="ct-pane ct-pane-right" style={{ width: 340, minWidth: 320 }}>
        <div style={{ fontWeight: 700, fontSize: 11.5, textTransform: "uppercase", color: "#5f6b7c", marginBottom: 10 }}>
          Selected Geo-Located Asset
        </div>
        {selectedItem ? (
          <div className="ct-card">
            <div style={{ display: "flex", gap: 6, marginBottom: 6 }}>
              <Tag intent={Intent.PRIMARY}>{selectedItem.kind}</Tag>
              <strong className="ct-mono">{selectedItem.pk}</strong>
            </div>
            <div style={{ fontWeight: 600, fontSize: 14, marginBottom: 8 }}>{selectedItem.title}</div>
            <pre className="ct-code">{JSON.stringify(selectedItem.details, null, 2)}</pre>
          </div>
        ) : (
          <div className="ct-muted">
            Click any Plant (P), Warehouse (W), or Shipment (S) marker on the map to inspect its live PostGIS coordinates,
            derived counts, and telemetry struct.
          </div>
        )}
      </aside>
    </div>
  );
}
