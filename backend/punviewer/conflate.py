"""Match PUN stations to OSM charging stations.

Every result has two independent classifications plus a flag.

Match type (how the PUN station was found on OSM)
-------------------------------------------------
ref        the OSM object carries the PUN reference (ref:PUN / ref:pun / pun:ref).
near       an OSM object within NEAR_RADIUS_M (50 m).
probable   between NEAR_RADIUS_M and MATCH_RADIUS_M, and operator or sockets agree.
shared     close to an OSM object already matched to another PUN station of a
           compatible operator: OSM maps several PUN locations as one feature.
pun_only   no suitable OSM object: missing from OSM.
osm_only   OSM object with no PUN station assigned.

Tag status (matched stations only)
----------------------------------
ok         every PUN tag is on OSM with the same (or an equivalent) value.
missing    no conflicts, but some PUN tags are absent on OSM.
conflict   at least one tag is present on both sides with different values
           (operator, capacity, sockets, power, authentication, hours...).

ambiguous  flag: another OSM object is an almost equally good candidate.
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
EVSE_KEY = "ref:EU:EVSE"  # EU EVSE ids (IT*PLN*EE000470*1;...), one per charging point


def evse_ids(value) -> set[str]:
    """Normalised EVSE ids of a ref:EU:EVSE value (the '*' separators are optional)."""
    if not value:
        return set()
    return {v.strip().upper().replace("*", "").replace("-", "") for v in str(value).split(";") if v.strip()}


def evse_cores(value) -> set[str]:
    """Charge point part of each id, without country, operator and EVSE suffix.

    OSM often holds the station id rather than the EVSE ids, written with other
    separators or an older operator code: IT-BEC-EE005658 and IT*PLN*EE005658*1
    both give E005658 (the 'E' that marks an EVSE id is dropped).
    """
    out = set()
    for v in str(value or "").split(";"):
        parts = [p for p in re.split(r"[*\-\s]+", v.strip().upper()) if p]
        if not parts:
            continue
        core = parts[2] if len(parts) >= 3 and len(parts[0]) == 2 and parts[0].isalpha() else parts[0]
        if len(parts) == 2 and len(parts[0]) == 2 and parts[0].isalpha():
            core = parts[1]
        out.add(core[1:] if core.startswith("E") and len(core) > 1 else core)
    return out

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
    low = v.lower()
    if ("w" in low and "kw" not in low) or ("w" not in low and x > 1000):
        x /= 1000  # plain watts ("22000 W" or a bare "22144")
    return x


_META = ("ref", "amenity", "name")


def _norm_hours(v: str) -> str:
    s = re.sub(r"\s+", " ", v.strip().lower())
    return "24/7" if s in ("24/7", "mo-su 00:00-24:00", "mo-su 00:00-23:59", "00:00-24:00") else s


def compare_value(key: str, pv: str, ov: str) -> str:
    """'same', 'equiv' (same meaning, written differently), 'fewer' (PUN count lower) or 'conflict'."""
    if pv.strip() == ov.strip():
        return "same"
    if key == "operator":
        sim = operator_similarity({"operator": pv}, {"operator": ov})
        return "conflict" if sim is not None and sim < 0.3 else "equiv"
    if key.endswith("output"):
        a, b = _num(pv), _num(ov)
        if a is not None and b is not None:
            # Nominal vs measured power differ slightly (22 vs 22.1 / 20.4 kW).
            return "equiv" if abs(a - b) <= max(0.6, 0.1 * max(a, b)) else "conflict"
    if key == "opening_hours":
        return "equiv" if _norm_hours(pv) == _norm_hours(ov) else "conflict"
    if key == EVSE_KEY:
        a, b = evse_ids(pv), evse_ids(ov)
        if a == b:
            return "equiv"
        # OSM may list only some charging points, or the station id instead of
        # the EVSE ids: compatible as long as they name the same charge point.
        return "equiv" if a & b or evse_cores(pv) & evse_cores(ov) else "conflict"
    if key == "capacity" or (key.startswith("socket:") and key.count(":") == 1):
        a, b = _num(pv), _num(ov)
        if a is not None and b is not None:
            if a == b:
                return "equiv"
            # PUN may not list every charging point of a site (and the old ATP
            # export split locations, undercounting them), so a lower PUN count
            # is not evidence against OSM; only a higher one is a real conflict.
            return "fewer" if a < b else "conflict"
    return "equiv" if pv.strip().lower() == ov.strip().lower() else "conflict"


def tag_check(pun: dict, osm: dict) -> tuple[str, dict]:
    """Compare the PUN tags with the OSM tags.

    Returns (status, diff) where diff maps each key that is not identical to
    [pun_value, osm_value, state] with state 'missing', 'equiv', 'fewer' or 'conflict'.
    """
    diff: dict[str, list] = {}
    for k, pv in sorted(pun.items()):
        if k in _META or k.startswith("addr:") or k.startswith("@") or pv in (None, ""):
            continue
        ov = osm.get(k)
        if ov is None:
            diff[k] = [pv, None, "missing"]
            continue
        state = compare_value(k, str(pv), str(ov))
        if state != "same":
            diff[k] = [pv, ov, state]
    states = {d[2] for d in diff.values()}
    status = "conflict" if "conflict" in states else "missing" if "missing" in states else "ok"
    return status, diff


def combine_tags(tag_sets: list[dict]) -> dict:
    """Merge the tags of several PUN entries describing one site."""
    out = dict(tag_sets[0])
    for k in {k for t in tag_sets for k in t}:
        vals = [t[k] for t in tag_sets if k in t]
        if k == EVSE_KEY:
            out[k] = ";".join(sorted({v.strip() for t in vals for v in str(t).split(";") if v.strip()}))
        elif k == "capacity" or (k.startswith("socket:") and k.count(":") == 1):
            nums = [_num(v) for v in vals]
            if all(n is not None for n in nums):
                out[k] = str(int(sum(nums)))
        elif k.endswith("output"):
            nums = [n for n in (_num(v) for v in vals) if n is not None]
            if nums:
                m = max(nums)
                out[k] = f"{int(m) if m.is_integer() else m} kW"
        else:
            out.setdefault(k, vals[0])
    return out


def tag_diff(pun: dict, osm: dict) -> dict:
    """Keys where OSM is missing or disagrees with PUN: {key: [pun, osm]} (legacy helper)."""
    return {k: v[:2] for k, v in tag_check(pun, osm)[1].items() if v[2] != "equiv"}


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


# Bump when the meaning of the result table changes: the updater then rebuilds
# the comparison on start-up instead of waiting for an OSM or PUN change.
MODEL_VERSION = 2


def classify(c: Cand, near: float) -> str | None:
    """Geometric / reference match type, or None if the candidate is not a match."""
    if c.ref:
        return "ref"
    if c.dist <= near:
        return "near"
    # Further away: only accept when the attributes agree. The operator is the
    # strongest signal; sockets decide only when OSM has no operator.
    if c.op is not None:
        agree, disagree = c.op >= 0.5, c.op < 0.3
    else:
        agree = c.sock is not None and c.sock > 0
        disagree = c.sock is not None and c.sock == 0
    return "probable" if agree and not disagree else None


def run(cfg: Config, conn: psycopg.Connection) -> dict:
    t0 = time.time()
    dirty = db.get_state(conn, "conflation.dirty") or {}
    osm_ts = (db.get_state(conn, "osm") or {}).get("timestamp")  # OSM data this run reflects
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
        is_ref = any(otags.get(k) == ref for k in REF_KEYS) or bool(
            evse_cores(ptags.get(EVSE_KEY)) & evse_cores(otags.get(EVSE_KEY)))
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
        amb = not c.ref and any(abs(o.score - c.score) < 0.02 and o.dist <= max(cfg.near_radius_m, c.dist)
                                and osm[o.osm][1] == osm[c.osm][1] for o in others)
        mtype = classify(c, cfg.near_radius_m)
        if mtype is None:
            continue
        used_pun.add(c.pun)
        used_osm.add(c.osm)
        rows.append((mtype, c, [o for o in others if abs(o.score - c.score) < 0.02] if amb else []))

    gen = int((db.get_state(conn, "conflation") or {}).get("generation", 0)) + 1
    out = []
    counts: dict[str, int] = {}
    tag_counts: dict[str, int] = {}
    n_ambiguous = 0

    def cand_json(o: Cand, **extra) -> dict:
        _, okind, olon, olat, otags = osm[o.osm]
        return {"osm_type": o.osm[0], "osm_id": o.osm[1], "lon": olon, "lat": olat, "kind": okind,
                "operator": otags.get("operator"), "distance_m": round(o.dist, 1), "score": o.score, **extra}

    def add(rid, mtype, lon, lat, pref, ptags, okey, dist, score, cands, ambiguous=False):
        nonlocal n_ambiguous
        plon = plat = ver = olon = olat = otags = None
        if pref is not None:
            plon, plat, _ = pun[pref]
        tstatus, diff = None, None
        if okey is not None:
            ver, _, olon, olat, otags = osm[okey]
            if ptags is not None:
                tstatus, diff = tag_check(combined.get(okey, ptags), otags)
                tag_counts[tstatus] = tag_counts.get(tstatus, 0) + 1
        counts[mtype] = counts.get(mtype, 0) + 1
        n_ambiguous += bool(ambiguous)
        out.append((rid, mtype, tstatus, bool(ambiguous), lon, lat, pref, plon, plat, ptags,
                    okey[0] if okey else None, okey[1] if okey else None, ver, olon, olat, otags,
                    dist, score, diff, cands))

    # PUN stations sharing an already matched OSM object.
    shared: dict[str, Cand] = {}
    for ref, cs in by_pun.items():
        if ref in used_pun:
            continue
        for c in sorted(cs, key=lambda c: c.dist):
            if c.osm in used_osm and c.dist <= cfg.near_radius_m and not (c.op is not None and c.op < 0.3):
                shared[ref] = c
                break
    # When several PUN entries share one OSM object, OSM describes the whole
    # site: compare it against the PUN entries combined (summed connectors).
    group: dict[tuple[str, int], list[str]] = {}
    for _, c, _ in rows:
        group.setdefault(c.osm, []).append(c.pun)
    for ref, c in shared.items():
        group.setdefault(c.osm, []).append(ref)
    # Only for the All The Places export, which splits PUN locations into
    # partial entries: their counts must be added up. Locations read directly
    # from PUN are complete and are compared one by one.
    split_source = (db.get_state(conn, "atp") or {}).get("source", "atp") == "atp"
    conn.commit()
    combined = {okey: combine_tags([pun[r][2] for r in refs])
                for okey, refs in group.items() if len(refs) > 1} if split_source else {}

    for mtype, c, others in rows:
        plon, plat, ptags = pun[c.pun]
        cands = [cand_json(o) for o in sorted(others, key=lambda o: -o.score)[:5]] or None
        add(f"pun:{c.pun}", mtype, plon, plat, c.pun, ptags, c.osm, round(c.dist, 1), c.score, cands,
            ambiguous=bool(others))
    for ref, c in shared.items():
        plon, plat, ptags = pun[ref]
        add(f"pun:{ref}", "shared", plon, plat, ref, ptags, c.osm, round(c.dist, 1), c.score, None)
        used_pun.add(ref)
    for ref, (plon, plat, ptags) in pun.items():
        if ref in used_pun:
            continue
        # Nearest (unassigned or not) OSM object as a hint for mappers.
        near = sorted(by_pun.get(ref, []), key=lambda c: c.dist)[:3]
        cands = [cand_json(o, taken=o.osm in used_osm) for o in near] or None
        add(f"pun:{ref}", "pun_only", plon, plat, ref, ptags, None, None, None, cands)
    for key, (ver, kind, olon, olat, otags) in osm.items():
        if key in used_osm:
            continue
        add(f"osm:{key[0]}{key[1]}", "osm_only", olon, olat, None, None, key, None, None, None)

    with conn.transaction():
        conn.execute("DELETE FROM result")
        with conn.cursor().copy("""COPY result (id, match_type, tag_status, ambiguous, geom, pun_ref, pun_geom, pun_tags,
                                   osm_type, osm_id, osm_version, osm_geom, osm_tags, distance_m, score, diff,
                                   candidates, generation) FROM STDIN""") as cp:
            for (rid, mtype, tstatus, amb, lon, lat, pref, plon, plat, ptags, ot, oid, ver, olon, olat, otags, dist,
                 score, diff, cands) in out:
                cp.write_row((rid, mtype, tstatus, amb, f"SRID=4326;POINT({lon} {lat})", pref,
                              f"SRID=4326;POINT({plon} {plat})" if plon is not None else None,
                              db.dumps(ptags) if ptags is not None else None, ot, oid, ver,
                              f"SRID=4326;POINT({olon} {olat})" if olon is not None else None,
                              db.dumps(otags) if otags is not None else None, dist, score,
                              db.dumps(diff) if diff is not None else None,
                              db.dumps(cands) if cands is not None else None, gen))
        stats = {"generation": gen, "model": MODEL_VERSION, "osm_timestamp": osm_ts, "built_at": datetime.now(timezone.utc).isoformat(), "counts": counts,
                 "tag_counts": tag_counts, "ambiguous": n_ambiguous,
                 "pun_total": len(pun), "osm_total": len(osm), "duration_s": round(time.time() - t0, 1)}
        db.set_state(conn, "conflation", stats)
        # Only clear the flag if nothing changed since we read the inputs.
        conn.execute("DELETE FROM kv_state WHERE key = 'conflation.dirty' AND (value->>'at')::float8 <= %s",
                     (float(dirty.get("at", 0)),))
    conn.commit()
    log.info("conflation generation %d: %s (%.1fs)", gen, counts, time.time() - t0)
    return stats
