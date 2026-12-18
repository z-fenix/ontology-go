-- The built-in search index keeps one entry per object and kind of index, so that searches with live, deterministic
-- and no embeddings do not overwrite each other: embedding_mode 'text' entries have no vector.
ALTER TABLE obj_vector.object_embedding
  DROP CONSTRAINT IF EXISTS object_embedding_embedding_mode_check,
  DROP CONSTRAINT IF EXISTS object_embedding_pkey;
ALTER TABLE obj_vector.object_embedding
  ADD CONSTRAINT object_embedding_embedding_mode_check CHECK (embedding_mode IN ('live', 'deterministic', 'text')),
  ADD CONSTRAINT object_embedding_pkey PRIMARY KEY (org_id, ontology, object_type, embedding_mode, pk, property_name);
-- The primary key now serves the lookups by type.
DROP INDEX IF EXISTS obj_vector.ix_obj_vector_lookup;
