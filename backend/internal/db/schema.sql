-- CSCS schema. Idempotent: safe to run at every start. With the OSM updater's
-- database the tables go to the schema named like the login role (`cscs`).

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

-- OSM charging stations: the view osm_station over the OSM updater's feed
-- (osm_feeds.<name>) is created by osmfeed.ensure_view once the feed exists.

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

-- v2: tag status and ambiguity flag, independent of the match type.
ALTER TABLE result ADD COLUMN IF NOT EXISTS tag_status text;
ALTER TABLE result ADD COLUMN IF NOT EXISTS ambiguous boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS result_tag_idx ON result (tag_status);

-- Names of the OSM streets near each PUN station (from the OSM updater's
-- POST /v1/nearby), to complete PUN street names that lack their DUG.
-- candidates: [{"name": "Via Roma", "d": 12.5}, ...], nearest first.
CREATE TABLE IF NOT EXISTS street_lookup (
    ref               text PRIMARY KEY,
    geom              geometry(Point, 4326) NOT NULL,
    candidates        jsonb NOT NULL,
    extract_timestamp timestamptz,
    checked_at        timestamptz NOT NULL DEFAULT now()
);
