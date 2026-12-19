-- The aircraft, technicians and work order that SKILL.md and the smoke test refer to. They are added to the example's
-- source tables, which examples/ontology/seed.sql creates.
BEGIN;
INSERT INTO public.aircraft (tail_no, model_code, status, total_fh, base_iata)
  VALUES ('B-1234', 'A320', 'ACTIVE', 1000.5, 'SIN')
  ON CONFLICT DO NOTHING;
INSERT INTO public.technicians (technician_id, name, base_airport)
  VALUES ('T-1', 'Lee', 'SIN'), ('T-2', 'Chen', 'SIN'), ('T-3', 'Park', 'SIN')
  ON CONFLICT DO NOTHING;
INSERT INTO public.work_orders (work_order_id, summary, status, priority, tail_number)
  VALUES ('WO-1', 'A-check', 'OPEN', 1, 'B-1234') ON CONFLICT DO NOTHING;
COMMIT;
