# PostgreSQL 19 + PostGIS 3.7 + native pgvector extension for ontology-go.
# Keeps postgis/postgis:19-3.7 as the authoritative base image and installs the
# official PGDG postgresql-19-pgvector package for vector(N) and HNSW indexes.
FROM postgis/postgis:19-3.7

RUN apt-get update \
    && apt-get install -y --no-install-recommends postgresql-19-pgvector \
    && rm -rf /var/lib/apt/lists/*
