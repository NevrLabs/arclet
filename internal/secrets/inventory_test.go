package secrets

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/chacha20poly1305"
)

func TestRedactInventory(t *testing.T) {
	dsn := os.Getenv("ARCLET_TEST_DSN")
	if dsn == "" {
		t.Skip("requires the CI PostgreSQL fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	admin, err := pgx.Connect(ctx, dsn)
	must(err)
	name := fmt.Sprintf("redact_%d", os.Getpid())
	defer admin.Close(context.Background())
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	must(err)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := admin.Exec(cleanup, "DROP DATABASE "+name+" WITH (FORCE)")
		if err != nil {
			t.Error("could not drop disposable inventory database")
		}
	}()
	cfg, err := pgxpool.ParseConfig(dsn)
	must(err)
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(err)
	defer pool.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		must(err)
	}
	exec(`CREATE SCHEMA arclet_core`)
	exec(`CREATE TABLE arclet_core.secrets (name text PRIMARY KEY, sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 41 AND 4136),
		provider_origin text CHECK (octet_length(provider_origin) BETWEEN 1 AND 267))`)
	key := make([]byte, 32)
	if values, short, err := ReadInventory(ctx, pool, key); err != nil || len(values) != 0 || short != 0 {
		t.Fatal("empty inventory refused")
	}
	origin, err := ParseProviderOrigin(testOrigin, false)
	must(err)
	must(Set(ctx, pool, key, "short", origin, []byte("tiny")))
	must(Set(ctx, pool, key, "bound", origin, []byte("sample/foo")))
	// Legacy records authenticate against a different AAD, but still belong in the snapshot.
	sealed := legacyInventoryFixture(t, key)
	exec(`INSERT INTO arclet_core.secrets VALUES ('legacy', $1, NULL)`, sealed)
	values, short, err := ReadInventory(ctx, pool, key)
	slices.Sort(values)
	if err != nil || short != 1 || !slices.Equal(values, []string{"legacy-value", "sample/foo"}) {
		t.Fatal("authenticated inventory or short count incorrect")
	}

	exec(`UPDATE arclet_core.secrets SET sealed=set_byte(sealed,0,get_byte(sealed,0)#1) WHERE name='bound'`)
	refuse := func(want error) {
		t.Helper()
		values, short, err := ReadInventory(ctx, pool, key)
		if err != want || values != nil || short != 0 {
			t.Fatalf("wrong inventory refusal: %v", err)
		}
	}
	refuse(errResolve)
	// The invalid envelopes must never reach decryption when either SQL limit trips.
	exec(`INSERT INTO arclet_core.secrets SELECT 'bad-'||i, decode(repeat('00',41),'hex'), NULL FROM generate_series(1,126) i`)
	refuse(errInventoryLimit)
	exec(`DELETE FROM arclet_core.secrets WHERE name LIKE 'bad-%'`)
	// 4 × 262000 + 4 × 41 fits without origins; 4 × 267 tips it over.
	exec(`TRUNCATE arclet_core.secrets`)
	exec(`INSERT INTO arclet_core.secrets SELECT i||repeat('n',261999), decode(repeat('00',41),'hex'), repeat('x',267) FROM generate_series(1,4) i`)
	refuse(errInventoryLimit)
}

func legacyInventoryFixture(t *testing.T, key []byte) []byte {
	t.Helper()
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	return aead.Seal(nonce, nonce, []byte("legacy-value"), []byte("arclet:provider:v1:legacy"))
}
