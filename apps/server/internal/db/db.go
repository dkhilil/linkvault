// Package db opens the PostgreSQL pool shared by the handlers.
package db

import (
	"context"
	"fmt"
	"net/url"

	"github.com/jackc/pgx/v5/pgxpool"
)

// prismaParams are DATABASE_URL query parameters only Prisma understands;
// PostgreSQL would reject them as unknown settings.
var prismaParams = []string{"schema", "connection_limit", "pool_timeout", "pgbouncer", "socket_timeout", "statement_cache_size", "sslaccept", "sslidentity", "sslpassword"}

// Open connects to the database of a Prisma-style DATABASE_URL.
func Open(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	connString, err := ConnString(databaseURL)
	if err != nil {
		return nil, err
	}

	pool, err := pgxpool.New(ctx, connString)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database: %w", err)
	}
	return pool, nil
}

// ConnString turns a Prisma-style DATABASE_URL into a pgx connection string:
// it drops the Prisma-only parameters and turns Prisma's schema parameter
// into a search_path.
func ConnString(databaseURL string) (string, error) {
	u, err := url.Parse(databaseURL)
	if err != nil {
		return "", fmt.Errorf("DATABASE_URL: %w", err)
	}

	q := u.Query()
	schema := q.Get("schema")
	for _, p := range prismaParams {
		q.Del(p)
	}
	if schema != "" {
		q.Set("search_path", schema)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}
