// Package store is the Postgres persistence layer (pgx/v5): a connection pool,
// an embedded migration runner, and typed queries for each table.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.up.sql
var migrationsFS embed.FS

// Store wraps the pgx pool.
type Store struct{ pool *pgxpool.Pool }

// connConfig parses the DSN. CacheDescribe avoids server-side prepared
// statements, which break behind transaction-mode poolers such as Neon's
// pooled endpoint / PgBouncer.
func connConfig(dsn string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeCacheDescribe
	cfg.ConnConfig.ConnectTimeout = 10 * time.Second
	return cfg, nil
}

// Open creates the pool (at most maxConns connections) and verifies connectivity.
func Open(ctx context.Context, dsn string, maxConns int) (*Store, error) {
	cfg, err := connConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	if maxConns < 1 {
		maxConns = 5
	}
	cfg.MaxConns = int32(maxConns)
	cfg.MinConns = 1
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.HealthCheckPeriod = time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	s := &Store{pool: pool}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := s.Ping(pctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres ping: %w", err)
	}
	return s, nil
}

// Close releases the pool.
func (s *Store) Close() { s.pool.Close() }

// Ping runs a trivial query.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// IsUniqueViolation reports a Postgres unique-constraint error, optionally
// restricted to one constraint/index name.
func IsUniqueViolation(err error, constraint string) bool {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23505" {
		return false
	}
	return constraint == "" || pe.ConstraintName == constraint
}

// ---- migrations -----------------------------------------------------------

// lockKey serializes concurrent boots on the same advisory lock.
const lockKey int64 = 4119872331

var migrationName = regexp.MustCompile(`^(\d+)_(.+)\.up\.sql$`)

type migration struct {
	version int64
	name    string
	sql     string
}

// Migrate applies pending migrations embedded in the binary.
//
// It is wire-compatible with golang-migrate: same migrations/NNN_name.up.sql
// naming and the same single-row schema_migrations(version, dirty) table, so a
// database previously migrated by golang-migrate (or the Node port) is picked
// up at its current version instead of re-running 001.
//
// Each migration runs in its own transaction holding a transaction-scoped
// advisory lock (safe behind a transaction pooler), so a failure rolls back
// completely and leaves no "dirty" state.
func Migrate(ctx context.Context, dsn string) error {
	migs, err := loadMigrations()
	if err != nil {
		return err
	}
	cfg, err := connConfig(dsn)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig)
	if err != nil {
		return fmt.Errorf("migrate: connect: %w", err)
	}
	defer conn.Close(ctx)

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version BIGINT NOT NULL PRIMARY KEY, dirty BOOLEAN NOT NULL)`); err != nil {
		return fmt.Errorf("migrate: create schema_migrations: %w", err)
	}

	for _, m := range migs {
		applied, err := applyOne(ctx, conn, m)
		if err != nil {
			return fmt.Errorf("migration %03d_%s failed: %w", m.version, m.name, err)
		}
		if applied {
			slog.Info("migration applied", "version", m.version, "name", m.name)
		}
	}
	return nil
}

func applyOne(ctx context.Context, conn *pgx.Conn, m migration) (bool, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockKey); err != nil {
		return false, err
	}
	var cur int64
	var dirty bool
	err = tx.QueryRow(ctx, "SELECT version, dirty FROM schema_migrations LIMIT 1").Scan(&cur, &dirty)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if dirty {
		return false, fmt.Errorf("database is dirty at version %d; fix the schema by hand, then UPDATE schema_migrations SET dirty = false", cur)
	}
	if m.version <= cur {
		return false, nil
	}
	if _, err := tx.Exec(ctx, m.sql); err != nil { // no args => simple protocol, multi-statement OK
		return false, err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM schema_migrations"); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version, dirty) VALUES ($1, false)", m.version); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func loadMigrations() ([]migration, error) {
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		mt := migrationName.FindStringSubmatch(e.Name())
		if mt == nil {
			continue
		}
		v, _ := strconv.ParseInt(mt[1], 10, 64)
		b, err := migrationsFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: mt[2], sql: string(b)})
	}
	if len(out) == 0 {
		return nil, errors.New("no migrations embedded")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}
