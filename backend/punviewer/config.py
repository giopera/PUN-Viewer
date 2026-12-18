"""Runtime configuration, read from environment variables."""

from __future__ import annotations

import os
from dataclasses import dataclass, field
from pathlib import Path


def _env(name: str, default: str) -> str:
    return os.environ.get(name, default)


def _int(name: str, default: int) -> int:
    return int(os.environ.get(name, default))


def _float(name: str, default: float) -> float:
    return float(os.environ.get(name, default))


@dataclass(frozen=True)
class Config:
    database_url: str = field(default_factory=lambda: _env("DATABASE_URL", "postgresql://pun:pun@localhost:5432/pun"))
    data_dir: Path = field(default_factory=lambda: Path(_env("DATA_DIR", "/data")))

    # All The Places
    atp_latest_url: str = field(default_factory=lambda: _env("ATP_LATEST_URL", "https://data.alltheplaces.xyz/runs/latest.json"))
    atp_spider: str = field(default_factory=lambda: _env("ATP_SPIDER", "piattaforma_unica_nazionale_it"))
    atp_check_interval: int = field(default_factory=lambda: _int("ATP_CHECK_INTERVAL", 6 * 3600))
    # Refuse a new PUN snapshot smaller than this share of the previous one.
    atp_min_ratio: float = field(default_factory=lambda: _float("ATP_MIN_RATIO", 0.8))

    # PUN read directly (preferred: complete locations and EVSE ids). Empty URL
    # disables it; All The Places is then the only source.
    pun_api_url: str = field(default_factory=lambda: _env("PUN_API_URL", "https://api.pun.piattaformaunicanazionale.it"))
    pun_check_interval: int = field(default_factory=lambda: _int("PUN_CHECK_INTERVAL", 24 * 3600))
    pun_api_delay: float = field(default_factory=lambda: _float("PUN_API_DELAY", 0.1))
    # Fall back to All The Places when no direct PUN import succeeded for this long.
    pun_fallback_hours: int = field(default_factory=lambda: _int("PUN_FALLBACK_HOURS", 72))

    # OpenStreetMap data comes from the OSM updater (github.com/giopera/osm-updater):
    # CSCS registers a subscription with its control API and reads the view
    # osm_feeds.<OSM_FEED_NAME> from the updater's PostGIS (DATABASE_URL).
    updater_url: str = field(default_factory=lambda: _env("UPDATER_URL", "http://osm-updater:8000"))
    updater_token: str = field(default_factory=lambda: _env("UPDATER_TOKEN", ""))
    osm_feed_name: str = field(default_factory=lambda: _env("OSM_FEED_NAME", "cscs_charging"))
    # Re-register the subscription this often (it is idempotent; repairs a deleted one).
    feed_register_interval: int = field(default_factory=lambda: _int("FEED_REGISTER_INTERVAL", 3600))

    # Conflation
    match_radius_m: float = field(default_factory=lambda: _float("MATCH_RADIUS_M", 150))
    near_radius_m: float = field(default_factory=lambda: _float("NEAR_RADIUS_M", 50))
    conflate_min_interval: int = field(default_factory=lambda: _int("CONFLATE_MIN_INTERVAL", 180))
    exports_keep: int = field(default_factory=lambda: _int("EXPORTS_KEEP", 14))

    # API
    cors_origins: str = field(default_factory=lambda: _env("CORS_ORIGINS", "https://charging.giope.re,https://giopera.github.io,http://localhost:5173,http://localhost:8000"))
    api_max_features: int = field(default_factory=lambda: _int("API_MAX_FEATURES", 4000))

    user_agent: str = field(default_factory=lambda: _env("USER_AGENT", "pun-viewer/0.1 (+https://github.com/giopera/PUN-Viewer)"))


def load() -> Config:
    return Config()
