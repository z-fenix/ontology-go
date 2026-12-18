-- One entry per object remains; the next search fills in what is missing.
DELETE FROM obj_vector.object_embedding e
 WHERE e.embedding_mode = 'text'
    OR e.embedding_mode = 'deterministic' AND EXISTS (
         SELECT 1 FROM obj_vector.object_embedding l
          WHERE (l.org_id, l.ontology, l.object_type, l.pk, l.property_name) = (e.org_id, e.ontology, e.object_type, e.pk, e.property_name)
            AND l.embedding_mode = 'live');
ALTER TABLE obj_vector.object_embedding
  DROP CONSTRAINT IF EXISTS object_embedding_embedding_mode_check,
  DROP CONSTRAINT IF EXISTS object_embedding_pkey;
ALTER TABLE obj_vector.object_embedding
  ADD CONSTRAINT object_embedding_embedding_mode_check CHECK (embedding_mode IN ('live', 'deterministic')),
  ADD CONSTRAINT object_embedding_pkey PRIMARY KEY (org_id, ontology, object_type, pk, property_name);
CREATE INDEX IF NOT EXISTS ix_obj_vector_lookup
  ON obj_vector.object_embedding (org_id, ontology, object_type, pk);
