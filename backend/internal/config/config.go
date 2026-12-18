// Package config reads the runtime configuration from environment variables.
// The variable names and defaults are the same as in the Python version.
package config

import (
	"os"
	"strconv"
	"strings"
)

type Config struct {
	DatabaseURL string
	DataDir     string

	// All The Places
	ATPLatestURL     string
	ATPSpider        string
	ATPCheckInterval int
	// Refuse a new PUN snapshot smaller than this share of the previous one.
	ATPMinRatio float64

	// PUN read directly (preferred). Empty URL disables it; All The Places is
	// then the only source.
	PUNAPIURL        string
	PUNCheckInterval int
	PUNAPIDelay      float64
	// Fall back to All The Places when no direct PUN import succeeded for this long.
	PUNFallbackHours int

	// OpenStreetMap data comes from the OSM updater (github.com/giopera/osm-updater).
	UpdaterURL           string
	UpdaterToken         string
	OSMFeedName          string
	FeedRegisterInterval int
	// Street names: DUG completed from the OSM streets near each station
	// (the updater's POST /v1/nearby). StreetLookup=false turns it off.
	StreetLookup        bool
	StreetRadiusM       float64
	StreetRefreshDays   int
	StreetCheckInterval int

	// Conflation
	MatchRadiusM        float64
	NearRadiusM         float64
	ConflateMinInterval int
	ExportsKeep         int

	// API
	CORSOrigins    string
	APIMaxFeatures int
	ListenAddr     string

	UserAgent string
}

func env(name, def string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	return def
}

func envInt(name string, def int) int {
	if v, ok := os.LookupEnv(name); ok {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			panic("invalid " + name + ": " + v)
		}
		return n
	}
	return def
}

func envFloat(name string, def float64) float64 {
	if v, ok := os.LookupEnv(name); ok {
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			panic("invalid " + name + ": " + v)
		}
		return f
	}
	return def
}

func Load() *Config {
	return &Config{
		DatabaseURL: env("DATABASE_URL", "postgresql://pun:pun@localhost:5432/pun"),
		DataDir:     env("DATA_DIR", "/data"),

		ATPLatestURL:     env("ATP_LATEST_URL", "https://data.alltheplaces.xyz/runs/latest.json"),
		ATPSpider:        env("ATP_SPIDER", "piattaforma_unica_nazionale_it"),
		ATPCheckInterval: envInt("ATP_CHECK_INTERVAL", 6*3600),
		ATPMinRatio:      envFloat("ATP_MIN_RATIO", 0.8),

		PUNAPIURL:        env("PUN_API_URL", "https://api.pun.piattaformaunicanazionale.it"),
		PUNCheckInterval: envInt("PUN_CHECK_INTERVAL", 24*3600),
		PUNAPIDelay:      envFloat("PUN_API_DELAY", 0.1),
		PUNFallbackHours: envInt("PUN_FALLBACK_HOURS", 72),

		UpdaterURL:           env("UPDATER_URL", "http://osm-updater:8000"),
		UpdaterToken:         env("UPDATER_TOKEN", ""),
		OSMFeedName:          env("OSM_FEED_NAME", "cscs_charging"),
		FeedRegisterInterval: envInt("FEED_REGISTER_INTERVAL", 3600),
		StreetLookup:         env("STREET_LOOKUP", "true") == "true",
		StreetRadiusM:        envFloat("STREET_RADIUS_M", 150),
		StreetRefreshDays:    envInt("STREET_REFRESH_DAYS", 30),
		StreetCheckInterval:  envInt("STREET_CHECK_INTERVAL", 3600),

		MatchRadiusM:        envFloat("MATCH_RADIUS_M", 150),
		NearRadiusM:         envFloat("NEAR_RADIUS_M", 50),
		ConflateMinInterval: envInt("CONFLATE_MIN_INTERVAL", 180),
		ExportsKeep:         envInt("EXPORTS_KEEP", 14),

		CORSOrigins:    env("CORS_ORIGINS", "https://charging.giope.re,https://giopera.github.io,http://localhost:5173,http://localhost:8000"),
		APIMaxFeatures: envInt("API_MAX_FEATURES", 4000),
		ListenAddr:     env("LISTEN_ADDR", ":8000"),

		UserAgent: env("USER_AGENT", "pun-viewer/0.2 (+https://github.com/giopera/PUN-Viewer)"),
	}
}
