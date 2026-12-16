-- M3: Copy-on-Write Scenarios sandbox, S3 two-phase attachments, and Kafka CDC offsets.

CREATE TABLE IF NOT EXISTS edits.scenario (
    scenario_id       TEXT PRIMARY KEY,
    ontology          TEXT NOT NULL,
    base_ontology_ver BIGINT NOT NULL,
    name              TEXT NOT NULL DEFAULT '',
    description       TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL CHECK (status IN ('OPEN', 'PENDING_APPROVAL', 'COMMITTED', 'DISCARDED', 'SCHEMA_OUTDATED')),
    created_by        TEXT NOT NULL,
    approved_by       TEXT,
    commit_action_rid TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    committed_at      TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ix_scenario_ontology_creator
    ON edits.scenario (ontology, created_by, created_at DESC);

CREATE TABLE IF NOT EXISTS edits.scenario_action (
    seq             BIGSERIAL PRIMARY KEY,
    scenario_id     TEXT NOT NULL REFERENCES edits.scenario (scenario_id) ON DELETE CASCADE,
    action_rid      TEXT NOT NULL,
    action_type     TEXT NOT NULL,
    actor_id        TEXT NOT NULL,
    parameters      JSONB NOT NULL DEFAULT '{}'::jsonb,
    edits           JSONB NOT NULL DEFAULT '[]'::jsonb,
    planned_effects JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_scenario_action_scenario
    ON edits.scenario_action (scenario_id, seq);

CREATE TABLE IF NOT EXISTS edits.scenario_object_overlay (
    scenario_id  TEXT NOT NULL REFERENCES edits.scenario (scenario_id) ON DELETE CASCADE,
    object_type  TEXT NOT NULL,
    object_pk    TEXT NOT NULL,
    base_version BIGINT NOT NULL DEFAULT 0,
    sim_version  BIGINT NOT NULL DEFAULT 1,
    op           TEXT NOT NULL CHECK (op IN ('CREATE', 'MODIFY', 'DELETE')),
    props_delta  JSONB NOT NULL DEFAULT '{}'::jsonb,
    full_props   JSONB NOT NULL DEFAULT '{}'::jsonb,
    deleted      BOOLEAN NOT NULL DEFAULT false,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (scenario_id, object_type, object_pk)
);

CREATE TABLE IF NOT EXISTS edits.scenario_link_overlay (
    scenario_id TEXT NOT NULL REFERENCES edits.scenario (scenario_id) ON DELETE CASCADE,
    link_type   TEXT NOT NULL,
    from_pk     TEXT NOT NULL,
    to_pk       TEXT NOT NULL,
    op          TEXT NOT NULL CHECK (op IN ('LINK', 'UNLINK')),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (scenario_id, link_type, from_pk, to_pk)
);

CREATE TABLE IF NOT EXISTS edits.attachment (
    attachment_id     TEXT PRIMARY KEY,
    ontology          TEXT NOT NULL,
    s3_key            TEXT NOT NULL,
    filename          TEXT NOT NULL,
    content_type      TEXT NOT NULL DEFAULT 'application/octet-stream',
    size_bytes        BIGINT NOT NULL DEFAULT 0,
    sha256            TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL CHECK (status IN ('STAGING', 'BOUND', 'DELETED')),
    uploader_id       TEXT NOT NULL,
    bound_object_type TEXT,
    bound_object_pk   TEXT,
    bound_property    TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    bound_at          TIMESTAMPTZ,
    expires_at        TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS ix_attachment_staging_expiry
    ON edits.attachment (expires_at)
    WHERE status = 'STAGING';

CREATE INDEX IF NOT EXISTS ix_attachment_bound_object
    ON edits.attachment (ontology, bound_object_type, bound_object_pk)
    WHERE status = 'BOUND';

CREATE TABLE IF NOT EXISTS indexer.kafka_offset (
    ontology    TEXT NOT NULL,
    connector   TEXT NOT NULL,
    topic       TEXT NOT NULL,
    partition   INTEGER NOT NULL,
    next_offset BIGINT NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ontology, connector, topic, partition)
);
