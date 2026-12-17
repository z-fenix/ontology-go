-- Seed source data for the Aviation MRO (`mro` ontology) example.
-- Populates `public.*` source tables mapped by `mro_db`; run `indexer --once` afterwards
-- to ingest into `obj.mro__*` and emit outbox events for `fga-sync`.

CREATE TABLE IF NOT EXISTS public.aircraft (
  tail_no           TEXT PRIMARY KEY,
  model_code        TEXT,
  status            TEXT,
  total_fh          DOUBLE PRECISION,
  base_iata         TEXT,
  engine_egt_series JSONB
);
ALTER TABLE public.aircraft ADD COLUMN IF NOT EXISTS engine_egt_series JSONB;

CREATE TABLE IF NOT EXISTS public.technicians (
  technician_id  TEXT PRIMARY KEY,
  name           TEXT,
  email          TEXT,
  certifications JSONB,
  base_airport   TEXT
);

CREATE TABLE IF NOT EXISTS public.parts (
  part_sn              TEXT PRIMARY KEY,
  part_number          TEXT,
  description          TEXT,
  remaining_life_hours DOUBLE PRECISION
);

CREATE TABLE IF NOT EXISTS public.work_orders (
  work_order_id  TEXT PRIMARY KEY,
  summary        TEXT,
  description    TEXT,
  status         TEXT,
  priority       INTEGER,
  tail_number    TEXT,
  technician_id  TEXT,
  due_at         TIMESTAMPTZ,
  estimated_cost NUMERIC(14,2),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS public.aircraft_parts (
  tail_no TEXT NOT NULL,
  part_sn TEXT NOT NULL,
  PRIMARY KEY (tail_no, part_sn)
);

-- 1. Aircraft (Singapore SIN & Beijing PEK bases matching dev OpenFGA tuples)
INSERT INTO public.aircraft (tail_no, model_code, status, total_fh, base_iata, engine_egt_series) VALUES
  ('9V-SKA', 'A350-900',   'ACTIVE',   18420.5, 'SIN', '{"seriesId":"egt-9V-SKA","source":"telemetry_api","unit":"°C","metric":"EGT_MARGIN"}'::jsonb),
  ('9V-SKB', 'B787-10',    'ACTIVE',   14210.0, 'SIN', '{"seriesId":"egt-9V-SKB","source":"telemetry_api","unit":"°C","metric":"EGT_MARGIN"}'::jsonb),
  ('9V-SKC', 'A350-900',   'GROUNDED', 22890.2, 'SIN', '{"seriesId":"egt-9V-SKC","source":"telemetry_api","unit":"°C","metric":"EGT_MARGIN"}'::jsonb),
  ('B-8810', 'A321neo',    'ACTIVE',    9650.8, 'PEK', '{"seriesId":"egt-B-8810","source":"telemetry_api","unit":"°C","metric":"EGT_MARGIN"}'::jsonb),
  ('B-8812', 'B777-300ER', 'ACTIVE',   31240.0, 'PEK', '{"seriesId":"egt-B-8812","source":"telemetry_api","unit":"°C","metric":"EGT_MARGIN"}'::jsonb)
ON CONFLICT (tail_no) DO UPDATE SET
  model_code        = EXCLUDED.model_code,
  status            = EXCLUDED.status,
  total_fh          = EXCLUDED.total_fh,
  base_iata         = EXCLUDED.base_iata,
  engine_egt_series = EXCLUDED.engine_egt_series;

-- 2. Technicians
INSERT INTO public.technicians (technician_id, name, email, certifications, base_airport) VALUES
  ('alice',       'Alice Chen',   'alice@ontology.local',       '["EASA-B1","EASA-B2","A350","B787"]'::jsonb, 'SIN'),
  ('bob',         'Bob Tan',      'bob@ontology.local',         '["EASA-B1","A350"]'::jsonb,                  'SIN'),
  ('engineer_li', '李工 · 航材专家', 'engineer_li@ontology.local', '["CAAC-ME","A350","B787","APU"]'::jsonb,     'SIN'),
  ('carol',       'Carol Wang',   'carol@ontology.local',       '["CAAC-AV","A321neo","B777"]'::jsonb,        'PEK')
ON CONFLICT (technician_id) DO UPDATE SET
  name           = EXCLUDED.name,
  email          = EXCLUDED.email,
  certifications = EXCLUDED.certifications,
  base_airport   = EXCLUDED.base_airport;

-- 3. Rotable & Life-Limited Parts
INSERT INTO public.parts (part_sn, part_number, description, remaining_life_hours) VALUES
  ('SN-APU-9001', 'PN-APU-350-9',  'A350 辅助动力装置 (APU) 核心模块',   1450.0),
  ('SN-HYD-4410', 'PN-HYD-PUMP-2', '绿系统主液压泵组件',                  620.5),
  ('SN-BRK-7820', 'PN-BRK-CARB-7', '主起落架碳刹车盘组件 (左内侧)',       380.0),
  ('SN-AVN-3105', 'PN-ADIRU-G4',   '大气数据惯性基准组件 (ADIRU #2)',    4200.0),
  ('SN-ENG-7712', 'PN-IDG-GE90',   '整体驱动发电机 (IDG) 右发',           890.0)
ON CONFLICT (part_sn) DO UPDATE SET
  part_number          = EXCLUDED.part_number,
  description          = EXCLUDED.description,
  remaining_life_hours = EXCLUDED.remaining_life_hours;

-- 4. Aircraft <-> Installed Parts links
INSERT INTO public.aircraft_parts (tail_no, part_sn) VALUES
  ('9V-SKA', 'SN-APU-9001'),
  ('9V-SKA', 'SN-HYD-4410'),
  ('9V-SKB', 'SN-BRK-7820'),
  ('9V-SKC', 'SN-AVN-3105'),
  ('B-8812', 'SN-ENG-7712')
ON CONFLICT (tail_no, part_sn) DO NOTHING;

-- 5. Maintenance Work Orders (estimated_cost is CONFIDENTIAL for sensitivity redaction showcase)
INSERT INTO public.work_orders (
  work_order_id, summary, description, status, priority, tail_number, technician_id, due_at, estimated_cost, updated_at
) VALUES
  ('WO-20261201-0001', 'A350 绿系统液压泵渗漏排查',
   '航后检查发现绿系统 2 号液压泵壳体存在轻微渗油，需按 AMM 29-11-00 执行压力测试与密封件更换。',
   'OPEN', 1, '9V-SKA', 'bob', now() + interval '18 hours', 28500.00, now()),
  ('WO-20261201-0002', 'B787 主起落架碳刹车磨损接近极限',
   '左内侧主轮刹车指示销余量不足 2mm，需在下次过夜停场窗口更换碳刹车盘组件。',
   'IN_PROGRESS', 2, '9V-SKB', 'alice', now() + interval '12 hours', 41200.00, now()),
  ('WO-20261201-0003', 'A350 ADIRU #2 停场隔离与校准',
   '航段报告 ADIRU #2 间歇性故障信息，飞机已停场检修，需更换组件并完成整机总线测试。',
   'IN_PROGRESS', 1, '9V-SKC', 'engineer_li', now() + interval '6 hours', 96400.00, now()),
  ('WO-20261201-0004', 'A321neo 客舱引气活门周期定检',
   '按 C 检附加项执行客舱空调组件流量控制活门润滑与功能测试。',
   'OPEN', 3, 'B-8810', 'carol', now() + interval '48 hours', 12800.00, now()),
  ('WO-20261201-0005', 'B777 右发 IDG 滑油温度传感器复测',
   '巡航段 IDG 滑油温升偏高 4°C，已完成采样复测与线束绝缘核验。',
   'DONE', 3, 'B-8812', 'carol', now() - interval '6 hours', 9500.00, now())
ON CONFLICT (work_order_id) DO UPDATE SET
  summary        = EXCLUDED.summary,
  description    = EXCLUDED.description,
  status         = EXCLUDED.status,
  priority       = EXCLUDED.priority,
  tail_number    = EXCLUDED.tail_number,
  technician_id  = EXCLUDED.technician_id,
  estimated_cost = EXCLUDED.estimated_cost,
  updated_at     = now();
