/* PUN Viewer web panel. Plain JS + MapLibre, no build step. */
(function () {
  "use strict";

  const cfg = window.PUN_VIEWER_CONFIG;
  const params = new URLSearchParams(location.search);
  const API = (params.get("api") || cfg.apiUrl).replace(/\/$/, "");

  const TYPES = [
    ["ref", "#065f46", "Same PUN reference on OSM"],
    ["exact", "#16a34a", "Close, attributes agree"],
    ["near", "#65a30d", "Close, OSM lacks details"],
    ["probable", "#0891b2", "50–150 m, attributes agree"],
    ["ambiguous", "#9333ea", "Several OSM candidates"],
    ["shared", "#0d9488", "Shares an OSM station with another PUN entry"],
    ["conflict", "#ea580c", "Close, attributes disagree"],
    ["pun_only", "#dc2626", "Missing from OSM"],
    ["osm_only", "#64748b", "On OSM, not in PUN"],
  ];
  const COLOR = Object.fromEntries(TYPES.map(([t, c]) => [t, c]));
  const LABEL = Object.fromEntries(TYPES.map(([t, , d]) => [t, d]));
  const OSM_TYPE = { n: "node", w: "way", r: "relation" };

  const saved = JSON.parse(localStorage.getItem("pv-types") || "null");
  const enabled = new Set(saved || TYPES.map(([t]) => t));

  // ---------------------------------------------------------------- legend
  // Click a name to show or hide the category; hidden ones get a faded dot.
  // Hovering shows the description and the count for all of Italy.
  const legendEl = document.getElementById("legend");
  const legendItems = {};
  for (const [t, color, desc] of TYPES) {
    const btn = document.createElement("button");
    btn.className = "lg-item";
    btn.type = "button";
    btn.setAttribute("aria-pressed", String(enabled.has(t)));
    btn.title = desc;  // fallback for touch screens
    btn.innerHTML = `<span class="swatch" style="background:${color}"></span>
      <span class="name">${t.replace("_", " ")}</span><span class="tip">${desc}<span class="count"></span></span>`;
    btn.addEventListener("click", () => {
      enabled.has(t) ? enabled.delete(t) : enabled.add(t);
      btn.setAttribute("aria-pressed", String(enabled.has(t)));
      localStorage.setItem("pv-types", JSON.stringify([...enabled]));
      refresh();
    });
    legendItems[t] = btn;
    legendEl.appendChild(btn);
  }

  // ---------------------------------------------------------------- status dot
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

  let opTimer;
  document.getElementById("operator").addEventListener("input", () => {
    clearTimeout(opTimer);
    opTimer = setTimeout(refresh, 400);
  });
  document.getElementById("dump").href = `${API}/v1/dumps/latest.osm.pbf`;

  // ---------------------------------------------------------------- map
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
    map.addSource("clusters", { type: "geojson", data: empty });
    // Labels use their own source: if glyphs fail to load, the circles still render.
    map.addSource("cluster-labels", { type: "geojson", data: empty });

    map.addLayer({ id: "links", type: "line", source: "links",
      paint: { "line-color": colorExpr, "line-width": 2, "line-dasharray": [2, 1.5], "line-opacity": 0.8 } });
    map.addLayer({ id: "osmpos", type: "circle", source: "osmpos",
      paint: { "circle-radius": 4, "circle-color": "#fff", "circle-stroke-width": 2, "circle-stroke-color": colorExpr } });
    map.addLayer({ id: "stations", type: "circle", source: "stations",
      paint: {
        "circle-radius": ["interpolate", ["linear"], ["zoom"], 8, 3.5, 14, 7],
        "circle-color": colorExpr, "circle-stroke-width": 1.2, "circle-stroke-color": "#fff",
      } });
    map.addLayer({ id: "clusters", type: "circle", source: "clusters",
      paint: {
        "circle-radius": ["interpolate", ["linear"], ["to-number", ["get", "count"], 1], 1, 6, 100, 12, 2000, 22],
        // Red when most stations in the cluster are missing from OSM.
        "circle-color": ["case",
          [">", ["to-number", ["get", "pun_only"], 0], ["*", 0.5, ["to-number", ["get", "count"], 1]]],
          "#dc2626", "#2563eb"],
        "circle-opacity": 0.75, "circle-stroke-width": 2, "circle-stroke-color": "#fff",
      } });
    map.addLayer({ id: "cluster-count", type: "symbol", source: "cluster-labels",
      layout: { "text-field": ["to-string", ["get", "count"]], "text-size": 11, "text-font": ["Noto Sans Bold"] },
      paint: { "text-color": "#fff" } });

    for (const layer of ["stations", "clusters"]) {
      map.on("mouseenter", layer, () => (map.getCanvas().style.cursor = "pointer"));
      map.on("mouseleave", layer, () => (map.getCanvas().style.cursor = ""));
    }
    map.on("click", "clusters", (e) => {
      map.easeTo({ center: e.features[0].geometry.coordinates, zoom: map.getZoom() + 2 });
    });
    map.on("click", "stations", (e) => openPopup(e.features[0].properties.id, e.lngLat));
    map.on("moveend", refresh);
    refresh();
  });

  // ---------------------------------------------------------------- data
  let ctrl, debounce;
  function refresh() {
    clearTimeout(debounce);
    debounce = setTimeout(load, 250);
  }

  async function load() {
    if (!map.getSource("stations")) return;
    if (ctrl) ctrl.abort();
    ctrl = new AbortController();
    const b = map.getBounds();
    const types = [...enabled];
    if (!types.length) return setData(empty);
    const q = new URLSearchParams({
      bbox: [b.getWest(), b.getSouth(), b.getEast(), b.getNorth()].map((x) => x.toFixed(5)).join(","),
      types: types.join(","),
      limit: "3000",
    });
    const op = document.getElementById("operator").value.trim();
    if (op) q.set("operator", op);
    const loading = document.getElementById("loading");
    loading.hidden = false;
    try {
      const res = await fetch(`${API}/v1/stations?${q}`, { signal: ctrl.signal });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      setData(await res.json());
    } catch (err) {
      if (err.name !== "AbortError") console.error(err);
    } finally {
      loading.hidden = true;
    }
  }

  function setData(fc) {
    if (fc.clustered) {
      const feats = fc.features.map((f) => ({
        ...f, properties: { count: f.properties.count, ...f.properties.counts },
      }));
      map.getSource("clusters").setData({ type: "FeatureCollection", features: feats });
      map.getSource("cluster-labels").setData({ type: "FeatureCollection", features: feats });
      for (const s of ["stations", "links", "osmpos"]) map.getSource(s).setData(empty);
      return;
    }
    map.getSource("clusters").setData(empty);
    map.getSource("cluster-labels").setData(empty);
    const links = [], osmpos = [];
    for (const f of fc.features) {
      const p = f.properties;
      if (p.pun && p.osm) {
        const a = [p.pun.lon, p.pun.lat], o = [p.osm.lon, p.osm.lat];
        links.push({ type: "Feature", properties: { match_type: p.match_type },
          geometry: { type: "LineString", coordinates: [a, o] } });
        osmpos.push({ type: "Feature", properties: { match_type: p.match_type, id: p.id },
          geometry: { type: "Point", coordinates: o } });
      }
    }
    map.getSource("stations").setData(fc);
    map.getSource("links").setData({ type: "FeatureCollection", features: links });
    map.getSource("osmpos").setData({ type: "FeatureCollection", features: osmpos });
  }

  // ---------------------------------------------------------------- popup
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  function josmTags(tags) {
    const keep = Object.entries(tags || {}).filter(([k]) => !k.startsWith("addr:") && !k.startsWith("@") && k !== "ref");
    return [["amenity", "charging_station"], ...keep].map(([k, v]) => `${k}=${v}`).join("|");
  }

  async function openPopup(id, lngLat) {
    const popup = new maplibregl.Popup({ maxWidth: "460px" }).setLngLat(lngLat).setHTML("Loading…").addTo(map);
    let data;
    try {
      const res = await fetch(`${API}/v1/stations/${encodeURIComponent(id)}`);
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      data = (await res.json()).properties;
    } catch (err) {
      popup.setHTML(`Could not load details: ${esc(err.message)}`);
      return;
    }
    const pun = data.pun, osm = data.osm, diff = data.diff || {};
    const ptags = pun?.tags || {}, otags = osm?.tags || {};
    const keys = [...new Set([...Object.keys(ptags), ...Object.keys(otags)])].sort();
    const rows = keys.map((k) => `<tr><th>${esc(k)}</th><td>${esc(ptags[k])}</td>
        <td class="${k in diff ? "diff" : ""}">${esc(otags[k])}</td></tr>`).join("");
    const lat = (pun || osm).lat, lon = (pun || osm).lon;
    const links = [];
    if (osm) {
      const t = OSM_TYPE[osm.type];
      links.push(`<a href="${osm.url}" target="_blank" rel="noopener">OSM ${t}/${osm.id}</a>`);
      links.push(`<a href="https://www.openstreetmap.org/edit?editor=id&${t}=${osm.id}" target="_blank" rel="noopener">Edit in iD</a>`);
      links.push(`<a href="http://127.0.0.1:8111/load_object?objects=${osm.type}${osm.id}" target="josm">JOSM</a>`);
    } else {
      links.push(`<a href="https://www.openstreetmap.org/edit?editor=id#map=20/${lat}/${lon}" target="_blank" rel="noopener">Add in iD</a>`);
      links.push(`<a href="http://127.0.0.1:8111/add_node?lon=${lon}&lat=${lat}&addtags=${encodeURIComponent(josmTags(ptags))}" target="josm">Add in JOSM</a>`);
    }
    const cands = (data.candidates || []).map((c) =>
      `<li><a href="https://www.openstreetmap.org/${OSM_TYPE[c.osm_type]}/${c.osm_id}" target="_blank" rel="noopener">${OSM_TYPE[c.osm_type]}/${c.osm_id}</a>
       · ${c.distance_m} m · score ${c.score}${c.taken ? " · matched to another PUN station" : ""}</li>`).join("");
    popup.setHTML(`<div class="popup">
      <h3>${esc(ptags.operator || otags.operator || otags.name || "Charging station")}</h3>
      <span class="badge" style="background:${COLOR[data.match_type]}">${esc(data.match_type)}</span>
      ${LABEL[data.match_type]}${data.distance_m != null ? ` · <b>${data.distance_m} m</b> apart` : ""}
      ${pun ? `<div>${esc(ptags["addr:street_address"] || "")} ${esc(ptags["addr:city"] || "")} · PUN ref <code>${esc(pun.ref)}</code></div>` : ""}
      <div class="links">${links.join("")}</div>
      ${keys.length ? `<table><tr><th></th><th>PUN</th><th>OSM</th></tr>${rows}</table>` : ""}
      ${cands ? `<div><b>Other OSM candidates</b><ul>${cands}</ul></div>` : ""}
    </div>`);
  }

  // ---------------------------------------------------------------- status + stats
  // Dates in Italian, Italian time, e.g. "16 dic 2026, 14:39".
  const DATE_FMT = new Intl.DateTimeFormat("it-IT", { dateStyle: "medium", timeStyle: "short", timeZone: "Europe/Rome" });
  const fmtDate = (s) => (s ? DATE_FMT.format(new Date(s)) : "unknown");
  async function loadStatus() {
    const el = document.getElementById("status-details");
    try {
      const s = await (await fetch(`${API}/v1/status`)).json();
      const lagMin = s.osm?.data_timestamp ? (Date.now() - new Date(s.osm.data_timestamp)) / 60000 : Infinity;
      const errors = Object.keys(s.errors || {});
      let state, text;
      if (errors.length) { state = "bad"; text = "Update problem: " + errors.join(", "); }
      else if (!s.conflation || s.pending_rebuild && lagMin > 30) { state = "updating"; text = "Catching up with OSM"; }
      else { state = "ok"; text = "Up to date"; }
      statusEl.dataset.state = state;
      statusBtn.title = text;
      el.innerHTML = `<div class="state">${esc(text)}</div>
        <div>PUN (All The Places run): ${esc(s.pun?.run_id || "not loaded")}</div>
        <div>OSM data up to: ${fmtDate(s.osm?.data_timestamp)}</div>
        <div>Last comparison: ${fmtDate(s.conflation?.built_at)}</div>
        ${s.warnings?.length ? `<div>${esc(s.warnings.map((w) => w.message).join("; "))}</div>` : ""}`;
    } catch (err) {
      statusEl.dataset.state = "bad";
      statusBtn.title = "API unreachable";
      el.innerHTML = `<div class="state">API unreachable</div><div>${esc(API)}</div>`;
    }
  }

  async function loadStats() {
    try {
      const s = await (await fetch(`${API}/v1/stats`)).json();
      for (const [t] of TYPES) {
        legendItems[t].querySelector(".count").innerHTML = ` · <b>${(s.counts[t] || 0).toLocaleString()}</b> in Italy`;
      }
    } catch (err) { /* counts are optional */ }
  }

  loadStatus();
  loadStats();
  setInterval(() => { loadStatus(); loadStats(); }, 5 * 60 * 1000);
})();
