"""Ingest the PUN dataset published by All The Places."""

from __future__ import annotations

import json
import logging
from datetime import datetime, timezone
from pathlib import Path

import psycopg

from . import db, net
from .config import Config

log = logging.getLogger(__name__)

# ATP bookkeeping keys we do not need to keep.
_DROP = {"@source_uri", "@spider"}


def spider_url(latest: dict, spider: str) -> str:
    output_url = latest["output_url"]  # .../runs/<run_id>/output.zip
    base = output_url.rsplit("/", 1)[0]
    return f"{base}/output/{spider}.geojson"


def parse_features(path: Path) -> list[tuple[str, float, float, dict]]:
    with open(path, "rb") as fh:
        data = json.load(fh)
    out = []
    for feat in data.get("features", []):
        geom = feat.get("geometry") or {}
        props = feat.get("properties") or {}
        ref = props.get("ref")
        if geom.get("type") != "Point" or not ref:
            continue
        lon, lat = geom["coordinates"][:2]
        if not (-180 <= lon <= 180 and -90 <= lat <= 90) or (lon == 0 and lat == 0):
            continue
        tags = {k: v for k, v in props.items() if k not in _DROP and v not in (None, "")}
        out.append((str(ref), float(lon), float(lat), tags))
    return out


def store(cfg: Config, conn: psycopg.Connection, rows: list[tuple[str, float, float, dict]], meta: dict,
          force: bool = False) -> bool:
    """Replace the PUN snapshot with `rows` (ref, lon, lat, tags). Returns True if stored.

    Shared by the All The Places import and the direct PUN import. A snapshot
    much smaller than the previous one is treated as a broken run and kept out.
    """
    state = db.get_state(conn, "atp", {}) or {}
    conn.commit()
    run_id = meta["run_id"]
    prev = int(state.get("count") or 0)
    if not rows:
        raise ValueError(f"PUN snapshot {run_id} ({meta['source']}) is empty")
    if prev and len(rows) < prev * cfg.atp_min_ratio and not force:
        log.warning("PUN snapshot %s has %d stations vs %d before; keeping old data", run_id, len(rows), prev)
        with conn.transaction():
            db.set_state(conn, "atp.warning", {
                "run_id": run_id, "count": len(rows), "previous": prev,
                "message": "new PUN snapshot looks incomplete, previous one kept",
                "at": datetime.now(timezone.utc).isoformat(),
            })
        conn.commit()
        return False

    with conn.transaction():
        conn.execute("""CREATE TEMP TABLE pun_in (ref text PRIMARY KEY, lon float8, lat float8, tags jsonb)
                        ON COMMIT DROP""")
        with conn.cursor().copy("COPY pun_in (ref, lon, lat, tags) FROM STDIN") as cp:
            seen = set()
            for ref, lon, lat, tags in rows:
                if ref in seen:
                    continue
                seen.add(ref)
                cp.write_row((ref, lon, lat, db.dumps(tags)))
        removed = conn.execute("DELETE FROM pun_station p WHERE NOT EXISTS (SELECT 1 FROM pun_in i WHERE i.ref = p.ref)").rowcount
        conn.execute("""
            INSERT INTO pun_station (ref, geom, tags, atp_run, first_seen, last_seen)
            SELECT ref, ST_SetSRID(ST_MakePoint(lon, lat), 4326), tags, %s, now(), now() FROM pun_in
            ON CONFLICT (ref) DO UPDATE SET geom = EXCLUDED.geom, tags = EXCLUDED.tags,
                atp_run = EXCLUDED.atp_run, last_seen = now()
        """, (run_id,))
        db.set_state(conn, "atp", {**meta, "count": len(seen), "removed": removed,
                                   "imported_at": datetime.now(timezone.utc).isoformat()})
        conn.execute("DELETE FROM kv_state WHERE key = 'atp.warning'")
        db.mark_dirty(conn, meta["source"])
    conn.commit()
    log.info("imported PUN snapshot %s from %s: %d stations (%d removed)", run_id, meta["source"], len(seen), removed)
    return True


def run(cfg: Config, conn: psycopg.Connection, force: bool = False) -> bool:
    """Import the latest ATP run if it is new. Returns True if data changed."""
    with net.client(cfg.user_agent) as http:
        latest = http.get(cfg.atp_latest_url).raise_for_status().json()
        run_id = latest["run_id"]
        state = db.get_state(conn, "atp", {}) or {}
        conn.commit()
        if state.get("run_id") == run_id and not force:
            log.info("ATP run %s already imported", run_id)
            return False

        url = spider_url(latest, cfg.atp_spider)
        dest = cfg.data_dir / "atp" / f"{run_id}-{cfg.atp_spider}.geojson"
        if not dest.exists():
            log.info("downloading %s", url)
            net.download(http, url, dest)

    rows = parse_features(dest)
    meta = {"source": "atp", "run_id": run_id, "run_start": latest.get("start_time"), "run_end": latest.get("end_time")}
    if not store(cfg, conn, rows, meta, force=force):
        return False
    # Keep only the latest two raw files.
    files = sorted((cfg.data_dir / "atp").glob(f"*-{cfg.atp_spider}.geojson"))
    for old in files[:-2]:
        old.unlink(missing_ok=True)
    return True
