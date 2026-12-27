/* Interfaccia comune dei siti di mappe di giope.re (ricarica, carburanti, parcheggi,
   segnali, lampioni, musei, farmacie, Natura 2000, trasporti). Lo stesso file è copiato in ogni repository: ogni modifica va
   riportata negli altri. Il sito è scelto da <body data-site="…">.
   Costruisce testata, elenco dei siti, ricerca, stato dei dati e pannello dei dettagli
   attorno al contenuto di #panel-body, e crea la mappa. */
window.UI = (function () {
  "use strict";

  // [chiave, nome, descrizione, colore, colore del simbolo, simbolo, non ancora online]
  const SITES = [
    ["charging", "Ricarica", "CSCS: colonnine, PUN e OSM", "#15803d", "#fff", '<path d="M13 2 5 13.5h6L10.5 22 19 10h-6.2z"/>'],
    ["fuel", "Carburanti", "FSCS: distributori e prezzi", "#c2410c", "#fff", '<path d="M4 21V5a2 2 0 0 1 2-2h6a2 2 0 0 1 2 2v16M3 21h12M7 7h4v4H7zM14 12h2a2 2 0 0 1 2 2v3a1.5 1.5 0 0 0 3 0V9l-3-3"/>'],
    ["parking", "Parcheggi", "Capienza e posti riservati", "#1d5fd1", "#fff", '<path d="M8 21V4h5.5a4.75 4.75 0 0 1 0 9.5H8" stroke-width="3"/>'],
    ["signs", "Segnali", "Segnali stradali", "#c01f2e", "#fff", '<path d="M12 3.5 21.5 20h-19zM12 10v4.5M12 17.200v.1"/>'],
    ["lights", "Lampioni", "Lampioni e strade illuminate", "#f5c542", "#1d1a0c", '<path d="M7 21V7a4 4 0 0 1 8 0v1M4 21h6M11 11a4 4 0 0 1 8 0zM15 14.5v2M11.5 14l-1 1.600M18.5 14l1 1.600"/>'],
    ["museums", "Musei", "Musei e luoghi della cultura", "#7e3a93", "#fff", '<path d="M3 9.500 12 4l9 5.500zM4 20.500h16M6 10v7.500M10 10v7.500M14 10v7.500M18 10v7.500"/>'],
    ["pharmacies", "Farmacie", "PCS: farmacie e parafarmacie", "#0f766e", "#fff", '<path d="M9 3h6v6h6v6h-6v6H9v-6H3V9h6z"/>'],
    ["natura", "Natura 2000", "Siti protetti europei e OSM", "#4d7c0f", "#fff", '<path d="M5 19C3.500 10 9 4.500 20 4c.5 11-5 16.500-13 14.500M4 21c2-5 5-8.500 10-11"/>', true],
    ["transit", "Trasporti", "Linee, fermate e orari", "#be185d", "#fff", '<path d="M6 3.500h12a2 2 0 0 1 2 2V17H4V5.500a2 2 0 0 1 2-2zM4 11.500h16M7 17v3M17 17v3M7.500 14.250h.1M16.500 14.250h.1"/>'],
  ];
  const icon = (paths) => `<svg class="icon" viewBox="0 0 24 24" aria-hidden="true">${paths}</svg>`;
  const ICON = {
    filters: '<path d="M4 6h9M17 6h3M4 12h3M11 12h9M4 18h9M17 18h3"/><circle cx="15" cy="6" r="2"/><circle cx="9" cy="12" r="2"/><circle cx="15" cy="18" r="2"/>',
    search: '<circle cx="11" cy="11" r="6.5"/><path d="m16 16 4.5 4.5"/>',
    close: '<path d="M6 6l12 12M18 6 6 18"/>',
    sites: '<rect x="4" y="4" width="6.5" height="6.5" rx="1.5"/><rect x="13.5" y="4" width="6.5" height="6.5" rx="1.5"/><rect x="4" y="13.5" width="6.5" height="6.5" rx="1.5"/><rect x="13.5" y="13.5" width="6.5" height="6.5" rx="1.5"/>',
  };
  const INFO = '<circle cx="12" cy="12" r="9"/><path d="M12 11v5.500M12 7.500v.1"/>';
  const MOON = '<path d="M20 14.5A8.5 8.5 0 1 1 9.5 4a7 7 0 0 0 10.5 10.5z"/>';
  const SUN = '<circle cx="12" cy="12" r="4"/><path d="M12 2.5v2M12 19.5v2M2.5 12h2M19.5 12h2M5.300 5.300l1.400 1.400M17.300 17.300l1.400 1.400M18.700 5.300l-1.400 1.400M6.700 17.300l-1.400 1.400"/>';
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const MOBILE = window.matchMedia("(max-width: 720px)");
  const HOVER = window.matchMedia("(hover: hover)");
  const $ = (id) => document.getElementById(id);
  const html = (markup) => { const t = document.createElement("template"); t.innerHTML = markup.trim(); return t.content.firstElementChild; };
  const NUM = new Intl.NumberFormat("it-IT", { useGrouping: "always" });
  let map = null;

  // ---------------------------------------------------------------- struttura
  const siteKey = document.body.dataset.site;
  const [, siteName, siteDesc, siteColor, siteOn, siteIcon] = SITES.find(([k]) => k === siteKey);
  const panel = $("panel"), body = $("panel-body");
  $("map").before(panel); // con il tasto Tab il menu viene prima dei comandi della mappa
  panel.prepend(
    html(`<header class="panel-head">
      <button type="button" class="site" id="panel-toggle" aria-controls="panel-menu">
        <span class="site-icon" data-state="loading">${icon(siteIcon)}<span class="dot"></span></span>
        <span class="site-text"><b>${siteName}</b><small>${siteDesc}</small></span><span class="flag" title="Alcune categorie sono nascoste" hidden></span><span class="chev"></span></button>
    </header>`),
    html('<div class="panel-menu" id="panel-menu"></div>'));
  // Sotto la testata: ricerca, scelta tra legenda ed elenco dei siti, contenuto scelto.
  const menu = $("panel-menu");
  menu.append(
    html(`<form class="search" id="search" role="search">${icon(ICON.search)}
      <input type="search" name="q" placeholder="Cerca un luogo" aria-label="Cerca un luogo" autocomplete="off" enterkeyhint="search">
      <div class="search-results" hidden></div></form>`),
    html(`<div class="views" role="group" aria-label="Contenuto del menu">
      <button type="button" data-view="legend" aria-controls="panel-body">${icon(ICON.filters)}Legenda e filtri<span class="flag" hidden></span></button>
      <button type="button" data-view="sites" aria-controls="site-menu">${icon(ICON.sites)}Tutti i siti</button></div>`),
    body,
    html(`<nav class="site-menu" id="site-menu" aria-label="Le altre mappe" hidden>${SITES.map(([k, name, desc, color, on, paths, soon]) =>
      `<a href="https://${k}.giope.re/" data-key="${k}"${k === siteKey ? ' aria-current="page"' : ""}>
        <span class="site-icon" style="--c:${color};--on:${on}">${icon(paths)}</span>
        <span class="site-text"><b>${name}</b><small>${desc}</small></span>${soon && k !== siteKey ? '<span class="soon">In arrivo</span>' : ""}</a>`).join("")}
      <a class="all" href="https://giope.re/">Tutti i siti su giope.re</a></nav>`));
  const about = $("about");
  about.classList.add("about-body");
  const aboutSection = html(`<section class="panel-foot"><button type="button" class="about-toggle" aria-expanded="false" aria-controls="about" data-state="loading">
    <span class="dot"></span><span class="state-text">Caricamento…</span><span class="chev"></span></button></section>`);
  about.remove();
  menu.append(aboutSection); // resta visibile sotto l'elenco che scorre
  about.hidden = true;
  about.prepend(html('<div id="status-details" class="details"></div>'));
  aboutSection.append(about);
  const filtered = html('<div class="filtered" hidden><span>Alcune categorie sono nascoste</span><button type="button">Mostra tutto</button></div>');
  body.prepend(filtered);
  // In cima alla legenda: completezza (se il sito la dà) e spiegazioni delle voci.
  const top = html(`<section class="lg-top"><div class="completeness" hidden></div>
    <div class="lg-hint"><span>Scegli cosa mostrare</span><button type="button" aria-pressed="false">${icon(INFO)}Spiegazioni</button></div></section>`);
  $("legend").before(top);
  const explain = top.querySelector("button");
  explain.addEventListener("click", () => explain.setAttribute("aria-pressed", String(body.classList.toggle("explained"))));
  document.body.append(
    html('<div class="toasts"><div id="notice" class="toast" role="status" hidden></div><div id="loading" class="toast" hidden><span class="spinner"></span>Caricamento…</div></div>'),
    html(`<section id="sheet" class="sheet" aria-label="Dettagli" hidden><button type="button" id="sheet-close" class="sheet-close" aria-label="Chiudi">${icon(ICON.close)}</button>
      <div id="sheet-body" class="sheet-body"></div></section>`));
  document.head.append(html(`<link rel="icon" href="data:image/svg+xml,${encodeURIComponent(
    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="-5 -5 34 34"><rect x="-5" y="-5" width="34" height="34" rx="9" fill="${siteColor}"/><g fill="none" stroke="${siteOn}" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">${siteIcon}</g></svg>`)}">`));

  // ---------------------------------------------------------------- pannello
  const siteMenu = $("site-menu"), panelToggle = $("panel-toggle");
  const aboutToggle = aboutSection.firstElementChild;
  const show = (button, el, open) => { el.hidden = !open; button.setAttribute("aria-expanded", String(open)); };
  function setPanel(open) {
    show(panelToggle, menu, open);
    panelToggle.title = open ? "Chiudi il menu" : "Apri il menu";
  }
  function setView(view) { // "legend" o "sites"
    body.hidden = view !== "legend";
    aboutSection.hidden = view !== "legend";
    siteMenu.hidden = view !== "sites";
    views.forEach((b) => b.setAttribute("aria-pressed", String(b.dataset.view === view)));
  }
  // Le altre mappe si aprono sulla stessa zona.
  function linkSites() {
    const c = map.getCenter();
    siteMenu.querySelectorAll("[data-key]").forEach((a) =>
      (a.href = `https://${a.dataset.key}.giope.re/#${map.getZoom().toFixed(2)}/${c.lat.toFixed(5)}/${c.lng.toFixed(5)}`));
  }
  const views = menu.querySelectorAll("[data-view]");
  views.forEach((b) => b.addEventListener("click", () => setView(b.dataset.view)));
  setView("legend");
  panelToggle.addEventListener("click", () => setPanel(menu.hidden));
  aboutToggle.addEventListener("click", () => show(aboutToggle, about, about.hidden));
  $("map").addEventListener("pointerdown", () => { if (MOBILE.matches) setPanel(false); });
  MOBILE.addEventListener("change", () => setPanel(!MOBILE.matches));
  setPanel(!MOBILE.matches);

  // Avviso "categorie nascoste", con il pulsante che riattiva tutto.
  let resetFilters = null;
  filtered.lastElementChild.addEventListener("click", () => resetFilters?.());
  function setFiltered(on, reset) {
    filtered.hidden = !on;
    panel.querySelectorAll(".flag").forEach((f) => (f.hidden = !on));
    resetFilters = reset;
  }

  // Quanta parte dell'elenco ufficiale è su OSM: numeri nazionali, che i filtri non
  // cambiano. text continua la percentuale: "delle stazioni PUN è su OSM". null nasconde.
  function setCompleteness(found, total, text) {
    const el = top.firstElementChild;
    el.hidden = !total;
    if (!total) return;
    const pct = found < total ? Math.min(99, Math.round((100 * found) / total)) : 100;
    el.innerHTML = `<b>${pct}%</b><span>${esc(text)}<small>${NUM.format(found)} su ${NUM.format(total)} in Italia</small></span><i style="--p:${pct}%"></i>`;
  }

  // state: ok, updating, bad. details: HTML già sicuro.
  function setStatus(state, text, details) {
    aboutToggle.dataset.state = state;
    aboutToggle.querySelector(".state-text").textContent = text;
    const mark = panelToggle.querySelector(".site-icon");
    mark.dataset.state = state;
    mark.title = text;
    $("status-details").innerHTML = details || "";
  }

  // Avviso sulla mappa, con un pulsante facoltativo.
  function notice(text, label, action) {
    const el = $("notice");
    el.hidden = !text;
    el.textContent = text || "";
    if (!text || !label) return;
    const b = document.createElement("button");
    b.type = "button";
    b.textContent = label;
    b.addEventListener("click", action);
    el.append(b);
  }

  // Descrizione delle voci della legenda, accanto al pannello.
  if (HOVER.matches) {
    const tip = html('<div class="ui-tip" hidden></div>');
    document.body.append(tip);
    panel.addEventListener("mouseover", (e) => {
      const item = e.target.closest(".lg-item"), text = item?.querySelector(".tip");
      tip.hidden = !text || body.classList.contains("explained");
      if (!text) return;
      tip.innerHTML = text.innerHTML;
      const r = item.getBoundingClientRect();
      tip.style.left = `${panel.getBoundingClientRect().right + 8}px`;
      tip.style.top = `${r.top + r.height / 2}px`;
    });
    panel.addEventListener("mouseleave", () => (tip.hidden = true));
  }

  // ---------------------------------------------------------------- ricerca (Nominatim)
  // Una richiesta solo all'invio, come chiedono le regole d'uso di Nominatim.
  const PLACE = { state: "Regione", province: "Provincia", county: "Provincia", city: "Città", town: "Comune", municipality: "Comune",
    village: "Comune", hamlet: "Frazione", isolated_dwelling: "Località", locality: "Località", borough: "Municipio", city_district: "Zona",
    suburb: "Quartiere", quarter: "Quartiere", neighbourhood: "Rione", island: "Isola", postcode: "CAP", road: "Strada", railway: "Ferrovia",
    building: "Edificio", house: "Edificio", amenity: "Servizio", shop: "Negozio", tourism: "Turismo", historic: "Luogo storico", natural: "Natura" };
  const search = $("search"), results = search.querySelector(".search-results"), input = search.elements.q;
  function goTo(place) {
    const [s, n, w, e] = place.boundingbox.map(Number);
    map.fitBounds([[w, s], [e, n]], { maxZoom: 16, duration: 800 });
    results.hidden = true;
    input.value = place.name || place.display_name.split(",")[0];
    input.blur();
    if (MOBILE.matches) setPanel(false);
  }
  search.addEventListener("submit", async (e) => {
    e.preventDefault();
    const q = input.value.trim();
    if (!q || !map) return;
    results.hidden = false;
    results.innerHTML = "<p>Ricerca…</p>";
    try {
      const res = await fetch(`https://nominatim.openstreetmap.org/search?${new URLSearchParams({ q, format: "jsonv2", countrycodes: "it", limit: "5", "accept-language": "it" })}`);
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const places = await res.json();
      if (places.length === 1) return goTo(places[0]);
      results.innerHTML = places.length ? "" : "<p>Nessun luogo trovato in Italia</p>";
      for (const p of places) {
        const [first, ...rest] = p.display_name.split(", ");
        const kind = PLACE[p.addresstype];
        const b = html(`<button type="button">${esc(first)}<small>${kind ? `<b>${kind}</b> · ` : ""}${esc(rest.join(", "))}</small></button>`);
        b.addEventListener("click", () => goTo(p));
        results.append(b);
      }
    } catch (err) {
      results.innerHTML = "<p>Ricerca non disponibile, riprova tra poco</p>";
    }
  });
  input.addEventListener("input", () => { if (!input.value) results.hidden = true; });

  // ---------------------------------------------------------------- tema chiaro o scuro
  // Segue il sistema, salvo una scelta salvata nel cookie giope_theme, comune a tutti i
  // siti di giope.re. Lo script nell'intestazione della pagina imposta data-theme prima
  // del disegno; i siti che non lo hanno (lampioni) hanno un tema solo.
  const root = document.documentElement, SYSTEM_DARK = window.matchMedia("(prefers-color-scheme: dark)");
  const themed = !!root.dataset.theme;
  const themeButton = html('<button type="button" class="theme-toggle"></button>');
  const isDark = () => root.dataset.theme === "dark";
  const systemTheme = () => (SYSTEM_DARK.matches ? "dark" : "light");
  let restyle = null; // cambia la mappa di base, quando la mappa esiste
  function showTheme(theme) {
    root.dataset.theme = theme;
    const label = isDark() ? "Passa al tema chiaro" : "Passa al tema scuro";
    themeButton.innerHTML = icon(isDark() ? SUN : MOON);
    themeButton.title = label;
    themeButton.setAttribute("aria-label", label);
    restyle?.();
  }
  function syncTheme() {
    const theme = document.cookie.match(/(?:^|; )giope_theme=(light|dark)/)?.[1] || systemTheme();
    if (theme !== root.dataset.theme) showTheme(theme);
  }
  if (themed) {
    showTheme(root.dataset.theme);
    themeButton.addEventListener("click", () => {
      const theme = isDark() ? "light" : "dark";
      // Una scelta uguale al sistema si cancella: il sito torna a seguirlo.
      document.cookie = `giope_theme=${theme}; Domain=giope.re; Path=/; Max-Age=${theme === systemTheme() ? 0 : 31536000}; SameSite=Lax; Secure`;
      showTheme(theme);
    });
    SYSTEM_DARK.addEventListener("change", syncTheme);
    document.addEventListener("visibilitychange", () => { if (!document.hidden) syncTheme(); }); // scelta fatta su un altro sito
  }

  // ---------------------------------------------------------------- mappa
  // MapTiler con la chiave del sito; se rifiuta la richiesta (chiave limitata ad altri
  // domini, quota esaurita) si torna ai tile vettoriali ufficiali di OpenStreetMap.
  // Versione scura della mappa di riserva: stessi colori con la luminosità invertita.
  function darken(style) {
    const invert = (v) => (Array.isArray(v) ? v.map(invert)
      : v && typeof v === "object" ? Object.fromEntries(Object.entries(v).map(([k, x]) => [k, invert(x)]))
      : typeof v === "string" ? v.replace(/^rgb(a?)\(([\d.]+),\s*([\d.]+),\s*([\d.]+)/, (_, a, r, g, b) => {
        const c = [r, g, b].map(Number), shift = 255 - Math.max(...c) - Math.min(...c);
        return `rgb${a}(${c.map((x) => Math.round(x + shift))}`;
      }) : v);
    return { ...style, layers: style.layers.map((l) => (l.paint ? { ...l, paint: invert(l.paint) } : l)) };
  }

  // Nomi in italiano per nazioni, città, regioni, mari e fiumi; il resto (strade, paesi,
  // negozi) usa il nome locale, così i nomi bilingui restano interi.
  const WIDE = /country|capital|city|state|water|lake|river|airport/i;
  const nameField = (l) => (/name:en/.test(JSON.stringify(l.layout?.["text-field"]) || "")
    ? (WIDE.test(l.id) ? ["coalesce", ["get", "name:it"], ["get", "name"]] : ["coalesce", ["get", "name:latin"], ["get", "name"]]) : null);
  const italian = (style) => ({ ...style, layers: style.layers.map((l) => {
    const field = nameField(l);
    return field ? { ...l, layout: { ...l.layout, "text-field": field } } : l;
  }) });
  const LOCALE = { "NavigationControl.ZoomIn": "Ingrandisci", "NavigationControl.ZoomOut": "Riduci", "NavigationControl.ResetBearing": "Rimetti il nord in alto",
    "GeolocateControl.FindMyLocation": "Vai alla mia posizione", "GeolocateControl.LocationNotAvailable": "Posizione non disponibile",
    "AttributionControl.ToggleAttribution": "Mostra le fonti della mappa", "Popup.Close": "Chiudi", "Map.Title": "Mappa", "Marker.Title": "Punto sulla mappa" };
  const ITALY = [[6.6, 35.4], [18.6, 47.1]];

  function createMap(cfg, options) {
    const placed = /^#\d/.test(location.hash) || !!options?.center; // posizione già scelta
    let maptiler = !!cfg.maptilerKey;
    const maptilerUrl = () => {
      const name = cfg.maptilerMap || "openstreetmap";
      return `https://api.maptiler.com/maps/${encodeURIComponent(themed && isDark() ? cfg.maptilerMapDark || `${name}-dark` : name)}/style.json?key=${encodeURIComponent(cfg.maptilerKey)}`;
    };
    let logo = null;
    if (maptiler) { // logo obbligatorio nel piano gratuito
      logo = html('<a class="maptiler-logo" href="https://www.maptiler.com" target="_blank" rel="noopener"><img src="https://api.maptiler.com/resources/logo.svg" alt="MapTiler logo"></a>');
      document.body.append(logo);
    }
    map = new maplibregl.Map({
      container: "map",
      style: maptiler ? maptilerUrl() : cfg.fallbackStyleUrl,
      center: cfg.center,
      zoom: cfg.zoom,
      hash: true,
      locale: LOCALE,
      // Il piano gratuito MapTiler richiede l'attribuzione sempre visibile.
      attributionControl: { compact: !maptiler },
      // Lo stile locale usa https://basemap.invalid/ per i propri sprite e font.
      transformRequest: (url) => (url.startsWith("https://basemap.invalid/")
        ? { url: new URL("basemap/" + url.slice(24), location.href).href } : undefined),
      ...options,
    });
    // Cambio della mappa di base: tema, o riserva se MapTiler rifiuta. I livelli e i dati
    // del sito (sorgenti geojson) passano da uno stile all'altro.
    let loaded = false, shownDark = maptiler && themed && isDark();
    const styles = {};
    const loadStyle = (url) => (styles[url] ??= getJSON(url).catch((err) => { delete styles[url]; throw err; }));
    function keepOwn(prev, next) {
      const own = Object.fromEntries(Object.entries(prev.sources).filter(([id, s]) => s.type === "geojson" || id.startsWith("own-")));
      return { ...next, sources: { ...next.sources, ...own }, layers: [...next.layers, ...prev.layers.filter((l) => own[l.source])] };
    }
    async function setBasemap() {
      const dark = themed && isDark(), url = maptiler ? maptilerUrl() : cfg.fallbackStyleUrl;
      try {
        const style = await loadStyle(url);
        if (dark !== (themed && isDark())) return; // tema cambiato di nuovo nel frattempo
        shownDark = dark;
        map.setStyle(italian(dark && !maptiler ? darken(style) : style), loaded ? { transformStyle: keepOwn } : {});
      } catch (err) {
        if (maptiler) fallBack(err); else console.error(err);
      }
    }
    function fallBack(err) {
      if (!maptiler || !cfg.fallbackStyleUrl) return;
      maptiler = false;
      console.warn("MapTiler non disponibile, uso la mappa di base di OpenStreetMap", err);
      logo.remove();
      setBasemap();
    }
    map.on("error", (e) => {
      if (!loaded && e.error?.status >= 400 && /api\.maptiler\.com/.test(e.error.url || "")) fallBack(e.error);
    });
    map.once("style.load", () => {
      loaded = true;
      for (const l of map.getStyle().layers) { const field = nameField(l); if (field) map.setLayoutProperty(l.id, "text-field", field); }
      restyle = () => { if (shownDark !== isDark()) setBasemap(); };
      if (themed) restyle();
    });
    map.addControl(new maplibregl.NavigationControl(), "top-right");
    map.addControl(new maplibregl.GeolocateControl({ trackUserLocation: false }), "top-right");
    if (themed) map.addControl({
      onAdd() { const el = html('<div class="maplibregl-ctrl maplibregl-ctrl-group"></div>'); el.append(themeButton); return el; },
      onRemove() { themeButton.parentElement.remove(); },
    }, "top-right");
    map.addControl(new maplibregl.ScaleControl(), "bottom-right");
    const pad = () => map.setPadding({ left: MOBILE.matches ? 0 : panel.offsetWidth + 12 }); // il centro è nella parte libera
    pad();
    if (!placed) map.fitBounds(ITALY, { duration: 0, padding: MOBILE.matches ? { top: 76, bottom: 30, left: 4, right: 4 } : { top: 12, bottom: 30, left: 12, right: 56 } });
    MOBILE.addEventListener("change", pad);
    linkSites();
    map.on("moveend", linkSites);
    map.on("click", closeDetails); // prima dei clic dei siti, che possono riaprirlo
    return map;
  }

  // ---------------------------------------------------------------- dati per tile
  // Per i siti senza aggregati: la vista è divisa in tile (web mercator) di livello
  // fisso, scaricate una volta sola e tenute in cache per qualche minuto.
  //  load(bbox) -> { features, truncated }; onChange() ridisegna; ogni feature ha un id.
  function tileLoader({ zoom, load, onChange }) {
    const MAX_AGE = 5 * 60 * 1000, CACHE_MAX = 300, n = 2 ** zoom;
    const cache = new Map(), pending = new Set();
    const lon2x = (lon) => Math.floor(((lon + 180) / 360) * n);
    const lat2y = (lat) => { const r = (lat * Math.PI) / 180; return Math.floor(((1 - Math.log(Math.tan(r) + 1 / Math.cos(r)) / Math.PI) / 2) * n); };
    const x2lon = (x) => (x / n) * 360 - 180;
    const y2lat = (y) => (Math.atan(Math.sinh(Math.PI * (1 - (2 * y) / n))) * 180) / Math.PI;
    function visible() {
      const b = map.getBounds(), keys = [];
      for (let x = lon2x(b.getWest()); x <= lon2x(b.getEast()); x++)
        for (let y = lat2y(b.getNorth()); y <= lat2y(b.getSouth()); y++) keys.push(`${x}/${y}`);
      return keys;
    }
    let queue = [], running = 0, failed = null;
    async function worker() {
      running++;
      while (queue.length) {
        const key = queue.shift(), [x, y] = key.split("/").map(Number);
        pending.add(key);
        try {
          cache.set(key, { ...(await load([x2lon(x), y2lat(y + 1), x2lon(x + 1), y2lat(y)].map((v) => v.toFixed(6)).join(","))), at: Date.now() });
          failed = null;
          while (cache.size > CACHE_MAX) cache.delete(cache.keys().next().value);
        } catch (err) {
          console.error(key, err);
          failed = err;
          queue = []; // si riprova al prossimo spostamento
        }
        pending.delete(key);
        onChange();
      }
      if (--running === 0) { $("loading").hidden = true; onChange(); }
    }
    return {
      // Scarica ciò che manca nella vista; le tile non più visibili escono dalla coda.
      update() {
        queue = visible().filter((k) => !pending.has(k) && !(cache.has(k) && Date.now() - cache.get(k).at < MAX_AGE));
        onChange();
        if (queue.length) $("loading").hidden = false;
        for (let i = Math.min(6 - running, queue.length); i > 0; i--) worker();
      },
      // Oggetti nella vista, senza doppioni.
      features() {
        const byId = new Map();
        for (const k of visible()) for (const f of cache.get(k)?.features || []) byId.set(f.id, f);
        return [...byId.values()];
      },
      state: () => ({ loading: running > 0, failed, truncated: visible().some((k) => cache.get(k)?.truncated) }),
    };
  }
  async function getJSON(url) {
    const res = await fetch(url);
    if (!res.ok) throw Object.assign(new Error(`HTTP ${res.status}`), { status: res.status });
    return res.json();
  }
  // Testo per un errore dell'API: 503 finché i dati OSM si stanno importando.
  const errorText = (err) => (err.status === 503 ? "I dati OSM si stanno importando, riprova più tardi" : "Dati non disponibili, riprova tra poco");

  // ---------------------------------------------------------------- dettagli
  // Un solo pannello per volta: a destra sugli schermi grandi, dal basso sui telefoni.
  // setHTML non fa nulla se nel frattempo il pannello è stato chiuso o riaperto.
  const sheet = $("sheet"), sheetBody = $("sheet-body");
  let current = null;
  // Con un id l'indirizzo della pagina contiene l'oggetto aperto (?r=id) e si può
  // condividere; linkedId è quello con cui la pagina è stata aperta: lo riapre il sito.
  const linkedId = new URLSearchParams(location.search).get("r");
  function setLink(id) {
    const url = new URL(location.href);
    if (id == null) url.searchParams.delete("r"); else url.searchParams.set("r", id);
    history.replaceState(history.state, "", url);
  }
  // Sui telefoni le fonti della mappa stanno sopra al pannello.
  new ResizeObserver(() => document.body.style.setProperty("--sheet", `${sheet.offsetHeight}px`)).observe(sheet);
  function closeDetails() {
    if (!current) return;
    const { marker, onClose, id } = current;
    current = null;
    marker.remove();
    sheet.hidden = true;
    sheetBody.innerHTML = "";
    document.body.classList.remove("has-details");
    if (id != null) setLink(null);
    onClose?.();
  }
  // Centro esatto di un punto cliccato: la geometria di queryRenderedFeatures è arrotondata
  // alla tile (si sposta ingrandendo), quindi i punti portano lon e lat tra le proprietà.
  const withPoint = (f, [lon, lat] = f.geometry.coordinates) => ({ ...f, properties: { ...f.properties, lon, lat } });
  const pointOf = (f) => [f.properties.lon, f.properties.lat];
  function openDetails(lngLat, onClose, id) {
    closeDetails();
    const ring = document.createElement("div");
    ring.className = "selected-ring";
    const me = { onClose, id, marker: new maplibregl.Marker({ element: ring, subpixelPositioning: true }).setLngLat(lngLat).addTo(map) };
    current = me;
    if (id != null) setLink(id);
    sheet.hidden = false;
    document.body.classList.add("has-details");
    sheetBody.innerHTML = '<div class="popup muted">Caricamento…</div>';
    // L'oggetto scelto resta visibile nella parte libera della mappa.
    const box = map.getContainer(), p = map.project(lngLat);
    if (MOBILE.matches) map.easeTo({ center: lngLat, offset: [0, -box.clientHeight * 0.24], duration: 300 });
    else if (p.x > box.clientWidth - sheet.offsetWidth - 60) map.easeTo({ center: lngLat, duration: 300 });
    return {
      isOpen: () => current === me,
      setHTML(markup) { if (current === me) { sheetBody.innerHTML = markup; sheetBody.scrollTop = 0; } return this; },
      setPosition(ll) { me.marker.setLngLat(ll); return this; },
    };
  }
  $("sheet-close").addEventListener("click", closeDetails);
  document.addEventListener("keydown", (e) => { if (e.key === "Escape") closeDetails(); });

  // ---------------------------------------------------------------- colori leggibili
  // Testo bianco dove il contrasto basta (4,5:1), altrimenti nero, che allora basta sempre.
  function luminance(color) {
    const rgb = color[0] === "#" ? color.slice(1).match(color.length < 7 ? /./g : /../g).map((h) => parseInt(h.length < 2 ? h + h : h, 16)) : color.match(/[\d.]+/g).map(Number);
    const [r, g, b] = rgb.map((v) => ((v /= 255) <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  }
  const textOn = (color) => (1.05 / (luminance(color) + 0.05) >= 4.5 ? "#fff" : "#000");
  // Etichetta con il colore di una categoria, più scuro della mappa dove serve al testo.
  const DEEP = { "#16a34a": "#15803d", "#4ade80": "#15803d", "#0891b2": "#0e7490", "#0d9488": "#0f766e", "#ea580c": "#c2410c" };
  function badge(label, color, title) {
    const c = DEEP[color] || color;
    return `<span class="badge"${title ? ` title="${esc(title)}"` : ""} style="background:${c};color:${textOn(c)}">${esc(label)}</span>`;
  }

  // ---------------------------------------------------------------- pulsanti
  // Messaggio temporaneo al posto del testo di un pulsante.
  function flash(el, text) {
    const old = el.dataset.label || (el.dataset.label = el.textContent);
    el.textContent = text;
    setTimeout(() => (el.textContent = old), 2500);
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
    return `<a class="wiki-k" href="${esc(wikiUrl(`Key:${k}`))}" target="_blank" rel="noopener" data-wiki="${esc(JSON.stringify(a))}">${esc(k).replace(/[:_]/g, "$&<wbr>")}</a>`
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

  // Pulsanti per modificare un oggetto esistente (type: node, way, relation).
  function editButtons(type, id, [lon, lat], changeset) {
    const hash = new URLSearchParams(changeset).toString().replace(/\+/g, "%20");
    return `<div class="editors"><a class="ed primary" href="https://www.openstreetmap.org/edit?editor=id&${type}=${id}#${esc(hash)}" target="_blank" rel="noopener">Modifica in iD</a>
      <button type="button" class="ed" data-edit="${esc(JSON.stringify({ select: type + id, lon, lat, changeset }))}">Apri in JOSM</button></div>`;
  }
  document.addEventListener("click", async (e) => {
    const b = e.target.closest("[data-edit]");
    if (!b) return;
    const { select, lon, lat, changeset } = JSON.parse(b.dataset.edit), d = 0.0008;
    const q = new URLSearchParams({ left: lon - d, right: lon + d, bottom: lat - d, top: lat + d, select,
      changeset_comment: changeset.comment, changeset_hashtags: changeset.hashtags });
    try {
      await fetch(`http://127.0.0.1:8111/load_and_zoom?${q}`, { mode: "no-cors" });
      flash(b, "Inviato a JOSM ✓");
    } catch (err) {
      flash(b, "JOSM non risponde (controllo remoto attivo?)");
    }
  });

  // Tabella di tutti i tag, richiudibile.
  function tagsTable(tags, open) {
    const keys = Object.keys(tags).sort();
    return `<details class="tags"${open ? " open" : ""}><summary>Tutti i tag (${keys.length})</summary>
      <table>${keys.map((k) => `<tr><th>${wikiKey(k, tags[k])}</th><td>${esc(tags[k])}</td></tr>`).join("")}</table></details>`;
  }

  return { esc, MOBILE, HOVER, createMap, tileLoader, getJSON, errorText, withPoint, pointOf, openDetails, closeDetails, linkedId, setStatus, setCompleteness, setFiltered, setPanel, notice, flash, wikiKey, tagsTable, editButtons, badge, textOn };
})();
