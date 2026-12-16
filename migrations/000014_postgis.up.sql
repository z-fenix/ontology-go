-- Enable PostGIS spatial types (GEOGRAPHY(Point, 4326), GiST indexes, ST_DWithin, ST_MakeEnvelope).
CREATE EXTENSION IF NOT EXISTS postgis;
