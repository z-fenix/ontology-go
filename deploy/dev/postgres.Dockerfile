# Multi-arch PostgreSQL 19 + PostGIS 3 + native pgvector + pgBackRest for ontology-go.
# Uses official dual-arch (linux/amd64, linux/arm64) postgres:19 and installs native PGDG
# packages for PostGIS, pgvector (vector(N) + HNSW), and pgBackRest (docs/backup-and-restore.md).
FROM postgres:19

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        postgresql-19-postgis-3 \
        postgresql-19-postgis-3-scripts \
        postgresql-19-pgvector \
        pgbackrest \
        ca-certificates \
        jq \
    && rm -rf /var/lib/apt/lists/*

COPY deploy/backup/pgbackrest.conf /etc/pgbackrest/pgbackrest.conf
COPY deploy/backup/postgres-backup.sh /usr/local/bin/postgres-backup
