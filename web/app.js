/* CSCS (Charging Stations Completeness Status): pannello web. Plain JS + MapLibre, nessun passaggio di build. */
(function () {
  "use strict";

  const cfg = window.PUN_VIEWER_CONFIG;
  const params = new URLSearchParams(location.search);
  const API = (params.get("api") || cfg.apiUrl).replace(/\/$/, "");

  // Ogni stazione ha più categorie indipendenti:
  //  - abbinamento: come è stata trovata la corrispondenza su OSM (colore del punto);
  //  - tag: se i tag OSM sono coerenti con il PUN (anello attorno al punto);
  //  - candidati: se c'erano altri oggetti OSM altrettanto plausibili (alone viola).
  // [chiave, colore, etichetta, descrizione]
  const MATCH = [
    ["ref", "#065f46", "Trovato Per Codice", "OSM riporta gli stessi codici dei punti di ricarica (ref:EU:EVSE)"],
    ["near", "#16a34a", "Trovato Vicino", "Oggetto OSM entro 50 m"],
    ["probable", "#0891b2", "Trovato Probabile", "Tra 50 e 150 m, operatore o prese coerenti"],
    ["shared", "#2563eb", "Condiviso", "Stesso oggetto OSM di un'altra voce PUN (sito con più colonnine)"],
    ["pun_only", "#dc2626", "Solo PUN", "Assente su OpenStreetMap"],
    ["osm_only", "#64748b", "Solo OSM", "Su OpenStreetMap, assente nel PUN"],
  ];
  const TAGS = [
    ["ok", "#ffffff", "Tag Coerenti", "Nessuna differenza, o solo valori equivalenti"],
    ["missing", "#f59e0b", "Tag Mancanti Su OSM", "OSM non ha alcuni tag presenti nel PUN"],
    ["conflict", "#e11d48", "Tag In Conflitto", "Valori diversi: operatore, prese, potenza, capacità, orari o pagamento"],
    ["none", "#cbd5e1", "Senza Confronto", "Solo PUN o solo OSM: niente da confrontare"],
  ];
  const AMB = [
    ["1", "#7c3aed", "Ambiguo", "Altri oggetti OSM vicini sono candidati altrettanto plausibili"],
    ["0", "#94a3b8", "Univoco", "Un solo candidato plausibile"],
  ];
  const AMB_COLOR = "#7c3aed";
  const COLOR = Object.fromEntries(MATCH.map(([t, c]) => [t, c]));
  const NAME = Object.fromEntries([...MATCH, ...TAGS].map(([t, , n]) => [t, n]));
  const DESC = Object.fromEntries([...MATCH, ...TAGS].map(([t, , , d]) => [t, d]));
  const TAG_COLOR = Object.fromEntries(TAGS.map(([t, c]) => [t, c]));
  const OSM_TYPE = { n: "node", w: "way", r: "relation" };
  const NUM = new Intl.NumberFormat("it-IT");
  const PCT = new Intl.NumberFormat("it-IT", { style: "percent", maximumFractionDigits: 1 });
  const DATE_FMT = new Intl.DateTimeFormat("it-IT", { dateStyle: "medium", timeStyle: "short", timeZone: "Europe/Rome" });

  // Filtri: chiavi "m:<abbinamento>", "t:<tag>", "a:<0|1>". Una stazione è visibile
  // se tutte le sue categorie sono attive.
  const ALL_KEYS = [...MATCH.map(([t]) => "m:" + t), ...TAGS.map(([t]) => "t:" + t), ...AMB.map(([t]) => "a:" + t)];
  const saved = JSON.parse(localStorage.getItem("pv-filters") || "null");
  const enabled = new Set((saved || ALL_KEYS).filter((k) => ALL_KEYS.includes(k)));
  const passes = (m, t, a) => enabled.has("m:" + m) && enabled.has("t:" + (t || "none")) && enabled.has("a:" + (a ? 1 : 0));

  // Compatibilità con la versione precedente dell'API (categorie uniche).
  const OLD = { exact: ["near", ""], conflict: ["near", "conflict"], ambiguous: ["near", "", 1] };
  function normProps(p) {
    if (p.match_type in OLD) {
      const [m, t, a] = OLD[p.match_type];
      p.match_type = m; p.tag_status = p.tag_status ?? (t || null); p.ambiguous = p.ambiguous ?? !!a;
    }
    if (p.tag_status === undefined) p.tag_status = null;
    return p;
  }
  function parseCombo(key) {
    let [m, t = "", a = "0"] = key.split("|");
    if (m in OLD) { const o = OLD[m]; m = o[0]; t = t || o[1]; a = o[2] ? "1" : a; }
    return [m, t || null, a === "1"];
  }

  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  // ---------------------------------------------------------------- legenda
  // Clic sul nome: mostra/nasconde la categoria (simbolo sbiadito se nascosta).
  // Al passaggio del mouse: descrizione e totale in Italia.
  const legendEl = document.getElementById("legend");
  const legendItems = {};
  function legendGroup(title, prefix, items, swatch) {
    const h = document.createElement("div");
    h.className = "lg-title";
    h.textContent = title;
    legendEl.appendChild(h);
    for (const [t, color, name, desc] of items) {
      const key = prefix + t;
      const btn = document.createElement("button");
      btn.className = "lg-item";
      btn.type = "button";
      btn.setAttribute("aria-pressed", String(enabled.has(key)));
      btn.title = desc;
      btn.innerHTML = `${swatch(t, color)}<span class="name">${name}</span><span class="tip">${desc}<span class="count"></span></span>`;
      btn.addEventListener("click", () => {
        enabled.has(key) ? enabled.delete(key) : enabled.add(key);
        btn.setAttribute("aria-pressed", String(enabled.has(key)));
        localStorage.setItem("pv-filters", JSON.stringify([...enabled]));
        render(); // i filtri lavorano sui dati già scaricati: nessuna nuova richiesta
      });
      legendItems[key] = btn;
      legendEl.appendChild(btn);
    }
  }
  // Legenda richiudibile: chiusa di default sugli schermi piccoli.
  const MOBILE = window.matchMedia("(max-width: 640px)");
  const HOVER = window.matchMedia("(hover: hover)");
  const legendToggle = document.getElementById("legend-toggle");
  function setLegendOpen(open) {
    legendEl.hidden = !open;
    legendToggle.setAttribute("aria-expanded", String(open));
  }
  legendToggle.addEventListener("click", () => setLegendOpen(legendEl.hidden));
  setLegendOpen(!MOBILE.matches);
  const updateFilteredBadge = () =>
    (legendToggle.querySelector(".lg-filtered").hidden = ALL_KEYS.every((k) => enabled.has(k)));
  legendEl.addEventListener("click", () => setTimeout(updateFilteredBadge));
  updateFilteredBadge();

  legendGroup("Abbinamento", "m:", MATCH, (t, c) => `<span class="swatch" style="background:${c}"></span>`);
  legendGroup("Tag", "t:", TAGS, (t, c) =>
    `<span class="swatch ring${t === "none" ? " none" : ""}" style="border-color:${t === "ok" ? "#4ade80" : c}"></span>`);
  legendGroup("Candidati", "a:", AMB, (t, c) => `<span class="swatch ${t === "1" ? "halo" : "plain"}"></span>`);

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
  document.getElementById("map").addEventListener("pointerdown", () => {
    setOpen(false);
    if (MOBILE.matches) setLegendOpen(false);
  });
  document.getElementById("dump").href = `${API}/v1/dumps/latest.osm.pbf`;

  // ---------------------------------------------------------------- mappa
  const MAPTILER = !!cfg.maptilerKey;
  if (MAPTILER) {
    // Logo MapTiler con link, obbligatorio nel piano gratuito.
    const logo = document.createElement("a");
    logo.className = "maptiler-logo";
    logo.href = "https://www.maptiler.com";
    logo.target = "_blank";
    logo.rel = "noopener";
    logo.innerHTML = '<img src="https://api.maptiler.com/resources/logo.svg" alt="MapTiler logo">';
    document.body.appendChild(logo);
    document.body.classList.add("has-maptiler");
  }
  const map = new maplibregl.Map({
    container: "map",
    style: MAPTILER
      ? `https://api.maptiler.com/maps/${encodeURIComponent(cfg.maptilerMap || "openstreetmap")}/style.json?key=${encodeURIComponent(cfg.maptilerKey)}`
      : cfg.fallbackStyleUrl || cfg.styleUrl,
    center: cfg.center,
    zoom: cfg.zoom,
    hash: true,
    // Il piano gratuito MapTiler richiede l'attribuzione sempre visibile.
    attributionControl: { compact: !MAPTILER },
    // Lo stile locale usa https://basemap.invalid/ per i propri sprite e font.
    transformRequest: (url) => (url.startsWith("https://basemap.invalid/")
      ? { url: new URL("basemap/" + url.slice(24), location.href).href } : undefined),
  });
  // Se MapTiler rifiuta la richiesta (chiave limitata ad altri domini, quota esaurita),
  // si torna ai tile vettoriali ufficiali di OpenStreetMap.
  if (MAPTILER && cfg.fallbackStyleUrl) {
    let fellBack = false;
    map.on("error", (e) => {
      const status = e.error?.status;
      if (fellBack || map.isStyleLoaded() || !(status >= 400) || !/api\.maptiler\.com/.test(e.error?.url || "")) return;
      fellBack = true;
      console.warn("MapTiler non disponibile, uso la mappa di base di OpenStreetMap", status);
      document.querySelector(".maptiler-logo")?.remove();
      document.body.classList.remove("has-maptiler");
      map.setStyle(cfg.fallbackStyleUrl);
    });
  }
  map.addControl(new maplibregl.NavigationControl(), "top-right");
  map.addControl(new maplibregl.GeolocateControl({ trackUserLocation: false }), "top-right");
  map.addControl(new maplibregl.ScaleControl(), "bottom-right");

  const empty = { type: "FeatureCollection", features: [] };
  const colorExpr = ["match", ["get", "match_type"], ...MATCH.flatMap(([t, c]) => [t, c]), "#000"];
  const linkColor = ["case", ["get", "alt"], AMB_COLOR, colorExpr];

  // Punta di freccia: triangolo pieno, disegnato in alta risoluzione per ogni colore
  // (niente SDF, così i bordi restano nitidi). Misure in px CSS a icon-size 1 (zoom 20).
  const ARROW = { len: 14, wide: 11, ratio: 4 };
  const ARROW_MIN_PX = 32; // sotto questa lunghezza della linea la punta si nasconde
  function arrowImage(color) {
    const r = ARROW.ratio, w = ARROW.len * r, h = ARROW.wide * r, c = document.createElement("canvas");
    c.width = w; c.height = h;
    const g = c.getContext("2d");
    g.fillStyle = color;
    g.beginPath();
    g.moveTo(w, h / 2);
    g.lineTo(0, 0);
    g.lineTo(0, h);
    g.closePath();
    g.fill();
    return g.getImageData(0, 0, w, h);
  }

  map.on("load", () => {
    for (const [t, color] of MATCH) map.addImage("arrow-" + t, arrowImage(color), { pixelRatio: ARROW.ratio });
    map.addImage("arrow-alt", arrowImage(AMB_COLOR), { pixelRatio: ARROW.ratio });
    for (const id of ["stations", "links", "arrows", "osmpos"]) map.addSource(id, { type: "geojson", data: empty });

    // Linea continua PUN → OSM con la punta di freccia sull'oggetto OSM.
    map.addLayer({ id: "links", type: "line", source: "links",
      layout: { "line-cap": "round" },
      paint: { "line-color": linkColor, "line-width": ["interpolate", ["linear"], ["zoom"], 12, 1.5, 16, 2.5, 20, 3.5] } });
    // Tutto è calcolato dal motore della mappa a ogni fotogramma, così punta, linea e
    // nodo restano allineati anche durante lo zoom. La punta tocca il bordo del nodo OSM
    // e si nasconde quando la linea è troppo corta per contenerla.
    const zooms = [13, 14, 15, 16, 17, 18, 19, 20, 21, 22];
    map.addLayer({ id: "arrows", type: "symbol", source: "arrows", minzoom: 13,
      layout: { "icon-image": ["case", ["get", "alt"], "arrow-alt", ["concat", "arrow-", ["get", "match_type"]]],
                "icon-anchor": "right", "icon-rotate": ["get", "rot"],
                "icon-rotation-alignment": "map", "icon-pitch-alignment": "map",
                "icon-allow-overlap": true, "icon-ignore-placement": true,
                "icon-size": ["interpolate", ["linear"], ["zoom"], 13, 0.6, 16, 0.8, 20, 1],
                // distanza punta-centro = raggio + bordo del nodo OSM, in unità dell'icona
                "icon-offset": ["interpolate", ["linear"], ["zoom"], 13, ["literal", [-12, 0]], 16, ["literal", [-10.6, 0]], 20, ["literal", [-8.5, 0]]] },
      paint: { "icon-opacity": ["step", ["zoom"], 0,
        ...zooms.flatMap((z) => [z, ["case", [">=", ["get", "l0"], ARROW_MIN_PX / 2 ** z], 1, 0]])] } });
    // Nodo OSM di arrivo: cerchio bianco bordato del colore dell'abbinamento.
    map.addLayer({ id: "osmpos", type: "circle", source: "osmpos",
      paint: { "circle-radius": ["interpolate", ["linear"], ["zoom"], 10, 3.5, 16, 6],
               "circle-color": "#fff", "circle-stroke-width": 2.5, "circle-stroke-color": linkColor } });
    // Alone viola per le stazioni ambigue.
    map.addLayer({ id: "halo", type: "circle", source: "stations", filter: ["==", ["get", "ambiguous"], true],
      paint: { "circle-radius": ["interpolate", ["linear"], ["zoom"], 8, 9, 13, 12, 17, 16],
               "circle-color": "rgba(124,58,237,0.12)", "circle-stroke-width": 2, "circle-stroke-color": AMB_COLOR } });
    // Stazione (posizione PUN, o OSM per "Solo OSM"): colore = abbinamento, anello = stato dei tag.
    map.addLayer({ id: "stations", type: "circle", source: "stations",
      paint: {
        "circle-radius": ["interpolate", ["linear"], ["zoom"], 8, 5, 13, 7, 17, 10],
        "circle-color": colorExpr,
        "circle-stroke-width": ["match", ["get", "tag_status"], ["missing", "conflict"], 3, 1.5],
        "circle-stroke-color": ["match", ["get", "tag_status"], "missing", TAG_COLOR.missing, "conflict", TAG_COLOR.conflict, "#fff"],
      } });

    for (const layer of ["stations", "osmpos"]) {
      map.on("mouseenter", layer, () => (map.getCanvas().style.cursor = "pointer"));
      map.on("mouseleave", layer, () => (map.getCanvas().style.cursor = ""));
    }
    // Il nodo OSM apre lo stesso popup della stazione PUN collegata.
    map.on("click", (e) => {
      const f = map.queryRenderedFeatures(e.point, { layers: ["stations", "osmpos"] })[0];
      if (f) openPopup(f.properties.id, e.lngLat);
    });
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
      if (!fc.clustered) fc.features.forEach((f) => normProps(f.properties));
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

  // Direzione (gradi da nord, in senso orario) da a verso b, in proiezione mercatore.
  function bearing(a, b) {
    const pa = maplibregl.MercatorCoordinate.fromLngLat(a), pb = maplibregl.MercatorCoordinate.fromLngLat(b);
    return (Math.atan2(pb.x - pa.x, -(pb.y - pa.y)) * 180) / Math.PI;
  }

  function addLink(out, id, mtype, from, to, alt) {
    const props = { id, match_type: mtype, alt };
    out.links.push({ type: "Feature", properties: props, geometry: { type: "LineString", coordinates: [from, to] } });
    out.osmpos.push({ type: "Feature", properties: props, geometry: { type: "Point", coordinates: to } });
    // l0: lunghezza della linea in pixel a zoom 0 (mondo di 512 px), per nascondere la punta se non ci sta.
    const pa = maplibregl.MercatorCoordinate.fromLngLat(from), pb = maplibregl.MercatorCoordinate.fromLngLat(to);
    const l0 = Math.hypot(pb.x - pa.x, pb.y - pa.y) * 512;
    out.arrows.push({ type: "Feature", properties: { ...props, rot: bearing(from, to) - 90, l0 },
      geometry: { type: "Point", coordinates: to } });
  }

  function render() {
    if (!map.getSource("stations")) return;
    const seen = new Set();
    const points = [], out = { links: [], arrows: [], osmpos: [] };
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
        if (seen.has(p.id) || !passes(p.match_type, p.tag_status, p.ambiguous)) continue;
        seen.add(p.id);
        points.push(f);
        if (!p.pun) continue;
        const from = [p.pun.lon, p.pun.lat];
        if (p.osm) addLink(out, p.id, p.match_type, from, [p.osm.lon, p.osm.lat], false);
        // Stazione ambigua: una freccia verso ogni altro candidato OSM.
        if (p.ambiguous) for (const c of p.candidates || []) addLink(out, p.id, p.match_type, from, [c.lon, c.lat], true);
      }
    }
    map.getSource("stations").setData({ type: "FeatureCollection", features: points });
    for (const k of ["links", "arrows", "osmpos"]) map.getSource(k).setData({ type: "FeatureCollection", features: out[k] });
    renderClusters(clusters);
  }

  const MIN_SPACING = 110; // distanza minima in px tra i centri di due aggregati
  const pieRadius = (total) => Math.round(21 + 7 * Math.log10(total + 1));

  // Unisce gli aggregati che sullo schermo si sovrapporrebbero, così la mappa
  // resta leggibile a qualsiasi zoom (anche tra tile diverse).
  function mergeOnScreen(clusters) {
    const items = [];
    for (const [, f] of clusters) {
      const counts = {}, tags = {};
      let total = 0, amb = 0;
      for (const [key, n] of Object.entries(f.properties.counts)) {
        const [m, t, a] = parseCombo(key);
        if (!n || !passes(m, t, a)) continue;
        counts[m] = (counts[m] || 0) + n;
        tags[t || "none"] = (tags[t || "none"] || 0) + n;
        if (a) amb += n;
        total += n;
      }
      if (!total) continue;
      const [lon, lat] = f.geometry.coordinates;
      const pt = map.project([lon, lat]);
      items.push({ lon, lat, x: pt.x, y: pt.y, counts, tags, amb, total });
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
      for (const [t, n] of Object.entries(it.tags)) host.tags[t] = (host.tags[t] || 0) + n;
      host.amb += it.amb;
      host.total = w;
    }
    return kept;
  }

  function renderClusters(clusters) {
    const keep = new Set();
    for (const c of mergeOnScreen(clusters)) {
      const counts = MATCH.map(([t]) => [t, c.counts[t] || 0]).filter(([, n]) => n > 0);
      const total = c.total, center = [c.lon, c.lat];
      const sig = `${c.lon.toFixed(5)},${c.lat.toFixed(5)}|${counts.map(([t, n]) => t + n).join(",")}|` +
        `${Object.entries(c.tags).map(([t, n]) => t + n).join(",")}|${c.amb}`;
      keep.add(sig);
      if (markers.has(sig)) continue;
      const el = pieElement(counts, c.tags, c.amb, total);
      el.addEventListener("click", (e) => {
        e.stopPropagation();
        hoverPopup?.remove();
        map.easeTo({ center, zoom: Math.min(map.getZoom() + 2, 16) });
      });
      el.addEventListener("pointerenter", (e) => {
        if (e.pointerType !== "mouse" || !HOVER.matches) return; // al tocco: solo ingrandimento
        hoverPopup?.remove();
        hoverPopup = new maplibregl.Popup({ closeButton: false, offset: el.offsetWidth / 2 + 4, className: "pie-popup" })
          .setLngLat(center).setHTML(pieDetails(counts, c.tags, c.amb, total)).addTo(map);
      });
      el.addEventListener("pointerleave", () => { hoverPopup?.remove(); hoverPopup = null; });
      markers.set(sig, new maplibregl.Marker({ element: el }).setLngLat(center).addTo(map));
    }
    for (const [sig, m] of markers) {
      if (!keep.has(sig)) { m.remove(); markers.delete(sig); }
    }
  }

  // Grafico ad anelli concentrici con il totale al centro:
  //  esterno = abbinamento, centrale = stato dei tag, interno = stazioni ambigue.
  const PIE_TAG_COLOR = { ok: "#4ade80", missing: TAG_COLOR.missing, conflict: TAG_COLOR.conflict, none: "#e2e8f0" };
  function ring(r, outer, inner, parts, total) {
    let angle = -Math.PI / 2, out = "";
    const p = (rad, a) => `${(r + rad * Math.cos(a)).toFixed(2)} ${(r + rad * Math.sin(a)).toFixed(2)}`;
    for (const [color, n] of parts) {
      const frac = n / total;
      if (frac <= 0) continue;
      if (frac >= 0.9999) {
        out += `<circle cx="${r}" cy="${r}" r="${(outer + inner) / 2}" fill="none" stroke="${color}" stroke-width="${outer - inner}"/>`;
        break;
      }
      const a1 = angle + frac * 2 * Math.PI, large = frac > 0.5 ? 1 : 0;
      out += `<path d="M ${p(outer, angle)} A ${outer} ${outer} 0 ${large} 1 ${p(outer, a1)} L ${p(inner, a1)} A ${inner} ${inner} 0 ${large} 0 ${p(inner, angle)} Z" fill="${color}"/>`;
      angle = a1;
    }
    return out;
  }

  function pieElement(counts, tags, amb, total) {
    const r = pieRadius(total); // raggio in px
    const r1 = r * 0.74, r2 = r * 0.56, r3 = r * 0.47; // limiti degli anelli
    const tagParts = TAGS.map(([t]) => [PIE_TAG_COLOR[t], tags[t] || 0]);
    const paths = ring(r, r, r1 + 1, counts.map(([t, n]) => [COLOR[t], n]), total)
      + ring(r, r1, r2 + 1, tagParts, total)
      + `<circle cx="${r}" cy="${r}" r="${(r2 + r3) / 2}" fill="none" stroke="#f1f5f9" stroke-width="${r2 - r3}"/>`
      + ring(r, r2, r3, [[AMB_COLOR, amb]], total);
    const size = r * 2;
    const el = document.createElement("div");
    el.className = "pie";
    el.innerHTML = `<svg width="${size}" height="${size}" viewBox="0 0 ${size} ${size}">
      <circle cx="${r}" cy="${r}" r="${r}" fill="#fff"/>${paths}
      <text x="50%" y="50%" text-anchor="middle" dominant-baseline="central" font-size="${Math.max(10, Math.round(r3 * 0.68))}">${NUM.format(total)}</text></svg>`;
    return el;
  }

  function pieDetails(counts, tags, amb, total) {
    const row = (sw, name, n) => `<tr><td>${sw}${name}</td><td class="n">${PCT.format(n / total)}</td><td class="n">${NUM.format(n)}</td></tr>`;
    const m = counts.slice().sort((a, b) => b[1] - a[1])
      .map(([t, n]) => row(`<span class="sw" style="background:${COLOR[t]}"></span>`, NAME[t], n)).join("");
    const t = TAGS.filter(([k]) => tags[k])
      .map(([k]) => row(`<span class="sw ring" style="border-color:${PIE_TAG_COLOR[k]}"></span>`, NAME[k], tags[k])).join("");
    const a = amb ? row(`<span class="sw halo"></span>`, "Ambiguo", amb) : "";
    return `<div class="pie-details"><b>${NUM.format(total)} stazioni</b><table>${m}
      ${t || a ? `<tr class="sep"><td colspan="3"></td></tr>${t}${a}` : ""}</table>
      <div class="hint">Clic per ingrandire</div></div>`;
  }

  // ---------------------------------------------------------------- popup stazione
  // Indirizzo PUN normalizzato (via con DUG, numero civico), o il testo del PUN.
  function address(ptags) {
    const street = ptags["addr:street"];
    if (!street) return ptags["addr:street_address"] || "";
    return ptags["addr:housenumber"] ? `${street}, ${ptags["addr:housenumber"]}` : street;
  }
  // ---------------------------------------------------------------- editor
  // Tag proposti per OSM a partire dal PUN: niente indirizzo né metadati. Gli
  // identificativi dei punti di ricarica (ref:EU:EVSE) permettono al prossimo
  // confronto di abbinare la stazione "per codice".
  function proposedTags(ptags) {
    const out = { amenity: "charging_station" };
    for (const [k, v] of Object.entries(ptags || {})) {
      if (k.startsWith("addr:") || k.startsWith("@") || k === "ref" || v == null || v === "") continue;
      if (String(v).length > 255) continue; // limite OSM: liste EVSE troppo lunghe vanno divise a mano
      out[k] = String(v);
    }
    return out;
  }
  const CHANGESET = {
    comment: "Stazioni di ricarica: dati dalla Piattaforma Unica Nazionale (PUN) tramite CSCS",
    source: "PUN (Piattaforma Unica Nazionale)",
    hashtags: "#CSCS",
  };
  const tagText = (tags) => Object.entries(tags).map(([k, v]) => `${k}=${v}`).join("\n");
  const josmTagParam = (tags) => encodeURIComponent(Object.entries(tags).map(([k, v]) => `${k}=${v}`).join("|"));
  const idHash = (extra) => new URLSearchParams({ ...extra, ...CHANGESET }).toString().replace(/\+/g, "%20");
  const JOSM = "http://127.0.0.1:8111";

  // JOSM: scarica l'area (con commento e fonte del changeset), poi esegue il comando.
  async function josm(lat, lon, then) {
    const d = 0.0008;
    const f = (v) => (+v).toFixed(6);
    const q = new URLSearchParams({ left: f(lon - d), right: f(+lon + d), bottom: f(lat - d), top: f(+lat + d),
      changeset_comment: CHANGESET.comment, changeset_source: CHANGESET.source, changeset_hashtags: CHANGESET.hashtags });
    try {
      await fetch(`${JOSM}/load_and_zoom?${q}${then.select ? `&select=${then.select}` : ""}${then.addtags ? `&addtags=${then.addtags}` : ""}`, { mode: "no-cors" });
      if (then.addNode) await fetch(`${JOSM}/add_node?lon=${lon}&lat=${lat}&addtags=${then.addNode}`, { mode: "no-cors" });
      return true;
    } catch (err) {
      return false;
    }
  }

  // Pulsanti nel popup/pannello (delegati: il contenuto viene ricreato a ogni apertura).
  document.addEventListener("click", async (e) => {
    const b = e.target.closest("[data-josm],[data-copy]");
    if (!b) return;
    e.preventDefault();
    if (b.dataset.copy != null) {
      // Prima copia (la pagina deve avere il focus), poi apri iD in una nuova scheda.
      let ok = true;
      try { await navigator.clipboard.writeText(b.dataset.copy); } catch (err) { ok = false; }
      if (b.dataset.open) {
        const win = window.open(b.dataset.open, "_blank");
        if (win) win.opener = null; else location.href = b.dataset.open;
      }
      flash(b, ok ? (b.dataset.open ? "Tag copiati: incollali in iD ✓" : "Copiati ✓") : "Copia dei tag non riuscita");
      return;
    }
    const o = JSON.parse(b.dataset.josm);
    flash(b, (await josm(o.lat, o.lon, o)) ? "Inviato a JOSM ✓" : "JOSM non risponde (controllo remoto attivo?)");
  });
  function flash(el, text) {
    const old = el.dataset.label || (el.dataset.label = el.textContent);
    el.textContent = text;
    setTimeout(() => (el.textContent = old), 2500);
  }


  // ---------------------------------------------------------------- confronto tag
  // Lo stato di ogni tag arriva dal server (stesse regole usate per le categorie):
  // in conflitto, mancante su OSM, PUN inferiore (compatibile), equivalente, uguale.
  const STATES = {
    conflict: { icon: "≠", label: "In conflitto", order: 0 },
    missing: { icon: "+", label: "Manca su OSM", order: 1 },
    partial: { icon: "◐", label: "In parte su OSM", order: 2 },
    fewer: { icon: "≤", label: "Meno nel PUN (compatibile)", order: 3 },
    equiv: { icon: "≈", label: "Equivalente", order: 4 },
    same: { icon: "✓", label: "Uguale", order: 5 },
    osm: { icon: "·", label: "Solo su OSM", order: 6 },
    pun: { icon: "·", label: "Solo nel PUN", order: 7 },
  };

  function diffTable(ptags, otags, serverDiff, hasOsm) {
    const keys = [...new Set([...Object.keys(ptags), ...Object.keys(otags)])];
    if (!keys.length) return "";
    const rows = keys.map((k) => {
      const pv = ptags[k], ov = otags[k], d = serverDiff[k];
      let st;
      if (!hasOsm) st = "pun";
      else if (d) st = { diff: "conflict" }[d[2]] || d[2] || "conflict"; // [pun, osm, stato]
      else if (pv == null) st = "osm";
      else if (ov == null) st = "pun";
      else st = String(pv).trim() === String(ov).trim() ? "same" : "equiv";
      // Per i siti condivisi il server confronta la somma delle voci PUN.
      const site = d && d[0] != null && String(d[0]) !== String(pv) ? d[0] : null;
      return { k, st: STATES[st] ? st : "conflict", pv, ov, site };
    }).sort((a, b) => STATES[a.st].order - STATES[b.st].order || a.k.localeCompare(b.k));
    const counts = {};
    rows.forEach((r) => (counts[r.st] = (counts[r.st] || 0) + 1));
    const summary = hasOsm ? ["conflict", "missing", "partial", "fewer", "equiv", "same"].filter((s) => counts[s])
      .map((s) => `<span class="chip ${s}">${STATES[s].icon} ${counts[s]} ${STATES[s].label}</span>`).join("") : "";
    const none = '<span class="none">—</span>';
    const body = rows.map((r) => `<tr class="${r.st}" title="${STATES[r.st].label}">
        <td class="st">${STATES[r.st].icon}</td><th>${wikiKey(r.k, r.ov ?? r.pv)}</th>
        <td>${r.pv == null ? none : esc(r.pv)}${r.site != null ? ` <span class="site" title="Somma delle voci PUN dello stesso sito">(sito: ${esc(r.site)})</span>` : ""}</td>
        ${hasOsm ? `<td>${r.ov == null ? none : esc(r.ov)}</td>` : ""}</tr>`).join("");
    return `${summary ? `<div class="chips">${summary}</div>` : ""}
      <table class="diff-table"><tr><th></th><th>Tag</th><th>PUN</th>${hasOsm ? "<th>OSM</th>" : ""}</tr>${body}</table>`;
  }

  // ---------------------------------------------------------------- wiki OSM
  // Ogni chiave della tabella rimanda alla sua pagina nella wiki di OSM; come in iD
  // l'anteprima (descrizione, immagine, stato) viene dagli elementi Wikibase della
  // wiki: al passaggio del mouse sui computer, con il pulsante ⓘ sui touch screen.
  const WIKI = "https://wiki.openstreetmap.org";
  const WIKI_STATUS = { Q13: "de facto", Q14: "in uso", Q15: "approvato", Q16: "rifiutato", Q17: "in votazione",
    Q18: "bozza", Q19: "abbandonato", Q20: "proposto", Q5061: "deprecato" };
  const wikiUrl = (title) => `${WIKI}/wiki/${encodeURIComponent(title.replace(/ /g, "_")).replace(/%3A/g, ":").replace(/%3D/g, "=")}`;
  const wikiNorm = (t) => t.replace(/_/g, " ").replace(/^(\w)/, (c) => c.toUpperCase());

  function wikiKey(k, v) {
    const a = { k, v: v == null ? "" : String(v) };
    return `<a class="wiki-k" href="${esc(wikiUrl(`Key:${k}`))}" target="_blank" rel="noopener" data-wiki="${esc(JSON.stringify(a))}">${esc(k)}</a>`
      + `<button type="button" class="wiki-i" aria-label="Informazioni sul tag ${esc(k)}" title="Informazioni sul tag">ⓘ</button>`;
  }

  // Pagine candidate, dalla più specifica: Tag:k=v, Key:k e poi le chiavi "madri"
  // (socket:type2:output → socket:type2 → socket) per le sottochiavi senza pagina.
  function wikiTitles(k, v) {
    const t = [];
    if (v && !v.includes(";") && v.length <= 100) t.push(`Tag:${k}=${v}`);
    const parts = k.split(":");
    for (let i = parts.length; i > 0 && t.length < 5; i--) t.push(`Key:${parts.slice(0, i).join(":")}`);
    return t;
  }

  const wikiCache = new Map();
  function wikiInfo(k, v) {
    const key = `${k}\u0000${v}`;
    if (!wikiCache.has(key)) wikiCache.set(key, wikiFetch(k, v).catch((err) => { wikiCache.delete(key); throw err; }));
    return wikiCache.get(key);
  }
  async function wikiFetch(k, v) {
    const titles = wikiTitles(k, v);
    const q = new URLSearchParams({ action: "wbgetentities", sites: "wiki", titles: titles.join("|"),
      props: "descriptions|claims|sitelinks", languages: "it|en", languagefallback: "1",
      origin: "*", format: "json", formatversion: "2" });
    const res = await fetch(`${WIKI}/w/api.php?${q}`);
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const byTitle = {};
    for (const e of Object.values((await res.json()).entities || {}))
      if (!e.missing && e.sitelinks?.wiki) byTitle[wikiNorm(e.sitelinks.wiki.title)] = e;
    const i = titles.findIndex((t) => byTitle[wikiNorm(t)]);
    if (i < 0) return null;
    const e = byTitle[wikiNorm(titles[i])], claims = e.claims || {};
    const val = (p) => claims[p]?.[0]?.mainsnak?.datavalue?.value;
    // P31: pagina della documentazione per lingua (italiana se c'è); P4/P28: immagine; P6: stato.
    const docs = (claims.P31 || []).map((c) => c.mainsnak?.datavalue?.value).filter(Boolean);
    const doc = docs.find((d) => d.language === "it") || docs.find((d) => d.language === "en");
    let image = null;
    if (val("P4")) image = `https://commons.wikimedia.org/w/index.php?title=Special:Redirect/file/${encodeURIComponent(val("P4"))}&width=240`;
    else if (val("P28")) image = `${WIKI}/w/index.php?title=Special:Redirect/file/${encodeURIComponent(val("P28"))}&width=240`;
    const title = e.sitelinks.wiki.title;
    return { title, exact: i === 0 || (i === 1 && titles[0].startsWith("Tag:")),
      url: wikiUrl(doc ? doc.text : title), description: e.descriptions?.it?.value || e.descriptions?.en?.value || "",
      image, status: WIKI_STATUS[val("P6")?.id] || null };
  }

  function wikiCardHTML(info, k) {
    if (!info) return `<div class="wiki-card"><div class="wiki-desc">Nessuna documentazione per <b>${esc(k)}</b> nella wiki di OSM.</div>
      <a href="${esc(wikiUrl(`Key:${k}`))}" target="_blank" rel="noopener">Cerca nella wiki →</a></div>`;
    return `<div class="wiki-card">
      ${info.image ? `<img src="${esc(info.image)}" alt="" loading="lazy" onerror="this.remove()">` : ""}
      <div class="wiki-title">${esc(info.title)}${info.status ? ` <span class="wiki-status">${esc(info.status)}</span>` : ""}</div>
      ${info.exact ? "" : `<div class="wiki-note">Nessuna pagina per ${esc(k)}: documentazione della chiave più generica.</div>`}
      ${info.description ? `<div class="wiki-desc">${esc(info.description)}</div>` : ""}
      <a href="${esc(info.url)}" target="_blank" rel="noopener">Apri nella wiki di OSM →</a></div>`;
  }

  async function wikiFill(link, target) {
    const { k, v } = JSON.parse(link.dataset.wiki);
    target.innerHTML = '<div class="wiki-card"><div class="wiki-desc">Caricamento…</div></div>';
    let info;
    try { info = await wikiInfo(k, v); } catch (err) {
      target.innerHTML = `<div class="wiki-card"><div class="wiki-desc">Wiki di OSM non raggiungibile (${esc(err.message)}).</div></div>`;
      return;
    }
    if (info) link.href = info.url;
    target.innerHTML = wikiCardHTML(info, k);
  }

  // Touch: ⓘ apre/chiude l'anteprima in una riga sotto il tag, come in iD.
  document.addEventListener("click", (e) => {
    const b = e.target.closest(".wiki-i");
    if (!b) return;
    e.preventDefault();
    const tr = b.closest("tr"), next = tr.nextElementSibling;
    if (next?.classList.contains("wiki-row")) { next.remove(); b.classList.remove("on"); return; }
    const row = document.createElement("tr");
    row.className = "wiki-row";
    row.innerHTML = `<td colspan="${tr.children.length}"></td>`;
    tr.after(row);
    b.classList.add("on");
    wikiFill(b.previousElementSibling, row.firstChild);
  });

  // Mouse: anteprima fluttuante dopo un breve indugio sul nome del tag.
  if (HOVER.matches) {
    const tip = document.createElement("div");
    tip.className = "wiki-tip";
    tip.hidden = true;
    document.body.appendChild(tip);
    let showT, hideT, cur = null;
    const hide = () => { clearTimeout(showT); hideT = setTimeout(() => { tip.hidden = true; cur = null; }, 150); };
    tip.addEventListener("mouseenter", () => clearTimeout(hideT));
    tip.addEventListener("mouseleave", hide);
    // Lo scorrimento del popup sposterebbe il tag sotto l'anteprima: meglio chiuderla.
    document.addEventListener("scroll", (e) => { if (!tip.contains(e.target)) { tip.hidden = true; cur = null; } }, true);
    document.addEventListener("mouseover", (e) => {
      const a = e.target.closest?.(".wiki-k");
      if (!a || a === cur) return;
      clearTimeout(hideT); clearTimeout(showT);
      showT = setTimeout(() => {
        cur = a;
        const r = a.getBoundingClientRect();
        tip.hidden = false;
        tip.style.left = `${Math.max(8, Math.min(r.left, innerWidth - tip.offsetWidth - 8))}px`;
        const below = r.bottom + 6, h = 260;
        tip.style.top = below + h < innerHeight ? `${below}px` : "";
        tip.style.bottom = below + h < innerHeight ? "" : `${innerHeight - r.top + 6}px`;
        wikiFill(a, tip).then(() => { tip.style.left = `${Math.max(8, Math.min(r.left, innerWidth - tip.offsetWidth - 8))}px`; });
      }, 300);
    });
    document.addEventListener("mouseout", (e) => {
      const a = e.target.closest?.(".wiki-k");
      if (a && !a.contains(e.relatedTarget)) hide();
    });
  }

  function badges(d) {
    const out = [`<span class="badge" style="background:${COLOR[d.match_type]}" title="${esc(DESC[d.match_type])}">${esc(NAME[d.match_type])}</span>`];
    if (d.tag_status) {
      const c = d.tag_status === "ok" ? "#16a34a" : TAG_COLOR[d.tag_status];
      out.push(`<span class="badge" style="background:${c}" title="${esc(DESC[d.tag_status])}">${esc(NAME[d.tag_status])}</span>`);
    }
    if (d.ambiguous) out.push(`<span class="badge" style="background:${AMB_COLOR}" title="${esc(AMB[0][3])}">Ambiguo</span>`);
    return out.join(" ");
  }

  // Pannello dal basso per i telefoni: stessa interfaccia minima di un Popup.
  const sheetEl = document.getElementById("sheet"), sheetBody = document.getElementById("sheet-body");
  const closeSheet = () => { sheetEl.hidden = true; sheetBody.innerHTML = ""; };
  document.getElementById("sheet-close").addEventListener("click", closeSheet);
  document.addEventListener("keydown", (e) => e.key === "Escape" && closeSheet());
  function openSheet(lngLat) {
    sheetEl.hidden = false;
    // Sposta la mappa perché la stazione resti visibile sopra il pannello.
    // (il pannello occupa al massimo il 62% dell'altezza: la stazione va al centro della parte libera)
    map.easeTo({ center: lngLat, offset: [0, -map.getContainer().clientHeight * 0.31], duration: 300 });
    return { setHTML(h) { sheetBody.innerHTML = h; sheetBody.scrollTop = 0; return this; } };
  }

  async function openPopup(id, lngLat) {
    const popup = MOBILE.matches ? openSheet(lngLat).setHTML("Caricamento…")
      : new maplibregl.Popup({ maxWidth: "540px" }).setLngLat(lngLat).setHTML("Caricamento…").addTo(map);
    let data;
    try {
      const res = await fetch(`${API}/v1/stations/${encodeURIComponent(id)}`);
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      data = normProps((await res.json()).properties);
    } catch (err) {
      popup.setHTML(`Impossibile caricare i dettagli: ${esc(err.message)}`);
      return;
    }
    const pun = data.pun, osm = data.osm, diff = data.diff || {};
    // Ogni voce PUN è una stazione di ricarica: il tag è implicito nel dato di origine.
    const ptags = pun ? { amenity: "charging_station", ...pun.tags } : {}, otags = osm?.tags || {};
    const table = diffTable(ptags, otags, diff, !!osm);
    const lat = (pun || osm).lat, lon = (pun || osm).lon;
    const links = [], editors = [];
    const attr = (o) => esc(JSON.stringify(o));
    if (osm) {
      const t = OSM_TYPE[osm.type];
      // Solo i tag che mancano su OSM: i valori in conflitto vanno controllati a mano.
      const missing = Object.fromEntries(Object.entries(diff)
        .filter(([, d]) => d[2] === "missing" && String(d[0]).length <= 255).map(([k, d]) => [k, String(d[0])]));
      const n = Object.keys(missing).length;
      links.push(`<a href="${osm.url}" target="_blank" rel="noopener">OSM ${t}/${osm.id}</a>`);
      const idUrl = `https://www.openstreetmap.org/edit?editor=id&${t}=${osm.id}#${idHash({})}`;
      editors.push(`<button type="button" class="ed" data-josm="${attr({ lat: osm.lat, lon: osm.lon, select: `${t}${osm.id}`,
        addtags: n ? josmTagParam(missing) : "" })}">${n ? `JOSM: aggiungi ${n} tag mancanti` : "Apri in JOSM"}</button>`);
      editors.push(n
        ? `<button type="button" class="ed" data-open="${esc(idUrl)}" data-copy="${esc(tagText(missing))}" title="Apre iD e copia i tag mancanti, da incollare nella vista testo dei tag">iD: aggiungi ${n} tag mancanti</button>`
        : `<a class="ed" href="${esc(idUrl)}" target="_blank" rel="noopener">Modifica in iD</a>`);
    } else if (pun) {
      const tags = proposedTags(pun.tags);

      editors.push(`<button type="button" class="ed primary" data-josm="${attr({ lat, lon, addNode: josmTagParam(tags) })}">Aggiungi in JOSM con tutti i tag</button>`);
      editors.push(`<button type="button" class="ed" data-open="${esc(`https://www.openstreetmap.org/edit?editor=id#${idHash({ map: `20/${lat}/${lon}` })}`)}"
        data-copy="${esc(tagText(tags))}" title="Apre iD sul punto e copia i tag: aggiungi un punto e incollali nella vista testo dei tag">Aggiungi in iD con tutti i tag</button>`);
    } else {
      links.push(`<a href="https://www.openstreetmap.org/edit?editor=id#map=20/${lat}/${lon}" target="_blank" rel="noopener">Modifica in iD</a>`);
    }
    const cands = (data.candidates || []).map((c) =>
      `<li><a href="https://www.openstreetmap.org/${OSM_TYPE[c.osm_type]}/${c.osm_id}" target="_blank" rel="noopener">${OSM_TYPE[c.osm_type]}/${c.osm_id}</a>
       · ${NUM.format(c.distance_m)} m${c.operator ? ` · ${esc(c.operator)}` : ""}${c.taken ? " · già abbinato a un'altra stazione PUN" : ""}</li>`).join("");
    const candTitle = data.ambiguous ? "Altri candidati OSM altrettanto plausibili" : "Oggetti OSM più vicini";
    popup.setHTML(`<div class="popup">
      <h3>${esc(ptags.operator || otags.operator || otags.name || "Stazione di ricarica")}</h3>
      <div class="badges">${badges(data)}</div>
      <div>${DESC[data.match_type]}${data.distance_m != null ? ` · <b>${NUM.format(data.distance_m)} m</b> di distanza` : ""}</div>
      ${pun ? `<div>${esc(address(ptags))} ${esc(ptags["addr:city"] || "")} · ${ptags.capacity ? `${esc(ptags.capacity)} ${ptags.capacity === "1" ? "punto" : "punti"} di ricarica` : "Stazione PUN"}</div>` : ""}
      <div class="links">${links.join("")}</div>
      ${editors.length ? `<div class="editors">${editors.join("")}</div>` : ""}
      ${table}
      ${cands ? `<div class="cands"><b>${candTitle}</b><ul>${cands}</ul></div>` : ""}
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
      else if (s.osm?.feed_status && s.osm.feed_status !== "ready") { state = "updating"; text = "Importazione dei dati OSM in corso"; }
      else if (!s.conflation || (s.pending_rebuild && lagMin > 30)) { state = "updating"; text = "Aggiornamento dei dati OSM in corso"; }
      else { state = "ok"; text = "Dati aggiornati"; }
      statusEl.dataset.state = state;
      statusBtn.title = text;
      el.innerHTML = `<div class="state">${esc(text)}</div>
        <div>Dati PUN aggiornati al${s.pun?.source === "atp" ? " (tramite All The Places)" : ""}: ${esc(s.pun?.run_id ? fmtDate(s.pun.run_end || s.pun.run_start) : "non caricati")}</div>
        <div>Dati OSM aggiornati al: ${fmtDate(s.osm?.data_timestamp)}</div>
        <div>Confronto aggiornato ai dati OSM del: ${fmtDate(s.current_as_of || s.conflation?.built_at)}</div>
        <div>Ultimo ricalcolo: ${fmtDate(s.conflation?.built_at)}</div>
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
      const set = (key, n) => {
        if (legendItems[key]) legendItems[key].querySelector(".count").innerHTML = ` · <b>${NUM.format(n || 0)}</b> in Italia`;
      };
      const total = Object.values(s.counts || {}).reduce((a, b) => a + b, 0);
      for (const [t] of MATCH) set("m:" + t, s.counts[t]);
      if (s.tag_counts) {
        const tc = s.tag_counts;
        for (const [t] of TAGS) set("t:" + t, t === "none" ? (s.counts.pun_only || 0) + (s.counts.osm_only || 0) : tc[t]);
        set("a:1", s.ambiguous);
        set("a:0", total - (s.ambiguous || 0));
      }
    } catch (err) { /* i totali sono facoltativi */ }
  }

  loadStatus();
  loadStats();
  setInterval(() => { loadStatus(); loadStats(); }, 5 * 60 * 1000);
})();
