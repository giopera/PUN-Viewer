"""OSM charging stations, from the OSM updater.

CSCS no longer downloads OpenStreetMap data itself. It asks the OSM updater
(github.com/giopera/osm-updater, on the same Docker network) to track charging
stations, and reads them from the updater's PostGIS through the view
`osm_feeds.<OSM_FEED_NAME>`. The local view `osm_station` keeps the columns the
comparison has always used.

The updater advances the subscription's `data_version` whenever one of its
objects changes; a new value marks the comparison for a rebuild.
"""

from __future__ import annotations

import logging

import httpx
import psycopg
from psycopg import sql

from . import db
from .config import Config

log = logging.getLogger(__name__)

FILTERS = ["nwr/amenity=charging_station", "nwr/man_made=charge_point"]


def register(cfg: Config) -> dict:
    """Create (or confirm) the subscription with the updater's control API. Idempotent."""
    headers = {"User-Agent": cfg.user_agent}
    if cfg.updater_token:
        headers["Authorization"] = f"Bearer {cfg.updater_token}"
    resp = httpx.put(f"{cfg.updater_url.rstrip('/')}/v1/subscriptions/{cfg.osm_feed_name}", headers=headers,
                     json={"filters": FILTERS, "description": "CSCS: OSM charging stations compared with PUN"},
                     timeout=30)
    resp.raise_for_status()
    sub = resp.json()
    log.info("OSM feed %s registered with the updater (%s)", sub["view"], sub["status"])
    return sub


def ensure_view(cfg: Config, conn: psycopg.Connection) -> bool:
    """(Re)create the local `osm_station` view over the feed. False if the feed does not exist yet."""
    feed = sql.Identifier("osm_feeds", cfg.osm_feed_name)
    if conn.execute("SELECT to_regclass(%s)", (f"osm_feeds.{cfg.osm_feed_name}",)).fetchone()[0] is None:
        conn.rollback()
        return False
    with conn.transaction():
        # The table of earlier versions, which downloaded OSM data themselves.
        if conn.execute("""SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
                           WHERE c.relname = 'osm_station' AND c.relkind = 'r'
                             AND n.nspname = ANY(current_schemas(false))""").fetchone():
            conn.execute("DROP TABLE osm_station")
        conn.execute(sql.SQL("""CREATE OR REPLACE VIEW osm_station AS
            SELECT osm_type, osm_id, version,
                   CASE WHEN tags->>'amenity' = 'charging_station' THEN 'station' ELSE 'charge_point' END AS kind,
                   point AS geom, tags, updated_at
            FROM {}""").format(feed))
    conn.commit()
    return True


def sync(cfg: Config, conn: psycopg.Connection) -> str | None:
    """Mirror the feed state into kv_state and flag a rebuild when its data changed.

    Returns the feed status ('backfill', 'catching_up', 'ready') or None if it
    is not registered.
    """
    row = conn.execute("SELECT status, data_version FROM osmu.subscription WHERE name = %s",
                       (cfg.osm_feed_name,)).fetchone()
    rep = (conn.execute("SELECT value FROM osmu.state WHERE key = 'replication'").fetchone() or [None])[0] or {}
    conn.commit()
    if row is None:
        return None
    status, version = row
    if conn.execute("SELECT to_regclass('osm_station')").fetchone()[0] is None:
        conn.commit()
        ensure_view(cfg, conn)
    prev = db.get_state(conn, "osm.feed") or {}
    old_osm = db.get_state(conn, "osm") or {}
    osm = {"timestamp": rep.get("timestamp"), "granularity": rep.get("granularity"), "sequence": rep.get("sequence"),
           "source": rep.get("source"), "bootstrap_at": rep.get("imported_at"), "feed": f"osm_feeds.{cfg.osm_feed_name}",
           "feed_status": status}
    feed = {"status": status, "data_version": version}
    with conn.transaction():
        if osm != old_osm:
            db.set_state(conn, "osm", osm)
        if feed != prev:
            db.set_state(conn, "osm.feed", feed)
            if status == "ready" and (prev.get("data_version") != version or prev.get("status") != "ready"):
                db.mark_dirty(conn, "osm")
    conn.commit()
    return status
