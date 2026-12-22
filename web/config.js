// Where the API lives. Override with ?api=http://localhost:8080 for local testing.
window.PUN_VIEWER_CONFIG = {
  apiUrl: "https://api-charging.giope.re",
  // Mappa di base: MapTiler (schema OpenMapTiles), stile "openstreetmap".
  // La chiave è pubblica per natura (viene inviata dal browser): su
  // cloud.maptiler.com limitala ai domini del sito (Allowed HTTP origins).
  // Piano gratuito: solo uso non commerciale, logo MapTiler e attribuzione visibili
  // (gestiti da app.js), nessuna cache lato server o proxy dei tile.
  maptilerKey: "WaijOQrVc5WJRYoGXHQb",
  maptilerMap: "openstreetmap",
  maptilerMapDark: "openstreetmap-dark", // tema scuro
  // Senza chiave: tile vettoriali ufficiali di OpenStreetMap (Shortbread, stile CC0
  // "colorful"; stile, sprite e font copiati in basemap/).
  fallbackStyleUrl: "basemap/colorful.json",
  center: [12.5, 42.2],
  zoom: 5.4,
};
