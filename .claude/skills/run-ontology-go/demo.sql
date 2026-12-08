-- The example indexes these source tables, not the OMS materialized tables.
BEGIN;
CREATE TABLE IF NOT EXISTS public.aircraft (
  tail_no text PRIMARY KEY, model_code text, status text, total_fh numeric, base_iata text
);
CREATE TABLE IF NOT EXISTS public.work_orders (
  work_order_id text PRIMARY KEY, summary text, description text, status text, priority int,
  tail_number text, technician_id text, due_at timestamptz, estimated_cost numeric(14,2),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS public.technicians (
  technician_id text PRIMARY KEY, name text, email text, certifications jsonb, base_airport text
);
CREATE TABLE IF NOT EXISTS public.parts (
  part_sn text PRIMARY KEY, part_number text, description text, remaining_life_hours double precision
);
CREATE TABLE IF NOT EXISTS public.aircraft_parts (tail_no text, part_sn text);

INSERT INTO public.aircraft VALUES ('B-1234', 'A320', 'ACTIVE', 1000.5, 'SIN')
  ON CONFLICT DO NOTHING;
INSERT INTO public.technicians (technician_id, name, base_airport)
  VALUES ('T-1', 'Lee', 'SIN'), ('T-2', 'Chen', 'SIN'), ('T-3', 'Park', 'SIN')
  ON CONFLICT DO NOTHING;
INSERT INTO public.work_orders (work_order_id, summary, status, priority, tail_number)
  VALUES ('WO-1', 'A-check', 'OPEN', 1, 'B-1234') ON CONFLICT DO NOTHING;
COMMIT;
