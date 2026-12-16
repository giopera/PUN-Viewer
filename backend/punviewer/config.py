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

    # OpenStreetMap
    osm_extract_url: str = field(default_factory=lambda: _env("OSM_EXTRACT_URL", "https://download.openstreetmap.fr/extracts/europe/italy.osm.pbf"))
    osm_region_poly_url: str = field(default_factory=lambda: _env("OSM_REGION_POLY_URL", "https://download.openstreetmap.fr/polygons/europe/italy.poly"))
    # Minutely diffs cropped to the region (OpenStreetMap France mirror, ~1 month retained).
    osm_minute_url: str = field(default_factory=lambda: _env("OSM_MINUTE_URL", "https://download.openstreetmap.fr/replication/europe/italy/minute/"))
    # Planet hourly/daily diffs, used to catch up after long outages.
    osm_replication_base: str = field(default_factory=lambda: _env("OSM_REPLICATION_BASE", "https://planet.openstreetmap.org/replication"))
    # OSM relation of the country border used to keep only Italian objects
    # (0 = use the mirror's .poly, which is buffered and includes border areas).
    region_relation: int = field(default_factory=lambda: _int("REGION_RELATION", 365331))
    region_refresh_days: int = field(default_factory=lambda: _int("REGION_REFRESH_DAYS", 30))
    osm_api_url: str = field(default_factory=lambda: _env("OSM_API_URL", "https://api.openstreetmap.org/api/0.6"))
    osm_replication_interval: int = field(default_factory=lambda: _int("OSM_REPLICATION_INTERVAL", 60))
    # Maximum MB of diffs applied in one transaction.
    # If the regional minutely mirror falls this many minutes behind, use the
    # planet minutely diffs instead (same sequence numbers, filtered to the region).
    osm_mirror_max_lag_min: int = field(default_factory=lambda: _int("OSM_MIRROR_MAX_LAG_MIN", 10))
    osm_max_batch_mb: int = field(default_factory=lambda: _int("OSM_MAX_BATCH_MB", 64))
    # Re-import the full extract every N days to correct any drift (0 = never).
    osm_resync_days: int = field(default_factory=lambda: _int("OSM_RESYNC_DAYS", 30))
    # If replication is further behind than this, re-import instead of replaying diffs.
    osm_max_lag_days: int = field(default_factory=lambda: _int("OSM_MAX_LAG_DAYS", 60))
    # Fallback region when the polygon is unavailable: minlon,minlat,maxlon,maxlat
    region_bbox: str = field(default_factory=lambda: _env("REGION_BBOX", "6.6,35.2,18.8,47.1"))

    # Conflation
    match_radius_m: float = field(default_factory=lambda: _float("MATCH_RADIUS_M", 150))
    near_radius_m: float = field(default_factory=lambda: _float("NEAR_RADIUS_M", 50))
    conflate_min_interval: int = field(default_factory=lambda: _int("CONFLATE_MIN_INTERVAL", 180))
    exports_keep: int = field(default_factory=lambda: _int("EXPORTS_KEEP", 14))

    # API
    cors_origins: str = field(default_factory=lambda: _env("CORS_ORIGINS", "https://charging.giope.re,https://giopera.github.io,http://localhost:5173,http://localhost:8000"))
    api_max_features: int = field(default_factory=lambda: _int("API_MAX_FEATURES", 4000))

    user_agent: str = field(default_factory=lambda: _env("USER_AGENT", "pun-viewer/0.1 (+https://github.com/giopera/PUN-Viewer)"))

    @property
    def region_bbox_tuple(self) -> tuple[float, float, float, float]:
        a = [float(x) for x in self.region_bbox.split(",")]
        return a[0], a[1], a[2], a[3]


def load() -> Config:
    return Config()
