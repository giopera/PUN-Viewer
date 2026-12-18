// Command cscs runs the CSCS backend: the HTTP API and the worker.
//
//	cscs serve                    HTTP API on LISTEN_ADDR (default :8000)
//	cscs worker [--once]          job loop: PUN import, comparison, export
//	cscs worker pun|atp           force a PUN / All The Places import now
//	cscs worker osm-feed          register the OSM feed again and show its state
//	cscs worker conflate|export   rebuild the comparison / write a PBF snapshot now
//	cscs healthcheck              exit 0 if the local API answers /healthz
//
// Called as punviewer-updater (the name of the old Python worker), it behaves
// like "cscs worker".
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/giopera/pun-viewer/backend/internal/api"
	"github.com/giopera/pun-viewer/backend/internal/config"
	"github.com/giopera/pun-viewer/backend/internal/conflate"
	"github.com/giopera/pun-viewer/backend/internal/db"
	"github.com/giopera/pun-viewer/backend/internal/export"
	"github.com/giopera/pun-viewer/backend/internal/osmfeed"
	"github.com/giopera/pun-viewer/backend/internal/pun"
	"github.com/giopera/pun-viewer/backend/internal/worker"
)

const usage = `usage: cscs serve | cscs worker [--once] [loop|pun|atp|osm-feed|conflate|export] | cscs healthcheck`

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	args := os.Args[1:]
	if filepath.Base(os.Args[0]) == "punviewer-updater" {
		args = append([]string{"worker"}, args...)
	} else if len(args) > 0 && args[0] == "punviewer-updater" {
		// An old docker-compose.yml: command ["punviewer-updater", "loop"].
		args[0] = "worker"
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	var err error
	switch args[0] {
	case "serve", "api":
		err = serve(ctx)
	case "worker":
		err = runWorker(ctx, args[1:])
	case "healthcheck":
		err = healthcheck()
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context) error {
	cfg := config.Load()
	// Create/upgrade the schema before serving (waits for the database).
	pool, err := db.Connect(ctx, poolURL(cfg.DatabaseURL), 10, 0)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           api.New(cfg, pool),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	slog.Info("API listening", "addr", cfg.ListenAddr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// poolURL adds a short connect timeout for the API (a down database answers 503 quickly).
func poolURL(u string) string {
	if strings.Contains(u, "connect_timeout") {
		return u
	}
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	if strings.HasPrefix(u, "postgres://") || strings.HasPrefix(u, "postgresql://") {
		return u + sep + "connect_timeout=5"
	}
	return u + " connect_timeout=5"
}

func printJSON(v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}

func runWorker(ctx context.Context, args []string) error {
	once := false
	cmd := "loop"
	for _, a := range args {
		switch a {
		case "--once":
			once = true
		case "loop", "pun", "atp", "osm-feed", "conflate", "export":
			cmd = a
		default:
			return fmt.Errorf("unknown worker argument %q\n%s", a, usage)
		}
	}
	cfg := config.Load()
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return err
	}
	pool, err := db.Connect(ctx, cfg.DatabaseURL, 4, 0)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	switch cmd {
	case "atp":
		_, err = pun.RunATP(ctx, cfg, pool, true)
		return err
	case "pun":
		_, err = pun.RunPUN(ctx, cfg, pool, true)
		return err
	case "osm-feed":
		sub, err := osmfeed.Register(ctx, cfg)
		if err != nil {
			return err
		}
		printJSON(sub)
		if _, err := osmfeed.EnsureView(ctx, cfg, pool); err != nil {
			return err
		}
		st, err := osmfeed.Sync(ctx, cfg, pool)
		fmt.Println(st)
		return err
	case "conflate":
		stats, err := conflate.Run(ctx, cfg, pool)
		if err == nil {
			printJSON(stats)
		}
		return err
	case "export":
		path, err := export.Run(ctx, cfg, pool)
		if err == nil {
			fmt.Println(path)
		}
		return err
	}
	worker.New(cfg, pool).Loop(ctx, once)
	return nil
}

func healthcheck() error {
	addr := config.Load().ListenAddr
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("healthz: HTTP %d", resp.StatusCode)
	}
	return nil
}
