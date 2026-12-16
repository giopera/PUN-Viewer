"""Match PUN stations to OSM charging stations.

Match types
-----------
ref        OSM object carries the PUN reference (ref:PUN / ref:pun / pun:ref).
exact      within NEAR_RADIUS_M and operator or sockets agree.
near       within NEAR_RADIUS_M, attributes not comparable (OSM lacks them).
conflict   within NEAR_RADIUS_M, but operator and/or sockets disagree.
probable   between NEAR_RADIUS_M and MATCH_RADIUS_M, attributes agree.
ambiguous  two OSM candidates score almost the same; best one assigned.
shared     close to an OSM object already matched to another PUN station of a
           compatible operator: OSM maps several PUN locations as one feature.
pun_only   no suitable OSM object: missing from OSM.
osm_only   OSM object with no PUN station assigned.
"""

from __future__ import annotations

import logging
import re
import time
import unicodedata
from dataclasses import dataclass
from datetime import datetime, timezone

import psycopg

from . import db
from .config import Config

log = logging.getLogger(__name__)

REF_KEYS = ("ref:PUN", "ref:pun", "pun:ref", "ref:IT:PUN")

# Legal-form noise in operator names.
_LEGAL = re.compile(r"\b(s\.?\s?p\.?\s?a|s\.?\s?r\.?\s?l\.?\s?s?|s\.?\s?a\.?\s?s|s\.?\s?n\.?\s?c|gmbh|ag|ltd|limited|"
                    r"inc|spa|srl|srls|sa|bv|nv|societa|società|unipersonale|a socio unico|italia|italy|vendita|"
                    r"group|holding|s\.?c\.?a\.?r\.?l)\b")

# Aliases between the legal names in PUN and the names mappers use in OSM.
ALIASES = {
    "enelx": ["enel x", "enel x way", "enelxway", "enel", "enx", "enel x way italia", "enel x mobility"],
    "becharge": ["be charge", "bec", "becharge", "plenitude", "eni plenitude", "plenitude on the road", "eniplenitude", "eni"],
    "a2a": ["a2a", "a2a e mobility", "a2a energia", "a2a emobility"],
    "repower": ["repower"],
    "ewiva": ["ewiva", "evviva"],
    "neogy": ["neogy"],
    "duferco": ["duferco", "duferco mobility", "duferco energia", "d mobility"],
    "free to x": ["free to x", "freetox", "free to x autostrade"],
    "ionity": ["ionity"],
    "tesla": ["tesla", "tesla supercharger", "tesla motors"],
    "atlante": ["atlante"],
    "a22": ["a22", "autostrada del brennero"],
    "electra": ["electra"],
    "hera": ["hera", "hera comm", "heracomm"],
    "iren": ["iren", "iren mercato"],
    "edison": ["edison", "edison energia"],
    "go electric": ["go electric", "go electric stations"],
    "evway": ["evway", "ev way", "route220"],
    "alperia": ["alperia", "neogy"],
    "estra": ["estra", "estra energie"],
    "porsche": ["porsche", "porsche sales marketplace"],
}
_ALIAS_INDEX = {alias: canon for canon, names in ALIASES.items() for alias in names}

SOCKET_KEYS = ("type2", "type2_combo", "type2_cable", "chademo", "type3a", "type3c", "schuko", "type1", "type1_combo",
               "tesla_supercharger", "tesla_standard", "cee_blue", "type_l")
SOCKET_ALIASES = {"type2_cable": "type2", "tesla_supercharger": "type2_combo", "tesla_standard": "type2"}
COMPARE_KEYS = ("operator", "capacity", "charging_station:output", "opening_hours", "authentication:nfc",
                "authentication:app")


def norm_name(value: str | None) -> str | None:
    if not value:
        return None
    s = unicodedata.normalize("NFKD", value).encode("ascii", "ignore").decode().lower()
    s = s.replace("&", " ").replace(".", " ").replace("-", " ").replace("_", " ")
    s = _LEGAL.sub(" ", s)
    s = re.sub(r"[^a-z0-9 ]", " ", s)
    s = re.sub(r"\s+", " ", s).strip()
    return s or None


def canon_operator(value: str | None) -> str | None:
    s = norm_name(value)
    if not s:
        return None
    if s in _ALIAS_INDEX:
        return _ALIAS_INDEX[s]
    for alias, canon in sorted(_ALIAS_INDEX.items(), key=lambda kv: -len(kv[0])):
        if len(alias) >= 4 and (s.startswith(alias + " ") or s == alias):
            return canon
    return s


def operator_similarity(pun: dict, osm: dict) -> float | None:
    """1.0 same operator, 0.0 clearly different, None when OSM has nothing to compare."""
    p = canon_operator(pun.get("operator"))
    names = [osm.get(k) for k in ("operator", "brand", "network", "name", "owner")]
    names = [n for v in names if v for n in v.split(";")]
    if not p or not names:
        return None
    best = 0.0
    pt = set(p.split())
    for raw in names:
        o = canon_operator(raw)
        if not o:
            continue
        if o == p:
            return 1.0
        ot = set(o.split())
        if pt and ot:
            best = max(best, len(pt & ot) / len(pt | ot))
    return best


def sockets(tags: dict) -> set[str]:
    out = set()
    for k, v in tags.items():
        if not k.startswith("socket:"):
            continue
        parts = k.split(":")
        if len(parts) != 2 or v in ("no", "0"):
            continue
        name = SOCKET_ALIASES.get(parts[1], parts[1])
        out.add(name)
    return out


def socket_overlap(pun: dict, osm: dict) -> float | None:
    a, b = sockets(pun), sockets(osm)
    if not a or not b:
        return None
    return len(a & b) / len(a | b)


def _num(v: str | None) -> float | None:
    if not v:
        return None
    m = re.search(r"[\d.,]+", v)
    if not m:
        return None
    try:
        x = float(m.group(0).replace(",", "."))
    except ValueError:
        return None
    if "w" in v.lower() and "kw" not in v.lower():
        x /= 1000  # plain watts
    return x


def tag_diff(pun: dict, osm: dict) -> dict:
    """Keys where OSM is missing or disagrees with PUN: {key: [pun, osm]}."""
    diff = {}
    keys = set(COMPARE_KEYS) | {k for k in pun if k.startswith("socket:")}
    for k in sorted(keys):
        pv, ov = pun.get(k), osm.get(k)
        if pv is None:
            continue
        if ov is None:
            diff[k] = [pv, None]
            continue
        if k == "operator":
            if operator_similarity(pun, {"operator": ov}) != 1.0:
                diff[k] = [pv, ov]
        elif k.endswith("output"):
            a, b = _num(pv), _num(ov)
            if a is None or b is None or abs(a - b) > 0.6:
                diff[k] = [pv, ov]
        elif pv.strip().lower() != ov.strip().lower():
            diff[k] = [pv, ov]
    return diff


@dataclass
class Cand:
    pun: str
    osm: tuple[str, int]
    dist: float
    op: float | None
    sock: float | None
    ref: bool
    score: float


def score_pair(dist: float, op: float | None, sock: float | None, ref: bool, kind: str, radius: float) -> float:
    if ref:
        return 2.0
    s = 0.6 * max(0.0, 1 - dist / radius)
    s += 0.25 * (0.5 if op is None else op)
    s += 0.15 * (0.5 if sock is None else sock)
    if kind == "charge_point":
        s -= 0.1  # prefer the station feature over its individual charge points
    return round(s, 4)


def classify(c: Cand, near: float, ambiguous: bool) -> str | None:
    if c.ref:
        return "ref"
    # The operator is the strongest signal. Sockets only decide when OSM has
    # no operator: socket tagging on OSM is often incomplete, so a socket
    # mismatch with a matching operator is reported as a tag diff, not a conflict.
    if c.op is not None:
        agree, disagree = c.op >= 0.5, c.op < 0.3
    else:
        agree = c.sock is not None and c.sock > 0
        disagree = c.sock is not None and c.sock == 0
    if c.dist <= near:
        if ambiguous:
            return "ambiguous"
        if disagree:
            return "conflict"
        return "exact" if agree else "near"
    if agree and not disagree:
        return "ambiguous" if ambiguous else "probable"
    return None


def run(cfg: Config, conn: psycopg.Connection) -> dict:
    t0 = time.time()
    dirty = db.get_state(conn, "conflation.dirty") or {}
    pun = {r[0]: (r[1], r[2], r[3]) for r in conn.execute(
        "SELECT ref, ST_X(geom), ST_Y(geom), tags FROM pun_station")}
    osm = {(r[0], r[1]): (r[2], r[3], r[4], r[5], r[6]) for r in conn.execute(
        "SELECT osm_type, osm_id, version, kind, ST_X(geom), ST_Y(geom), tags FROM osm_station")}
    deg = cfg.match_radius_m / 111_320 * 1.6  # bbox prefilter, generous for longitude at 47°N
    pairs = conn.execute("""
        SELECT p.ref, o.osm_type, o.osm_id, ST_Distance(p.geom::geography, o.geom::geography) AS d
        FROM pun_station p JOIN osm_station o ON o.geom && ST_Expand(p.geom, %s)
        WHERE ST_DWithin(p.geom::geography, o.geom::geography, %s)
    """, (deg, cfg.match_radius_m)).fetchall()
    conn.commit()

    by_pun: dict[str, list[Cand]] = {}
    for ref, ot, oid, d in pairs:
        ptags = pun[ref][2]
        _, kind, _, _, otags = osm[(ot, oid)]
        is_ref = any(otags.get(k) == ref for k in REF_KEYS)
        op = operator_similarity(ptags, otags)
        so = socket_overlap(ptags, otags)
        c = Cand(ref, (ot, oid), float(d), op, so, is_ref, score_pair(float(d), op, so, is_ref, kind, cfg.match_radius_m))
        by_pun.setdefault(ref, []).append(c)

    # Greedy one-to-one assignment, best score first.
    allc = sorted((c for cs in by_pun.values() for c in cs), key=lambda c: (-c.score, c.dist))
    used_pun: set[str] = set()
    used_osm: set[tuple[str, int]] = set()
    rows = []
    for c in allc:
        if c.pun in used_pun or c.osm in used_osm:
            continue
        others = [o for o in by_pun[c.pun] if o is not c and o.osm not in used_osm]
        amb = not c.ref and any(abs(o.score - c.score) < 0.02 and o.dist <= cfg.near_radius_m
                                and osm[o.osm][1] == osm[c.osm][1] for o in others)
        mtype = classify(c, cfg.near_radius_m, amb)
        if mtype is None:
            continue
        used_pun.add(c.pun)
        used_osm.add(c.osm)
        rows.append((mtype, c, others if amb else []))

    gen = int((db.get_state(conn, "conflation") or {}).get("generation", 0)) + 1
    out = []
    counts: dict[str, int] = {}

    def add(row):
        out.append(row)
        counts[row[1]] = counts.get(row[1], 0) + 1

    for mtype, c, others in rows:
        plon, plat, ptags = pun[c.pun]
        ver, kind, olon, olat, otags = osm[c.osm]
        cands = [{"osm_type": o.osm[0], "osm_id": o.osm[1], "distance_m": round(o.dist, 1), "score": o.score}
                 for o in sorted(others, key=lambda o: -o.score)[:5]] or None
        add((f"pun:{c.pun}", mtype, plon, plat, c.pun, plon, plat, ptags, c.osm[0], c.osm[1], ver, olon, olat, otags,
             round(c.dist, 1), c.score, tag_diff(ptags, otags), cands))
    # PUN stations sharing an already matched OSM object.
    shared: dict[str, Cand] = {}
    for ref, cs in by_pun.items():
        if ref in used_pun:
            continue
        for c in sorted(cs, key=lambda c: c.dist):
            if c.osm in used_osm and c.dist <= cfg.near_radius_m and not (c.op is not None and c.op < 0.3):
                shared[ref] = c
                break
    for ref, c in shared.items():
        plon, plat, ptags = pun[ref]
        ver, kind, olon, olat, otags = osm[c.osm]
        add((f"pun:{ref}", "shared", plon, plat, ref, plon, plat, ptags, c.osm[0], c.osm[1], ver, olon, olat, otags,
             round(c.dist, 1), c.score, tag_diff(ptags, otags), None))
        used_pun.add(ref)
    for ref, (plon, plat, ptags) in pun.items():
        if ref in used_pun:
            continue
        # Nearest (unassigned or not) OSM object as a hint for mappers.
        near = sorted(by_pun.get(ref, []), key=lambda c: c.dist)[:3]
        cands = [{"osm_type": o.osm[0], "osm_id": o.osm[1], "distance_m": round(o.dist, 1), "score": o.score,
                  "taken": o.osm in used_osm} for o in near] or None
        add((f"pun:{ref}", "pun_only", plon, plat, ref, plon, plat, ptags, None, None, None, None, None, None,
             None, None, None, cands))
    for key, (ver, kind, olon, olat, otags) in osm.items():
        if key in used_osm:
            continue
        add((f"osm:{key[0]}{key[1]}", "osm_only", olon, olat, None, None, None, None, key[0], key[1], ver, olon, olat,
             otags, None, None, None, None))

    with conn.transaction():
        conn.execute("DELETE FROM result")
        with conn.cursor().copy("""COPY result (id, match_type, geom, pun_ref, pun_geom, pun_tags, osm_type, osm_id,
                                   osm_version, osm_geom, osm_tags, distance_m, score, diff, candidates, generation)
                                   FROM STDIN""") as cp:
            for (rid, mtype, lon, lat, pref, plon, plat, ptags, ot, oid, ver, olon, olat, otags, dist, score, diff,
                 cands) in out:
                cp.write_row((rid, mtype, f"SRID=4326;POINT({lon} {lat})", pref,
                              f"SRID=4326;POINT({plon} {plat})" if plon is not None else None,
                              db.dumps(ptags) if ptags is not None else None, ot, oid, ver,
                              f"SRID=4326;POINT({olon} {olat})" if olon is not None else None,
                              db.dumps(otags) if otags is not None else None, dist, score,
                              db.dumps(diff) if diff is not None else None,
                              db.dumps(cands) if cands is not None else None, gen))
        stats = {"generation": gen, "built_at": datetime.now(timezone.utc).isoformat(), "counts": counts,
                 "pun_total": len(pun), "osm_total": len(osm), "duration_s": round(time.time() - t0, 1)}
        db.set_state(conn, "conflation", stats)
        # Only clear the flag if nothing changed since we read the inputs.
        conn.execute("DELETE FROM kv_state WHERE key = 'conflation.dirty' AND (value->>'at')::float8 <= %s",
                     (float(dirty.get("at", 0)),))
    conn.commit()
    log.info("conflation generation %d: %s (%.1fs)", gen, counts, time.time() - t0)
    return stats
