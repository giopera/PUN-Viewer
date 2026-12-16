"""Database helpers."""

from __future__ import annotations

import json
import logging
import time
from importlib import resources
from typing import Any

import psycopg
from psycopg.types.json import Jsonb

log = logging.getLogger(__name__)


def connect(url: str, retries: int = 60) -> psycopg.Connection:
    """Connect, waiting for the database to come up (e.g. after a reboot)."""
    delay = 1.0
    for attempt in range(retries):
        try:
            return psycopg.connect(url, autocommit=False)
        except psycopg.OperationalError as exc:
            if attempt == retries - 1:
                raise
            log.warning("database not ready (%s), retrying in %.0fs", exc, delay)
            time.sleep(delay)
            delay = min(delay * 2, 30)
    raise RuntimeError("unreachable")


def migrate(conn: psycopg.Connection) -> None:
    sql = resources.files("punviewer").joinpath("schema.sql").read_text()
    with conn.transaction():
        # Serialise concurrent migrations (api + updater starting together).
        conn.execute("SELECT pg_advisory_xact_lock(4242)")
        conn.execute(sql)


def get_state(conn: psycopg.Connection, key: str, default: Any = None) -> Any:
    row = conn.execute("SELECT value FROM kv_state WHERE key = %s", (key,)).fetchone()
    return row[0] if row else default


def set_state(conn: psycopg.Connection, key: str, value: Any) -> None:
    conn.execute(
        """INSERT INTO kv_state (key, value, updated_at) VALUES (%s, %s, now())
           ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()""",
        (key, Jsonb(value)),
    )


def mark_dirty(conn: psycopg.Connection, source: str) -> None:
    """Flag that inputs changed and conflation must run again."""
    set_state(conn, "conflation.dirty", {"source": source, "at": time.time()})


def dumps(obj: Any) -> str:
    return json.dumps(obj, separators=(",", ":"), ensure_ascii=False)
