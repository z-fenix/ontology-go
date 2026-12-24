-- Source data of the Global Supply Chain Control Tower (`supply_chain` ontology).
-- Creates the `public.sc_*` tables that the connector `erp_db` reads and the table its write-back sink fills. Run it
-- in that database, then let the indexer synchronize the ontology.

-- 1. Manufacturing Plants (4 global plants)
CREATE TABLE IF NOT EXISTS public.sc_plants (
  plant_id            TEXT PRIMARY KEY,
  facility_name       TEXT,
  region              TEXT,
  country             TEXT,
  city                TEXT,
  location            JSONB,
  status              TEXT,
  utilization_pct     BIGINT,
  daily_output_target BIGINT,
  telemetry           JSONB
);
INSERT INTO public.sc_plants (
  plant_id, facility_name, region, country, city, location,
  status, utilization_pct, daily_output_target, telemetry
) VALUES
  ('PLT-SZ', 'Shenzhen Gigafactory South', 'APAC', 'China', 'Shenzhen',
   '{"lat": 22.5431, "lon": 114.0579}',
   'CONSTRAINED', 94, 1850, '{"lineHealth":"DEGRADED","powerStatus":"NOMINAL","activeShifts":3}'::jsonb),
  ('PLT-MUC', 'Munich Powertrain Assembly', 'EMEA', 'Germany', 'Munich',
   '{"lat": 48.1351, "lon": 11.5820}',
   'OPERATIONAL', 86, 1200, '{"lineHealth":"NOMINAL","powerStatus":"NOMINAL","activeShifts":2}'::jsonb),
  ('PLT-AUS', 'Austin Robotics & EV Plant', 'AMER', 'United States', 'Austin',
   '{"lat": 30.2672, "lon": -97.7431}',
   'CONSTRAINED', 91, 1600, '{"lineHealth":"AT_RISK","powerStatus":"NOMINAL","activeShifts":3}'::jsonb),
  ('PLT-OSA', 'Osaka Precision Photonics Plant', 'APAC', 'Japan', 'Osaka',
   '{"lat": 34.6937, "lon": 135.5023}',
   'OPERATIONAL', 78, 950, '{"lineHealth":"NOMINAL","powerStatus":"NOMINAL","activeShifts":2}'::jsonb)
ON CONFLICT (plant_id) DO UPDATE SET facility_name = EXCLUDED.facility_name, status = EXCLUDED.status, utilization_pct = EXCLUDED.utilization_pct, location = EXCLUDED.location, telemetry = EXCLUDED.telemetry;

-- 2. Distribution Warehouses (5 strategic safety-stock hubs)
CREATE TABLE IF NOT EXISTS public.sc_warehouses (
  warehouse_id       TEXT PRIMARY KEY,
  facility_name      TEXT,
  region             TEXT,
  country            TEXT,
  city               TEXT,
  location           JSONB,
  service_zone       JSONB,
  status             TEXT,
  capacity_sqft      BIGINT,
  hub_tier           TEXT,
  parent_warehouse_id TEXT,
  manager_email      TEXT,
  operating_cost_usd DOUBLE PRECISION
);
ALTER TABLE public.sc_warehouses ADD COLUMN IF NOT EXISTS service_zone JSONB;
ALTER TABLE public.sc_warehouses ADD COLUMN IF NOT EXISTS parent_warehouse_id TEXT;
INSERT INTO public.sc_warehouses (
  warehouse_id, facility_name, region, country, city, location, service_zone,
  status, capacity_sqft, hub_tier, parent_warehouse_id, manager_email, operating_cost_usd
) VALUES
  ('WH-SG', 'Singapore Jurong Strategic Hub', 'APAC', 'Singapore', 'Singapore',
   '{"lat": 1.3521, "lon": 103.8198}',
   '{"type":"Polygon","coordinates":[[[102.5,0.5],[105.0,0.5],[105.0,2.5],[102.5,2.5],[102.5,0.5]]]}',
   'OPERATIONAL', 420000, 'TIER_1_MEGAHUB', NULL, 'ops.sg@controltower.internal', 1480000.00),
  ('WH-SHA', 'Shanghai Pudong Free-Trade Depot', 'APAC', 'China', 'Shanghai',
   '{"lat": 31.2304, "lon": 121.4737}',
   '{"type":"Polygon","coordinates":[[[119.8,30.0],[122.8,30.0],[122.8,32.4],[119.8,32.4],[119.8,30.0]]]}',
   'CONSTRAINED', 380000, 'TIER_1_MEGAHUB', 'WH-SG', 'ops.sha@controltower.internal', 1320000.00),
  ('WH-RTM', 'Rotterdam Europort Logistics Center', 'EMEA', 'Netherlands', 'Rotterdam',
   '{"lat": 51.9244, "lon": 4.4777}',
   '{"type":"Polygon","coordinates":[[[3.0,50.8],[6.2,50.8],[6.2,53.0],[3.0,53.0],[3.0,50.8]]]}',
   'OPERATIONAL', 510000, 'TIER_1_MEGAHUB', NULL, 'ops.rtm@controltower.internal', 1650000.00),
  ('WH-MEM', 'Memphis Air-Cargo Superhub', 'AMER', 'United States', 'Memphis',
   '{"lat": 35.1495, "lon": -90.0490}',
   '{"type":"Polygon","coordinates":[[[-92.0,33.5],[-88.0,33.5],[-88.0,36.8],[-92.0,36.8],[-92.0,33.5]]]}',
   'OPERATIONAL', 460000, 'TIER_1_MEGAHUB', NULL, 'ops.mem@controltower.internal', 1590000.00),
  ('WH-NRT', 'Tokyo Narita Precision Buffer Depot', 'APAC', 'Japan', 'Tokyo',
   '{"lat": 35.6895, "lon": 139.6917}',
   '{"type":"Polygon","coordinates":[[[138.2,34.5],[141.2,34.5],[141.2,36.8],[138.2,36.8],[138.2,34.5]]]}',
   'OPERATIONAL', 240000, 'TIER_2_REGIONAL', 'WH-SG', 'ops.nrt@controltower.internal', 920000.00)
ON CONFLICT (warehouse_id) DO UPDATE SET facility_name = EXCLUDED.facility_name, status = EXCLUDED.status, location = EXCLUDED.location, service_zone = EXCLUDED.service_zone, parent_warehouse_id = EXCLUDED.parent_warehouse_id, operating_cost_usd = EXCLUDED.operating_cost_usd;

-- 3. Critical Parts / Materials (5 Tier-1 & Tier-2 BOM components)
CREATE TABLE IF NOT EXISTS public.sc_materials (
  material_id      TEXT PRIMARY KEY,
  sku              TEXT,
  material_name    TEXT,
  category         TEXT,
  criticality_tier TEXT,
  lead_time_days   BIGINT,
  unit_cost_usd    DOUBLE PRECISION,
  spec_sheet       JSONB
);
INSERT INTO public.sc_materials (
  material_id, sku, material_name, category, criticality_tier,
  lead_time_days, unit_cost_usd, spec_sheet
) VALUES
  ('MAT-MCU-7NM', 'SKU-SEMI-7NM-901', '7nm Automotive Compute MCU', 'Semiconductors', 'TIER_1_CRITICAL',
   42, 185.50, '{"weightKg":0.08,"dualSourced":false,"originCountry":"Taiwan"}'::jsonb),
  ('MAT-IGBT-800V', 'SKU-PWR-800V-440', '800V SiC Inverter IGBT Module', 'Power Electronics', 'TIER_1_CRITICAL',
   35, 310.00, '{"weightKg":1.45,"dualSourced":true,"originCountry":"Germany"}'::jsonb),
  ('MAT-LIDAR-G4', 'SKU-OPT-LDR-404', 'Solid-State Gen4 LiDAR Array', 'Optics & Sensors', 'TIER_1_CRITICAL',
   28, 640.00, '{"weightKg":0.92,"dualSourced":false,"originCountry":"Japan"}'::jsonb),
  ('MAT-CELL-2170', 'SKU-BAT-2170-882', 'High-Density 2170 Lithium Cell Pack', 'Energy Storage', 'TIER_2_HIGH',
   21, 94.25, '{"weightKg":4.80,"dualSourced":true,"originCountry":"China"}'::jsonb),
  ('MAT-SERVO-A9', 'SKU-ACT-SRV-910', 'Precision Harmonic Servo Actuator', 'Actuators', 'TIER_2_HIGH',
   18, 225.00, '{"weightKg":2.30,"dualSourced":true,"originCountry":"Japan"}'::jsonb)
ON CONFLICT (material_id) DO UPDATE SET material_name = EXCLUDED.material_name, unit_cost_usd = EXCLUDED.unit_cost_usd;

-- 4. Multi-Warehouse Inventory Positions (12 ledgers)
CREATE TABLE IF NOT EXISTS public.sc_inventory_positions (
  position_id      TEXT PRIMARY KEY,
  warehouse_id     TEXT,
  material_id      TEXT,
  on_hand_qty      BIGINT,
  allocated_qty    BIGINT,
  safety_stock_qty BIGINT,
  reorder_point    BIGINT
);
INSERT INTO public.sc_inventory_positions (
  position_id, warehouse_id, material_id, on_hand_qty, allocated_qty, safety_stock_qty, reorder_point
) VALUES
  ('INV-SG-MCU',  'WH-SG',  'MAT-MCU-7NM',   4800, 1200, 1500, 2200),
  ('INV-SHA-MCU', 'WH-SHA', 'MAT-MCU-7NM',   950,  820,  1200, 1800),
  ('INV-RTM-MCU', 'WH-RTM', 'MAT-MCU-7NM',   2900, 900,  1000, 1500),
  ('INV-MEM-MCU', 'WH-MEM', 'MAT-MCU-7NM',   1650, 1400, 1000, 1400),
  ('INV-RTM-IGBT','WH-RTM', 'MAT-IGBT-800V', 3600, 800,  900,  1400),
  ('INV-SG-IGBT', 'WH-SG',  'MAT-IGBT-800V', 2100, 600,  800,  1200),
  ('INV-MEM-IGBT','WH-MEM', 'MAT-IGBT-800V', 640,  580,  750,  1100),
  ('INV-NRT-LDR', 'WH-NRT', 'MAT-LIDAR-G4',  2450, 450,  600,  900),
  ('INV-MEM-LDR', 'WH-MEM', 'MAT-LIDAR-G4',  420,  390,  500,  750),
  ('INV-SHA-CELL','WH-SHA', 'MAT-CELL-2170', 8400, 3200, 2500, 4000),
  ('INV-SG-CELL', 'WH-SG',  'MAT-CELL-2170', 5200, 1100, 2000, 3000),
  ('INV-NRT-SRV', 'WH-NRT', 'MAT-SERVO-A9',  3100, 700,  800,  1200)
ON CONFLICT (position_id) DO UPDATE SET on_hand_qty = EXCLUDED.on_hand_qty, allocated_qty = EXCLUDED.allocated_qty;

-- 5. Supply Orders (8 production & commercial fulfillment orders)
CREATE TABLE IF NOT EXISTS public.sc_orders (
  order_id            TEXT PRIMARY KEY,
  order_number        TEXT,
  customer_name       TEXT,
  plant_id            TEXT,
  material_id         TEXT,
  requested_qty       BIGINT,
  requested_date      DATE,
  priority            TEXT,
  status              TEXT,
  shortage_risk_score BIGINT,
  total_value_usd     DOUBLE PRECISION
);
INSERT INTO public.sc_orders (
  order_id, order_number, customer_name, plant_id, material_id,
  requested_qty, requested_date, priority, status, shortage_risk_score, total_value_usd
) VALUES
  ('ORD-8801', 'SO-2026-8801', 'Apex Autonomous Fleet Corp', 'PLT-SZ', 'MAT-MCU-7NM',
   1800, '2026-12-22', 'CRITICAL', 'AT_RISK', 92, 1985000.00),
  ('ORD-8802', 'SO-2026-8802', 'Nordic EV Mobility GmbH', 'PLT-MUC', 'MAT-IGBT-800V',
   1200, '2026-12-24', 'CRITICAL', 'AT_RISK', 84, 1520000.00),
  ('ORD-8803', 'SO-2026-8803', 'Horizon Robotics Austin', 'PLT-AUS', 'MAT-LIDAR-G4',
   750, '2026-12-23', 'CRITICAL', 'AT_RISK', 89, 1340000.00),
  ('ORD-8804', 'SO-2026-8804', 'Pacific Grid Storage Ltd', 'PLT-SZ', 'MAT-CELL-2170',
   3500, '2026-12-28', 'HIGH', 'DELAYED', 67, 890000.00),
  ('ORD-8805', 'SO-2026-8805', 'Bavaria Industrial Drives', 'PLT-MUC', 'MAT-MCU-7NM',
   900, '2026-12-29', 'HIGH', 'ON_TRACK', 24, 610000.00),
  ('ORD-8806', 'SO-2026-8806', 'LoneStar Autonomous Trucking', 'PLT-AUS', 'MAT-IGBT-800V',
   1100, '2026-12-25', 'HIGH', 'AT_RISK', 79, 1120000.00),
  ('ORD-8807', 'SO-2026-8807', 'Kansai Precision Robotics', 'PLT-OSA', 'MAT-SERVO-A9',
   650, '2026-12-30', 'NORMAL', 'ON_TRACK', 15, 420000.00),
  ('ORD-8808', 'SO-2026-8808', 'Alpine EV Systems AG', 'PLT-MUC', 'MAT-CELL-2170',
   2000, '2026-12-27', 'NORMAL', 'EXPEDITED', 31, 560000.00)
ON CONFLICT (order_id) DO UPDATE SET status = EXCLUDED.status, shortage_risk_score = EXCLUDED.shortage_risk_score;

-- 6. In-Transit Shipments (7 global movements)
CREATE TABLE IF NOT EXISTS public.sc_shipments (
  shipment_id          TEXT PRIMARY KEY,
  tracking_number      TEXT,
  carrier_name         TEXT,
  transport_mode       TEXT,
  status               TEXT,
  region               TEXT,
  location             JSONB,
  origin_warehouse_id  TEXT,
  destination_plant_id TEXT,
  material_id          TEXT,
  order_id             TEXT,
  quantity             BIGINT,
  delay_hours          BIGINT,
  eta_hours            BIGINT,
  route_metrics        JSONB
);
INSERT INTO public.sc_shipments (
  shipment_id, tracking_number, carrier_name, transport_mode, status,
  region, location, origin_warehouse_id, destination_plant_id,
  material_id, order_id, quantity, delay_hours, eta_hours, route_metrics
) VALUES
  ('SHP-9001', 'MAEU-778201', 'Maersk Ocean Line', 'OCEAN', 'DELAYED',
   'APAC', '{"lat": 26.0700, "lon": 119.5200}',
   'WH-SHA', 'PLT-SZ', 'MAT-MCU-7NM', 'ORD-8801', 1800, 68, 96,
   '{"originHub":"Shanghai Yangshan","destHub":"Shenzhen Yantian","customsStatus":"PORT_CONGESTION","vesselOrFlight":"MV-PACIFIC-STAR"}'::jsonb),
  ('SHP-9002', 'HLAG-442910', 'Hapag-Lloyd Rail Freight', 'RAIL', 'CUSTOMS_HOLD',
   'EMEA', '{"lat": 50.9375, "lon": 6.9603}',
   'WH-RTM', 'PLT-MUC', 'MAT-IGBT-800V', 'ORD-8802', 1200, 44, 62,
   '{"originHub":"Rotterdam Europort","destHub":"Munich Riem","customsStatus":"INSPECTION_HOLD","vesselOrFlight":"EU-RAIL-408"}'::jsonb),
  ('SHP-9003', 'ANA-CGO-8812', 'ANA Cargo Trans-Pacific', 'OCEAN', 'DELAYED',
   'AMER', '{"lat": 37.7749, "lon": -122.4194}',
   'WH-NRT', 'PLT-AUS', 'MAT-LIDAR-G4', 'ORD-8803', 750, 54, 82,
   '{"originHub":"Tokyo Narita","destHub":"Austin Bergstrom","customsStatus":"BERTH_BACKLOG","vesselOrFlight":"MV-KANSAI-WAVE"}'::jsonb),
  ('SHP-9004', 'COSCO-319044', 'COSCO Container Lines', 'OCEAN', 'DELAYED',
   'APAC', '{"lat": 23.3500, "lon": 116.6500}',
   'WH-SHA', 'PLT-SZ', 'MAT-CELL-2170', 'ORD-8804', 3500, 36, 58,
   '{"originHub":"Shanghai Waigaoqiao","destHub":"Shenzhen Shekou","customsStatus":"WEATHER_HOLD","vesselOrFlight":"MV-EAST-GLORY"}'::jsonb),
  ('SHP-9005', 'DHL-EU-99102', 'DHL EuroLine Express', 'TRUCK', 'IN_TRANSIT',
   'EMEA', '{"lat": 50.1109, "lon": 8.6821}',
   'WH-RTM', 'PLT-MUC', 'MAT-MCU-7NM', 'ORD-8805', 900, 0, 14,
   '{"originHub":"Rotterdam","destHub":"Munich","customsStatus":"CLEARED","vesselOrFlight":"TRK-DE-882"}'::jsonb),
  ('SHP-9006', 'FDX-US-61042', 'FedEx Heavy Freight', 'TRUCK', 'DELAYED',
   'AMER', '{"lat": 32.5252, "lon": -93.7502}',
   'WH-MEM', 'PLT-AUS', 'MAT-IGBT-800V', 'ORD-8806', 1100, 29, 41,
   '{"originHub":"Memphis Hub","destHub":"Austin Plant","customsStatus":"CLEARED","vesselOrFlight":"TRK-US-514"}'::jsonb),
  ('SHP-9007', 'LH-AIR-55019', 'Lufthansa Cargo Express', 'AIR_FREIGHT', 'REROUTED',
   'EMEA', '{"lat": 52.2297, "lon": 24.9384}',
   'WH-SG', 'PLT-MUC', 'MAT-CELL-2170', 'ORD-8808', 2000, 4, 16,
   '{"originHub":"Singapore Changi","destHub":"Munich Cargo","customsStatus":"PRIORITY_PRECLEARED","vesselOrFlight":"LH-8402"}'::jsonb)
ON CONFLICT (shipment_id) DO UPDATE SET status = EXCLUDED.status, delay_hours = EXCLUDED.delay_hours, eta_hours = EXCLUDED.eta_hours, location = EXCLUDED.location;

-- 7. Active Supply Alerts (6 realistic Palantir Control Tower Disruption Triage Alerts)
CREATE TABLE IF NOT EXISTS public.sc_alerts (
  alert_id        TEXT PRIMARY KEY,
  title           TEXT,
  disruption_type TEXT,
  severity        TEXT,
  status          TEXT,
  region          TEXT,
  plant_id        TEXT,
  order_id        TEXT,
  shipment_id     TEXT,
  material_id     TEXT,
  assigned_to     TEXT,
  root_cause      TEXT,
  resolution_note TEXT,
  impact_summary  JSONB
);
INSERT INTO public.sc_alerts (
  alert_id, title, disruption_type, severity, status, region,
  plant_id, order_id, shipment_id, material_id,
  assigned_to, root_cause, resolution_note, impact_summary
) VALUES
  ('ALT-1001', 'Shenzhen Line-3 MCU Starvation — Yantian Berth Congestion (+68h)', 'PORT_CONGESTION', 'CRITICAL', 'OPEN', 'APAC',
   'PLT-SZ', 'ORD-8801', 'SHP-9001', 'MAT-MCU-7NM',
   'lin.chen', 'Typhoon berth queue at Yantian delayed MV-PACIFIC-STAR by 68 hours; Shenzhen buffer below 18h.', '',
   '{"revenueAtRiskUsd":1985000,"delayedUnits":1800,"delayHours":68,"affectedLine":"Shenzhen Line-3 ECU"}'::jsonb),
  ('ALT-1002', 'Austin Robotics LiDAR Stockout — Trans-Pacific Vessel Backlog (+54h)', 'STOCKOUT', 'CRITICAL', 'OPEN', 'AMER',
   'PLT-AUS', 'ORD-8803', 'SHP-9003', 'MAT-LIDAR-G4',
   'marcus.vance', 'Memphis buffer exhausted (30 free units); West Coast berth congestion pushed SHP-9003 past build freeze.', '',
   '{"revenueAtRiskUsd":1340000,"delayedUnits":750,"delayHours":54,"affectedLine":"Austin Sensor Bay B"}'::jsonb),
  ('ALT-1003', 'Munich SiC Inverter Hold — Cologne Customs Inspection (+44h)', 'CUSTOMS_HOLD', 'HIGH', 'ACKNOWLEDGED', 'EMEA',
   'PLT-MUC', 'ORD-8802', 'SHP-9002', 'MAT-IGBT-800V',
   'elena.rostova', 'Dual-use semiconductor tariff paperwork flagged at Cologne intermodal hub.', '',
   '{"revenueAtRiskUsd":1520000,"delayedUnits":1200,"delayHours":44,"affectedLine":"Munich Drivetrain-1"}'::jsonb),
  ('ALT-1004', 'Austin 800V IGBT Buffer Breach — I-30 Carrier Mechanical Delay (+29h)', 'CARRIER_DELAY', 'HIGH', 'OPEN', 'AMER',
   'PLT-AUS', 'ORD-8806', 'SHP-9006', 'MAT-IGBT-800V',
   'david.kim', 'FedEx Heavy Freight tractor failure near Shreveport; Memphis safety stock at 60 free units.', '',
   '{"revenueAtRiskUsd":1120000,"delayedUnits":1100,"delayHours":29,"affectedLine":"Austin Final Assembly"}'::jsonb),
  ('ALT-1005', 'Shenzhen Battery Cell Coastal Weather Delay (+36h)', 'PORT_CONGESTION', 'MEDIUM', 'ACKNOWLEDGED', 'APAC',
   'PLT-SZ', 'ORD-8804', 'SHP-9004', 'MAT-CELL-2170',
   'lin.chen', 'Taiwan Strait gale warnings slowing coastal feeder vessel COSCO-319044.', '',
   '{"revenueAtRiskUsd":890000,"delayedUnits":3500,"delayHours":36,"affectedLine":"Shenzhen Pack Line-2"}'::jsonb),
  ('ALT-1006', 'Munich Cell Pack Expedited via Singapore Air Bridge', 'CARRIER_DELAY', 'LOW', 'MITIGATING', 'EMEA',
   'PLT-MUC', 'ORD-8808', 'SHP-9007', 'MAT-CELL-2170',
   'elena.rostova', 'Original sea freight bypassed via Lufthansa Cargo LH-8402 from Singapore Hub.', 'Air bridge confirmed; ETA 16h.',
   '{"revenueAtRiskUsd":140000,"delayedUnits":2000,"delayHours":4,"affectedLine":"Munich Battery Module"}'::jsonb)
ON CONFLICT (alert_id) DO UPDATE SET status = EXCLUDED.status, severity = EXCLUDED.severity, impact_summary = EXCLUDED.impact_summary;

-- 8. Target of the write-back sink erpOrderStatusSync
CREATE TABLE IF NOT EXISTS public.erp_order_writeback (
  order_id      TEXT PRIMARY KEY,
  order_no      TEXT,
  status_code   TEXT,
  priority_code TEXT,
  risk_score    NUMERIC
);
