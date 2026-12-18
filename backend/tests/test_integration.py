"""End-to-end test against a real PostGIS (set DATABASE_URL)."""

import os

from punviewer import db
from punviewer.db import dumps

import pytest

pytestmark = pytest.mark.skipif(not os.environ.get("DATABASE_URL"), reason="needs DATABASE_URL")


@pytest.fixture()
def conn(tmp_path, monkeypatch):
    monkeypatch.setenv("DATA_DIR", str(tmp_path))
    from punviewer import db
    from punviewer.config import load

    c = db.connect(load().database_url)
    c.execute("CREATE EXTENSION IF NOT EXISTS postgis")
    c.execute("DROP VIEW IF EXISTS osm_station")
    c.execute("DROP SCHEMA IF EXISTS osm_feeds CASCADE")
    c.execute("DROP SCHEMA IF EXISTS osmu CASCADE")
    # What the OSM updater provides (github.com/giopera/osm-updater), reduced to
    # the columns CSCS reads.
    c.execute("""CREATE SCHEMA osmu;
        CREATE TABLE osmu.subscription (name text PRIMARY KEY, status text, data_version bigint);
        CREATE TABLE osmu.state (key text PRIMARY KEY, value jsonb);
        CREATE SCHEMA osm_feeds;
        CREATE TABLE osm_feeds.cscs_charging (osm_type char(1), osm_id bigint, version int, timestamp timestamptz,
            tags jsonb, geom geometry, point geometry(Point, 4326), updated_at timestamptz DEFAULT now())""")
    c.commit()
    db.migrate(c)
    with c.transaction():
        for t in ("result", "pun_station", "kv_state"):
            c.execute(f"DELETE FROM {t}")
    c.commit()
    yield c
    c.close()


def _pun(conn, ref, lon, lat, **tags):
    conn.execute("INSERT INTO pun_station (ref, geom, tags, atp_run) VALUES (%s, ST_SetSRID(ST_MakePoint(%s,%s),4326), %s, 't')",
                 (ref, lon, lat, dumps(tags)))


def test_conflation_and_api(conn, tmp_path):
    from fastapi.testclient import TestClient

    from punviewer import conflate, export, osmfeed
    from punviewer.config import load

    cfg = load()
    assert osmfeed.sync(cfg, conn) is None  # not registered yet
    _pun(conn, "A", 9.1900, 45.4640, operator="ENEL X WAY ITALIA SRL", **{"socket:type2": "2"})
    _pun(conn, "B", 9.2000, 45.4700, operator="BEC")
    _pun(conn, "C", 12.0000, 42.0000, operator="EWIVA SRL")
    for t, i, lon, lat, tags in [
        ("n", 1, 9.19005, 45.46405, {"amenity": "charging_station", "operator": "Enel X"}),
        ("n", 2, 9.20010, 45.47005, {"amenity": "charging_station"}),
        ("n", 3, 11.0, 44.0, {"amenity": "charging_station", "operator": "Tesla"}),
    ]:
        conn.execute("""INSERT INTO osm_feeds.cscs_charging (osm_type, osm_id, version, tags, geom, point)
                        VALUES (%s, %s, 1, %s, ST_SetSRID(ST_MakePoint(%s, %s), 4326), ST_SetSRID(ST_MakePoint(%s, %s), 4326))""",
                     (t, i, dumps(tags), lon, lat, lon, lat))
    conn.execute("INSERT INTO osmu.subscription VALUES ('cscs_charging', 'catching_up', 1)")
    conn.execute("""INSERT INTO osmu.state VALUES ('replication', '{"timestamp": "2026-12-18T08:00:00+00:00"}')""")
    conn.commit()
    assert osmfeed.sync(cfg, conn) == "catching_up"
    assert db.get_state(conn, "conflation.dirty") is None  # partial data: no rebuild
    conn.execute("UPDATE osmu.subscription SET status = 'ready'")
    conn.commit()
    assert osmfeed.sync(cfg, conn) == "ready"
    assert db.get_state(conn, "conflation.dirty")["source"] == "osm"
    assert db.get_state(conn, "osm")["timestamp"] == "2026-12-18T08:00:00+00:00"
    conn.commit()
    stats = conflate.run(cfg, conn)
    assert stats["counts"] == {"near": 2, "pun_only": 1, "osm_only": 1}
    path = export.run(cfg, conn)
    assert path.exists() and (tmp_path / "exports" / "latest.osm.pbf").exists()

    assert db.get_state(conn, "conflation.dirty") is None
    conn.commit()
    conn.execute("UPDATE osmu.subscription SET data_version = 2")  # the updater saw a change
    conn.commit()
    osmfeed.sync(cfg, conn)
    assert db.get_state(conn, "conflation.dirty") is not None
    conn.commit()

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
