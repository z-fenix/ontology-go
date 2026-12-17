-- Seed data for Palantir-style Global Supply Chain Control Tower (`supply_chain` ontology).
-- Run after publishing `examples/supply-chain` to OMS (which creates the PostGIS obj.* tables).

-- 1. Manufacturing Plants (4 global plants with native PostGIS GEOGRAPHY(Point, 4326))
INSERT INTO obj.supply_chain__plant (
  "_pk", "_rid", "_version", "_deleted", "_source_ts",
  "plant_id", "facility_name", "region", "country", "city", "location",
  "status", "utilization_pct", "daily_output_target", "telemetry"
) VALUES
  ('PLT-SZ', 'ri.supply_chain.plant.PLT-SZ', 1, false, now(),
   'PLT-SZ', 'Shenzhen Gigafactory South', 'APAC', 'China', 'Shenzhen',
   ST_SetSRID(ST_MakePoint(114.0579, 22.5431), 4326)::geography,
   'CONSTRAINED', 94, 1850, '{"lineHealth":"DEGRADED","powerStatus":"NOMINAL","activeShifts":3}'::jsonb),
  ('PLT-MUC', 'ri.supply_chain.plant.PLT-MUC', 1, false, now(),
   'PLT-MUC', 'Munich Powertrain Assembly', 'EMEA', 'Germany', 'Munich',
   ST_SetSRID(ST_MakePoint(11.5820, 48.1351), 4326)::geography,
   'OPERATIONAL', 86, 1200, '{"lineHealth":"NOMINAL","powerStatus":"NOMINAL","activeShifts":2}'::jsonb),
  ('PLT-AUS', 'ri.supply_chain.plant.PLT-AUS', 1, false, now(),
   'PLT-AUS', 'Austin Robotics & EV Plant', 'AMER', 'United States', 'Austin',
   ST_SetSRID(ST_MakePoint(-97.7431, 30.2672), 4326)::geography,
   'CONSTRAINED', 91, 1600, '{"lineHealth":"AT_RISK","powerStatus":"NOMINAL","activeShifts":3}'::jsonb),
  ('PLT-OSA', 'ri.supply_chain.plant.PLT-OSA', 1, false, now(),
   'PLT-OSA', 'Osaka Precision Photonics Plant', 'APAC', 'Japan', 'Osaka',
   ST_SetSRID(ST_MakePoint(135.5023, 34.6937), 4326)::geography,
   'OPERATIONAL', 78, 950, '{"lineHealth":"NOMINAL","powerStatus":"NOMINAL","activeShifts":2}'::jsonb)
ON CONFLICT ("_org_id", "_pk") DO UPDATE SET
  "facility_name" = EXCLUDED."facility_name",
  "status" = EXCLUDED."status",
  "utilization_pct" = EXCLUDED."utilization_pct",
  "location" = EXCLUDED."location",
  "telemetry" = EXCLUDED."telemetry",
  "_deleted" = false;

-- 2. Distribution Warehouses (5 strategic safety-stock hubs)
INSERT INTO obj.supply_chain__warehouse (
  "_pk", "_rid", "_version", "_deleted", "_source_ts",
  "warehouse_id", "facility_name", "region", "country", "city", "location",
  "status", "capacity_sqft", "hub_tier", "manager_email", "operating_cost_usd"
) VALUES
  ('WH-SG', 'ri.supply_chain.warehouse.WH-SG', 1, false, now(),
   'WH-SG', 'Singapore Jurong Strategic Hub', 'APAC', 'Singapore', 'Singapore',
   ST_SetSRID(ST_MakePoint(103.8198, 1.3521), 4326)::geography,
   'OPERATIONAL', 420000, 'TIER_1_MEGAHUB', 'ops.sg@controltower.internal', 1480000.00),
  ('WH-SHA', 'ri.supply_chain.warehouse.WH-SHA', 1, false, now(),
   'WH-SHA', 'Shanghai Pudong Free-Trade Depot', 'APAC', 'China', 'Shanghai',
   ST_SetSRID(ST_MakePoint(121.4737, 31.2304), 4326)::geography,
   'CONSTRAINED', 380000, 'TIER_1_MEGAHUB', 'ops.sha@controltower.internal', 1320000.00),
  ('WH-RTM', 'ri.supply_chain.warehouse.WH-RTM', 1, false, now(),
   'WH-RTM', 'Rotterdam Europort Logistics Center', 'EMEA', 'Netherlands', 'Rotterdam',
   ST_SetSRID(ST_MakePoint(4.4777, 51.9244), 4326)::geography,
   'OPERATIONAL', 510000, 'TIER_1_MEGAHUB', 'ops.rtm@controltower.internal', 1650000.00),
  ('WH-MEM', 'ri.supply_chain.warehouse.WH-MEM', 1, false, now(),
   'WH-MEM', 'Memphis Air-Cargo Superhub', 'AMER', 'United States', 'Memphis',
   ST_SetSRID(ST_MakePoint(-90.0490, 35.1495), 4326)::geography,
   'OPERATIONAL', 460000, 'TIER_1_MEGAHUB', 'ops.mem@controltower.internal', 1590000.00),
  ('WH-NRT', 'ri.supply_chain.warehouse.WH-NRT', 1, false, now(),
   'WH-NRT', 'Tokyo Narita Precision Buffer Depot', 'APAC', 'Japan', 'Tokyo',
   ST_SetSRID(ST_MakePoint(139.6917, 35.6895), 4326)::geography,
   'OPERATIONAL', 240000, 'TIER_2_REGIONAL', 'ops.nrt@controltower.internal', 920000.00)
ON CONFLICT ("_org_id", "_pk") DO UPDATE SET
  "facility_name" = EXCLUDED."facility_name",
  "status" = EXCLUDED."status",
  "location" = EXCLUDED."location",
  "operating_cost_usd" = EXCLUDED."operating_cost_usd",
  "_deleted" = false;

-- 3. Critical Parts / Materials (5 Tier-1 & Tier-2 BOM components)
INSERT INTO obj.supply_chain__material (
  "_pk", "_rid", "_version", "_deleted", "_source_ts",
  "material_id", "sku", "material_name", "category", "criticality_tier",
  "lead_time_days", "unit_cost_usd", "spec_sheet"
) VALUES
  ('MAT-MCU-7NM', 'ri.supply_chain.material.MAT-MCU-7NM', 1, false, now(),
   'MAT-MCU-7NM', 'SKU-SEMI-7NM-901', '7nm Automotive Compute MCU', 'Semiconductors', 'TIER_1_CRITICAL',
   42, 185.50, '{"weightKg":0.08,"dualSourced":false,"originCountry":"Taiwan"}'::jsonb),
  ('MAT-IGBT-800V', 'ri.supply_chain.material.MAT-IGBT-800V', 1, false, now(),
   'MAT-IGBT-800V', 'SKU-PWR-800V-440', '800V SiC Inverter IGBT Module', 'Power Electronics', 'TIER_1_CRITICAL',
   35, 310.00, '{"weightKg":1.45,"dualSourced":true,"originCountry":"Germany"}'::jsonb),
  ('MAT-LIDAR-G4', 'ri.supply_chain.material.MAT-LIDAR-G4', 1, false, now(),
   'MAT-LIDAR-G4', 'SKU-OPT-LDR-404', 'Solid-State Gen4 LiDAR Array', 'Optics & Sensors', 'TIER_1_CRITICAL',
   28, 640.00, '{"weightKg":0.92,"dualSourced":false,"originCountry":"Japan"}'::jsonb),
  ('MAT-CELL-2170', 'ri.supply_chain.material.MAT-CELL-2170', 1, false, now(),
   'MAT-CELL-2170', 'SKU-BAT-2170-882', 'High-Density 2170 Lithium Cell Pack', 'Energy Storage', 'TIER_2_HIGH',
   21, 94.25, '{"weightKg":4.80,"dualSourced":true,"originCountry":"China"}'::jsonb),
  ('MAT-SERVO-A9', 'ri.supply_chain.material.MAT-SERVO-A9', 1, false, now(),
   'MAT-SERVO-A9', 'SKU-ACT-SRV-910', 'Precision Harmonic Servo Actuator', 'Actuators', 'TIER_2_HIGH',
   18, 225.00, '{"weightKg":2.30,"dualSourced":true,"originCountry":"Japan"}'::jsonb)
ON CONFLICT ("_org_id", "_pk") DO UPDATE SET
  "material_name" = EXCLUDED."material_name",
  "unit_cost_usd" = EXCLUDED."unit_cost_usd",
  "_deleted" = false;

-- 4. Multi-Warehouse Inventory Positions (12 ledgers; derived available_qty = on_hand_qty - allocated_qty)
INSERT INTO obj.supply_chain__inventory_position (
  "_pk", "_rid", "_version", "_deleted", "_source_ts",
  "position_id", "warehouse_id", "material_id", "on_hand_qty", "allocated_qty", "safety_stock_qty", "reorder_point"
) VALUES
  ('INV-SG-MCU',  'ri.supply_chain.inventory_position.INV-SG-MCU',  1, false, now(), 'INV-SG-MCU',  'WH-SG',  'MAT-MCU-7NM',   4800, 1200, 1500, 2200),
  ('INV-SHA-MCU', 'ri.supply_chain.inventory_position.INV-SHA-MCU', 1, false, now(), 'INV-SHA-MCU', 'WH-SHA', 'MAT-MCU-7NM',   950,  820,  1200, 1800),
  ('INV-RTM-MCU', 'ri.supply_chain.inventory_position.INV-RTM-MCU', 1, false, now(), 'INV-RTM-MCU', 'WH-RTM', 'MAT-MCU-7NM',   2900, 900,  1000, 1500),
  ('INV-MEM-MCU', 'ri.supply_chain.inventory_position.INV-MEM-MCU', 1, false, now(), 'INV-MEM-MCU', 'WH-MEM', 'MAT-MCU-7NM',   1650, 1400, 1000, 1400),
  ('INV-RTM-IGBT','ri.supply_chain.inventory_position.INV-RTM-IGBT',1, false, now(), 'INV-RTM-IGBT','WH-RTM', 'MAT-IGBT-800V', 3600, 800,  900,  1400),
  ('INV-SG-IGBT', 'ri.supply_chain.inventory_position.INV-SG-IGBT', 1, false, now(), 'INV-SG-IGBT', 'WH-SG',  'MAT-IGBT-800V', 2100, 600,  800,  1200),
  ('INV-MEM-IGBT','ri.supply_chain.inventory_position.INV-MEM-IGBT',1, false, now(), 'INV-MEM-IGBT','WH-MEM', 'MAT-IGBT-800V', 640,  580,  750,  1100),
  ('INV-NRT-LDR', 'ri.supply_chain.inventory_position.INV-NRT-LDR', 1, false, now(), 'INV-NRT-LDR', 'WH-NRT', 'MAT-LIDAR-G4',  2450, 450,  600,  900),
  ('INV-MEM-LDR', 'ri.supply_chain.inventory_position.INV-MEM-LDR', 1, false, now(), 'INV-MEM-LDR', 'WH-MEM', 'MAT-LIDAR-G4',  420,  390,  500,  750),
  ('INV-SHA-CELL','ri.supply_chain.inventory_position.INV-SHA-CELL',1, false, now(), 'INV-SHA-CELL','WH-SHA', 'MAT-CELL-2170', 8400, 3200, 2500, 4000),
  ('INV-SG-CELL', 'ri.supply_chain.inventory_position.INV-SG-CELL', 1, false, now(), 'INV-SG-CELL', 'WH-SG',  'MAT-CELL-2170', 5200, 1100, 2000, 3000),
  ('INV-NRT-SRV', 'ri.supply_chain.inventory_position.INV-NRT-SRV', 1, false, now(), 'INV-NRT-SRV', 'WH-NRT', 'MAT-SERVO-A9',  3100, 700,  800,  1200)
ON CONFLICT ("_org_id", "_pk") DO UPDATE SET
  "on_hand_qty" = EXCLUDED."on_hand_qty",
  "allocated_qty" = EXCLUDED."allocated_qty",
  "_deleted" = false;

-- 5. Supply Orders (8 production & commercial fulfillment orders)
INSERT INTO obj.supply_chain__supply_order (
  "_pk", "_rid", "_version", "_deleted", "_source_ts",
  "order_id", "order_number", "customer_name", "plant_id", "material_id",
  "requested_qty", "requested_date", "priority", "status", "shortage_risk_score", "total_value_usd"
) VALUES
  ('ORD-8801', 'ri.supply_chain.supply_order.ORD-8801', 1, false, now(),
   'ORD-8801', 'SO-2026-8801', 'Apex Autonomous Fleet Corp', 'PLT-SZ', 'MAT-MCU-7NM',
   1800, '2026-12-22', 'CRITICAL', 'AT_RISK', 92, 1985000.00),
  ('ORD-8802', 'ri.supply_chain.supply_order.ORD-8802', 1, false, now(),
   'ORD-8802', 'SO-2026-8802', 'Nordic EV Mobility GmbH', 'PLT-MUC', 'MAT-IGBT-800V',
   1200, '2026-12-24', 'CRITICAL', 'AT_RISK', 84, 1520000.00),
  ('ORD-8803', 'ri.supply_chain.supply_order.ORD-8803', 1, false, now(),
   'ORD-8803', 'SO-2026-8803', 'Horizon Robotics Austin', 'PLT-AUS', 'MAT-LIDAR-G4',
   750, '2026-12-23', 'CRITICAL', 'AT_RISK', 89, 1340000.00),
  ('ORD-8804', 'ri.supply_chain.supply_order.ORD-8804', 1, false, now(),
   'ORD-8804', 'SO-2026-8804', 'Pacific Grid Storage Ltd', 'PLT-SZ', 'MAT-CELL-2170',
   3500, '2026-12-28', 'HIGH', 'DELAYED', 67, 890000.00),
  ('ORD-8805', 'ri.supply_chain.supply_order.ORD-8805', 1, false, now(),
   'ORD-8805', 'SO-2026-8805', 'Bavaria Industrial Drives', 'PLT-MUC', 'MAT-MCU-7NM',
   900, '2026-12-29', 'HIGH', 'ON_TRACK', 24, 610000.00),
  ('ORD-8806', 'ri.supply_chain.supply_order.ORD-8806', 1, false, now(),
   'ORD-8806', 'SO-2026-8806', 'LoneStar Autonomous Trucking', 'PLT-AUS', 'MAT-IGBT-800V',
   1100, '2026-12-25', 'HIGH', 'AT_RISK', 79, 1120000.00),
  ('ORD-8807', 'ri.supply_chain.supply_order.ORD-8807', 1, false, now(),
   'ORD-8807', 'SO-2026-8807', 'Kansai Precision Robotics', 'PLT-OSA', 'MAT-SERVO-A9',
   650, '2026-12-30', 'NORMAL', 'ON_TRACK', 15, 420000.00),
  ('ORD-8808', 'ri.supply_chain.supply_order.ORD-8808', 1, false, now(),
   'ORD-8808', 'SO-2026-8808', 'Alpine EV Systems AG', 'PLT-MUC', 'MAT-CELL-2170',
   2000, '2026-12-27', 'NORMAL', 'EXPEDITED', 31, 560000.00)
ON CONFLICT ("_org_id", "_pk") DO UPDATE SET
  "status" = EXCLUDED."status",
  "shortage_risk_score" = EXCLUDED."shortage_risk_score",
  "_deleted" = false;

-- 6. In-Transit Shipments (7 global movements with PostGIS coordinates)
INSERT INTO obj.supply_chain__shipment (
  "_pk", "_rid", "_version", "_deleted", "_source_ts",
  "shipment_id", "tracking_number", "carrier_name", "transport_mode", "status",
  "region", "location", "origin_warehouse_id", "destination_plant_id",
  "material_id", "order_id", "quantity", "delay_hours", "eta_hours", "route_metrics"
) VALUES
  ('SHP-9001', 'ri.supply_chain.shipment.SHP-9001', 1, false, now(),
   'SHP-9001', 'MAEU-778201', 'Maersk Ocean Line', 'OCEAN', 'DELAYED',
   'APAC', ST_SetSRID(ST_MakePoint(119.5200, 26.0700), 4326)::geography,
   'WH-SHA', 'PLT-SZ', 'MAT-MCU-7NM', 'ORD-8801', 1800, 68, 96,
   '{"originHub":"Shanghai Yangshan","destHub":"Shenzhen Yantian","customsStatus":"PORT_CONGESTION","vesselOrFlight":"MV-PACIFIC-STAR"}'::jsonb),
  ('SHP-9002', 'ri.supply_chain.shipment.SHP-9002', 1, false, now(),
   'SHP-9002', 'HLAG-442910', 'Hapag-Lloyd Rail Freight', 'RAIL', 'CUSTOMS_HOLD',
   'EMEA', ST_SetSRID(ST_MakePoint(6.9603, 50.9375), 4326)::geography,
   'WH-RTM', 'PLT-MUC', 'MAT-IGBT-800V', 'ORD-8802', 1200, 44, 62,
   '{"originHub":"Rotterdam Europort","destHub":"Munich Riem","customsStatus":"INSPECTION_HOLD","vesselOrFlight":"EU-RAIL-408"}'::jsonb),
  ('SHP-9003', 'ri.supply_chain.shipment.SHP-9003', 1, false, now(),
   'SHP-9003', 'ANA-CGO-8812', 'ANA Cargo Trans-Pacific', 'OCEAN', 'DELAYED',
   'AMER', ST_SetSRID(ST_MakePoint(-122.4194, 37.7749), 4326)::geography,
   'WH-NRT', 'PLT-AUS', 'MAT-LIDAR-G4', 'ORD-8803', 750, 54, 82,
   '{"originHub":"Tokyo Narita","destHub":"Austin Bergstrom","customsStatus":"BERTH_BACKLOG","vesselOrFlight":"MV-KANSAI-WAVE"}'::jsonb),
  ('SHP-9004', 'ri.supply_chain.shipment.SHP-9004', 1, false, now(),
   'SHP-9004', 'COSCO-319044', 'COSCO Container Lines', 'OCEAN', 'DELAYED',
   'APAC', ST_SetSRID(ST_MakePoint(116.6500, 23.3500), 4326)::geography,
   'WH-SHA', 'PLT-SZ', 'MAT-CELL-2170', 'ORD-8804', 3500, 36, 58,
   '{"originHub":"Shanghai Waigaoqiao","destHub":"Shenzhen Shekou","customsStatus":"WEATHER_HOLD","vesselOrFlight":"MV-EAST-GLORY"}'::jsonb),
  ('SHP-9005', 'ri.supply_chain.shipment.SHP-9005', 1, false, now(),
   'SHP-9005', 'DHL-EU-99102', 'DHL EuroLine Express', 'TRUCK', 'IN_TRANSIT',
   'EMEA', ST_SetSRID(ST_MakePoint(8.6821, 50.1109), 4326)::geography,
   'WH-RTM', 'PLT-MUC', 'MAT-MCU-7NM', 'ORD-8805', 900, 0, 14,
   '{"originHub":"Rotterdam","destHub":"Munich","customsStatus":"CLEARED","vesselOrFlight":"TRK-DE-882"}'::jsonb),
  ('SHP-9006', 'ri.supply_chain.shipment.SHP-9006', 1, false, now(),
   'SHP-9006', 'FDX-US-61042', 'FedEx Heavy Freight', 'TRUCK', 'DELAYED',
   'AMER', ST_SetSRID(ST_MakePoint(-93.7502, 32.5252), 4326)::geography,
   'WH-MEM', 'PLT-AUS', 'MAT-IGBT-800V', 'ORD-8806', 1100, 29, 41,
   '{"originHub":"Memphis Hub","destHub":"Austin Plant","customsStatus":"CLEARED","vesselOrFlight":"TRK-US-514"}'::jsonb),
  ('SHP-9007', 'ri.supply_chain.shipment.SHP-9007', 1, false, now(),
   'SHP-9007', 'LH-AIR-55019', 'Lufthansa Cargo Express', 'AIR_FREIGHT', 'REROUTED',
   'EMEA', ST_SetSRID(ST_MakePoint(24.9384, 52.2297), 4326)::geography,
   'WH-SG', 'PLT-MUC', 'MAT-CELL-2170', 'ORD-8808', 2000, 4, 16,
   '{"originHub":"Singapore Changi","destHub":"Munich Cargo","customsStatus":"PRIORITY_PRECLEARED","vesselOrFlight":"LH-8402"}'::jsonb)
ON CONFLICT ("_org_id", "_pk") DO UPDATE SET
  "status" = EXCLUDED."status",
  "delay_hours" = EXCLUDED."delay_hours",
  "eta_hours" = EXCLUDED."eta_hours",
  "location" = EXCLUDED."location",
  "_deleted" = false;

-- 7. Active Supply Alerts (6 realistic Palantir Control Tower Disruption Triage Alerts)
INSERT INTO obj.supply_chain__supply_alert (
  "_pk", "_rid", "_version", "_deleted", "_source_ts",
  "alert_id", "title", "disruption_type", "severity", "status", "region",
  "plant_id", "order_id", "shipment_id", "material_id",
  "assigned_to", "root_cause", "resolution_note", "impact_summary"
) VALUES
  ('ALT-1001', 'ri.supply_chain.supply_alert.ALT-1001', 1, false, now(),
   'ALT-1001', 'Shenzhen Line-3 MCU Starvation — Yantian Berth Congestion (+68h)', 'PORT_CONGESTION', 'CRITICAL', 'OPEN', 'APAC',
   'PLT-SZ', 'ORD-8801', 'SHP-9001', 'MAT-MCU-7NM',
   'lin.chen', 'Typhoon berth queue at Yantian delayed MV-PACIFIC-STAR by 68 hours; Shenzhen buffer below 18h.', '',
   '{"revenueAtRiskUsd":1985000,"delayedUnits":1800,"delayHours":68,"affectedLine":"Shenzhen Line-3 ECU"}'::jsonb),
  ('ALT-1002', 'ri.supply_chain.supply_alert.ALT-1002', 1, false, now(),
   'ALT-1002', 'Austin Robotics LiDAR Stockout — Trans-Pacific Vessel Backlog (+54h)', 'STOCKOUT', 'CRITICAL', 'OPEN', 'AMER',
   'PLT-AUS', 'ORD-8803', 'SHP-9003', 'MAT-LIDAR-G4',
   'marcus.vance', 'Memphis buffer exhausted (30 free units); West Coast berth congestion pushed SHP-9003 past build freeze.', '',
   '{"revenueAtRiskUsd":1340000,"delayedUnits":750,"delayHours":54,"affectedLine":"Austin Sensor Bay B"}'::jsonb),
  ('ALT-1003', 'ri.supply_chain.supply_alert.ALT-1003', 1, false, now(),
   'ALT-1003', 'Munich SiC Inverter Hold — Cologne Customs Inspection (+44h)', 'CUSTOMS_HOLD', 'HIGH', 'ACKNOWLEDGED', 'EMEA',
   'PLT-MUC', 'ORD-8802', 'SHP-9002', 'MAT-IGBT-800V',
   'elena.rostova', 'Dual-use semiconductor tariff paperwork flagged at Cologne intermodal hub.', '',
   '{"revenueAtRiskUsd":1520000,"delayedUnits":1200,"delayHours":44,"affectedLine":"Munich Drivetrain-1"}'::jsonb),
  ('ALT-1004', 'ri.supply_chain.supply_alert.ALT-1004', 1, false, now(),
   'ALT-1004', 'Austin 800V IGBT Buffer Breach — I-30 Carrier Mechanical Delay (+29h)', 'CARRIER_DELAY', 'HIGH', 'OPEN', 'AMER',
   'PLT-AUS', 'ORD-8806', 'SHP-9006', 'MAT-IGBT-800V',
   'david.kim', 'FedEx Heavy Freight tractor failure near Shreveport; Memphis safety stock at 60 free units.', '',
   '{"revenueAtRiskUsd":1120000,"delayedUnits":1100,"delayHours":29,"affectedLine":"Austin Final Assembly"}'::jsonb),
  ('ALT-1005', 'ri.supply_chain.supply_alert.ALT-1005', 1, false, now(),
   'ALT-1005', 'Shenzhen Battery Cell Coastal Weather Delay (+36h)', 'PORT_CONGESTION', 'MEDIUM', 'ACKNOWLEDGED', 'APAC',
   'PLT-SZ', 'ORD-8804', 'SHP-9004', 'MAT-CELL-2170',
   'lin.chen', 'Taiwan Strait gale warnings slowing coastal feeder vessel COSCO-319044.', '',
   '{"revenueAtRiskUsd":890000,"delayedUnits":3500,"delayHours":36,"affectedLine":"Shenzhen Pack Line-2"}'::jsonb),
  ('ALT-1006', 'ri.supply_chain.supply_alert.ALT-1006', 1, false, now(),
   'ALT-1006', 'Munich Cell Pack Expedited via Singapore Air Bridge', 'CARRIER_DELAY', 'LOW', 'MITIGATING', 'EMEA',
   'PLT-MUC', 'ORD-8808', 'SHP-9007', 'MAT-CELL-2170',
   'elena.rostova', 'Original sea freight bypassed via Lufthansa Cargo LH-8402 from Singapore Hub.', 'Air bridge confirmed; ETA 16h.',
   '{"revenueAtRiskUsd":140000,"delayedUnits":2000,"delayHours":4,"affectedLine":"Munich Battery Module"}'::jsonb)
ON CONFLICT ("_org_id", "_pk") DO UPDATE SET
  "status" = EXCLUDED."status",
  "severity" = EXCLUDED."severity",
  "impact_summary" = EXCLUDED."impact_summary",
  "_deleted" = false;
