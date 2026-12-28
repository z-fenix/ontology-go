import L from "leaflet";
import { useEffect, useMemo, useRef, useState } from "react";
import { searchGeoLocatedInterface, type ControlTowerSession } from "../api";
import {
  Button,
  ButtonGroup,
  Callout,
  HTMLSelect,
  HTMLTable,
  Icon,
  Intent,
  NumericInput,
  Tag,
} from "../components/WatchdeskPrimitives";
import { deployment } from "../deployment";
import type { ObjectView, PlantProps, ShipmentProps, WarehouseProps } from "../types";

export const MIN_SPATIAL_RADIUS_KM = 100;
export const MAX_SPATIAL_RADIUS_KM = 15000;

export function validateSpatialRadiusKm(value: number): string | null {
  if (!Number.isFinite(value) || value < MIN_SPATIAL_RADIUS_KM || value > MAX_SPATIAL_RADIUS_KM) {
    return `空间围栏半径必须在 ${MIN_SPATIAL_RADIUS_KM}–${MAX_SPATIAL_RADIUS_KM} km 之间`;
  }
  return null;
}

interface NetworkMapViewProps {
  session: ControlTowerSession;
  regionFilter: string;
  plants: ObjectView<PlantProps>[];
  warehouses: ObjectView<WarehouseProps>[];
  shipments: ObjectView<ShipmentProps>[];
}

type TileMode = "offline" | "configured";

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
      ctx.strokeStyle = "rgba(125, 177, 240, 0.16)";
      ctx.strokeRect(0, 0, sz.x, sz.y);
      ctx.fillStyle = "rgba(143, 153, 168, 0.45)";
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
    html: `<div style="width:${size}px;height:${size}px;border-radius:3px;background:${bg};color:#fff;border:2px solid #fff;box-shadow:0 2px 6px rgba(0,0,0,.35);display:flex;align-items:center;justify-content:center;font-weight:700;font-size:10px;">${symbol}</div>`,
  });
}

export function NetworkMapView({ session, regionFilter, plants, warehouses, shipments }: NetworkMapViewProps) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const mapRef = useRef<L.Map | null>(null);
  const tileRef = useRef<L.Layer | null>(null);
  const overlayRef = useRef<L.LayerGroup | null>(null);
  const circleRef = useRef<L.Circle | null>(null);

  const configuredTileUrl = deployment.mapTileUrl || import.meta.env.VITE_MAP_TILE_URL || "";
  const [viewMode, setViewMode] = useState<"map" | "list">("map");
  const [tileMode, setTileMode] = useState<TileMode>(configuredTileUrl ? "configured" : "offline");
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

  const allGeoRows = useMemo(() => {
    const rows: Array<{ kind: string; pk: string; title: string; region: string; status: string; lat?: number; lon?: number; details: Record<string, unknown> }> = [];
    for (const p of visiblePlants) {
      if (spatialHitKeys && !spatialHitKeys.has(`Plant:${p.pk}`)) continue;
      rows.push({
        kind: "Plant",
        pk: p.pk,
        title: p.properties.facilityName,
        region: p.properties.region,
        status: p.properties.status,
        lat: p.properties.location?.lat,
        lon: p.properties.location?.lon,
        details: p.properties as unknown as Record<string, unknown>,
      });
    }
    for (const w of visibleWarehouses) {
      if (spatialHitKeys && !spatialHitKeys.has(`Warehouse:${w.pk}`)) continue;
      rows.push({
        kind: "Warehouse",
        pk: w.pk,
        title: w.properties.facilityName,
        region: w.properties.region,
        status: w.properties.status,
        lat: w.properties.location?.lat,
        lon: w.properties.location?.lon,
        details: w.properties as unknown as Record<string, unknown>,
      });
    }
    for (const s of visibleShipments) {
      if (spatialHitKeys && !spatialHitKeys.has(`Shipment:${s.pk}`)) continue;
      rows.push({
        kind: "Shipment",
        pk: s.pk,
        title: `${s.properties.trackingNumber} (${s.properties.transportMode})`,
        region: s.properties.region,
        status: s.properties.status,
        lat: s.properties.location?.lat,
        lon: s.properties.location?.lon,
        details: s.properties as unknown as Record<string, unknown>,
      });
    }
    return rows;
  }, [visiblePlants, visibleWarehouses, visibleShipments, spatialHitKeys]);

  useEffect(() => {
    if (viewMode !== "map" || !containerRef.current || mapRef.current) return;
    const map = L.map(containerRef.current, { center: [28, 30], zoom: 2, minZoom: 2, maxZoom: 14, worldCopyJump: true });
    overlayRef.current = L.layerGroup().addTo(map);
    mapRef.current = map;

    map.on("click", (ev: L.LeafletMouseEvent) => {
      if (!radiusModeRef.current) return;
      const km = radiusKmRef.current;
      const errMsg = validateSpatialRadiusKm(km);
      if (errMsg) {
        setSpatialErr(errMsg);
        setRadiusMode(false);
        return;
      }
      const lat = Number(ev.latlng.lat.toFixed(4));
      const lon = Number(ev.latlng.lng.toFixed(4));
      if (circleRef.current) circleRef.current.remove();
      circleRef.current = L.circle([lat, lon], {
        radius: km * 1000,
        color: "#1f61b8",
        weight: 1.5,
        fillColor: "#1f61b8",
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
  }, [session, viewMode]);

  useEffect(() => {
    const map = mapRef.current;
    if (!map) return;
    if (tileRef.current) {
      map.removeLayer(tileRef.current);
      tileRef.current = null;
    }
    const layer: L.Layer =
      tileMode === "configured" && configuredTileUrl
        ? L.tileLayer(configuredTileUrl, { maxZoom: 16 })
        : new TacticalGridLayer();
    layer.addTo(map);
    tileRef.current = layer;
  }, [tileMode, configuredTileUrl, viewMode]);

  useEffect(() => {
    const group = overlayRef.current;
    const map = mapRef.current;
    if (!group || !map) return;
    group.clearLayers();

    const whById = new Map(warehouses.map((w) => [w.pk, w]));
    const plById = new Map(plants.map((p) => [p.pk, p]));

    for (const s of visibleShipments) {
      const origin = whById.get(s.properties.originWarehouseId)?.properties.location;
      const dest = plById.get(s.properties.destinationPlantId)?.properties.location;
      const cur = s.properties.location;
      const color =
        s.properties.status === "DELAYED" || s.properties.status === "CUSTOMS_HOLD"
          ? "#b42318"
          : s.properties.status === "REROUTED"
            ? "#1f61b8"
            : "#1b6e3e";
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
      addMarker("Warehouse", w.pk, w.properties.facilityName, w.properties.location, "#1b6e3e", "W", w.properties as unknown as Record<string, unknown>);
    }
    for (const p of visiblePlants) {
      const col = p.properties.status === "CONSTRAINED" ? "#8a5300" : p.properties.status === "HALTED" ? "#b42318" : "#1f61b8";
      addMarker("Plant", p.pk, p.properties.facilityName, p.properties.location, col, "P", p.properties as unknown as Record<string, unknown>);
    }
    for (const s of visibleShipments) {
      const col = s.properties.status === "DELAYED" || s.properties.status === "CUSTOMS_HOLD" ? "#b42318" : "#1f61b8";
      addMarker("Shipment", s.pk, `${s.properties.trackingNumber} (${s.properties.transportMode})`, s.properties.location, col, "S", s.properties as unknown as Record<string, unknown>);
    }
  }, [visiblePlants, visibleWarehouses, visibleShipments, warehouses, plants, spatialHitKeys, viewMode]);

  const toggleRadiusMode = () => {
    const errMsg = validateSpatialRadiusKm(radiusKm);
    if (errMsg) {
      setSpatialErr(errMsg);
      setRadiusMode(false);
      return;
    }
    setSpatialErr("");
    setRadiusMode((v) => !v);
  };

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
      .then((hits) => setSpatialResult({ label: `PostGIS ST_MakeEnvelope (${hits.length} hits)`, hits }))
      .catch((e) => setSpatialErr((e as Error).message));
  };

  const clearSpatial = () => {
    if (circleRef.current) {
      circleRef.current.remove();
      circleRef.current = null;
    }
    setSpatialResult(null);
    setRadiusMode(false);
    setSpatialErr("");
  };

  return (
    <div style={{ display: "flex", flex: 1, minHeight: 0, overflow: "hidden" }}>
      <div style={{ flex: 1, display: "flex", flexDirection: "column", minWidth: 0 }}>
        <div
          style={{
            padding: "8px 12px",
            background: "var(--sc-canvas)",
            borderBottom: "1px solid var(--sc-line)",
            display: "flex",
            flexDirection: "column",
            gap: 6,
          }}
        >
          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", flexWrap: "wrap", gap: 6 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
              <Icon icon="globe-network" color="var(--sc-accent)" />
              <strong>全球网络地理态势 (PostGIS)</strong>
              <Tag intent={Intent.PRIMARY}>工厂 P: {visiblePlants.length}</Tag>
              <Tag intent={Intent.SUCCESS}>仓库 W: {visibleWarehouses.length}</Tag>
              <Tag intent={Intent.DANGER}>运单 S: {visibleShipments.length}</Tag>
            </div>
            <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
              <ButtonGroup>
                <Button small intent={viewMode === "map" ? Intent.PRIMARY : Intent.NONE} onClick={() => setViewMode("map")}>
                  地图视图
                </Button>
                <Button small intent={viewMode === "list" ? Intent.PRIMARY : Intent.NONE} onClick={() => setViewMode("list")}>
                  列表视图
                </Button>
              </ButtonGroup>
              <HTMLSelect minimal value={tileMode} onChange={(e) => setTileMode(e.target.value as TileMode)}>
                <option value="offline">离线坐标网格 (内网零外联)</option>
                {configuredTileUrl && <option value="configured">已配置私有瓦片底图</option>}
              </HTMLSelect>
            </div>
          </div>

          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", flexWrap: "wrap", gap: 8 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
              <ButtonGroup>
                <Button
                  small
                  icon="locate"
                  intent={radiusMode ? Intent.PRIMARY : Intent.NONE}
                  onClick={toggleRadiusMode}
                  data-testid="spatial-radius-btn"
                >
                  {radiusMode ? "点击地图选中心点…" : "PostGIS 半径围栏"}
                </Button>
                <Button small icon="maximize" onClick={filterViewport} disabled={viewMode !== "map"}>
                  当前视口范围查询
                </Button>
              </ButtonGroup>
              <div style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
                <NumericInput
                  aria-label="空间围栏半径(km)"
                  style={{ width: 82 }}
                  min={MIN_SPATIAL_RADIUS_KM}
                  max={MAX_SPATIAL_RADIUS_KM}
                  stepSize={250}
                  value={radiusKm}
                  onValueChange={(v) => {
                    setRadiusKm(v);
                    setSpatialErr(validateSpatialRadiusKm(v) ?? "");
                  }}
                />
                <span className="ct-muted" style={{ fontSize: 11 }}>km (100–15000)</span>
              </div>
            </div>
            {spatialResult && (
              <Tag intent={Intent.PRIMARY} onRemove={clearSpatial}>
                {spatialResult.label}: {spatialResult.hits.length} 项
              </Tag>
            )}
          </div>
        </div>

        {spatialErr && (
          <div style={{ padding: "8px 12px" }} data-testid="spatial-radius-error">
            <Callout intent={Intent.DANGER}>{spatialErr}</Callout>
          </div>
        )}

        {viewMode === "map" ? (
          <div ref={containerRef} style={{ flex: 1, width: "100%", cursor: radiusMode ? "crosshair" : "grab" }} />
        ) : (
          <div style={{ flex: 1, overflow: "auto", padding: 12 }} data-testid="network-map-list-view">
            <div className="ct-table-wrap">
              <HTMLTable>
                <thead>
                  <tr>
                    <th>类型</th>
                    <th>ID</th>
                    <th>名称</th>
                    <th>区域</th>
                    <th>坐标 (Lat, Lon)</th>
                    <th>状态</th>
                  </tr>
                </thead>
                <tbody>
                  {allGeoRows.map((row) => (
                    <tr
                      key={`${row.kind}:${row.pk}`}
                      onClick={() => setSelectedItem({ kind: row.kind, title: row.title, pk: row.pk, details: row.details })}
                      style={{ cursor: "pointer" }}
                    >
                      <td><Tag intent={Intent.PRIMARY}>{row.kind}</Tag></td>
                      <td className="ct-mono">{row.pk}</td>
                      <td>{row.title}</td>
                      <td>{row.region}</td>
                      <td className="ct-mono">
                        {row.lat !== undefined && row.lon !== undefined ? `${row.lat.toFixed(3)}, ${row.lon.toFixed(3)}` : "—"}
                      </td>
                      <td><Tag>{row.status}</Tag></td>
                    </tr>
                  ))}
                </tbody>
              </HTMLTable>
            </div>
          </div>
        )}
      </div>

      {/* Right Telemetry Inspector */}
      <aside className="ct-pane ct-pane-right" style={{ width: 320, minWidth: 300 }}>
        <div style={{ fontWeight: 700, fontSize: 11.5, textTransform: "uppercase", color: "var(--sc-text-2)", marginBottom: 10 }}>
          地理资产遥测详情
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
            点击地图标记或列表行以查看工厂 (P)、仓库 (W) 或运单 (S) 的实时 PostGIS 坐标与遥测状态。
          </div>
        )}
      </aside>
    </div>
  );
}
