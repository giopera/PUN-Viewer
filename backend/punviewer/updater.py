"""Long-running update loop.

There is no cron: every job's "last run" lives in the database, so after a
reboot or a long offline period the loop sees what is overdue and catches up
immediately. Each job commits its data and its checkpoint in one transaction,
so it can be killed at any moment and simply runs again.
"""

from __future__ import annotations

import argparse
import logging
import signal
import threading
import time
from datetime import datetime, timedelta, timezone

import psycopg

from . import atp, conflate, db, export, osm, punapi
from .config import Config, load

log = logging.getLogger("punviewer.updater")
stop = threading.Event()


class Backoff:
    def __init__(self) -> None:
        self.until: dict[str, float] = {}
        self.delay: dict[str, float] = {}

    def ready(self, job: str) -> bool:
        return time.time() >= self.until.get(job, 0)

    def fail(self, job: str) -> None:
        d = min(self.delay.get(job, 30) * 2, 3600)
        self.delay[job] = d
        self.until[job] = time.time() + d
        log.info("%s: retry in %.0fs", job, d)

    def ok(self, job: str) -> None:
        self.delay.pop(job, None)
        self.until.pop(job, None)


def _age(iso: str | None) -> timedelta:
    if not iso:
        return timedelta.max
    return datetime.now(timezone.utc) - datetime.fromisoformat(iso)


def _record_error(conn: psycopg.Connection, job: str, exc: BaseException) -> None:
    try:
        conn.rollback()
        with conn.transaction():
            db.set_state(conn, f"error.{job}", {"error": f"{type(exc).__name__}: {exc}",
                                                "at": datetime.now(timezone.utc).isoformat()})
        conn.commit()
    except Exception:  # the DB itself may be the problem
        pass


def _clear_error(conn: psycopg.Connection, job: str) -> None:
    conn.execute("DELETE FROM kv_state WHERE key = %s", (f"error.{job}",))
    conn.commit()


def step(cfg: Config, conn: psycopg.Connection, backoff: Backoff) -> bool:
    """Run whatever is due. Returns True if more work is immediately pending."""
    busy = False

    def run_job(name: str, fn):
        nonlocal busy
        if not backoff.ready(name) or stop.is_set():
            return None
        try:
            res = fn()
            backoff.ok(name)
            _clear_error(conn, name)
            return res
        except Exception as exc:
            log.exception("%s failed", name)
            _record_error(conn, name, exc)
            backoff.fail(name)
            return None

    osm_state = db.get_state(conn, "osm")
    conn.commit()
    need_bootstrap = osm_state is None
    if osm_state and cfg.osm_resync_days and _age(osm_state.get("bootstrap_at")) > timedelta(days=cfg.osm_resync_days):
        log.info("periodic OSM resync due")
        need_bootstrap = True
    if osm_state and _age(osm_state.get("timestamp")) > timedelta(days=cfg.osm_max_lag_days):
        log.info("OSM data too old for diffs, re-importing")
        need_bootstrap = True
    if need_bootstrap:
        run_job("osm_bootstrap", lambda: osm.bootstrap(cfg, conn))
        osm_state = db.get_state(conn, "osm")
        conn.commit()

    if osm_state:
        # The country border; on failure the previous region (or the mirror's .poly) stays.
        run_job("region", lambda: osm.ensure_region(cfg, conn))
        last = db.get_state(conn, "osm.checked_at")
        conn.commit()
        if last is None or time.time() - float(last) >= cfg.osm_replication_interval:
            res = run_job("osm_replication", lambda: osm.replicate_once(cfg, conn))
            if res is not None:
                with conn.transaction():
                    db.set_state(conn, "osm.checked_at", time.time())
                if not res.get("caught_up", True):
                    busy = True
                    with conn.transaction():  # keep going without waiting
                        db.set_state(conn, "osm.checked_at", 0)

    # PUN: read directly from the PUN API; All The Places only as a fallback
    # when the direct import has not worked for a while (or is disabled).
    if cfg.pun_api_url:
        last = db.get_state(conn, "pun.checked_at")
        conn.commit()
        if last is None or time.time() - float(last) >= cfg.pun_check_interval:
            if run_job("pun", lambda: punapi.run(cfg, conn)) is not None:
                with conn.transaction():
                    db.set_state(conn, "pun.checked_at", time.time())
    snap = db.get_state(conn, "atp") or {}
    conn.commit()
    direct_ok = snap.get("source") == "pun" and _age(snap.get("imported_at")) < timedelta(hours=cfg.pun_fallback_hours)
    if not cfg.pun_api_url or not direct_ok:
        last = db.get_state(conn, "atp.checked_at")
        conn.commit()
        if last is None or time.time() - float(last) >= cfg.atp_check_interval:
            if run_job("atp", lambda: atp.run(cfg, conn)) is not None:
                with conn.transaction():
                    db.set_state(conn, "atp.checked_at", time.time())

    dirty = db.get_state(conn, "conflation.dirty")
    cstate = db.get_state(conn, "conflation") or {}
    conn.commit()
    stale_model = cstate.get("model") != conflate.MODEL_VERSION
    if stale_model or (dirty and not busy and _age(cstate.get("built_at")) >= timedelta(seconds=cfg.conflate_min_interval)):
        if run_job("conflation", lambda: conflate.run(cfg, conn)) is not None:
            run_job("export", lambda: export.run(cfg, conn))
    elif db.get_state(conn, "error.export") is not None:
        # A failed export is retried (with backoff) even if nothing changed,
        # so an update that fixes it takes effect without waiting for new data.
        conn.commit()
        run_job("export", lambda: export.run(cfg, conn))
    else:
        conn.commit()

    with conn.transaction():
        db.set_state(conn, "updater.heartbeat", datetime.now(timezone.utc).isoformat())
    return busy


def main() -> None:
    parser = argparse.ArgumentParser(description="PUN Viewer updater")
    parser.add_argument("--once", action="store_true", help="run one pass and exit")
    parser.add_argument("command", nargs="?", choices=["loop", "pun", "atp", "osm-bootstrap", "osm-replicate", "conflate",
                                                       "export"], default="loop")
    args = parser.parse_args()
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s: %(message)s")
    cfg = load()
    cfg.data_dir.mkdir(parents=True, exist_ok=True)

    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, lambda *_: stop.set())

    conn = db.connect(cfg.database_url)
    db.migrate(conn)
    if args.command == "atp":
        atp.run(cfg, conn, force=True)
        return
    if args.command == "pun":
        punapi.run(cfg, conn, force=True)
        return
    if args.command == "osm-bootstrap":
        osm.bootstrap(cfg, conn)
        return
    if args.command == "osm-replicate":
        print(osm.replicate_once(cfg, conn))
        return
    if args.command == "conflate":
        print(conflate.run(cfg, conn))
        return
    if args.command == "export":
        print(export.run(cfg, conn))
        return

    backoff = Backoff()
    log.info("updater started")
    while not stop.is_set():
        try:
            busy = step(cfg, conn, backoff)
        except (psycopg.OperationalError, psycopg.InterfaceError) as exc:
            log.warning("database connection lost (%s), reconnecting", exc)
            try:
                conn.close()
            except Exception:
                pass
            conn = db.connect(cfg.database_url, retries=10**6)
            continue
        if args.once:
            break
        stop.wait(1 if busy else 15)
    log.info("updater stopped")


if __name__ == "__main__":
    main()
