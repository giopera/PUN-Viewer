/* PUN Viewer: pannello web. Plain JS + MapLibre, nessun passaggio di build. */
(function () {
  "use strict";

  const cfg = window.PUN_VIEWER_CONFIG;
  const params = new URLSearchParams(location.search);
  const API = (params.get("api") || cfg.apiUrl).replace(/\/$/, "");

  // [tipo API, colore, etichetta, descrizione]
  const TYPES = [
    ["ref", "#065f46", "Riferimento", "Lo stesso codice PUN è presente su OSM"],
    ["exact", "#16a34a", "Esatto", "Entro 50 m, attributi coerenti"],
    ["near", "#65a30d", "Vicino", "Entro 50 m, OSM senza dettagli da confrontare"],
    ["probable", "#0891b2", "Probabile", "Tra 50 e 150 m, attributi coerenti"],
    ["ambiguous", "#9333ea", "Ambiguo", "Più oggetti OSM candidati"],
    ["shared", "#0d9488", "Condiviso", "Stessa stazione OSM di un'altra voce PUN"],
    ["conflict", "#ea580c", "Conflitto", "Entro 50 m, ma l'operatore è diverso"],
    ["pun_only", "#dc2626", "Solo PUN", "Assente su OpenStreetMap"],
    ["osm_only", "#64748b", "Solo OSM", "Su OpenStreetMap, assente nel PUN"],
  ];
  const COLOR = Object.fromEntries(TYPES.map(([t, c]) => [t, c]));
  const NAME = Object.fromEntries(TYPES.map(([t, , n]) => [t, n]));
  const DESC = Object.fromEntries(TYPES.map(([t, , , d]) => [t, d]));
  const OSM_TYPE = { n: "node", w: "way", r: "relation" };
  const NUM = new Intl.NumberFormat("it-IT");
  const PCT = new Intl.NumberFormat("it-IT", { style: "percent", maximumFractionDigits: 1 });
  const DATE_FMT = new Intl.DateTimeFormat("it-IT", { dateStyle: "medium", timeStyle: "short", timeZone: "Europe/Rome" });

  const saved = JSON.parse(localStorage.getItem("pv-types") || "null");
  const enabled = new Set(saved || TYPES.map(([t]) => t));

  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  // ---------------------------------------------------------------- legenda
  // Clic sul nome: mostra/nasconde la categoria (pallino sbiadito se nascosta).
  // Al passaggio del mouse: descrizione e totale in Italia.
  const legendEl = document.getElementById("legend");
  const legendItems = {};
  for (const [t, color, name, desc] of TYPES) {
    const btn = document.createElement("button");
    btn.className = "lg-item";
    btn.type = "button";
    btn.setAttribute("aria-pressed", String(enabled.has(t)));
    btn.title = desc;
    btn.innerHTML = `<span class="swatch" style="background:${color}"></span>
      <span class="name">${name}</span><span class="tip">${desc}<span class="count"></span></span>`;
    btn.addEventListener("click", () => {
      enabled.has(t) ? enabled.delete(t) : enabled.add(t);
      btn.setAttribute("aria-pressed", String(enabled.has(t)));
      localStorage.setItem("pv-types", JSON.stringify([...enabled]));
      render(); // i filtri lavorano sui dati già scaricati: nessuna nuova richiesta
    });
    legendItems[t] = btn;
    legendEl.appendChild(btn);
  }

  // ---------------------------------------------------------------- stato
  const statusEl = document.getElementById("status");
  const statusBtn = document.getElementById("status-toggle");
  const statusBody = document.getElementById("status-body");
  function setOpen(open) {
    statusBody.hidden = !open;
    statusBtn.setAttribute("aria-expanded", String(open));
  }
  statusBtn.addEventListener("click", () => setOpen(statusBody.hidden));
  document.addEventListener("keydown", (e) => e.key === "Escape" && setOpen(false));
  document.getElementById("map").addEventListener("pointerdown", () => setOpen(false));
  document.getElementById("dump").href = `${API}/v1/dumps/latest.osm.pbf`;

  // ---------------------------------------------------------------- mappa
  const map = new maplibregl.Map({
    container: "map",
    style: cfg.styleUrl,
    center: cfg.center,
    zoom: cfg.zoom,
    hash: true,
    attributionControl: { compact: true },
  });
  map.addControl(new maplibregl.NavigationControl(), "top-right");
  map.addControl(new maplibregl.GeolocateControl({ trackUserLocation: false }), "top-right");
  map.addControl(new maplibregl.ScaleControl(), "bottom-right");

  const empty = { type: "FeatureCollection", features: [] };
  const colorExpr = ["match", ["get", "match_type"], ...TYPES.flatMap(([t, c]) => [t, c]), "#000"];

  map.on("load", () => {
    map.addSource("stations", { type: "geojson", data: empty });
    map.addSource("links", { type: "geojson", data: empty });
    map.addSource("osmpos", { type: "geojson", data: empty });

    map.addLayer({ id: "links", type: "line", source: "links",
      paint: { "line-color": colorExpr, "line-width": 2, "line-dasharray": [2, 1.5], "line-opacity": 0.8 } });
    map.addLayer({ id: "osmpos", type: "circle", source: "osmpos",
      paint: { "circle-radius": ["interpolate", ["linear"], ["zoom"], 10, 3.5, 16, 6],
               "circle-color": "#fff", "circle-stroke-width": 2, "circle-stroke-color": colorExpr } });
    map.addLayer({ id: "stations", type: "circle", source: "stations",
      paint: {
        "circle-radius": ["interpolate", ["linear"], ["zoom"], 8, 5, 13, 7, 17, 10],
        "circle-color": colorExpr, "circle-stroke-width": 1.5, "circle-stroke-color": "#fff",
      } });

    map.on("mouseenter", "stations", () => (map.getCanvas().style.cursor = "pointer"));
    map.on("mouseleave", "stations", () => (map.getCanvas().style.cursor = ""));
    map.on("click", "stations", (e) => openPopup(e.features[0].properties.id, e.lngLat));
    map.on("moveend", update);
    update();
  });

  // ---------------------------------------------------------------- dati per tile
  // La vista è divisa in tile (schema web mercator). Ogni tile viene scaricata
  // una sola volta e tenuta in cache: spostando la mappa si scaricano solo le
  // aree mancanti. Se una tile a zoom più basso contiene già tutti i punti
  // (non aggregati), viene riusata per gli zoom più alti senza nuove richieste.
  const MIN_TZ = 3, MAX_TZ = 14;
  const POINTS_FROM_TZ = 12; // sotto questo zoom si mostrano sempre aggregati
  const TILE_LIMIT = 1500;   // anche da vicino, oltre questa soglia l'API aggrega
  const GRID = 4;            // celle di aggregazione per lato di tile
  const CACHE_MAX = 600;
  const cache = new Map();  // "z/x/y" -> {clustered, features}
  const pending = new Set();
  let generation = null;

  const lon2x = (lon, z) => Math.floor(((lon + 180) / 360) * 2 ** z);
  const lat2y = (lat, z) => {
    const r = (Math.max(-85, Math.min(85, lat)) * Math.PI) / 180;
    return Math.floor(((1 - Math.log(Math.tan(r) + 1 / Math.cos(r)) / Math.PI) / 2) * 2 ** z);
  };
  const x2lon = (x, z) => (x / 2 ** z) * 360 - 180;
  const y2lat = (y, z) => (Math.atan(Math.sinh(Math.PI * (1 - (2 * y) / 2 ** z))) * 180) / Math.PI;
  const tileBbox = (z, x, y) => [x2lon(x, z), y2lat(y + 1, z), x2lon(x + 1, z), y2lat(y, z)];

  function visibleTiles() {
    const z = Math.max(MIN_TZ, Math.min(MAX_TZ, Math.floor(map.getZoom())));
    const b = map.getBounds();
    const x0 = lon2x(Math.max(-180, b.getWest()), z), x1 = lon2x(Math.min(179.999, b.getEast()), z);
    const y0 = lat2y(b.getNorth(), z), y1 = lat2y(b.getSouth(), z);
    const tiles = [];
    for (let x = x0; x <= x1; x++) for (let y = y0; y <= y1; y++) tiles.push([z, x, y]);
    return tiles;
  }

  // Tile in cache per questa posizione: la tile stessa o un antenato con tutti i punti.
  function cached(z, x, y) {
    const own = cache.get(`${z}/${x}/${y}`);
    if (own) return own;
    for (let dz = 1; z - dz >= MIN_TZ; dz++) {
      const anc = cache.get(`${z - dz}/${x >> dz}/${y >> dz}`);
      if (anc && !anc.clustered) return anc;
    }
    return null;
  }

  function remember(key, value) {
    cache.delete(key);
    cache.set(key, value);
    while (cache.size > CACHE_MAX) cache.delete(cache.keys().next().value);
  }

  async function fetchTile(z, x, y) {
    const key = `${z}/${x}/${y}`;
    if (pending.has(key)) return;
    pending.add(key);
    try {
      const q = new URLSearchParams({ bbox: tileBbox(z, x, y).map((v) => v.toFixed(6)).join(","),
                                      limit: String(z >= POINTS_FROM_TZ ? TILE_LIMIT : 1), grid: String(GRID) });
      const res = await fetch(`${API}/v1/stations?${q}`);
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const fc = await res.json();
      if (generation !== null && fc.generation !== generation) cache.clear(); // nuovi dati sul server
      generation = fc.generation;
      remember(key, { clustered: !!fc.clustered, features: fc.features });
    } catch (err) {
      console.error(key, err);
    } finally {
      pending.delete(key);
    }
  }

  let loads = 0;
  async function update() {
    const tiles = visibleTiles();
    const missing = tiles.filter(([z, x, y]) => !cached(z, x, y));
    render();
    if (!missing.length) return;
    const loading = document.getElementById("loading");
    loading.hidden = false;
    loads++;
    // Al massimo 6 richieste in parallelo.
    const queue = missing.slice();
    await Promise.all(Array.from({ length: Math.min(6, queue.length) }, async () => {
      while (queue.length) {
        await fetchTile(...queue.shift());
        render();
      }
    }));
    if (--loads === 0) loading.hidden = true;
  }

  // ---------------------------------------------------------------- disegno
  const markers = new Map(); // chiave aggregato -> marker HTML
  let hoverPopup = null;

  function render() {
    if (!map.getSource("stations")) return;
    const seen = new Set();
    const points = [], links = [], osmpos = [];
    const clusters = [];
    const used = new Set();
    for (const [z, x, y] of visibleTiles()) {
      const t = cached(z, x, y);
      if (!t || used.has(t)) continue;
      used.add(t);
      if (t.clustered) {
        t.features.forEach((f, i) => clusters.push([`${z}/${x}/${y}/${i}`, f]));
        continue;
      }
      for (const f of t.features) {
        const p = f.properties;
        if (seen.has(p.id) || !enabled.has(p.match_type)) continue;
        seen.add(p.id);
        points.push(f);
        if (p.pun && p.osm) {
          const a = [p.pun.lon, p.pun.lat], o = [p.osm.lon, p.osm.lat];
          links.push({ type: "Feature", properties: { match_type: p.match_type },
            geometry: { type: "LineString", coordinates: [a, o] } });
          osmpos.push({ type: "Feature", properties: { match_type: p.match_type },
            geometry: { type: "Point", coordinates: o } });
        }
      }
    }
    map.getSource("stations").setData({ type: "FeatureCollection", features: points });
    map.getSource("links").setData({ type: "FeatureCollection", features: links });
    map.getSource("osmpos").setData({ type: "FeatureCollection", features: osmpos });
    renderClusters(clusters);
  }

  const MIN_SPACING = 110; // distanza minima in px tra i centri di due aggregati
  const pieRadius = (total) => Math.round(17 + 6 * Math.log10(total + 1));

  // Unisce gli aggregati che sullo schermo si sovrapporrebbero, così la mappa
  // resta leggibile a qualsiasi zoom (anche tra tile diverse).
  function mergeOnScreen(clusters) {
    const items = [];
    for (const [, f] of clusters) {
      const counts = {};
      let total = 0;
      for (const [t] of TYPES) {
        const n = enabled.has(t) ? f.properties.counts[t] || 0 : 0;
        if (n) { counts[t] = n; total += n; }
      }
      if (!total) continue;
      const [lon, lat] = f.geometry.coordinates;
      const pt = map.project([lon, lat]);
      items.push({ lon, lat, x: pt.x, y: pt.y, counts, total });
    }
    items.sort((a, b) => b.total - a.total);
    const kept = [];
    for (const it of items) {
      const host = kept.find((k) => Math.hypot(k.x - it.x, k.y - it.y) <
        Math.max(MIN_SPACING, pieRadius(k.total) + pieRadius(it.total) + 12));
      if (!host) { kept.push(it); continue; }
      const w = host.total + it.total;
      host.lon = (host.lon * host.total + it.lon * it.total) / w;
      host.lat = (host.lat * host.total + it.lat * it.total) / w;
      host.x = (host.x * host.total + it.x * it.total) / w;
      host.y = (host.y * host.total + it.y * it.total) / w;
      for (const [t, n] of Object.entries(it.counts)) host.counts[t] = (host.counts[t] || 0) + n;
      host.total = w;
    }
    return kept;
  }

  function renderClusters(clusters) {
    const keep = new Set();
    for (const c of mergeOnScreen(clusters)) {
      const counts = TYPES.map(([t]) => [t, c.counts[t] || 0]).filter(([, n]) => n > 0);
      const total = c.total, center = [c.lon, c.lat];
      const sig = `${c.lon.toFixed(5)},${c.lat.toFixed(5)}|${counts.map(([t, n]) => t + n).join(",")}`;
      keep.add(sig);
      if (markers.has(sig)) continue;
      const el = pieElement(counts, total);
      el.addEventListener("click", (e) => {
        e.stopPropagation();
        hoverPopup?.remove();
        map.easeTo({ center, zoom: Math.min(map.getZoom() + 2, 16) });
      });
      el.addEventListener("mouseenter", () => {
        hoverPopup?.remove();
        hoverPopup = new maplibregl.Popup({ closeButton: false, offset: el.offsetWidth / 2 + 4, className: "pie-popup" })
          .setLngLat(center).setHTML(pieDetails(counts, total)).addTo(map);
      });
      el.addEventListener("mouseleave", () => { hoverPopup?.remove(); hoverPopup = null; });
      markers.set(sig, new maplibregl.Marker({ element: el }).setLngLat(center).addTo(map));
    }
    for (const [sig, m] of markers) {
      if (!keep.has(sig)) { m.remove(); markers.delete(sig); }
    }
  }

  // Grafico a torta (ad anello) con il totale al centro.
  function pieElement(counts, total) {
    const r = pieRadius(total); // raggio in px
    const inner = r * 0.58;
    let angle = -Math.PI / 2, paths = "";
    for (const [t, n] of counts) {
      const frac = n / total;
      if (frac >= 0.9999) {
        paths += `<circle cx="${r}" cy="${r}" r="${(r + inner) / 2}" fill="none" stroke="${COLOR[t]}" stroke-width="${r - inner}"/>`;
        break;
      }
      const a1 = angle + frac * 2 * Math.PI, large = frac > 0.5 ? 1 : 0;
      const p = (rad, a) => `${r + rad * Math.cos(a)} ${r + rad * Math.sin(a)}`;
      paths += `<path d="M ${p(r, angle)} A ${r} ${r} 0 ${large} 1 ${p(r, a1)} L ${p(inner, a1)} A ${inner} ${inner} 0 ${large} 0 ${p(inner, angle)} Z" fill="${COLOR[t]}"/>`;
      angle = a1;
    }
    const size = r * 2;
    const el = document.createElement("div");
    el.className = "pie";
    el.innerHTML = `<svg width="${size}" height="${size}" viewBox="0 0 ${size} ${size}">${paths}
      <circle cx="${r}" cy="${r}" r="${inner}" fill="#fff"/>
      <text x="50%" y="50%" text-anchor="middle" dominant-baseline="central" font-size="${Math.max(11, Math.round(inner * 0.62))}">${NUM.format(total)}</text></svg>`;
    return el;
  }

  function pieDetails(counts, total) {
    const rows = counts.slice().sort((a, b) => b[1] - a[1]).map(([t, n]) =>
      `<tr><td><span class="sw" style="background:${COLOR[t]}"></span>${NAME[t]}</td>
       <td class="n">${PCT.format(n / total)}</td><td class="n">${NUM.format(n)}</td></tr>`).join("");
    return `<div class="pie-details"><b>${NUM.format(total)} stazioni</b><table>${rows}</table>
      <div class="hint">Clic per ingrandire</div></div>`;
  }

  // ---------------------------------------------------------------- popup stazione
  function josmTags(tags) {
    const keep = Object.entries(tags || {}).filter(([k]) => !k.startsWith("addr:") && !k.startsWith("@") && k !== "ref");
    return [["amenity", "charging_station"], ...keep].map(([k, v]) => `${k}=${v}`).join("|");
  }

  // ---------------------------------------------------------------- confronto tag
  // Stato di ogni tag: diverso, equivalente (stesso valore scritto in modo diverso),
  // mancante su OSM, solo OSM, uguale. Le differenze vengono mostrate per prime.
  const STATES = {
    diff: { icon: "≠", label: "Diverso", order: 0 },
    missing: { icon: "+", label: "Manca su OSM", order: 1 },
    equiv: { icon: "≈", label: "Equivalente", order: 2 },
    same: { icon: "✓", label: "Uguale", order: 3 },
    osm: { icon: "·", label: "Solo su OSM", order: 4 },
    pun: { icon: "·", label: "Solo nel PUN", order: 5 },
  };
  // Tag del PUN che descrivono la fonte o l'indirizzo: non sono "mancanti" su OSM.
  const PUN_META = (k) => k === "ref" || k.startsWith("addr:");

  function normValue(k, v) {
    let s = String(v).trim().toLowerCase();
    if (/output$/.test(k)) {
      const m = s.replace(",", ".").match(/[\d.]+/);
      if (m) s = String(parseFloat(m[0]) / (/kw/.test(s) || !/w/.test(s) ? 1 : 1000));
    }
    return s;
  }

  function compareTag(k, pv, ov, serverDiff) {
    if (pv == null) return "osm";
    if (ov == null) return PUN_META(k) || !serverDiff ? "pun" : "missing";
    if (normValue(k, pv) === normValue(k, ov)) return String(pv).trim() === String(ov).trim() ? "same" : "equiv";
    if (k === "operator" && !(k in serverDiff)) return "equiv"; // stesso operatore secondo gli alias
    return "diff";
  }

  function diffTable(ptags, otags, serverDiff, hasOsm) {
    const keys = [...new Set([...Object.keys(ptags), ...Object.keys(otags)])];
    if (!keys.length) return "";
    const rows = keys.map((k) => {
      let st = compareTag(k, ptags[k], otags[k], hasOsm ? serverDiff : null);
      if (!hasOsm) st = "pun";
      if (st === "pun" && !PUN_META(k) && hasOsm) st = "missing";
      return { k, st, pv: ptags[k], ov: otags[k] };
    }).sort((a, b) => STATES[a.st].order - STATES[b.st].order || a.k.localeCompare(b.k));
    const counts = {};
    rows.forEach((r) => (counts[r.st] = (counts[r.st] || 0) + 1));
    const summary = hasOsm ? ["diff", "missing", "equiv", "same"].filter((s) => counts[s])
      .map((s) => `<span class="chip ${s}">${STATES[s].icon} ${counts[s]} ${STATES[s].label}</span>`).join("") : "";
    const body = rows.map((r) => `<tr class="${r.st}" title="${STATES[r.st].label}">
        <td class="st">${STATES[r.st].icon}</td><th>${esc(r.k)}</th>
        <td>${r.pv == null ? '<span class="none">—</span>' : esc(r.pv)}</td>
        ${hasOsm ? `<td>${r.ov == null ? '<span class="none">—</span>' : esc(r.ov)}</td>` : ""}</tr>`).join("");
    return `${summary ? `<div class="chips">${summary}</div>` : ""}
      <table class="diff-table"><tr><th></th><th>Tag</th><th>PUN</th>${hasOsm ? "<th>OSM</th>" : ""}</tr>${body}</table>`;
  }

  async function openPopup(id, lngLat) {
    const popup = new maplibregl.Popup({ maxWidth: "540px" }).setLngLat(lngLat).setHTML("Caricamento…").addTo(map);
    let data;
    try {
      const res = await fetch(`${API}/v1/stations/${encodeURIComponent(id)}`);
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      data = (await res.json()).properties;
    } catch (err) {
      popup.setHTML(`Impossibile caricare i dettagli: ${esc(err.message)}`);
      return;
    }
    const pun = data.pun, osm = data.osm, diff = data.diff || {};
    // Ogni voce PUN è una stazione di ricarica: il tag è implicito nel dato di origine.
    const ptags = pun ? { amenity: "charging_station", ...pun.tags } : {}, otags = osm?.tags || {};
    const table = diffTable(ptags, otags, diff, !!osm);
    const lat = (pun || osm).lat, lon = (pun || osm).lon;
    const links = [];
    if (osm) {
      const t = OSM_TYPE[osm.type];
      links.push(`<a href="${osm.url}" target="_blank" rel="noopener">OSM ${t}/${osm.id}</a>`);
      links.push(`<a href="https://www.openstreetmap.org/edit?editor=id&${t}=${osm.id}" target="_blank" rel="noopener">Modifica in iD</a>`);
      links.push(`<a href="http://127.0.0.1:8111/load_object?objects=${osm.type}${osm.id}" target="josm">JOSM</a>`);
    } else {
      links.push(`<a href="https://www.openstreetmap.org/edit?editor=id#map=20/${lat}/${lon}" target="_blank" rel="noopener">Aggiungi in iD</a>`);
      links.push(`<a href="http://127.0.0.1:8111/add_node?lon=${lon}&lat=${lat}&addtags=${encodeURIComponent(josmTags(ptags))}" target="josm">Aggiungi in JOSM</a>`);
    }
    const cands = (data.candidates || []).map((c) =>
      `<li><a href="https://www.openstreetmap.org/${OSM_TYPE[c.osm_type]}/${c.osm_id}" target="_blank" rel="noopener">${OSM_TYPE[c.osm_type]}/${c.osm_id}</a>
       · ${NUM.format(c.distance_m)} m · punteggio ${NUM.format(c.score)}${c.taken ? " · già abbinato a un'altra stazione PUN" : ""}</li>`).join("");
    popup.setHTML(`<div class="popup">
      <h3>${esc(ptags.operator || otags.operator || otags.name || "Stazione di ricarica")}</h3>
      <span class="badge" style="background:${COLOR[data.match_type]}">${esc(NAME[data.match_type])}</span>
      ${DESC[data.match_type]}${data.distance_m != null ? ` · <b>${NUM.format(data.distance_m)} m</b> di distanza` : ""}
      ${pun ? `<div>${esc(ptags["addr:street_address"] || "")} ${esc(ptags["addr:city"] || "")} · Codice PUN <code>${esc(pun.ref)}</code></div>` : ""}
      <div class="links">${links.join("")}</div>
      ${table}
      ${cands ? `<div><b>Altri candidati OSM</b><ul>${cands}</ul></div>` : ""}
    </div>`);
  }

  // ---------------------------------------------------------------- stato e totali
  const fmtDate = (s) => (s ? DATE_FMT.format(new Date(s)) : "sconosciuto");
  async function loadStatus() {
    const el = document.getElementById("status-details");
    try {
      const s = await (await fetch(`${API}/v1/status`)).json();
      const lagMin = s.osm?.data_timestamp ? (Date.now() - new Date(s.osm.data_timestamp)) / 60000 : Infinity;
      const errors = Object.keys(s.errors || {});
      let state, text;
      if (errors.length) { state = "bad"; text = "Problema di aggiornamento: " + errors.join(", "); }
      else if (!s.conflation || (s.pending_rebuild && lagMin > 30)) { state = "updating"; text = "Aggiornamento dei dati OSM in corso"; }
      else { state = "ok"; text = "Dati aggiornati"; }
      statusEl.dataset.state = state;
      statusBtn.title = text;
      el.innerHTML = `<div class="state">${esc(text)}</div>
        <div>Dati PUN (All The Places): ${esc(s.pun?.run_id ? fmtDate(s.pun.run_end || s.pun.run_start) : "non caricati")}</div>
        <div>Dati OSM aggiornati al: ${fmtDate(s.osm?.data_timestamp)}</div>
        <div>Ultimo confronto: ${fmtDate(s.conflation?.built_at)}</div>
        ${s.warnings?.length ? `<div>${esc(s.warnings.map((w) => w.message).join("; "))}</div>` : ""}`;
    } catch (err) {
      statusEl.dataset.state = "bad";
      statusBtn.title = "API non raggiungibile";
      el.innerHTML = `<div class="state">API non raggiungibile</div><div>${esc(API)}</div>`;
    }
  }

  async function loadStats() {
    try {
      const s = await (await fetch(`${API}/v1/stats`)).json();
      for (const [t] of TYPES) {
        legendItems[t].querySelector(".count").innerHTML = ` · <b>${NUM.format(s.counts[t] || 0)}</b> in Italia`;
      }
    } catch (err) { /* i totali sono facoltativi */ }
  }

  loadStatus();
  loadStats();
  setInterval(() => { loadStatus(); loadStats(); }, 5 * 60 * 1000);
})();
