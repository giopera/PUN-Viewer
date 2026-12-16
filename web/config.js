// Where the API lives. Override with ?api=http://localhost:8080 for local testing.
window.PUN_VIEWER_CONFIG = {
  apiUrl: "https://api.giope.re",
  // Stile "colorful" dei tile vettoriali ufficiali di OpenStreetMap (Shortbread, CC0).
  // Stile, sprite e font sono copiati in basemap/ perché vector.openstreetmap.org li
  // serve solo a openstreetmap.org; i tile invece arrivano direttamente da lì.
  styleUrl: "basemap/colorful.json",
  center: [12.5, 42.2],
  zoom: 5.4,
};
