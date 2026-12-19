# PostgreSQL 19 + PostGIS 3.7 + native pgvector extension for ontology-go.
# Keeps postgis/postgis:19-3.7 as the authoritative base image and installs the
# official PGDG postgresql-19-pgvector package for vector(N) and HNSW indexes, and pgBackRest
# for backups (docs/backup-and-restore.md).
FROM postgis/postgis:19-3.7

RUN apt-get update \
    && apt-get install -y --no-install-recommends postgresql-19-pgvector pgbackrest ca-certificates jq \
    && rm -rf /var/lib/apt/lists/*

COPY deploy/backup/pgbackrest.conf /etc/pgbackrest/pgbackrest.conf
COPY deploy/backup/postgres-backup.sh /usr/local/bin/postgres-backup
