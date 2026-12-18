-- Instance markings of simulated objects. A scenario's copy of an object carries the markings the object had when
-- it was first touched, or the ones a simulated action gave it, so the copy is as restricted as the object.
-- markings_set: an action in the scenario set them, so committing the scenario writes them.
ALTER TABLE edits.scenario_object_overlay
  ADD COLUMN IF NOT EXISTS markings TEXT[] NOT NULL DEFAULT '{}',
  ADD COLUMN IF NOT EXISTS markings_set BOOLEAN NOT NULL DEFAULT false;
