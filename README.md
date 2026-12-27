# PUN Viewer

Compares Italy's national registry of public charging points, the **PUN**
(Piattaforma Unica Nazionale), with **OpenStreetMap**. For every PUN station it
finds the matching OSM charging station (if any), keeps **both positions**,
and records the **type of match** and the tags that differ.

- **Web panel:** <https://charging.giope.re> (static site in `web/`, served by GitHub Pages)
- **API:** <https://api-charging.giope.re> (`backend/`, run with Docker Compose)

The server runs two separate stacks:

```
 ┌─ osm-updater stack (github.com/giopera/osm-updater) ───────────────────┐
 │ OSM Italy extract + minutely diffs ──► updater ──► PostGIS             │
 │                                    control API ◄── "track these tags"  │
 └────────────────────────────────────────────┬───────────────────────────┘
                     view osm_feeds.cscs_charging │ (schema `cscs`: CSCS tables)
 ┌─ CSCS stack (this repository) ─────────────▼───────────────────────────┐
 │ PUN API daily ──► PUN stations ─► conflation ─► `result` ─► API ─► web │
 │ (All The Places fallback)                       └─► .osm.pbf snapshots │
 └────────────────────────────────────────────────────────────────────────┘
```

CSCS does not download OpenStreetMap data itself. At start it asks the
[OSM updater](https://github.com/giopera/osm-updater) to track
`amenity=charging_station` and `man_made=charge_point`, then reads them from
the updater's PostGIS (view `osm_feeds.cscs_charging`, seen locally as the view
`osm_station`). When the updater reports a change (`data_version` of the
subscription), CSCS rebuilds the comparison, at most every
`CONFLATE_MIN_INTERVAL` seconds. Until the feed is `ready` (first import and
catch-up done) no comparison is built.

## Data sources

| Source | What | How often |
| --- | --- | --- |
| PUN public API, read directly (`backend/internal/pun/punapi.go`) | One feature per PUN location with all its charging points: operator, sockets, power, `capacity` (number of charging points, counted from their EVSE ids) and `ref:EU:EVSE` (station ids: the EVSE ids without the `*1`, `*2`... charging point number) | Daily (`PUN_CHECK_INTERVAL`). Same API and tag mapping as the All The Places spider, but charging points are grouped across the whole dataset: the spider groups per batch of 100 and drops the rest, so about 24k of 33k locations lose charging points there. |
| [All The Places](https://www.alltheplaces.xyz/), spider `piattaforma_unica_nazionale_it` (fallback, used when the direct import has failed for `PUN_FALLBACK_HOURS`) | One feature per PUN location, with operator, sockets, power, capacity and access tags in OSM style | ATP runs **weekly** (starts on Saturday and is published a few days later). We check `runs/latest.json` every 6 h and download only this spider's GeoJSON. |
| [OSM updater](https://github.com/giopera/osm-updater) `POST /v1/nearby` | Names of the OSM streets (`highway=*`, `place=square`) within 150 m of each PUN station, read from the updater's Italy extract, to normalize street names (below) | New or moved stations, checked hourly (`STREET_CHECK_INTERVAL`); every station again after `STREET_REFRESH_DAYS` (30) |
| [OSM updater](https://github.com/giopera/osm-updater) feed `cscs_charging` | `amenity=charging_station` and `man_made=charge_point` (nodes, ways, relations) inside the Italian border, from the openstreetmap.fr Italy extract and minutely diffs | Every minute (the updater's replication) |

If a new ATP run contains less than 80 % of the previous station count (a broken
scraper run, for example), the previous PUN snapshot is kept and `/v1/status` shows a warning.

### Street names

The PUN gives each location one free-text address (`addr:street_address`:
"Via Roma, 12", "VIA ROMA 12", "Giuseppe Garibaldi", "TASSULLO - Via dei
Glavasi 12"). CSCS splits it into `addr:street` and `addr:housenumber`
(`backend/internal/street`) and normalizes the street name with the OSM
streets around the station:

- **Missing DUG** (*denominazione urbanistica generica*: Via, Piazza, Corso,
  Località...; about 6k of 33k PUN addresses): it is taken from the OSM street
  with the same name ("Giuseppe Garibaldi" → "Via Giuseppe Garibaldi"), or with
  a name the PUN one ends or starts ("Marconi" → "Viale Guglielmo Marconi",
  "Dante" → "Via Dante Alighieri"), numbers in words or Roman numerals ("I
  Maggio" → "Via Primo Maggio"), or with one typo. Only when one such street is
  nearby, or one is at less than half the distance of the others; partial
  matches skip provincial and state roads, whose names hold place names. About
  two thirds get their DUG; the rest are mostly not street names (car parks,
  service areas, hamlets).
- **Same name as an OSM street**: OSM's spelling is used ("VIA ROMA" → "Via
  Roma", "Via S. Giorgio" → "Via San Giorgio"), so `addr:street` matches the
  street's `name` as OSM wants.
- Abbreviated DUG are written in full ("V.le" → "Viale", "P.zza" → "Piazza").

`addr:street_address` keeps the PUN text. Set `STREET_LOOKUP=false` to skip the
lookups (addresses are still split, with the street names as the PUN writes them).

## Categories

Every row has three independent attributes, so one station can appear in
several categories at once (for example "near", "tag conflict" and "ambiguous").

**`match_type`: how the OSM object was found.**

| Type | Meaning |
| --- | --- |
| `ref` | The OSM object carries the PUN reference (`ref:PUN`, `ref:pun`, `pun:ref`) or the same station in `ref:EU:EVSE`. |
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

**PUN tags.** The PUN location id is the row key (`pun:<id>`), not a tag:
there is no `ref=*`. `ref:EU:EVSE` holds the station ids: the EVSE ids
without their charging point number (`IT*PLN*EE000470*1;IT*PLN*EE000470*2`
becomes `IT*PLN*EE000470`; also `*01*2`, `_1` forms), and `capacity` is the
number of charging points those ids name.

**Capacity.** When the OSM object is one PUN location read directly from
PUN, its capacity must equal the counted charging points: a different value
on OSM, higher or lower, is a `conflict`. Otherwise (several PUN locations on
one OSM object, or the All The Places fallback, which undercounts) a PUN
count lower than OSM's is only `fewer`: PUN may not list every charging point
of a site. The same holds for `socket:*` counts. With the All The Places
fallback, whose export splits locations, the PUN counts of all entries
sharing an OSM object are summed before comparing.

**`ref:EU:EVSE`** is compared without the charging point numbers, so OSM may
hold the station ids or all the EVSE ids. The same stations in another
notation or with an older operator code (`IT-BEC-EE005658` for
`IT*PLN*EE005658*1`) are `equiv`. When OSM and PUN have only some stations
in common, the state is `partial`, which makes the tag status `missing`
(OSM lacks some PUN stations). The same comparison finds `ref` matches.

The `diff` field gives each differing key as `[pun, osm, state]` with state `missing`,
`partial`, `equiv`, `fewer` or `conflict`.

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
| `GET /v1/status` | Data freshness: PUN import, OSM data timestamp and feed state (`osm.feed_status`), last rebuild, errors and warnings. |
| `GET /v1/dumps/latest.osm.pbf` | The latest result as an OSM PBF file: one node per station with `pun:*`, `osm:*` and `match:*` tags. It opens in JOSM and QGIS. The last 14 snapshots are kept on disk. |
| `GET /docs` | Interactive OpenAPI documentation. |

Bounding-box queries use the GiST index on the display point (`geom && ST_MakeEnvelope(...)`).

## Running the API (Docker)

Requirements: Docker with the Compose plugin and a running
[osm-updater](https://github.com/giopera/osm-updater) stack on the same host
(it owns PostGIS and the Docker network `osm`).

```sh
# 1. In the osm-updater directory: a database login for CSCS
docker compose exec updater osm-updater add-client cscs
#    prints postgresql://cscs:<password>@postgis:5432/geo

# 2. Here
git clone https://github.com/giopera/PUN-Viewer.git && cd PUN-Viewer
cp .env.example .env        # set CSCS_DATABASE_URL (step 1) and UPDATER_TOKEN (the updater's CONTROL_TOKEN)
docker compose up -d        # pulls ghcr.io/giopera/pun-viewer (or: docker compose up -d --build)
docker compose logs -f worker
```

The first start registers the feed and downloads the PUN data. The updater
imports the charging stations from the Italy extract and catches up with the
diffs; the first comparison follows, after about 10 to 20 minutes. The API
listens on `127.0.0.1:8080`. Point your reverse proxy at it, for example:

```nginx
server {
    server_name api-charging.giope.re;
    location / { proxy_pass http://127.0.0.1:8080; proxy_set_header Host $host;
                 proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
                 proxy_set_header X-Forwarded-Proto $scheme; }
}
```

```caddy
api-charging.giope.re {
    reverse_proxy 127.0.0.1:8080
}
```

To update: `docker compose pull && docker compose up -d`.

### Moving from the single-stack setup

Until December 2026 this repository ran its own PostGIS and OSM replication.
To move a running server to the two stacks:

```sh
# 0. Optional: keep the PUN history (first_seen dates). In the old PUN-Viewer directory:
docker compose exec -T db pg_dump -U pun -d pun --data-only -t pun_station > ~/pun_station.sql

# 1. Stop the old stack (its volumes stay until you remove them)
docker compose down

# 2. Start the OSM updater stack and make the CSCS login
git clone https://github.com/giopera/osm-updater.git ~/osm-updater && cd ~/osm-updater
cp .env.example .env            # set POSTGRES_PASSWORD and CONTROL_TOKEN
docker compose up -d
docker compose exec updater osm-updater add-client cscs   # copy the printed URL

# 3. Update CSCS and start it
cd ~/PUN-Viewer && git pull
#    in .env: remove POSTGRES_PASSWORD and the OSM_* settings, add CSCS_DATABASE_URL and UPDATER_TOKEN
docker compose pull && docker compose up -d --remove-orphans

# 4. Optional, after the worker has started once (it creates the tables):
docker compose stop worker
sed 's/public\.pun_station/cscs.pun_station/g' ~/pun_station.sql | \
  docker compose -f ~/osm-updater/docker-compose.yml exec -T postgis \
  sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "TRUNCATE cscs.pun_station" -f -'
docker compose start worker

# 5. When everything works: docker volume rm pun-viewer_pgdata
```

### Resilience: long offline periods and sudden reboots

- **No in-memory schedule.** Every job's last run time and checkpoint is stored
  in PostgreSQL. After a reboot, the worker sees what is overdue and catches up
  immediately. All services use `restart: unless-stopped`.
- **Atomic writes.** Each step (a PUN import, a conflation rebuild) commits its
  data and its checkpoint in a single transaction. Killing the process at any
  moment leaves the previous consistent state, and the step simply runs again.
- **OSM data** is kept by the OSM updater, with the same guarantees (see its
  README). If its control API is down, CSCS keeps reading the feed from the
  database; if the database is down, the API answers 503 and the worker
  reconnects.
- **Crash-safe downloads.** Files are downloaded to `*.part`, resumed with
  HTTP Range requests, checked against the published MD5, fsynced, and only
  then renamed.
- **The API keeps serving** the last complete result while offline or while a
  rebuild is running (PostgreSQL MVCC). Readers never see a half-built result.

Useful commands:

```sh
docker compose exec worker cscs worker conflate   # rebuild now
docker compose exec worker cscs worker export     # write a new PBF snapshot now
docker compose exec worker cscs worker pun        # force a direct PUN import now
docker compose exec worker cscs worker atp        # force re-import of the latest ATP run
docker compose exec worker cscs worker osm-feed   # register the OSM feed again and show its state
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
The legend starts with the share of PUN stations found on OSM (every match type except `pun_only`).
An open station is kept in the address as `?r=<station id>`, so the link can be shared.
Test it locally against a local API with
`python -m http.server -d web 5173` and then open `http://localhost:5173/?api=http://localhost:8080`.

`web/ui.css` and `web/ui.js` (header, site menu, place search, status, details panel, tag tables, editor
links) are the same files in all the giope.re map sites. The
`data-site` attribute of `<body>` selects the site. After a change, copy both files to the other
repositories.

`web/maplibre-gl.js` and `web/maplibre-gl.css` are the unchanged files of MapLibre GL JS 4.7.1
(BSD-3-Clause), served with the site. `web/og.jpg` is the preview image of shared links.

## Development

The backend (`backend/`) is written in Go: one binary, `cscs`, runs the API
(`cscs serve`) and the worker (`cscs worker`). Until December 2026 it was
written in Python; the Go version keeps the same database tables, API
responses, settings and Docker setup, so it is a drop-in replacement.

```sh
docker run -d --name pv-db -e POSTGRES_USER=pun -e POSTGRES_PASSWORD=pun -e POSTGRES_DB=pun -p 5432:5432 postgis/postgis:16-3.5
cd backend
go vet ./...
DATABASE_URL=postgresql://pun:pun@localhost:5432/pun go test ./...   # without DATABASE_URL only the unit tests run
go build -o cscs ./cmd/cscs
DATABASE_URL=postgresql://pun:pun@localhost:5432/pun DATA_DIR=./data ./cscs serve    # API on :8000
DATABASE_URL=postgresql://pun:pun@localhost:5432/pun DATA_DIR=./data ./cscs worker   # job loop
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
