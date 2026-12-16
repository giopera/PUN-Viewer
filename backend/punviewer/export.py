"""Export the conflation result as an OSM PBF snapshot (opens in JOSM / QGIS)."""

from __future__ import annotations

import logging
import os
from datetime import datetime, timezone
from pathlib import Path

import osmium
import psycopg

from . import db, net
from .config import Config

log = logging.getLogger(__name__)


MAX_VALUE = 255  # OSM limit for tag values (libosmium refuses longer ones)


def _fit(key: str, value: str) -> dict:
    """Split a long value (e.g. many ref:EU:EVSE ids) over key, key:2, key:3...

    Lists are cut at ';' so no id is broken; anything else is truncated.
    """
    if len(value) <= MAX_VALUE:
        return {key: value}
    if ";" not in value:
        return {key: value[:MAX_VALUE - 1] + "…"}
    out, chunk, n = {}, "", 1
    for item in value.split(";"):
        cand = f"{chunk};{item}" if chunk else item
        if len(cand) > MAX_VALUE and chunk:
            out[key if n == 1 else f"{key}:{n}"] = chunk
            n, chunk = n + 1, item[:MAX_VALUE]
        else:
            chunk = cand[:MAX_VALUE]
    out[key if n == 1 else f"{key}:{n}"] = chunk
    return out


def _prefixed(prefix: str, tags: dict | None) -> dict:
    out: dict[str, str] = {}
    for k, v in (tags or {}).items():
        out.update(_fit(f"{prefix}:{k}", str(v)))
    return out


def run(cfg: Config, conn: psycopg.Connection) -> Path:
    out_dir = cfg.data_dir / "exports"
    out_dir.mkdir(parents=True, exist_ok=True)
    state = db.get_state(conn, "conflation") or {}
    gen = state.get("generation", 0)
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    final = out_dir / f"pun-viewer-{stamp}-g{gen}.osm.pbf"
    tmp = out_dir / (final.name + ".tmp.osm.pbf")
    tmp.unlink(missing_ok=True)
    rows = conn.execute("""SELECT id, match_type, ST_X(geom), ST_Y(geom), pun_ref, pun_tags, osm_type, osm_id,
                                  osm_version, ST_X(osm_geom), ST_Y(osm_geom), osm_tags, distance_m, score,
                                  tag_status, ambiguous
                           FROM result ORDER BY id""")
    header = osmium.io.Header()
    header.set("generator", "pun-viewer")
    header.set("osmosis_replication_timestamp", datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"))
    writer = osmium.SimpleWriter(str(tmp), header=header)
    try:
        nid = 0
        for (rid, mtype, lon, lat, pref, ptags, ot, oid, over, olon, olat, otags, dist, score, tstatus, amb) in rows:
            nid -= 1
            tags = {"amenity": "charging_station", "match:type": mtype, "match:id": rid}
            if tstatus:
                tags["match:tags"] = tstatus
            if amb:
                tags["match:ambiguous"] = "yes"
            tags.update(_prefixed("pun", ptags))
            if pref:
                tags["pun:ref"] = pref
            tags.update(_prefixed("osm", otags))
            if ot:
                tags["osm:object"] = f"{ {'n': 'node', 'w': 'way', 'r': 'relation'}[ot] }/{oid}".replace(" ", "")
                tags["osm:version"] = str(over)
                tags["osm:lat"] = f"{olat:.7f}"
                tags["osm:lon"] = f"{olon:.7f}"
            if dist is not None:
                tags["match:distance_m"] = f"{dist:.1f}"
                tags["match:score"] = f"{score:.3f}"
            writer.add_node(osmium.osm.mutable.Node(id=nid, version=1, location=(lon, lat), tags=tags))
    finally:
        writer.close()
    conn.commit()
    with open(tmp, "rb") as fh:
        os.fsync(fh.fileno())
    os.replace(tmp, final)
    latest = out_dir / "latest.osm.pbf"
    link_tmp = out_dir / "latest.osm.pbf.tmp"
    link_tmp.unlink(missing_ok=True)
    link_tmp.symlink_to(final.name)
    os.replace(link_tmp, latest)
    net.fsync_dir(out_dir)
    for old in sorted(out_dir.glob("pun-viewer-*.osm.pbf"))[:-cfg.exports_keep]:
        old.unlink(missing_ok=True)
    log.info("exported %s", final.name)
    return final
