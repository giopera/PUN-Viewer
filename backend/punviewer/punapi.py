"""Read the PUN (Piattaforma Unica Nazionale) public API directly.

Same API and tag mapping as the All The Places spider
`piattaforma_unica_nazionale_it`, with two corrections:

* charging points (EVSEs) are grouped into locations across the whole
  dataset. The spider groups per request batch of 100 and All The Places then
  drops repeated refs, so most locations lose charging points (24k of 33k in
  December 2026; capacity=1 instead of 2 for typical columns);
* the EVSE ids are kept as ref:EU:EVSE, and capacity is the number of
  charging points (the OSM meaning), not the number of sockets.

The API is the one the public PUN map uses: anonymous AWS Cognito
credentials, SigV4-signed requests.
"""

from __future__ import annotations

import hashlib
import hmac
import json
import logging
import time
from collections import defaultdict
from datetime import datetime, timezone
from urllib.parse import urlparse

import httpx
import psycopg

from . import atp
from .config import Config

log = logging.getLogger(__name__)

COGNITO_URL = "https://cognito-identity.eu-south-1.amazonaws.com/"
IDENTITY_POOL_ID = "eu-south-1:e3b2ab05-2046-43dd-8ed0-c0f14c69d507"
REGION = "eu-south-1"
PAGE_SIZE = 1000
BATCH = 100

SOCKET_MAP = {
    "IEC_62196_T2": "type2",
    "IEC_62196_T2_COMBO": "type2_combo",
    "CHADEMO": "chademo",
    "IEC_62196_T3A": "type3a",
    "IEC_62196_T3C": "type3c",
    "DOMESTIC_F": "schuko",
    "SCHUKO": "schuko",
    "IEC_60884": "schuko",
    "DOMESTIC_L": "type_l",
    "TESLA": "type2_combo",
}


def _sign(key: bytes, msg: str) -> bytes:
    return hmac.new(key, msg.encode(), hashlib.sha256).digest()


def _signed_headers(url: str, body: bytes, creds: dict) -> dict:
    """AWS SigV4 headers for a JSON POST to API Gateway."""
    p = urlparse(url)
    now = datetime.now(timezone.utc)
    amz, day = now.strftime("%Y%m%dT%H%M%SZ"), now.strftime("%Y%m%d")
    token = creds["SessionToken"]
    canonical_headers = f"content-type:application/json\nhost:{p.netloc}\nx-amz-date:{amz}\nx-amz-security-token:{token}\n"
    signed = "content-type;host;x-amz-date;x-amz-security-token"
    request = f"POST\n{p.path or '/'}\n{p.query}\n{canonical_headers}\n{signed}\n{hashlib.sha256(body).hexdigest()}"
    scope = f"{day}/{REGION}/execute-api/aws4_request"
    to_sign = f"AWS4-HMAC-SHA256\n{amz}\n{scope}\n{hashlib.sha256(request.encode()).hexdigest()}"
    key = _sign(_sign(_sign(_sign(("AWS4" + creds["SecretKey"]).encode(), day), REGION), "execute-api"), "aws4_request")
    sig = hmac.new(key, to_sign.encode(), hashlib.sha256).hexdigest()
    return {"content-type": "application/json", "x-amz-date": amz, "x-amz-security-token": token,
            "Authorization": f"AWS4-HMAC-SHA256 Credential={creds['AccessKeyId']}/{scope}, SignedHeaders={signed}, Signature={sig}"}


class _Client:
    def __init__(self, cfg: Config):
        self.cfg = cfg
        self.http = httpx.Client(timeout=httpx.Timeout(120, connect=30), headers={"User-Agent": cfg.user_agent},
                                 follow_redirects=True)
        self.creds: dict | None = None
        self.creds_at = 0.0

    def close(self) -> None:
        self.http.close()

    def _credentials(self) -> dict:
        # Cognito credentials last an hour; refresh well before.
        if self.creds is None or time.time() - self.creds_at > 30 * 60:
            h = {"Content-Type": "application/x-amz-json-1.1"}
            ident = self.http.post(COGNITO_URL, content=json.dumps({"IdentityPoolId": IDENTITY_POOL_ID}),
                                   headers={**h, "X-Amz-Target": "AWSCognitoIdentityService.GetId"}).raise_for_status()
            resp = self.http.post(COGNITO_URL, content=json.dumps({"IdentityId": ident.json()["IdentityId"]}),
                                  headers={**h, "X-Amz-Target": "AWSCognitoIdentityService.GetCredentialsForIdentity"})
            self.creds = resp.raise_for_status().json()["Credentials"]
            self.creds_at = time.time()
        return self.creds

    def post(self, path: str, payload) -> object:
        url = f"{self.cfg.pun_api_url}{path}"
        body = json.dumps(payload).encode()
        for attempt in range(5):
            try:
                resp = self.http.post(url, content=body, headers=_signed_headers(url, body, self._credentials()))
                if resp.status_code in (401, 403):
                    self.creds = None  # expired or rejected: get new credentials
                resp.raise_for_status()
                return resp.json()
            except (httpx.HTTPError, ValueError) as exc:
                if attempt == 4:
                    raise
                log.warning("PUN API %s failed (%s), retrying", path, exc)
                time.sleep(2 ** attempt)
        raise RuntimeError("unreachable")


def fetch_evses(cfg: Config) -> list[dict]:
    """All published charging points with their details."""
    client = _Client(cfg)
    try:
        ids: list[str] = []
        page, pages = 0, 1
        while page < pages:
            data = client.post("/v1/chargepoints/public/map/search", {"page": page, "size": PAGE_SIZE})
            content = data if isinstance(data, list) else data.get("content", [])
            pages = 1 if isinstance(data, list) else int(data.get("totalPages") or 0)
            ids += [i["evse_id"] for i in content if i.get("evse_id")]
            page += 1
        ids = list(dict.fromkeys(ids))
        log.info("PUN API: %d charging points in %d pages", len(ids), pages)
        evses: list[dict] = []
        for i in range(0, len(ids), BATCH):
            batch = client.post("/v1/chargepoints/group", ids[i:i + BATCH])
            if isinstance(batch, list):
                evses += batch
            time.sleep(cfg.pun_api_delay)
        return evses
    finally:
        client.close()


def _kw(value: float) -> str:
    return f"{int(value) if float(value).is_integer() else value} kW"


def location_tags(evses: list[dict]) -> dict:
    """OSM-style tags for one location (all its charging points)."""
    first = evses[0]
    loc = first.get("location") or {}
    tags: dict[str, str] = {"amenity": "charging_station", "addr:country": "IT"}
    for key, src in (("addr:street_address", loc.get("address")), ("addr:city", loc.get("city")),
                     ("addr:state", loc.get("state") or loc.get("region")), ("addr:postcode", loc.get("postal_code")),
                     ("operator", first.get("businessName"))):
        if src not in (None, ""):
            tags[key] = str(src).strip()
    if (loc.get("opening_times") or {}).get("twentyfourseven") is True:
        tags["opening_hours"] = "24/7"

    sockets: dict[str, list[float | None]] = defaultdict(list)
    caps: set[str] = set()
    max_kw = 0.0
    for e in evses:
        caps.update(e.get("capabilities") or [])
        for c in e.get("connectors") or []:
            kw = round(c["max_electric_power"] / 1000.0, 1) if (c.get("max_electric_power") or 0) > 0 else None
            if kw:
                max_kw = max(max_kw, kw)
            if key := SOCKET_MAP.get(c.get("standard")):
                sockets[key].append(kw)
    for key, powers in sockets.items():
        tags[f"socket:{key}"] = str(len(powers))
        if valid := [p for p in powers if p]:
            tags[f"socket:{key}:output"] = _kw(max(valid))
    tags["capacity"] = str(len(evses))  # one vehicle per charging point (EVSE)
    if max_kw:
        tags["charging_station:output"] = _kw(max_kw)
    if "RFID_READER" in caps:
        tags["authentication:nfc"] = "yes"
    if "REMOTE_START_STOP_CAPABLE" in caps:
        tags["authentication:app"] = "yes"
    if ids := sorted({e["evse_id"] for e in evses if e.get("evse_id")}):
        tags["ref:EU:EVSE"] = ";".join(ids)
    return tags


def group(evses: list[dict]) -> list[tuple[str, float, float, dict]]:
    """Group charging points by location: rows of (ref, lon, lat, tags)."""
    by_loc: dict[str, list[dict]] = defaultdict(list)
    for e in evses:
        loc_id = e.get("locationId") or (e.get("location") or {}).get("_id") or e.get("evse_id")
        if loc_id:
            by_loc[str(loc_id)].append(e)
    rows = []
    for loc_id, items in by_loc.items():
        loc = items[0].get("location") or {}
        coords = loc.get("coordinates") or items[0].get("coordinates") or {}
        lat, lon = coords.get("latitude"), coords.get("longitude")
        if not lat or not lon:
            continue
        lon, lat = float(lon), float(lat)
        if not (-180 <= lon <= 180 and -90 <= lat <= 90):
            continue
        tags = location_tags(items)
        tags["ref"] = loc_id
        rows.append((loc_id, lon, lat, tags))
    return rows


def run(cfg: Config, conn: psycopg.Connection, force: bool = False) -> bool:
    """Fetch PUN and replace the snapshot. Returns True if stored."""
    t0 = time.time()
    evses = fetch_evses(cfg)
    rows = group(evses)
    now = datetime.now(timezone.utc).isoformat()
    meta = {"source": "pun", "run_id": now, "run_start": datetime.fromtimestamp(t0, timezone.utc).isoformat(),
            "run_end": now, "charging_points": len(evses)}
    log.info("PUN API: %d charging points in %d locations (%.0fs)", len(evses), len(rows), time.time() - t0)
    return atp.store(cfg, conn, rows, meta, force=force)
