-- PUN Viewer schema. Idempotent: safe to run at every start.
CREATE EXTENSION IF NOT EXISTS postgis;

-- Small key/value store for pipeline checkpoints. Updated in the same
-- transaction as the data it describes, so a crash never desynchronises them.
CREATE TABLE IF NOT EXISTS kv_state (
    key        text PRIMARY KEY,
    value      jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- One row per PUN location (as published by All The Places).
CREATE TABLE IF NOT EXISTS pun_station (
    ref        text PRIMARY KEY,
    geom       geometry(Point, 4326) NOT NULL,
    tags       jsonb NOT NULL,
    atp_run    text NOT NULL,
    first_seen timestamptz NOT NULL DEFAULT now(),
    last_seen  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS pun_station_geom_idx ON pun_station USING gist (geom);

-- OSM charging stations (amenity=charging_station) and charge points
-- (man_made=charge_point) inside the region. Ways and relations are stored
-- as a representative point; `nodes` keeps way node ids so that moving a
-- node triggers a geometry refresh.
CREATE TABLE IF NOT EXISTS osm_station (
    osm_type   char(1) NOT NULL CHECK (osm_type IN ('n', 'w', 'r')),
    osm_id     bigint  NOT NULL,
    version    integer NOT NULL,
    kind       text    NOT NULL,
    geom       geometry(Point, 4326) NOT NULL,
    tags       jsonb   NOT NULL,
    nodes      bigint[],
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (osm_type, osm_id)
);
CREATE INDEX IF NOT EXISTS osm_station_geom_idx ON osm_station USING gist (geom);
CREATE INDEX IF NOT EXISTS osm_station_nodes_idx ON osm_station USING gin (nodes);

-- Region polygon (Italy) used to keep only relevant OSM objects.
CREATE TABLE IF NOT EXISTS region (
    id   integer PRIMARY KEY,
    name text NOT NULL,
    geom geometry(MultiPolygon, 4326) NOT NULL
);
CREATE INDEX IF NOT EXISTS region_geom_idx ON region USING gist (geom);

-- Conflation output. Rebuilt atomically (DELETE + INSERT in one transaction),
-- so readers always see one complete generation.
CREATE TABLE IF NOT EXISTS result (
    id          text PRIMARY KEY,
    match_type  text NOT NULL,
    geom        geometry(Point, 4326) NOT NULL,
    pun_ref     text,
    pun_geom    geometry(Point, 4326),
    pun_tags    jsonb,
    osm_type    char(1),
    osm_id      bigint,
    osm_version integer,
    osm_geom    geometry(Point, 4326),
    osm_tags    jsonb,
    distance_m  real,
    score       real,
    diff        jsonb,
    candidates  jsonb,
    generation  integer NOT NULL
);
CREATE INDEX IF NOT EXISTS result_geom_idx ON result USING gist (geom);
CREATE INDEX IF NOT EXISTS result_type_idx ON result (match_type);

-- True if `g` is inside the region polygon, or inside the fallback bbox when
-- no polygon has been loaded.
CREATE OR REPLACE FUNCTION in_region(g geometry, minx float8, miny float8, maxx float8, maxy float8)
RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT CASE
        WHEN EXISTS (SELECT 1 FROM region) THEN EXISTS (SELECT 1 FROM region r WHERE ST_Intersects(r.geom, g))
        ELSE g && ST_MakeEnvelope(minx, miny, maxx, maxy, 4326)
    END
$$;

-- v2: tag status and ambiguity flag, independent of the match type.
ALTER TABLE result ADD COLUMN IF NOT EXISTS tag_status text;
ALTER TABLE result ADD COLUMN IF NOT EXISTS ambiguous boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS result_tag_idx ON result (tag_status);
