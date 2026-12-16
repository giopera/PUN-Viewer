# PUN Viewer

Compares Italy's national registry of public charging points, the **PUN**
(Piattaforma Unica Nazionale), with **OpenStreetMap**. For every PUN station it
finds the matching OSM charging station (if any), keeps **both positions**,
and records the **type of match** and the tags that differ.

- **Web panel:** <https://charging.giope.re> (static site in `web/`, served by GitHub Pages)
- **API:** <https://api.giope.re> (`backend/`, run with Docker Compose)

```
 All The Places (weekly) ──► PUN stations ─┐
                                           ├─► conflation ─► PostGIS `result` ─► API ─► web panel
 OSM Italy extract + minutely diffs ──► OSM stations ─┘                    └─► .osm.pbf snapshots
```

## Data sources

| Source | What | How often |
| --- | --- | --- |
| PUN public API, read directly (`punviewer/punapi.py`) | One feature per PUN location with all its charging points: operator, sockets, power, `capacity` (number of charging points) and `ref:EU:EVSE` | Daily (`PUN_CHECK_INTERVAL`). Same API and tag mapping as the All The Places spider, but charging points are grouped across the whole dataset: the spider groups per batch of 100 and drops the rest, so about 24k of 33k locations lose charging points there. |
| [All The Places](https://www.alltheplaces.xyz/), spider `piattaforma_unica_nazionale_it` (fallback, used when the direct import has failed for `PUN_FALLBACK_HOURS`) | One feature per PUN location, with operator, sockets, power, capacity and access tags in OSM style | ATP runs **weekly** (starts on Saturday and is published a few days later). We check `runs/latest.json` every 6 h and download only this spider's GeoJSON. |
| [openstreetmap.fr](https://download.openstreetmap.fr/) Italy extract | `amenity=charging_station` and `man_made=charge_point` (nodes, ways, relations) | Used once to bootstrap, and again every 30 days to correct any drift |
| openstreetmap.fr **Italy minutely diffs** | Changes cropped to Italy | Every minute |
| planet.openstreetmap.org **hour/day diffs** | Planet-wide changes, filtered to Italy | Only to catch up after long outages |

If a new ATP run contains less than 80 % of the previous station count (a broken
scraper run, for example), the previous PUN snapshot is kept and `/v1/status` shows a warning.

## Categories

Every row has three independent attributes, so one station can appear in
several categories at once (for example "near", "tag conflict" and "ambiguous").

**`match_type`: how the OSM object was found.**

| Type | Meaning |
| --- | --- |
| `ref` | The OSM object carries the PUN reference (`ref:PUN`, `ref:pun`, `pun:ref`). |
| `near` | An OSM object within 50 m. |
| `probable` | 50 to 150 m apart, accepted only because the operator (or, without an operator, the sockets) agree. |
| `shared` | Within 50 m of an OSM object that is already matched to another PUN station with a compatible operator. OSM maps several PUN locations (for example, separate columns at one car park) as one feature. |
| `pun_only` | Nothing suitable on OSM, so the station is **missing from OSM**. The nearest candidates are listed as hints. |
| `osm_only` | On OSM, with no PUN station assigned. It may be private, closed, or simply not registered in PUN. |

**`tag_status`: how the OSM tags compare with PUN** (null for `pun_only` and `osm_only`).

| Status | Meaning |
| --- | --- |
| `ok` | No differences, or only equivalent spellings (`22kW` vs `22 kW`, `24/7` vs `Mo-Su 00:00-24:00`, operator aliases). |
| `missing` | OSM lacks some tags that PUN has, with no conflicting values. |
| `conflict` | At least one tag has a different value on both sides: an unrelated operator, a different power output, more sockets or capacity in PUN than on OSM, different opening hours or authentication/payment values. |

A PUN count (capacity, `socket:*`) *lower* than OSM's is not a conflict
(`fewer`): PUN may not list every charging point of a site. With the
All The Places fallback, whose export splits locations, the PUN counts of all
entries sharing an OSM object are summed before comparing. `ref:EU:EVSE` is
compatible when OSM names the same charge point, also as a station id in
another notation (`IT-BEC-EE005658` for `IT*PLN*EE005658*1`). The `diff`
field gives each differing key as `[pun, osm, state]` with state `missing`,
`equiv`, `fewer` or `conflict`.

**`ambiguous`: other OSM objects were almost equally good candidates.** The best
one is assigned and the others are listed in `candidates` (with coordinates).

Matching is one-to-one: each OSM object is assigned to at most one PUN station,
best score first. The score combines distance, operator similarity (legal
names such as "ENEL X WAY ITALIA SRL" are normalised and aliased to OSM
names such as "Enel X"), socket overlap, and an exact reference match.
`man_made=charge_point` objects score slightly lower than stations.
The thresholds are configurable (`MATCH_RADIUS_M`, `NEAR_RADIUS_M`).

## API

All endpoints are read-only and return JSON with ETag caching and gzip.

| Endpoint | Description |
| --- | --- |
| `GET /v1/stations?bbox=minLon,minLat,maxLon,maxLat` | GeoJSON for a bounding box. Optional parameters: `types=near,pun_only`, `tags=missing,conflict`, `ambiguous=true`, `operator=enel`, `limit` (default 4000). When more stations match than `limit`, it returns grid clusters instead, with counts keyed by `match_type|tag_status|ambiguous` (for example `near|conflict|1`). |
| `GET /v1/stations/{id}` | Full record: PUN and OSM tags, both positions, distance, score, tag differences, other candidates. Ids look like `pun:<ref>` or `osm:n123`. |
| `GET /v1/stats?by=match_type\|region\|operator` | Counts per match type, or per match type within each province (`region` groups by the PUN `addr:state`) or operator. |
| `GET /v1/status` | Data freshness: ATP run, OSM data timestamp, last rebuild, errors and warnings. |
| `GET /v1/dumps/latest.osm.pbf` | The latest result as an OSM PBF file: one node per station with `pun:*`, `osm:*` and `match:*` tags. It opens in JOSM and QGIS. The last 14 snapshots are kept on disk. |
| `GET /docs` | Interactive OpenAPI documentation. |

Bounding-box queries use the GiST index on the display point (`geom && ST_MakeEnvelope(...)`).

## Running the API (Docker)

Requirements: Docker with the Compose plugin, about 6 GB of free disk for the
first import (the 2 GB extract is deleted afterwards), and 2 GB of RAM.

```sh
git clone https://github.com/giopera/PUN-Viewer.git && cd PUN-Viewer
cp .env.example .env        # set POSTGRES_PASSWORD
docker compose up -d        # pulls ghcr.io/giopera/pun-viewer (or: docker compose up -d --build)
docker compose logs -f updater
```

The first start downloads the PUN data and the Italy extract. The first comparison
is ready after about 10 to 20 minutes. The API listens on `127.0.0.1:8080`. Point your reverse proxy at it, for example:

```nginx
server {
    server_name api.giope.re;
    location / { proxy_pass http://127.0.0.1:8080; proxy_set_header Host $host;
                 proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
                 proxy_set_header X-Forwarded-Proto $scheme; }
}
```

```caddy
api.giope.re {
    reverse_proxy 127.0.0.1:8080
}
```

To update: `docker compose pull && docker compose up -d`.

### Resilience: long offline periods and sudden reboots

- **No in-memory schedule.** Every job's last run time and checkpoint is stored
  in PostgreSQL. After a reboot, the updater sees what is overdue and catches up
  immediately. All services use `restart: unless-stopped`.
- **Atomic writes.** Each step (an ATP import, a batch of OSM diffs, a
  conflation rebuild) commits its data and its checkpoint in a single
  transaction. Killing the process at any moment leaves the previous
  consistent state, and the step simply runs again.
- **Idempotent OSM updates.** Changes are applied only when the incoming
  object version is greater than or equal to the stored one, so replaying diffs
  after a crash is harmless.
- **Catch-up after long outages.** Up to 6 h behind, the updater uses Italy
  minutely diffs. Further behind, it switches to planet hourly or daily diffs. Beyond 60 days
  it re-imports the extract.
- **Crash-safe downloads.** Files are downloaded to `*.part`, resumed with
  HTTP Range requests, checked against the published MD5, fsynced, and only
  then renamed.
- **The API keeps serving** the last complete result while offline or while a
  rebuild is running (PostgreSQL MVCC). Readers never see a half-built result.
- **PostgreSQL durability** settings (`fsync`, `full_page_writes`,
  `synchronous_commit`) are on. After a power cut it recovers from its WAL.

Useful commands:

```sh
docker compose exec updater punviewer-updater conflate        # rebuild now
docker compose exec updater punviewer-updater pun             # force a direct PUN import now
docker compose exec updater punviewer-updater atp             # force re-import of the latest ATP run
docker compose exec updater punviewer-updater osm-bootstrap   # full OSM re-import
curl -s localhost:8080/v1/status | jq
```

## Web panel

`web/` is a static page in Italian (MapLibre GL, OpenFreeMap basemap) with no build step.
It loads data per map tile and caches each tile, so panning or toggling categories only fetches areas not yet loaded.
Below zoom 12 stations are aggregated into pie charts showing the share of each match type.
It loads stations for the visible area, colours them by match type, draws a line
from each PUN position to its OSM position, and shows a side-by-side tag
comparison with links to OSM, iD and JOSM (including "add in JOSM" with
pre-filled tags for stations missing from OSM).
Test it locally against a local API with
`python -m http.server -d web 5173` and then open `http://localhost:5173/?api=http://localhost:8080`.

## Development

```sh
docker run -d --name pv-db -e POSTGRES_USER=pun -e POSTGRES_PASSWORD=pun -e POSTGRES_DB=pun -p 5432:5432 postgis/postgis:16-3.5
pip install -e "backend[test]"
DATABASE_URL=postgresql://pun:pun@localhost:5432/pun pytest backend/tests
```

## Licences and attribution

- Code: MIT (see `LICENSE`).
- OpenStreetMap data © OpenStreetMap contributors, [ODbL](https://www.openstreetmap.org/copyright).
  The API output and PBF snapshots contain OSM data, so they are ODbL too.
- PUN data: Piattaforma Unica Nazionale (MASE / GSE), collected by
  [All The Places](https://github.com/alltheplaces/alltheplaces).

## Basemap

The map uses MapTiler (OpenMapTiles schema, "openstreetmap" style) when
`maptilerKey` is set in `web/config.js`. The key is sent by every browser, so
restrict it to the site's origins in the MapTiler dashboard. Free-plan terms
the panel follows: the MapTiler logo (linked to maptiler.com) and the
"© MapTiler © OpenStreetMap contributors" attribution are always visible, tiles
are requested directly from MapTiler (no proxy or server-side cache), and the
plan is limited to non-commercial use.

Without a key it falls back to the official OpenStreetMap vector tiles
(`vector.openstreetmap.org`, Shortbread schema) with the CC0 "colorful" style,
within the [vector tile usage policy](https://operations.osmfoundation.org/policies/vector/).
That style, its sprites and glyphs are copied into `web/basemap/`, because the
OSM server only allows cross-origin requests for them from openstreetmap.org.
