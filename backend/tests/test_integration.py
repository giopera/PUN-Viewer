"""End-to-end test against a real PostGIS (set DATABASE_URL)."""

import os

import pytest

pytestmark = pytest.mark.skipif(not os.environ.get("DATABASE_URL"), reason="needs DATABASE_URL")


@pytest.fixture()
def conn(tmp_path, monkeypatch):
    monkeypatch.setenv("DATA_DIR", str(tmp_path))
    from punviewer import db
    from punviewer.config import load

    c = db.connect(load().database_url)
    db.migrate(c)
    with c.transaction():
        for t in ("result", "pun_station", "osm_station", "region", "kv_state"):
            c.execute(f"DELETE FROM {t}")
    c.commit()
    yield c
    c.close()


def _pun(conn, ref, lon, lat, **tags):
    from punviewer.db import dumps

    conn.execute("INSERT INTO pun_station (ref, geom, tags, atp_run) VALUES (%s, ST_SetSRID(ST_MakePoint(%s,%s),4326), %s, 't')",
                 (ref, lon, lat, dumps(tags)))


def test_conflation_and_api(conn, tmp_path):
    from fastapi.testclient import TestClient

    from punviewer import conflate, export
    from punviewer.config import load
    from punviewer.osm import Obj, write_objects

    cfg = load()
    _pun(conn, "A", 9.1900, 45.4640, operator="ENEL X WAY ITALIA SRL", **{"socket:type2": "2"})
    _pun(conn, "B", 9.2000, 45.4700, operator="BEC")
    _pun(conn, "C", 12.0000, 42.0000, operator="EWIVA SRL")
    write_objects(conn, cfg, [
        Obj("n", 1, 1, "station", 9.19005, 45.46405, {"amenity": "charging_station", "operator": "Enel X"}),
        Obj("n", 2, 1, "station", 9.20010, 45.47005, {"amenity": "charging_station"}),
        Obj("n", 3, 1, "station", 11.0, 44.0, {"amenity": "charging_station", "operator": "Tesla"}),
        Obj("n", 4, 1, "station", 2.35, 48.85, {"amenity": "charging_station"}),  # Paris: outside region
    ], [])
    conn.commit()
    stats = conflate.run(cfg, conn)
    assert stats["counts"] == {"near": 2, "pun_only": 1, "osm_only": 1}
    path = export.run(cfg, conn)
    assert path.exists() and (tmp_path / "exports" / "latest.osm.pbf").exists()

    # Version guard: an older version never overwrites a newer one.
    write_objects(conn, cfg, [Obj("n", 1, 0, "station", 0, 0, {"amenity": "charging_station"})], [])
    conn.commit()
    assert conn.execute("SELECT version FROM osm_station WHERE osm_id = 1").fetchone()[0] == 1

    from punviewer.api import app

    with TestClient(app) as client:
        r = client.get("/v1/stations", params={"bbox": "9,45,10,46"})
        assert r.status_code == 200
        ids = {f["id"] for f in r.json()["features"]}
        assert ids == {"pun:A", "pun:B"}
        etag = r.headers["etag"]
        assert client.get("/v1/stations", params={"bbox": "9,45,10,46"}, headers={"If-None-Match": etag}).status_code == 304
        r = client.get("/v1/stations", params={"bbox": "6,35,19,48", "limit": 2})
        assert r.json()["clustered"] is True
        assert sum(f["properties"]["count"] for f in r.json()["features"]) == 4
        coarse = client.get("/v1/stations", params={"bbox": "6,35,19,48", "limit": 2, "grid": 1}).json()
        assert len(coarse["features"]) <= 2 and sum(f["properties"]["count"] for f in coarse["features"]) == 4
        d = client.get("/v1/stations/pun:A").json()["properties"]
        assert d["match_type"] == "near" and d["tag_status"] in ("ok", "missing") and d["ambiguous"] is False and d["osm"]["id"] == 1 and d["distance_m"] < 10
        st = client.get("/v1/stats").json()
        assert st["counts"]["pun_only"] == 1 and st["ambiguous"] == 0 and sum(st["tag_counts"].values()) == 2
        props = r.json()["features"][0]["properties"]
        assert all("|" in k for k in props["counts"])
        rows = client.get("/v1/stats", params={"by": "operator"}).json()["rows"]
        assert sum(r["total"] for r in rows) == 3
        assert client.get("/v1/status").json()["conflation"]["generation"] == 1
        assert client.get("/v1/stations", params={"bbox": "bad"}).status_code == 400
        assert client.get("/v1/dumps/latest.osm.pbf").status_code == 200
