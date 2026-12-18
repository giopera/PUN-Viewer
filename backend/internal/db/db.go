// Package db holds the database helpers: connection, schema migration and the
// kv_state checkpoint store.
package db

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/giopera/pun-viewer/backend/internal/pyval"
)

//go:embed schema.sql
var schemaSQL string

// Querier is what both a pool and a transaction offer.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Connect opens a pool, waiting for the database to come up (e.g. after a
// reboot). retries <= 0 waits forever.
func Connect(ctx context.Context, url string, maxConns int32, retries int) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = 10 * time.Second
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	delay := time.Second
	for attempt := 1; ; attempt++ {
		err = pool.Ping(ctx)
		if err == nil {
			return pool, nil
		}
		if retries > 0 && attempt >= retries {
			pool.Close()
			return nil, err
		}
		slog.Warn("database not ready, retrying", "err", err, "in", delay)
		select {
		case <-ctx.Done():
			pool.Close()
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, 30*time.Second)
	}
}

// Migrate runs the idempotent schema.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Serialise concurrent migrations (api + worker starting together).
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(4242)"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schemaSQL)
		return err
	})
}

// GetStateRaw returns the raw JSON of a kv_state value, or nil.
func GetStateRaw(ctx context.Context, q Querier, key string) ([]byte, error) {
	var raw []byte
	err := q.QueryRow(ctx, "SELECT value FROM kv_state WHERE key = $1", key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return raw, err
}

// GetState decodes a kv_state value into v (json.Number for numbers). It
// returns false when the key does not exist or holds JSON null.
func GetState(ctx context.Context, q Querier, key string, v any) (bool, error) {
	raw, err := GetStateRaw(ctx, q, key)
	if err != nil || raw == nil || string(raw) == "null" {
		return false, err
	}
	return true, pyval.Decode(raw, v)
}

// GetMap returns a kv_state object value, or an empty map.
func GetMap(ctx context.Context, q Querier, key string) (map[string]any, error) {
	m := map[string]any{}
	ok, err := GetState(ctx, q, key, &m)
	if err != nil {
		return nil, err
	}
	if !ok || m == nil {
		m = map[string]any{}
	}
	return m, nil
}

// GetFloat returns a numeric kv_state value (an epoch timestamp, say).
func GetFloat(ctx context.Context, q Querier, key string) (float64, bool, error) {
	var v any
	ok, err := GetState(ctx, q, key, &v)
	if err != nil || !ok {
		return 0, false, err
	}
	f, fok := pyval.Float(v)
	return f, fok, nil
}

// SetState upserts a kv_state value.
func SetState(ctx context.Context, q Querier, key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO kv_state (key, value, updated_at) VALUES ($1, $2::jsonb, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, key, string(b))
	return err
}

// DeleteState removes a kv_state key.
func DeleteState(ctx context.Context, q Querier, key string) error {
	_, err := q.Exec(ctx, "DELETE FROM kv_state WHERE key = $1", key)
	return err
}

// MarkDirty flags that inputs changed and the comparison must run again.
func MarkDirty(ctx context.Context, q Querier, source string) error {
	return SetState(ctx, q, "conflation.dirty", map[string]any{"source": source, "at": pyval.Epoch()})
}

// Normalize round-trips a value through JSON, so that it compares equal to the
// same value decoded from the database.
func Normalize(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = pyval.Decode(b, &out)
	return out
}

// IsUnavailable reports errors caused by the database being unreachable
// (as opposed to a bad query).
func IsUnavailable(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// Class 08: connection exception; 57P: operator intervention (shutdown).
		return len(pgErr.Code) >= 2 && (pgErr.Code[:2] == "08" || pgErr.Code[:3] == "57P")
	}
	return true
}
