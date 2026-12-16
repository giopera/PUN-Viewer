"""OpenStreetMap ingest: one-off bootstrap from an extract, then planet diffs.

Bootstrap: download the regional extract (openstreetmap.fr Italy), keep only
charging stations with `osmium tags-filter`, load them into PostGIS.

Replication: apply minutely diffs cropped to Italy (openstreetmap.fr). When
far behind, use planet.openstreetmap.org hour / day diffs instead, so a box that
was offline for weeks catches up in a few large steps instead of tens of
thousands of minutely files. Every batch is written in one transaction together
with the new replication position, and upserts are version-guarded, so a
batch interrupted at any point is simply replayed.
"""

from __future__ import annotations

import logging
import subprocess
import time
from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Iterable

import httpx
import osmium
import psycopg
from osmium.replication.server import ReplicationServer
from osmium.replication.utils import get_replication_header

from . import db, net
from .config import Config

log = logging.getLogger(__name__)

TAG_FILTERS = ["nwr/amenity=charging_station", "nwr/man_made=charge_point"]
KEEP_LIFECYCLE = False


def station_kind(tags) -> str | None:
    if tags.get("amenity") == "charging_station":
        return "station"
    if tags.get("man_made") == "charge_point":
        return "charge_point"
    return None


def _tags(o) -> dict:
    return {t.k: t.v for t in o.tags}


@dataclass
class Obj:
    osm_type: str
    osm_id: int
    version: int
    kind: str
    lon: float
    lat: float
    tags: dict
    nodes: list[int] | None = None


def _mean(points: Iterable[tuple[float, float]]) -> tuple[float, float] | None:
    pts = list(dict.fromkeys(points))  # unique, keeps order (closed rings repeat the first node)
    if not pts:
        return None
    return sum(p[0] for p in pts) / len(pts), sum(p[1] for p in pts) / len(pts)


# ---------------------------------------------------------------- database


def write_objects(conn: psycopg.Connection, cfg: Config, upserts: list[Obj], deletes: list[tuple[str, int, int]],
                  replace_all: bool = False) -> int:
    """Apply upserts and deletes (type, id, version) inside the caller's transaction."""
    bbox = cfg.region_bbox_tuple
    changed = 0
    if replace_all:
        changed += conn.execute("DELETE FROM osm_station").rowcount
    if deletes:
        conn.execute("CREATE TEMP TABLE IF NOT EXISTS osm_del (osm_type char(1), osm_id bigint, version int) ON COMMIT DROP")
        with conn.cursor().copy("COPY osm_del FROM STDIN") as cp:
            for row in deletes:
                cp.write_row(row)
        changed += conn.execute("""DELETE FROM osm_station s USING osm_del d
                                   WHERE s.osm_type = d.osm_type AND s.osm_id = d.osm_id AND s.version <= d.version""").rowcount
    if upserts:
        conn.execute("""CREATE TEMP TABLE IF NOT EXISTS osm_in (osm_type char(1), osm_id bigint, version int, kind text,
                        lon float8, lat float8, tags jsonb, nodes bigint[]) ON COMMIT DROP""")
        with conn.cursor().copy("COPY osm_in FROM STDIN") as cp:
            for o in upserts:
                cp.write_row((o.osm_type, o.osm_id, o.version, o.kind, o.lon, o.lat, db.dumps(o.tags),
                              "{" + ",".join(map(str, o.nodes)) + "}" if o.nodes else None))
        # Newest version wins; equal version is re-applied (geometry refresh after a node move).
        changed += conn.execute("""DELETE FROM osm_station s USING osm_in i
                                   WHERE s.osm_type = i.osm_type AND s.osm_id = i.osm_id AND s.version <= i.version""").rowcount
        changed += conn.execute("""
            INSERT INTO osm_station (osm_type, osm_id, version, kind, geom, tags, nodes, updated_at)
            SELECT DISTINCT ON (osm_type, osm_id) osm_type, osm_id, version, kind, g, tags, nodes, now()
            FROM (SELECT *, ST_SetSRID(ST_MakePoint(lon, lat), 4326) AS g FROM osm_in) i
            WHERE in_region(g, %s, %s, %s, %s)
              AND NOT EXISTS (SELECT 1 FROM osm_station s WHERE s.osm_type = i.osm_type AND s.osm_id = i.osm_id)
            ORDER BY osm_type, osm_id, version DESC
        """, bbox).rowcount
        conn.execute("TRUNCATE osm_in")
    if deletes:
        conn.execute("TRUNCATE osm_del")
    return changed


def load_region_poly(conn: psycopg.Connection, text: str, name: str) -> None:
    """Parse an Osmosis .poly file into the region table (inside caller's tx)."""
    lines = [ln.strip() for ln in text.splitlines()]
    polys: list[list[list[tuple[float, float]]]] = []  # polygons -> rings
    i = 1
    while i < len(lines):
        head = lines[i]
        i += 1
        if head == "END" or head == "":
            continue
        ring = []
        while i < len(lines) and lines[i] != "END":
            parts = lines[i].split()
            if len(parts) >= 2:
                ring.append((float(parts[0]), float(parts[1])))
            i += 1
        i += 1
        if len(ring) < 3:
            continue
        if ring[0] != ring[-1]:
            ring.append(ring[0])
        if head.startswith("!") and polys:
            polys[-1].append(ring)  # hole
        else:
            polys.append([ring])
    if not polys:
        raise ValueError("empty .poly file")
    wkt = "MULTIPOLYGON(" + ",".join(
        "(" + ",".join("(" + ",".join(f"{x} {y}" for x, y in r) + ")" for r in p) + ")" for p in polys) + ")"
    conn.execute("DELETE FROM region")
    conn.execute("INSERT INTO region (id, name, geom) VALUES (1, %s, ST_Multi(ST_MakeValid(ST_GeomFromText(%s, 4326))))",
                 (name, wkt))


def region_from_relation(cfg: Config, rel_id: int) -> str:
    """Download a boundary relation from the OSM API and assemble it (hex WKB)."""
    path = cfg.data_dir / "osm" / f"boundary-{rel_id}.osm"
    path.parent.mkdir(parents=True, exist_ok=True)
    with net.client(cfg.user_agent, timeout=300) as http:
        net.download(http, f"{cfg.osm_api_url}/relation/{rel_id}/full", path)
    fab = osmium.geom.WKBFactory()
    for o in osmium.FileProcessor(str(path)).with_areas():
        if o.is_area() and not o.from_way() and o.orig_id() == rel_id:
            return fab.create_multipolygon(o)
    raise RuntimeError(f"relation {rel_id} could not be assembled into a polygon")


def ensure_region(cfg: Config, conn: psycopg.Connection) -> bool:
    """Use the real country border as region (refreshed every few weeks).

    Objects outside it are removed. Returns True if the region changed.
    """
    if not cfg.region_relation:
        return False
    source = f"relation/{cfg.region_relation}"
    st = db.get_state(conn, "region") or {}
    conn.commit()
    fresh = st.get("source") == source and st.get("loaded_at") and \
        datetime.now(timezone.utc) - datetime.fromisoformat(st["loaded_at"]) < timedelta(days=cfg.region_refresh_days)
    if fresh:
        return False
    wkb = region_from_relation(cfg, cfg.region_relation)
    with conn.transaction():
        conn.execute("DELETE FROM region")
        conn.execute("""INSERT INTO region (id, name, geom)
                        VALUES (1, %s, ST_Multi(ST_CollectionExtract(ST_MakeValid(ST_GeomFromWKB(decode(%s, 'hex'), 4326)), 3)))""",
                     (source, wkb))
        removed = conn.execute("DELETE FROM osm_station s WHERE NOT EXISTS "
                               "(SELECT 1 FROM region r WHERE ST_Intersects(r.geom, s.geom))").rowcount
        db.set_state(conn, "region", {"source": source, "loaded_at": datetime.now(timezone.utc).isoformat()})
        db.mark_dirty(conn, "region")
    conn.commit()
    log.info("region set to OSM %s; removed %d OSM objects outside it", source, removed)
    return True


# ---------------------------------------------------------------- bootstrap


def read_extract(path: Path) -> list[Obj]:
    """Read charging stations (with geometry) from a filtered PBF."""
    node_loc: dict[int, tuple[float, float]] = {}
    way_pts: dict[int, tuple[float, float]] = {}
    out: list[Obj] = []
    for o in osmium.FileProcessor(str(path)).with_locations():
        if o.is_node():
            if not o.location.valid():
                continue
            pt = (o.location.lon, o.location.lat)
            node_loc[o.id] = pt
            kind = station_kind(o.tags)
            if kind:
                out.append(Obj("n", o.id, o.version, kind, pt[0], pt[1], _tags(o)))
        elif o.is_way():
            pts = [(n.lon, n.lat) for n in o.nodes if n.location.valid()]
            c = _mean(pts)
            if c is None:
                continue
            way_pts[o.id] = c
            kind = station_kind(o.tags)
            if kind:
                out.append(Obj("w", o.id, o.version, kind, c[0], c[1], _tags(o), [n.ref for n in o.nodes]))
        elif o.is_relation():
            kind = station_kind(o.tags)
            if not kind:
                continue
            pts = []
            for m in o.members:
                if m.type == "w" and m.ref in way_pts:
                    pts.append(way_pts[m.ref])
                elif m.type == "n" and m.ref in node_loc:
                    pts.append(node_loc[m.ref])
            c = _mean(pts)
            if c:
                out.append(Obj("r", o.id, o.version, kind, c[0], c[1], _tags(o)))
    return out


def bootstrap(cfg: Config, conn: psycopg.Connection) -> None:
    """Full import from the regional extract. Safe to interrupt and restart."""
    osm_dir = cfg.data_dir / "osm"
    osm_dir.mkdir(parents=True, exist_ok=True)
    pbf = osm_dir / "extract.osm.pbf"
    filtered = osm_dir / "charging.osm.pbf"

    with net.client(cfg.user_agent) as http:
        if not pbf.exists():
            md5 = None
            try:
                md5 = http.get(cfg.osm_extract_url + ".md5").raise_for_status().text.split()[0]
            except Exception as exc:  # checksum is optional
                log.warning("no checksum for extract: %s", exc)
            log.info("downloading %s", cfg.osm_extract_url)
            net.download(http, cfg.osm_extract_url, pbf, md5=md5)
        poly_text = None
        if cfg.osm_region_poly_url:
            try:
                poly_text = http.get(cfg.osm_region_poly_url).raise_for_status().text
            except Exception as exc:
                log.warning("region polygon unavailable, using bbox %s: %s", cfg.region_bbox, exc)

    url, seq, ts = get_replication_header(str(pbf))
    if ts is None:
        # openstreetmap.fr publishes the extract position next to the file.
        try:
            with net.client(cfg.user_agent) as http:
                txt = http.get(cfg.osm_extract_url.removesuffix(".osm.pbf") + ".state.txt").raise_for_status().text
            for line in txt.splitlines():
                if line.startswith("timestamp="):
                    ts = datetime.fromisoformat(line.split("=", 1)[1].replace("\\", "").replace("Z", "+00:00"))
        except Exception as exc:
            log.warning("no extract state file: %s", exc)
    if ts is None:
        ts = datetime.fromtimestamp(pbf.stat().st_mtime, timezone.utc) - timedelta(days=1)
        log.warning("extract has no replication timestamp, assuming %s", ts.isoformat())

    tmp = osm_dir / "charging.tmp.osm.pbf"
    subprocess.run(["osmium", "tags-filter", "--overwrite", "-o", str(tmp), str(pbf), *TAG_FILTERS], check=True)
    tmp.replace(filtered)
    objs = read_extract(filtered)
    log.info("extract contains %d charging objects (data up to %s)", len(objs), ts.isoformat())

    with conn.transaction():
        region_state = db.get_state(conn, "region") or {}
        if poly_text and not str(region_state.get("source", "")).startswith("relation/"):
            load_region_poly(conn, poly_text, cfg.osm_region_poly_url.rsplit("/", 1)[-1])
        write_objects(conn, cfg, objs, [], replace_all=True)
        db.set_state(conn, "osm", {
            "timestamp": ts.isoformat(),
            "granularity": None,
            "sequence": None,
            "bootstrap_at": datetime.now(timezone.utc).isoformat(),
            "bootstrap_source": cfg.osm_extract_url,
        })
        db.mark_dirty(conn, "osm-bootstrap")
    conn.commit()
    # The full extract is only needed for bootstrap; free the disk space.
    pbf.unlink(missing_ok=True)
    count = conn.execute("SELECT count(*) FROM osm_station").fetchone()[0]
    conn.commit()
    log.info("bootstrap done: %d OSM charging objects in region", count)


# -------------------------------------------------------------- replication


class DiffCollector(osmium.SimpleHandler):
    """Collects relevant changes from a (simplified) replication diff."""

    def __init__(self, known: set[tuple[str, int]], way_nodes: set[int], bbox: tuple[float, float, float, float]):
        super().__init__()
        self.known = known
        self.way_nodes = way_nodes
        self.bbox = bbox
        self.upserts: list[Obj] = []
        self.deletes: list[tuple[str, int, int]] = []
        self.fetch: dict[tuple[str, int], int] = {}  # objects needing geometry from the API
        self.region_nodes: set[int] = set()
        self.moved_nodes: set[int] = set()
        self.candidate_ways: list[tuple[int, int, list[int]]] = []
        self.candidate_rels: list[tuple[int, int, list[tuple[str, int]]]] = []

    def _in_bbox(self, lon, lat) -> bool:
        b = self.bbox
        return b[0] <= lon <= b[2] and b[1] <= lat <= b[3]

    def node(self, n):
        key = ("n", n.id)
        if n.deleted:
            if key in self.known:
                self.deletes.append(("n", n.id, n.version))
            return
        loc_ok = n.location.valid()
        if loc_ok and self._in_bbox(n.location.lon, n.location.lat):
            self.region_nodes.add(n.id)
            if n.id in self.way_nodes:
                self.moved_nodes.add(n.id)
        kind = station_kind(n.tags)
        if kind and loc_ok:
            if self._in_bbox(n.location.lon, n.location.lat) or key in self.known:
                self.upserts.append(Obj("n", n.id, n.version, kind, n.location.lon, n.location.lat, _tags(n)))
        elif key in self.known:
            self.deletes.append(("n", n.id, n.version))  # tag removed

    def way(self, w):
        key = ("w", w.id)
        if w.deleted:
            if key in self.known:
                self.deletes.append(("w", w.id, w.version))
            return
        if station_kind(w.tags):
            # Location check happens after the whole diff is read (nodes first).
            self.candidate_ways.append((w.id, w.version, [n.ref for n in w.nodes]))
        elif key in self.known:
            self.deletes.append(("w", w.id, w.version))

    def relation(self, r):
        key = ("r", r.id)
        if r.deleted:
            if key in self.known:
                self.deletes.append(("r", r.id, r.version))
            return
        if station_kind(r.tags):
            self.candidate_rels.append((r.id, r.version, [(m.type, m.ref) for m in r.members]))
        elif key in self.known:
            self.deletes.append(("r", r.id, r.version))

    def finish(self) -> None:
        fetch_ways = set()
        for wid, ver, nodes in self.candidate_ways:
            if ("w", wid) in self.known or any(n in self.region_nodes for n in nodes):
                self.fetch[("w", wid)] = ver
                fetch_ways.add(wid)
        for rid, ver, members in self.candidate_rels:
            if ("r", rid) in self.known or any(
                    (t == "w" and ref in fetch_ways) or (t == "n" and ref in self.region_nodes) for t, ref in members):
                self.fetch[("r", rid)] = ver


def fetch_full(http: httpx.Client, cfg: Config, osm_type: str, osm_id: int) -> Obj | None | str:
    """Fetch an object with its geometry from the OSM API. Returns 'gone' if deleted."""
    name = {"w": "way", "r": "relation"}[osm_type]
    resp = http.get(f"{cfg.osm_api_url}/{name}/{osm_id}/full.json")
    if resp.status_code in (404, 410):
        return "gone"
    resp.raise_for_status()
    elements = resp.json()["elements"]
    nodes = {e["id"]: (e["lon"], e["lat"]) for e in elements if e["type"] == "node" and "lon" in e}
    ways = {e["id"]: e for e in elements if e["type"] == "way"}
    me = next(e for e in elements if e["type"] == name and e["id"] == osm_id)
    tags = me.get("tags", {})
    kind = station_kind(tags)
    if not kind:
        return "gone"
    if osm_type == "w":
        c = _mean(nodes[n] for n in me["nodes"] if n in nodes)
        node_ids = me["nodes"]
    else:
        pts = []
        for m in me.get("members", []):
            if m["type"] == "node" and m["ref"] in nodes:
                pts.append(nodes[m["ref"]])
            elif m["type"] == "way" and m["ref"] in ways:
                wc = _mean(nodes[n] for n in ways[m["ref"]]["nodes"] if n in nodes)
                if wc:
                    pts.append(wc)
        c = _mean(pts)
        node_ids = None
    if c is None:
        return None
    return Obj(osm_type, osm_id, me["version"], kind, c[0], c[1], tags, node_ids)


GRANULARITY_PERIOD = {"minute": timedelta(minutes=1), "hour": timedelta(hours=1), "day": timedelta(days=1)}


def _server(cfg: Config, url: str) -> ReplicationServer:
    server = ReplicationServer(url)
    server.set_request_parameter("headers", {"User-Agent": cfg.user_agent})
    server.set_request_parameter("timeout", 60)  # never hang on a stalled mirror
    return server


def pick_granularity(lag: timedelta) -> str:
    # Regional minutely diffs are small; planet hour/day files catch up long
    # outages in a few large steps.
    if lag > timedelta(days=2):
        return "day"
    if lag > timedelta(hours=6):
        return "hour"
    return "minute"


def replicate_once(cfg: Config, conn: psycopg.Connection) -> dict:
    """Apply one batch of diffs. Returns a small status dict."""
    state = db.get_state(conn, "osm")
    conn.commit()
    if not state:
        raise RuntimeError("OSM not bootstrapped")
    ts = datetime.fromisoformat(state["timestamp"])
    now = datetime.now(timezone.utc)
    lag = now - ts
    gran = pick_granularity(lag)
    url = cfg.osm_minute_url if gran == "minute" else f"{cfg.osm_replication_base}/{gran}/"
    server = _server(cfg, url)

    if state.get("granularity") == gran and state.get("sequence") is not None:
        start = int(state["sequence"]) + 1
    else:
        # Switching granularity: step back one period so nothing is skipped.
        # Re-applying already seen changes is harmless (version-guarded).
        start = server.timestamp_to_sequence(ts - GRANULARITY_PERIOD[gran])
        if start is None:
            raise RuntimeError(f"cannot map {ts} to a {gran} sequence")
        log.info("replication: switching to %s diffs from sequence %d (lag %s)", gran, start, lag)

    latest = server.get_state_info()
    source = "region" if gran == "minute" else "planet"
    if gran == "minute" and cfg.osm_mirror_max_lag_min > 0:
        # The regional mirror publishes in bursts and can fall far behind the
        # planet. Its sequence numbers are the planet's, so when it lags we can
        # continue from the planet minutely diffs and switch back later.
        mirror_lag = now - latest.timestamp if latest is not None else None
        if mirror_lag is None or mirror_lag > timedelta(minutes=cfg.osm_mirror_max_lag_min):
            planet = _server(cfg, f"{cfg.osm_replication_base}/minute/")
            planet_latest = planet.get_state_info()
            if planet_latest is not None and (latest is None or planet_latest.sequence > latest.sequence):
                if state.get("source") != "planet":
                    log.info("regional mirror is %s behind, using planet minutely diffs",
                             str(mirror_lag).split(".")[0] if mirror_lag else "unreachable and")
                server, latest, source = planet, planet_latest, "planet"
    if latest is None:
        raise RuntimeError("replication server unreachable")
    if start > latest.sequence:
        return {"granularity": gran, "applied": 0, "lag_s": lag.total_seconds()}

    known = {(t, i) for t, i in conn.execute("SELECT osm_type, osm_id FROM osm_station")}
    way_nodes = {r[0] for r in conn.execute("SELECT DISTINCT unnest(nodes) FROM osm_station WHERE nodes IS NOT NULL")}
    conn.commit()

    collector = DiffCollector(known, way_nodes, cfg.region_bbox_tuple)
    end_seq = server.apply_diffs(collector, start, max_size=cfg.osm_max_batch_mb * 1024)
    if end_seq is None:
        raise RuntimeError(f"no diffs applied from sequence {start}")
    collector.finish()

    # Ways whose nodes moved: refresh their geometry too.
    if collector.moved_nodes:
        rows = conn.execute("SELECT osm_id, version FROM osm_station WHERE osm_type = 'w' AND nodes && %s::bigint[]",
                            (list(collector.moved_nodes),)).fetchall()
        conn.commit()
        for wid, ver in rows:
            collector.fetch.setdefault(("w", wid), ver)

    upserts = list(collector.upserts)
    deletes = list(collector.deletes)
    if collector.fetch:
        with net.client(cfg.user_agent, timeout=60) as http:
            for (t, i), ver in collector.fetch.items():
                obj = fetch_full(http, cfg, t, i)
                if obj == "gone":
                    deletes.append((t, i, 2**31 - 1))
                elif obj is not None:
                    upserts.append(obj)
                time.sleep(0.2)  # be gentle with the OSM API

    info = server.get_state_info(end_seq)
    new_ts = info.timestamp if info else ts
    with conn.transaction():
        changed = write_objects(conn, cfg, upserts, deletes)
        db.set_state(conn, "osm", {**state, "timestamp": new_ts.isoformat(), "granularity": gran, "sequence": end_seq,
                                        "source": source})
        if changed:
            db.mark_dirty(conn, f"osm-{gran}")
    conn.commit()
    log.info("replication %s (%s) %d..%d: +%d -%d changes=%d, data up to %s", gran, source, start, end_seq,
             len(upserts), len(deletes), changed, new_ts.isoformat())
    return {"granularity": gran, "applied": end_seq - start + 1, "changed": changed,
            "lag_s": (now - new_ts).total_seconds(), "caught_up": end_seq >= latest.sequence}
