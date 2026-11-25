package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/NevrLabs/arclet/internal/engine"
	"github.com/jackc/pgx/v5/pgxpool"
)

func databasePool(ctx context.Context) (*pgxpool.Pool, error) {
	dsn := os.Getenv("ARCLET_DSN")
	if dsn == "" {
		return nil, errors.New("set ARCLET_DSN to a dedicated PostgreSQL database")
	}
	pool, err := engine.Connect(ctx, dsn, engine.DefaultLimits)
	if errors.Is(err, engine.ErrInsecureTransport) {
		return nil, err
	}
	if err != nil {
		return nil, errors.New("invalid database configuration")
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, errors.New("cannot connect to PostgreSQL")
	}
	return pool, nil
}

// schemaCheck is shared by serve and the doctor lane.
func schemaCheck(ctx context.Context, pool *pgxpool.Pool) error {
	return engine.SchemaReady(ctx, pool)
}

func migrateCommand(ctx context.Context, out io.Writer, plan bool) error {
	pool, err := databasePool(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	steps, err := engine.Migrate(ctx, pool, plan, nil)
	if err != nil {
		return err
	}
	if len(steps) == 0 {
		_, err := fmt.Fprintln(out, "Arclet schema is up to date")
		return err
	}
	for _, step := range steps {
		if _, err := fmt.Fprintln(out, step); err != nil {
			return err
		}
	}
	return nil
}
