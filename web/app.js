/* CSCS (Charging Stations Completeness Status): pannello web. Plain JS + MapLibre, nessun passaggio di build. */
(function () {
  "use strict";

  const { esc, HOVER, wikiKey, flash } = UI; // interfaccia comune (ui.js)

  const cfg = window.PUN_VIEWER_CONFIG;
  const params = new URLSearchParams(location.search);
  const API = (params.get("api") || cfg.apiUrl).replace(/\/$/, "");

  // Ogni stazione ha più categorie indipendenti:
  //  - abbinamento: come è stata trovata la corrispondenza su OSM (colore del punto);
  //  - tag: se i tag OSM sono coerenti con il PUN (anello attorno al punto);
  //  - ambigua: se c'erano altri oggetti OSM altrettanto plausibili (alone viola).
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
    ["ok", "#4ade80", "Tag Coerenti", "Nessuna differenza, o solo valori equivalenti"],
    ["missing", "#f59e0b", "Tag Mancanti Su OSM", "OSM non ha alcuni tag presenti nel PUN"],
    ["conflict", "#e11d48", "Tag In Conflitto", "Valori diversi: operatore, prese, potenza, capacità, orari o pagamento"],
    ["none", "#cbd5e1", "Senza Confronto", "Solo PUN o solo OSM: niente da confrontare"],
  ];
  const AMB_COLOR = "#7c3aed", AMB_DESC = "Altri oggetti OSM vicini sono candidati altrettanto plausibili";
  const FOUND = ["ref", "near", "probable", "shared"]; // abbinamenti che contano come "presente su OSM"
  const TODO = ["pun_only", "missing", "conflict"]; // voci che chiedono un intervento, in evidenza nella legenda
  // Segni bianchi dentro i punti (su 12 × 12) e tratti e vuoti degli anelli dei tag (in
  // gradi): le categorie si distinguono anche senza i colori. Sono gli stessi disegni di
  // UI.swatch e UI.ring.
  const MARK = {
    ref: "M2.800 4.300h6.400M2.800 7.700h6.400",
    near: "M6 5.300a.7.7 0 1 0 .01 0z",
    probable: "M2.400 6.900c1.200-2.400 2.400-2.400 3.600-.9s2.400 1.500 3.600-.9",
    shared: "M4.200 2.900v6.200M7.800 2.900v6.200",
    pun_only: "M6 2.400v7.200M2.400 6h7.200",
    osm_only: "M2.600 6h6.800",
  };
  const DASH = { ok: [], missing: [130, 50], conflict: [35, 25] }; // intero, con due vuoti, tratteggiato
  const MARK_NAME = { ref: "code", near: "near", probable: "probable", shared: "shared", pun_only: "missing", osm_only: "osm" };
  const COLOR = Object.fromEntries(MATCH.map(([t, c]) => [t, c]));
  const NAME = Object.fromEntries([...MATCH, ...TAGS].map(([t, , n]) => [t, n]));
  const DESC = Object.fromEntries([...MATCH, ...TAGS].map(([t, , , d]) => [t, d]));
  const TAG_COLOR = Object.fromEntries(TAGS.map(([t, c]) => [t, c]));
  const OSM_TYPE = { n: "node", w: "way", r: "relation" };
  const PCT = new Intl.NumberFormat("it-IT", { style: "percent", maximumFractionDigits: 1 });
  const PCT0 = new Intl.NumberFormat("it-IT", { style: "percent", maximumFractionDigits: 0 });
  const DATE_FMT = new Intl.DateTimeFormat("it-IT", { dateStyle: "medium", timeStyle: "short", timeZone: "Europe/Rome" });

  // Filtri: chiavi "m:<abbinamento>" e "t:<tag>", più ONLY_AMB per vedere solo le stazioni
  // ambigue. Una stazione è visibile se tutte le sue categorie sono attive.
  const ALL_KEYS = [...MATCH.map(([t]) => "m:" + t), ...TAGS.map(([t]) => "t:" + t)];
  const ONLY_AMB = "only-amb";
  const saved = JSON.parse(localStorage.getItem("pv-filters") || "null");
  const enabled = new Set((saved || ALL_KEYS).filter((k) => ALL_KEYS.includes(k) || k === ONLY_AMB));
  // Scelta salvata quando "Ambiguo" (a:1) e "Univoco" (a:0) erano due voci.
  if (saved?.includes("a:1") && !saved.includes("a:0")) enabled.add(ONLY_AMB);
  const passes = (m, t, a) => enabled.has("m:" + m) && enabled.has("t:" + (t || "none")) && (a || !enabled.has(ONLY_AMB));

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

  // ---------------------------------------------------------------- legenda
  // In alto quante stazioni PUN sono su OSM, poi le categorie con i totali in Italia.
  // Clic sul nome: mostra/nasconde la categoria (simbolo sbiadito se nascosta).
  const legendEl = document.getElementById("legend");
  const legendItems = {};

  const saveFilters = () => localStorage.setItem("pv-filters", JSON.stringify([...enabled]));
  // Una voce della legenda; stateAttr dice ai lettori di schermo se è attiva.
  function legendItem(parent, key, stateAttr, className, content) {
    const btn = document.createElement("button");
    btn.className = `lg-item ${className}`;
    btn.type = "button";
    const showState = () => btn.setAttribute(stateAttr, String(enabled.has(key)));
    btn.innerHTML = content;
    btn.addEventListener("click", () => {
      enabled.has(key) ? enabled.delete(key) : enabled.add(key);
      showState();
      saveFilters();
      render(); // i filtri lavorano sui dati già scaricati: nessuna nuova richiesta
    });
    showState();
    legendItems[key] = { btn, showState };
    parent.append(btn);
    return btn;
  }
  function legendGroup(title, options, prefix, items, swatch) {
    const box = UI.legendGroup(title, options);
    for (const [t, , name, desc] of items) {
      legendItem(box, prefix + t, "aria-pressed", TODO.includes(t) ? "act" : "",
        `${swatch(t)}<span class="name">${name}</span><span class="lg-n"></span><span class="tip">${desc}</span>`);
    }
  }
  const filtersActive = () => enabled.has(ONLY_AMB) || !ALL_KEYS.every((k) => enabled.has(k));
  function showAll() {
    ALL_KEYS.forEach((k) => enabled.add(k));
    enabled.delete(ONLY_AMB);
    Object.values(legendItems).forEach((i) => i.showState());
    localStorage.removeItem("pv-filters");
    updateFilteredBadge();
    render();
  }
  const updateFilteredBadge = () => UI.setFiltered(filtersActive(), showAll);
  legendEl.addEventListener("click", () => setTimeout(updateFilteredBadge));
  updateFilteredBadge();

  // Simboli della legenda e dei riquadri, con gli stessi segni dei punti sulla mappa.
  const matchSwatch = (t) => UI.swatch(COLOR[t], MARK_NAME[t]);
  const tagSwatch = (t) => UI.ring(TAG_COLOR[t], t);
  legendGroup("Abbinamento", { ring: "Anello Esterno", scope: "in Italia" }, "m:", MATCH, matchSwatch);
  legendGroup("Tag", { ring: "Anello Medio" }, "t:", TAGS, tagSwatch);
  // Interruttore: spento non nasconde nulla, acceso lascia solo le stazioni ambigue.
  const onlyAmb = legendItem(legendEl, ONLY_AMB, "aria-checked", "lg-switch",
    `<span class="swatch halo"></span><span class="name">Solo Ambigui</span><span class="lg-n"></span><span class="tip">Mostra solo le stazioni con più oggetti OSM vicini altrettanto plausibili (Anello Interno negli aggregati)</span>`);
  onlyAmb.setAttribute("role", "switch");

  document.getElementById("dump").href = `${API}/v1/dumps/latest.osm.pbf`;

  // ---------------------------------------------------------------- mappa
  const hadPosition = !!location.hash; // prima di createMap, che scrive la posizione nell'indirizzo
  const map = UI.createMap(cfg);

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

  // Punto completo di una stazione: disco dell'abbinamento con il suo segno e anello dei tag.
  // Copre il cerchio del livello "stations", che appare prima perché non aspetta le icone
  // della mappa di base. Misure in px CSS a icon-size 1, cioè sul punto più grande.
  const POINT = { r: 10, ring: 3.5, plain: 2, ratio: 4 };
  function pointImage(match, tag) {
    const { r, ratio } = POINT, ring = tag in DASH ? POINT.ring : POINT.plain, half = r + POINT.ring + 1, c = document.createElement("canvas");
    c.width = c.height = 2 * half * ratio;
    const g = c.getContext("2d");
    g.scale(ratio, ratio);
    g.translate(half, half);
    const circle = (radius, dash = []) => {
      const deg = (2 * Math.PI * radius) / 360;
      g.setLineDash(dash.map((v) => v * deg));
      g.lineDashOffset = ((dash[0] || 0) / 2) * deg;
      g.beginPath();
      g.arc(0, 0, radius, 0, 2 * Math.PI);
    };
    circle(r + ring);
    g.fillStyle = "#fff";
    g.fill();
    if (tag in DASH) {
      circle(r + ring / 2, DASH[tag]);
      g.strokeStyle = TAG_COLOR[tag];
      g.lineWidth = ring;
      g.stroke();
    }
    circle(r);
    g.fillStyle = COLOR[match];
    g.fill();
    g.scale(1.1, 1.1);
    g.translate(-6, -6);
    g.strokeStyle = "#fff";
    g.lineWidth = 2;
    g.lineCap = "round";
    g.stroke(new Path2D(MARK[match]));
    return g.getImageData(0, 0, c.width, c.height);
  }

  // Disegnate quando servono, anche dopo un cambio della mappa di base.
  const ARROWS = Object.fromEntries([...MATCH, ["alt", AMB_COLOR]].map(([t, color]) => ["arrow-" + t, color]));
  map.on("styleimagemissing", ({ id }) => {
    if (map.hasImage(id)) return;
    const [, match, tag] = id.match(/^point-(\w+)\|(\w*)$/) || [];
    if (match in MARK) map.addImage(id, pointImage(match, tag), { pixelRatio: POINT.ratio });
    if (ARROWS[id]) map.addImage(id, arrowImage(ARROWS[id]), { pixelRatio: ARROW.ratio });
  });

  // I dati non aspettano la mappa di base: gli aggregati si disegnano appena arrivano, i
  // punti appena c'è lo stile, senza attendere tile e icone.
  map.once("style.load", () => {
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
    // Le "Solo PUN" stanno sopra le altre.
    const scale = (px) => ["interpolate", ["linear"], ["zoom"], 8, px * 0.5, 13, px * 0.7, 17, px];
    const onTop = ["case", ["==", ["get", "match_type"], "pun_only"], 1, 0];
    const ringed = (yes, no) => ["match", ["get", "tag_status"], Object.keys(DASH), yes, no];
    const strokeWidth = (k) => ringed(POINT.ring * k, POINT.plain * k);
    map.addLayer({ id: "stations", type: "circle", source: "stations",
      layout: { "circle-sort-key": onTop },
      paint: {
        "circle-radius": scale(POINT.r),
        "circle-color": colorExpr,
        "circle-stroke-width": ["interpolate", ["linear"], ["zoom"], 8, strokeWidth(0.5), 13, strokeWidth(0.7), 17, strokeWidth(1)],
        "circle-stroke-color": ["match", ["get", "tag_status"], ...Object.keys(DASH).flatMap((t) => [t, TAG_COLOR[t]]), "#fff"],
      } });
    map.addLayer({ id: "points", type: "symbol", source: "stations",
      layout: { "icon-image": ["concat", "point-", ["get", "match_type"], "|", ["coalesce", ["get", "tag_status"], ""]],
                "icon-allow-overlap": true, "icon-ignore-placement": true, "symbol-sort-key": onTop, "icon-size": scale(1) } });

    for (const layer of ["stations", "osmpos"]) {
      map.on("mouseenter", layer, () => (map.getCanvas().style.cursor = "pointer"));
      map.on("mouseleave", layer, () => (map.getCanvas().style.cursor = ""));
    }
    // Il nodo OSM apre lo stesso popup della stazione PUN collegata.
    map.on("click", (e) => {
      const f = map.queryRenderedFeatures(e.point, { layers: ["stations", "osmpos"] })[0];
      if (f) openPopup(f.properties.id, UI.pointOf(f));
    });
    render();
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
  let failed = null; // ultimo errore delle tile: null se l'ultima richiesta è andata bene

  // Un server che non risponde conta come un errore, dopo un po'.
  async function getJSON(url) {
    const res = await fetch(url, { signal: AbortSignal.timeout(20000) });
    if (!res.ok) throw Object.assign(new Error(`HTTP ${res.status}`), { status: res.status });
    return res.json();
  }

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
    failed = null;
    try {
      const q = new URLSearchParams({ bbox: tileBbox(z, x, y).map((v) => v.toFixed(6)).join(","),
                                      limit: String(z >= POINTS_FROM_TZ ? TILE_LIMIT : 1), grid: String(GRID) });
      const fc = await getJSON(`${API}/v1/stations?${q}`);
      if (generation !== null && fc.generation !== generation) cache.clear(); // nuovi dati sul server
      generation = fc.generation;
      if (!fc.clustered) fc.features.forEach((f) => normProps(f.properties));
      remember(key, { clustered: !!fc.clustered, features: fc.features });
    } catch (err) {
      console.error(key, err);
      failed = err;
    } finally {
      pending.delete(key);
    }
  }

  let loads = 0;
  async function update() {
    const tiles = visibleTiles();
    const missing = tiles.filter(([z, x, y]) => !cached(z, x, y));
    render();
    if (!missing.length) return showFailure(null);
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
    if (--loads > 0) return;
    loading.hidden = true;
    showFailure(visibleTiles().every(([z, x, y]) => cached(z, x, y)) ? null : failed);
  }

  // Una mappa vuota sembrerebbe senza stazioni: se mancano dati si dice. Senza errori si
  // toglie solo questo avviso, non gli altri.
  let failureShown = false;
  function showFailure(err) {
    if (err || failureShown) UI.dataError(err, retry);
    failureShown = !!err;
  }
  let linked = UI.linkedId; // stazione dell'indirizzo ancora da aprire
  function retry() {
    showFailure(null);
    loadStatus();
    loadStats();
    if (linked) openLinked(linked);
    update();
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
    out.osmpos.push(UI.withPoint({ type: "Feature", properties: props, geometry: { type: "Point", coordinates: to } }));
    // l0: lunghezza della linea in pixel a zoom 0 (mondo di 512 px), per nascondere la punta se non ci sta.
    const pa = maplibregl.MercatorCoordinate.fromLngLat(from), pb = maplibregl.MercatorCoordinate.fromLngLat(to);
    const l0 = Math.hypot(pb.x - pa.x, pb.y - pa.y) * 512;
    out.arrows.push({ type: "Feature", properties: { ...props, rot: bearing(from, to) - 90, l0 },
      geometry: { type: "Point", coordinates: to } });
  }

  function render() {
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
        points.push(UI.withPoint(f));
        if (!p.pun) continue;
        const from = [p.pun.lon, p.pun.lat];
        if (p.osm) addLink(out, p.id, p.match_type, from, [p.osm.lon, p.osm.lat], false);
        // Stazione ambigua: una freccia verso ogni altro candidato OSM.
        if (p.ambiguous) for (const c of p.candidates || []) addLink(out, p.id, p.match_type, from, [c.lon, c.lat], true);
      }
    }
    // Prima che lo stile sia pronto ci sono solo gli aggregati.
    for (const [k, features] of Object.entries({ stations: points, ...out })) map.getSource(k)?.setData({ type: "FeatureCollection", features });
    renderClusters(clusters);
    shown = points;
    if (points.length || markers.size) UI.drawn();
    UI.refreshObjects();
  }

  // Elenco delle stazioni nella vista, per chi non usa il mouse: le stesse della mappa.
  let shown = [];
  UI.setObjects({
    title: "Stazioni nella vista",
    rows() {
      if (!shown.length && markers.size) return "Avvicinati per vedere le singole stazioni";
      const view = map.getBounds();
      return shown.filter((f) => view.contains(f.geometry.coordinates)).map(({ geometry, properties: p }) => ({
        id: p.id, at: geometry.coordinates, color: COLOR[p.match_type], mark: MARK_NAME[p.match_type],
        title: p.pun?.operator || p.osm?.operator || "Stazione di ricarica",
        sub: [NAME[p.match_type], p.tag_status && NAME[p.tag_status], p.ambiguous && "Ambiguo"].filter(Boolean).join(" · "),
      }));
    },
    open: (row) => openPopup(row.id, row.at),
  });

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
      const showDetails = () => {
        hoverPopup?.remove();
        hoverPopup = new maplibregl.Popup({ closeButton: false, focusAfterOpen: false, offset: el.offsetWidth / 2 + 4, className: "pie-popup" })
          .setLngLat(center).setHTML(pieDetails(counts, c.tags, c.amb, total)).addTo(map);
      };
      const hideDetails = () => { hoverPopup?.remove(); hoverPopup = null; };
      el.addEventListener("pointerenter", (e) => {
        if (e.pointerType === "mouse" && HOVER.matches) showDetails(); // al tocco: solo ingrandimento
      });
      el.addEventListener("pointerleave", hideDetails);
      el.addEventListener("focus", () => { if (el.matches(":focus-visible")) showDetails(); }); // da tastiera
      el.addEventListener("blur", hideDetails);
      markers.set(sig, new maplibregl.Marker({ element: el }).setLngLat(center).addTo(map));
      // Dopo addTo, che mette un'etichetta generica in inglese.
      el.setAttribute("aria-label", `${UI.num(total)} ${total === 1 ? "stazione" : "stazioni"}, ${PCT0.format((c.counts.pun_only || 0) / total)} solo PUN. Ingrandisci`);
    }
    for (const [sig, m] of markers) {
      if (keep.has(sig)) continue;
      // Chi usa la tastiera riparte dalla mappa: con Tab si passa ai nuovi aggregati.
      if (m.getElement() === document.activeElement) map.getCanvas().focus({ preventScroll: true });
      m.remove();
      markers.delete(sig);
    }
  }

  // Grafico ad anelli concentrici con il totale al centro:
  //  esterno = abbinamento, centrale = stato dei tag, interno = stazioni ambigue.
  const PIE_TAG_COLOR = { ...TAG_COLOR, none: "var(--line)" };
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
      + `<circle cx="${r}" cy="${r}" r="${(r2 + r3) / 2}" class="track" stroke-width="${r2 - r3}"/>`
      + ring(r, r2, r3, [[AMB_COLOR, amb]], total);
    const size = r * 2;
    const el = document.createElement("button");
    el.type = "button";
    el.className = "pie";
    el.innerHTML = `<svg aria-hidden="true" width="${size}" height="${size}" viewBox="0 0 ${size} ${size}">
      <circle cx="${r}" cy="${r}" r="${r}" class="bg"/>${paths}
      <text x="50%" y="50%" text-anchor="middle" dominant-baseline="central" font-size="${Math.max(10, Math.round(r3 * 0.68))}">${UI.num(total)}</text></svg>`;
    return el;
  }

  function pieDetails(counts, tags, amb, total) {
    const row = (sw, name, n) => `<tr><td>${sw}${name}</td><td class="n">${PCT.format(n / total)}</td><td class="n">${UI.num(n)}</td></tr>`;
    const head = (title, ring) => `<tr class="ring-name"><td colspan="3">${title}: ${ring}</td></tr>`;
    const m = counts.slice().sort((a, b) => b[1] - a[1]).map(([t, n]) => row(matchSwatch(t), NAME[t], n)).join("");
    const t = TAGS.filter(([k]) => tags[k]).map(([k]) => row(tagSwatch(k), NAME[k], tags[k])).join("");
    return `<div class="pie-details"><b>${UI.num(total)} ${total === 1 ? "stazione" : "stazioni"}</b><table>
      ${head("Abbinamento", "Anello Esterno")}${m}${t ? head("Tag", "Anello Medio") + t : ""}
      ${amb ? head("Candidati", "Anello Interno") + row(`<span class="sw halo"></span>`, "Ambiguo", amb) : ""}</table>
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

  // ---------------------------------------------------------------- confronto tag
  // Lo stato di ogni tag arriva dal server (stesse regole usate per le categorie):
  // in conflitto, mancante su OSM, PUN inferiore (compatibile), equivalente, uguale.
  const STATES = {
    conflict: { icon: "≠", label: "In conflitto", one: "in conflitto", many: "in conflitto", order: 0 },
    missing: { icon: "+", label: "Manca su OSM", one: "manca su OSM", many: "mancano su OSM", order: 1 },
    partial: { icon: "◐", label: "In parte su OSM", one: "in parte su OSM", many: "in parte su OSM", order: 2 },
    fewer: { icon: "≤", label: "Meno nel PUN (compatibile)", one: "meno nel PUN (compatibile)", many: "meno nel PUN (compatibili)", order: 3 },
    equiv: { icon: "≈", label: "Equivalente", one: "equivalente", many: "equivalenti", order: 4 },
    same: { icon: "✓", label: "Uguale", one: "uguale", many: "uguali", order: 5 },
    osm: { icon: "·", label: "Solo su OSM", order: 6 },
    pun: { icon: "·", label: "Solo nel PUN", order: 7 },
  };

  // Testo che va a capo dopo i separatori dei tag (charging_|station) invece che a metà
  // parola; solo i pezzi troppo lunghi per una colonna si possono spezzare ovunque.
  const soft = (text) => String(text).split(/(?<=[:_;,*/@=-])/)
    .map((part) => (part.length > 16 ? `<span class="long">${esc(part)}</span>` : esc(part))).join("<wbr>");

  function diffTable(ptags, otags, serverDiff, hasPun, hasOsm) {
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
    const summary = hasPun && hasOsm ? ["conflict", "missing", "partial", "fewer", "equiv", "same"].filter((s) => counts[s])
      .map((s) => `<span class="chip ${s}">${STATES[s].icon} ${counts[s]} ${STATES[s][counts[s] === 1 ? "one" : "many"]}</span>`).join("") : "";
    const none = '<span class="none">—</span>';
    const both = hasPun && hasOsm; // con una fonte sola non c'è nulla da confrontare
    const body = rows.map((r) => `<tr class="${r.st}" title="${STATES[r.st].label}">
        <th>${wikiKey(r.k, r.ov ?? r.pv)}</th>
        ${hasPun ? `<td>${r.pv == null ? none : soft(r.pv)}${r.site != null ? ` <span class="site-sum" title="Somma delle voci PUN dello stesso sito">(sito: ${soft(r.site)})</span>` : ""}</td>` : ""}
        ${hasOsm ? `<td>${r.ov == null ? none : soft(r.ov)}</td>` : ""}
        ${both ? `<td class="st"><span aria-hidden="true">${STATES[r.st].icon}</span><span class="sr-only">${STATES[r.st].label}</span></td>` : ""}</tr>`).join("");
    return `${summary ? `<div class="chips">${summary}</div>` : ""}
      <table class="diff-table"><tr><th>Tag</th>${hasPun ? "<th>PUN</th>" : ""}${hasOsm ? "<th>OSM</th>" : ""}${both ? '<th class="st">Stato</th>' : ""}</tr>${body}</table>`;
  }

  function badges(d) {
    const out = [d.match_type, d.tag_status].filter(Boolean).map((t) => UI.badge(NAME[t], COLOR[t] || TAG_COLOR[t], DESC[t]));
    if (d.ambiguous) out.push(UI.badge("Ambiguo", AMB_COLOR, AMB_DESC));
    return out.join("");
  }

  const fetchStation = async (id) => normProps((await getJSON(`${API}/v1/stations/${encodeURIComponent(id)}`)).properties);
  // Stazione scritta nell'indirizzo (?r=<id>, gestito da ui.js): si apre al caricamento.
  async function openLinked(id) {
    try {
      const data = await fetchStation(id), { lon, lat } = data.pun || data.osm;
      linked = null;
      if (!hadPosition) map.jumpTo({ center: [lon, lat], zoom: 17 });
      openPopup(id, [lon, lat], data);
    } catch (err) {
      console.error(id, err);
      if (err.status !== 404) return showFailure(err);
      linked = null;
      UI.notice("La stazione del collegamento non è disponibile", "Chiudi", () => UI.notice(""));
    }
  }

  async function openPopup(id, lngLat, data) {
    const popup = UI.openDetails(lngLat, null, id);
    try {
      data ??= await fetchStation(id);
    } catch (err) {
      popup.setHTML(`<div class="popup">${esc(UI.errorText(err))}</div>`);
      return;
    }
    const pun = data.pun, osm = data.osm, diff = data.diff || {};
    // Ogni voce PUN è una stazione di ricarica: il tag è implicito nel dato di origine.
    const ptags = pun ? { amenity: "charging_station", ...pun.tags } : {}, otags = osm?.tags || {};
    const table = diffTable(ptags, otags, diff, !!pun, !!osm);
    const lat = (pun || osm).lat, lon = (pun || osm).lon;
    const links = [], editors = [];
    const attr = (o) => esc(JSON.stringify(o));
    if (osm) {
      const t = OSM_TYPE[osm.type];
      // Solo i tag che mancano su OSM: i valori in conflitto vanno controllati a mano.
      const missing = Object.fromEntries(Object.entries(diff)
        .filter(([, d]) => d[2] === "missing" && String(d[0]).length <= 255).map(([k, d]) => [k, String(d[0])]));
      const n = Object.keys(missing).length;
      const main = n || data.tag_status === "conflict" ? "ed primary" : "ed"; // colorato solo se c'è qualcosa da fare
      links.push(`<a href="${osm.url}" target="_blank" rel="noopener">OSM ${t}/${osm.id}</a>`);
      const idUrl = `https://www.openstreetmap.org/edit?editor=id&${t}=${osm.id}#${idHash({})}`;
      editors.push(n
        ? `<button type="button" class="${main}" data-open="${esc(idUrl)}" data-copy="${esc(tagText(missing))}" title="Apre iD e copia i tag mancanti, da incollare nella vista testo dei tag">iD: aggiungi ${n} tag mancanti</button>`
        : `<a class="${main}" href="${esc(idUrl)}" target="_blank" rel="noopener">Modifica in iD</a>`);
      editors.push(`<button type="button" class="ed" data-josm="${attr({ lat: osm.lat, lon: osm.lon, select: `${t}${osm.id}`,
        addtags: n ? josmTagParam(missing) : "" })}">${n ? `JOSM: aggiungi ${n} tag mancanti` : "Apri in JOSM"}</button>`);
    } else {
      const tags = proposedTags(pun.tags);
      editors.push(`<button type="button" class="ed primary" data-open="${esc(`https://www.openstreetmap.org/edit?editor=id#${idHash({ map: `20/${lat}/${lon}` })}`)}"
        data-copy="${esc(tagText(tags))}" title="Apre iD sul punto e copia i tag: aggiungi un punto e incollali nella vista testo dei tag">Aggiungi in iD con tutti i tag</button>`);
      editors.push(`<button type="button" class="ed" data-josm="${attr({ lat, lon, addNode: josmTagParam(tags) })}">Aggiungi in JOSM con tutti i tag</button>`);
    }
    const cands = (data.candidates || []).map((c) =>
      `<li><a href="https://www.openstreetmap.org/${OSM_TYPE[c.osm_type]}/${c.osm_id}" target="_blank" rel="noopener">${OSM_TYPE[c.osm_type]}/${c.osm_id}</a>
       · ${UI.num(c.distance_m)} m${c.operator ? ` · ${esc(c.operator)}` : ""}${c.taken ? " · già abbinato a un'altra stazione PUN" : ""}</li>`).join("");
    const candTitle = data.ambiguous ? "Altri candidati OSM altrettanto plausibili" : "Oggetti OSM più vicini";
    popup.setHTML(`<div class="popup">
      <h2>${esc(ptags.operator || otags.operator || otags.name || "Stazione di ricarica")}</h2>
      <div class="badges">${badges(data)}</div>
      <div>${DESC[data.match_type]}${data.distance_m != null ? ` · <b>${UI.num(data.distance_m)} m</b> di distanza` : ""}</div>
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
    try {
      const s = await (await fetch(`${API}/v1/status`)).json();
      const lagMin = s.osm?.data_timestamp ? (Date.now() - new Date(s.osm.data_timestamp)) / 60000 : Infinity;
      const errors = Object.keys(s.errors || {});
      let state, text;
      if (errors.length) { state = "bad"; text = "Problema di aggiornamento: " + errors.join(", "); }
      else if (s.osm?.feed_status && s.osm.feed_status !== "ready") { state = "updating"; text = "Importazione dei dati OSM in corso"; }
      else if (!s.conflation || (s.pending_rebuild && lagMin > 30)) { state = "updating"; text = "Aggiornamento dei dati OSM in corso"; }
      else { state = "ok"; text = "Dati aggiornati"; }
      UI.setStatus(state, text, `<div>Dati PUN aggiornati al${s.pun?.source === "atp" ? " (tramite All The Places)" : ""}: ${esc(s.pun?.run_id ? fmtDate(s.pun.run_end || s.pun.run_start) : "non caricati")}</div>
        <div>Dati OSM aggiornati al: ${fmtDate(s.osm?.data_timestamp)}</div>
        <div>Confronto aggiornato ai dati OSM del: ${fmtDate(s.current_as_of || s.conflation?.built_at)}</div>
        <div>Ultimo ricalcolo: ${fmtDate(s.conflation?.built_at)}</div>
        ${s.warnings?.length ? `<div>${esc(s.warnings.map((w) => w.message).join("; "))}</div>` : ""}`);
    } catch (err) {
      UI.setStatus("bad", "API non raggiungibile", `<div>${esc(API)}</div>`);
    }
  }

  async function loadStats() {
    try {
      const s = await (await fetch(`${API}/v1/stats`)).json();
      const set = (key, n) => (legendItems[key].btn.querySelector(".lg-n").textContent = UI.num(n || 0));
      for (const [t] of MATCH) set("m:" + t, s.counts[t]);
      const found = FOUND.reduce((n, t) => n + (s.counts[t] || 0), 0), total = found + (s.counts.pun_only || 0);
      if (total) UI.setCompleteness(found, total, "delle stazioni PUN è su OSM");
      if (s.tag_counts) {
        const tc = s.tag_counts;
        for (const [t] of TAGS) set("t:" + t, t === "none" ? (s.counts.pun_only || 0) + (s.counts.osm_only || 0) : tc[t]);
        set(ONLY_AMB, s.ambiguous);
      }
    } catch (err) { /* i totali sono facoltativi */ }
  }

  map.on("moveend", update);
  update();
  if (linked) openLinked(linked);
  loadStatus();
  loadStats();
  setInterval(() => { loadStatus(); loadStats(); }, 5 * 60 * 1000);
})();
