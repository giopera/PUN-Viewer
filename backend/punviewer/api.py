"""Read-only HTTP API serving the conflation result."""

from __future__ import annotations

import hashlib
import json
import logging
from contextlib import asynccontextmanager
from typing import Annotated

from fastapi import FastAPI, HTTPException, Query, Request, Response
from fastapi.middleware.cors import CORSMiddleware
from fastapi.middleware.gzip import GZipMiddleware
from fastapi.responses import FileResponse
import psycopg
from fastapi.responses import JSONResponse
from psycopg_pool import AsyncConnectionPool, PoolTimeout

from . import __version__, db
from .config import load

log = logging.getLogger(__name__)
cfg = load()

MATCH_TYPES = ("ref", "near", "probable", "shared", "pun_only", "osm_only")
TAG_STATUSES = ("ok", "missing", "conflict")
SUMMARY_KEYS = ("operator", "charging_station:output", "capacity", "name", "network", "brand")


@asynccontextmanager
async def lifespan(app: FastAPI):
    # Create/upgrade the schema synchronously before serving (waits for the DB).
    conn = db.connect(cfg.database_url, retries=10**6)
    db.migrate(conn)
    conn.close()
    # check_connection drops connections broken by a database restart.
    pool = AsyncConnectionPool(cfg.database_url, min_size=1, max_size=10, open=False,
                               kwargs={"autocommit": True, "connect_timeout": 5}, timeout=5,
                               check=AsyncConnectionPool.check_connection, reconnect_timeout=0)
    await pool.open()
    app.state.pool = pool
    yield
    await pool.close()


app = FastAPI(title="PUN Viewer API", version=__version__, lifespan=lifespan,
              description="PUN (Piattaforma Unica Nazionale) charging stations conflated with OpenStreetMap.")
app.add_middleware(GZipMiddleware, minimum_size=1024)
app.add_middleware(CORSMiddleware, allow_origins=[o.strip() for o in cfg.cors_origins.split(",") if o.strip()],
                   allow_methods=["GET"], allow_headers=["*"], max_age=86400)


async def _generation(request: Request) -> int:
    async with request.app.state.pool.connection() as conn:
        row = await (await conn.execute("SELECT value->>'generation' FROM kv_state WHERE key = 'conflation'")).fetchone()
    return int(row[0]) if row and row[0] else 0


def _etag(gen: int, request: Request) -> str:
    return 'W/"' + hashlib.sha1(f"{gen}|{request.url.query}|{request.url.path}".encode()).hexdigest()[:20] + '"'


def _cached(request: Request, response: Response, gen: int) -> bool:
    tag = _etag(gen, request)
    response.headers["ETag"] = tag
    response.headers["Cache-Control"] = "public, max-age=60"
    return request.headers.get("if-none-match") == tag


def _parse_bbox(bbox: str) -> tuple[float, float, float, float]:
    try:
        a = [float(x) for x in bbox.split(",")]
        assert len(a) == 4
    except (ValueError, AssertionError):
        raise HTTPException(400, "bbox must be minLon,minLat,maxLon,maxLat")
    minx, miny, maxx, maxy = a
    if not (-180 <= minx < maxx <= 180 and -90 <= miny < maxy <= 90):
        raise HTTPException(400, "invalid bbox")
    return minx, miny, maxx, maxy


def _parse_types(types: str | None) -> list[str]:
    if not types:
        return []  # no filter: also keeps rows from an older comparison visible until it is rebuilt
    out = [t.strip() for t in types.split(",") if t.strip()]
    bad = [t for t in out if t not in MATCH_TYPES]
    if bad:
        raise HTTPException(400, f"unknown match type(s): {', '.join(bad)}")
    return out


def _summary(tags: dict | None) -> dict | None:
    if not tags:
        return None
    return {k: tags[k] for k in SUMMARY_KEYS if k in tags}


@app.exception_handler(PoolTimeout)
@app.exception_handler(psycopg.OperationalError)
async def db_unavailable(request: Request, exc: Exception):
    return JSONResponse({"detail": "database temporarily unavailable"}, status_code=503,
                        headers={"Retry-After": "30"})


@app.get("/", include_in_schema=False)
async def root():
    return {"name": "PUN Viewer API", "version": __version__, "docs": "/docs",
            "endpoints": ["/v1/stations", "/v1/stations/{id}", "/v1/stats", "/v1/status", "/v1/dumps/latest.osm.pbf"]}


@app.get("/v1/stations")
async def stations(
    request: Request,
    response: Response,
    bbox: Annotated[str, Query(description="minLon,minLat,maxLon,maxLat (WGS84)")],
    types: Annotated[str | None, Query(description="comma-separated match types")] = None,
    tags: Annotated[str | None, Query(description="comma-separated tag statuses: ok, missing, conflict")] = None,
    ambiguous: Annotated[bool | None, Query(description="only ambiguous (true) or non-ambiguous (false)")] = None,
    operator: Annotated[str | None, Query(description="case-insensitive substring of the PUN or OSM operator")] = None,
    limit: Annotated[int, Query(ge=1, le=20000)] = 4000,
    cluster: Annotated[bool, Query(description="return clusters when more than `limit` features match")] = True,
    grid: Annotated[int, Query(ge=1, le=256, description="clusters: number of grid cells across the bbox")] = 48,
):
    """Stations in a bounding box, as GeoJSON. Uses the GiST index on the display point."""
    minx, miny, maxx, maxy = _parse_bbox(bbox)
    mtypes = _parse_types(types)
    limit = min(limit, cfg.api_max_features)
    gen = await _generation(request)
    if _cached(request, response, gen):
        return Response(status_code=304, headers=dict(response.headers))

    where = "geom && ST_MakeEnvelope(%s, %s, %s, %s, 4326)"
    params: list = [minx, miny, maxx, maxy]
    if mtypes:
        where += " AND match_type = ANY(%s)"
        params.append(mtypes)
    if tags:
        statuses = [t.strip() for t in tags.split(",") if t.strip()]
        if any(t not in TAG_STATUSES for t in statuses):
            raise HTTPException(400, f"tags must be among {', '.join(TAG_STATUSES)}")
        where += " AND tag_status = ANY(%s)"
        params.append(statuses)
    if ambiguous is not None:
        where += " AND ambiguous = %s"
        params.append(ambiguous)
    if operator:
        where += " AND (pun_tags->>'operator' ILIKE %s OR osm_tags->>'operator' ILIKE %s)"
        params += [f"%{operator}%", f"%{operator}%"]

    async with request.app.state.pool.connection() as conn:
        cur = await conn.execute(f"""
            SELECT id, match_type, ST_X(geom), ST_Y(geom), pun_ref, ST_X(pun_geom), ST_Y(pun_geom), pun_tags,
                   osm_type, osm_id, ST_X(osm_geom), ST_Y(osm_geom), osm_tags, distance_m, score,
                   (SELECT count(*) FROM jsonb_object_keys(COALESCE(diff, '{{}}'::jsonb))), tag_status, ambiguous,
                   CASE WHEN ambiguous THEN candidates END
            FROM result WHERE {where} LIMIT %s""", params + [limit + 1])
        rows = await cur.fetchall()
        if len(rows) > limit and cluster:
            # Too many points for the client: aggregate on a grid (`grid` cells across the bbox).
            # Cells are anchored at 0,0, so adjacent tiles requested separately line up.
            cell = max((maxx - minx), (maxy - miny)) / grid
            cur = await conn.execute(f"""
                SELECT ST_X(c), ST_Y(c), n, counts FROM (
                    SELECT ST_Centroid(ST_Collect(geom)) AS c, sum(k)::int AS n,
                           jsonb_object_agg(combo, k) AS counts
                    FROM (SELECT ST_SnapToGrid(geom, %s) AS cellg,
                                 match_type || '|' || COALESCE(tag_status, '') || '|' || (CASE WHEN ambiguous THEN 1 ELSE 0 END) AS combo,
                                 count(*) AS k, ST_Collect(geom) AS geom
                          FROM result WHERE {where} GROUP BY 1, 2) s
                    GROUP BY cellg) t""", [cell] + params)
            clusters = await cur.fetchall()
            return {"type": "FeatureCollection", "clustered": True, "generation": gen,
                    "total": sum(r[2] for r in clusters),
                    "features": [{"type": "Feature", "geometry": {"type": "Point", "coordinates": [r[0], r[1]]},
                                  "properties": {"cluster": True, "count": r[2], "counts": r[3]}} for r in clusters]}

    feats = []
    for (rid, mtype, x, y, pref, px, py, ptags, ot, oid, ox, oy, otags, dist, score, ndiff, tstatus, amb,
         cands) in rows[:limit]:
        feats.append({
            "type": "Feature",
            "id": rid,
            "geometry": {"type": "Point", "coordinates": [x, y]},
            "properties": {
                "id": rid, "match_type": mtype, "tag_status": tstatus, "ambiguous": amb,
                "distance_m": dist, "score": score, "diff_count": ndiff,
                "candidates": [{k: c[k] for k in ("osm_type", "osm_id", "lon", "lat", "distance_m") if k in c}
                               for c in cands if "lon" in c] if cands else None,
                "pun": {"ref": pref, "lon": px, "lat": py, **(_summary(ptags) or {})} if pref else None,
                "osm": {"type": ot, "id": oid, "lon": ox, "lat": oy, **(_summary(otags) or {})} if ot else None,
            },
        })
    return {"type": "FeatureCollection", "clustered": False, "generation": gen, "truncated": len(rows) > limit,
            "total": len(feats), "features": feats}


@app.get("/v1/stations/{station_id}")
async def station(request: Request, response: Response, station_id: str):
    """Full record: PUN and OSM tags, distance, tag differences, other candidates."""
    gen = await _generation(request)
    if _cached(request, response, gen):
        return Response(status_code=304, headers=dict(response.headers))
    async with request.app.state.pool.connection() as conn:
        cur = await conn.execute("""
            SELECT r.id, r.match_type, ST_X(r.geom), ST_Y(r.geom), r.pun_ref, ST_X(r.pun_geom), ST_Y(r.pun_geom),
                   r.pun_tags, r.osm_type, r.osm_id, r.osm_version, ST_X(r.osm_geom), ST_Y(r.osm_geom), r.osm_tags,
                   r.distance_m, r.score, r.diff, r.candidates, p.first_seen, p.last_seen, p.atp_run,
                   r.tag_status, r.ambiguous
            FROM result r LEFT JOIN pun_station p ON p.ref = r.pun_ref WHERE r.id = %s""", (station_id,))
        r = await cur.fetchone()
    if not r:
        raise HTTPException(404, "not found")
    return {
        "type": "Feature", "id": r[0], "geometry": {"type": "Point", "coordinates": [r[2], r[3]]},
        "properties": {
            "id": r[0], "match_type": r[1], "tag_status": r[21], "ambiguous": r[22], "distance_m": r[14], "score": r[15], "diff": r[16], "candidates": r[17],
            "pun": {"ref": r[4], "lon": r[5], "lat": r[6], "tags": r[7], "first_seen": r[18], "last_seen": r[19],
                    "atp_run": r[20]} if r[4] else None,
            "osm": {"type": r[8], "id": r[9], "version": r[10], "lon": r[11], "lat": r[12], "tags": r[13],
                    "url": f"https://www.openstreetmap.org/{ {'n': 'node', 'w': 'way', 'r': 'relation'}[r[8]] }/{r[9]}".replace(" ", "")}
            if r[8] else None,
        },
    }


@app.get("/v1/stats")
async def stats(request: Request, response: Response,
                by: Annotated[str, Query(pattern="^(match_type|region|operator)$")] = "match_type"):
    """Counts per match type, or match type x region / operator."""
    gen = await _generation(request)
    if _cached(request, response, gen):
        return Response(status_code=304, headers=dict(response.headers))
    async with request.app.state.pool.connection() as conn:
        if by == "match_type":
            counts = {k: v for k, v in await (await conn.execute(
                "SELECT match_type, count(*) FROM result GROUP BY 1 ORDER BY 2 DESC")).fetchall()}
            tag_counts = {k: v for k, v in await (await conn.execute(
                "SELECT tag_status, count(*) FROM result WHERE tag_status IS NOT NULL GROUP BY 1")).fetchall()}
            amb = (await (await conn.execute("SELECT count(*) FROM result WHERE ambiguous")).fetchone())[0]
            return {"generation": gen, "by": by, "counts": counts, "tag_counts": tag_counts, "ambiguous": amb}
        key = "pun_tags->>'addr:state'" if by == "region" else "pun_tags->>'operator'"
        cur = await conn.execute(f"""SELECT k, jsonb_object_agg(match_type, n), sum(n)::int FROM
                                     (SELECT {key} AS k, match_type, count(*) n FROM result WHERE pun_ref IS NOT NULL
                                      GROUP BY 1, 2) s GROUP BY 1 ORDER BY 3 DESC LIMIT 200""")
        return {"generation": gen, "by": by,
                "rows": [{"key": k, "total": t, "counts": c} for k, c, t in await cur.fetchall()]}


@app.get("/v1/status")
async def status(request: Request):
    """Data freshness and pipeline health."""
    async with request.app.state.pool.connection() as conn:
        cur = await conn.execute("SELECT key, value, updated_at FROM kv_state")
        kv = {k: (v, u) for k, v, u in await cur.fetchall()}
    def val(k):
        return kv[k][0] if k in kv else None
    osm = val("osm") or {}
    errors = {k[6:]: v for k, (v, _) in kv.items() if k.startswith("error.")}
    warnings = [v for k, (v, _) in kv.items() if k.endswith(".warning")]
    return {
        "version": __version__,
        "ok": not errors and val("conflation") is not None and osm.get("feed_status") == "ready",
        "pun": val("atp"),
        "osm": {"data_timestamp": osm.get("timestamp"), "granularity": osm.get("granularity"),
                "sequence": osm.get("sequence"), "bootstrap_at": osm.get("bootstrap_at"),
                "feed": osm.get("feed"), "feed_status": osm.get("feed_status")},
        "conflation": val("conflation"),
        "pending_rebuild": val("conflation.dirty") is not None,
        # OSM data the comparison reflects: everything replicated so far, unless a
        # relevant change is still waiting for the next rebuild.
        "current_as_of": ((val("conflation") or {}).get("osm_timestamp") if val("conflation.dirty") is not None
                          else (val("osm") or {}).get("timestamp")),
        "updater_heartbeat": val("updater.heartbeat"),
        "errors": errors,
        "warnings": warnings,
    }


@app.get("/v1/dumps/latest.osm.pbf")
async def latest_dump():
    """Latest conflation snapshot as an OSM PBF (nodes tagged pun:*, osm:*, match:*)."""
    path = cfg.data_dir / "exports" / "latest.osm.pbf"
    if not path.exists():
        raise HTTPException(404, "no export yet")
    real = path.resolve()
    return FileResponse(real, media_type="application/vnd.openstreetmap.data+pbf", filename=real.name)


@app.get("/healthz", include_in_schema=False)
async def healthz(request: Request):
    async with request.app.state.pool.connection() as conn:
        await conn.execute("SELECT 1")
    return {"ok": True}
