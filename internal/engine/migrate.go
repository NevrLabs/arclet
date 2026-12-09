package engine

import (
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/0*.sql
var migrationSQL embed.FS

//go:embed migrations/catalog.sql
var catalogSQL string

var migrations = []string{"baseline", "schedules", "import", "hardening", "task_created_at", "messaging", "context_event", "memory", "skill_selection", "definition_candidates", "session_search", "secret_origin", "session_model", "workspace_undo", "tool_source", "session_tool_rule", "session_children", "session_workspace", "session_approval_mode", "intent_approval_attribution", "context_estimate", "session_reasoning", "delivery_lineage"}

// Masks are in schedule/import/hardening bit order. These pins come from the
// reviewed pre-ledger DDL, not from the database being adopted.
var legacyMasks = map[string]uint8{
	"900a9ed188df84da788e8e220318e3b79e5065bba5309667e733612e1abe2dd5": 0,
	"93dceaa740c7c8239148264cffc9093798a7db59a9f2a6cadb11121130ceec1a": 1,
	"c62fe317926253d647d9dd3088b4780b05f02961469354add7afe5690e6b4d92": 2,
	"c1f140c74a872d7920991d25db5fc91df716a2a436e01264625507022d0b25b3": 3,
	"626552958250cbf7d38e7b64a6fc669b1ff631b8a0e5d12aa2a42c5e8d600577": 4,
	"e116ae0b5d342e058981c74e60a22da7b3dd2b788ef5904af22e3921731af970": 5,
	"b18783193a47576c7008b7d7413eb1fb63c46497f08662a001e36311982f1544": 6,
	"4bb774b2fbf8a6919187fe150bdd381cdd3544bbb49eb5358bd1664906f87219": 7,
}

// Update this pin with each new migration, not in response to database drift.
const currentCatalog = "0000000000000000000000000000000000000000000000000000000000000000" // provisional until CI measures the catalog

const migrationLock = `SELECT pg_advisory_xact_lock(1095910220, 1)` // ARCL, schema
const createLedger = `CREATE TABLE arclet_core.schema_version (
  version integer PRIMARY KEY CHECK (version > 0),
  checksum text NOT NULL CHECK (checksum COLLATE "C" ~ '^[0-9a-f]{64}$')
)`

type schemaState struct {
	ledger  bool
	version int
	legacy  uint8 // bit 0 is baseline, then schedules/import/hardening
}

func migrationFile(i int) string {
	return fmt.Sprintf("%04d_%s.sql", i+1, migrations[i])
}

func migrationBytes(i int) []byte {
	data, err := migrationSQL.ReadFile("migrations/" + migrationFile(i))
	if err != nil {
		panic(err) // build invariant: every listed file must be embedded
	}
	return data
}

func schemaEnvironment(ctx context.Context, tx pgx.Tx) error {
	var encoding, version string
	if err := tx.QueryRow(ctx, `SELECT current_setting('server_encoding'), current_setting('server_version_num')`).Scan(&encoding, &version); err != nil {
		return errors.New("cannot read PostgreSQL version and encoding")
	}
	if len(version) != 6 || version[:2] != "18" {
		return errors.New("Arclet requires PostgreSQL 18")
	}
	if encoding != "UTF8" {
		return errors.New("Arclet requires a UTF8-encoded PostgreSQL database")
	}
	return nil
}

func inspectSchema(ctx context.Context, tx pgx.Tx) (schemaState, error) {
	var s schemaState
	if err := schemaEnvironment(ctx, tx); err != nil {
		return s, err
	}
	var core bool
	var ledgerKind string
	if err := tx.QueryRow(ctx, `SELECT to_regnamespace('arclet_core') IS NOT NULL,
		coalesce((SELECT CASE WHEN relrowsecurity OR relispartition OR relpersistence <> 'p' THEN '?' ELSE relkind::text END
		FROM pg_class WHERE oid = to_regclass('arclet_core.schema_version')), '')`).Scan(&core, &ledgerKind); err != nil {
		return s, errors.New("cannot inspect Arclet schema")
	}
	if !core {
		return s, nil
	}
	if ledgerKind != "" && ledgerKind != "r" {
		return s, errors.New("invalid Arclet schema_version ledger; restore or inspect the database")
	}
	if ledgerKind == "r" {
		s.ledger = true
		rows, err := tx.Query(ctx, `SELECT version, checksum FROM ONLY arclet_core.schema_version ORDER BY version`)
		if err != nil {
			return s, errors.New("cannot read Arclet schema_version ledger")
		}
		defer rows.Close()
		for rows.Next() {
			var version int
			var checksum string
			if err := rows.Scan(&version, &checksum); err != nil {
				return s, errors.New("invalid Arclet schema_version ledger")
			}
			if version > len(migrations) {
				return s, fmt.Errorf("Arclet schema version %d is ahead of this binary (%d); use a newer binary", version, len(migrations))
			}
			if version != s.version+1 {
				return s, errors.New("Arclet schema_version ledger has a gap or duplicate; restore or inspect the database")
			}
			if checksum != fmt.Sprintf("%x", sha256.Sum256(migrationBytes(version-1))) {
				return s, fmt.Errorf("Arclet migration %s checksum mismatch; restore or use the matching binary", migrationFile(version-1))
			}
			s.version = version
		}
		if rows.Err() != nil || s.version == 0 {
			return s, errors.New("cannot read a complete Arclet schema_version ledger")
		}
		rows.Close()
		if s.version == len(migrations) {
			return s, verifyCurrentCatalog(ctx, tx)
		}
		return s, nil
	}
	var fingerprint string
	if err := tx.QueryRow(ctx, catalogSQL).Scan(&fingerprint); err != nil {
		return s, errors.New("cannot inspect pre-ledger Arclet catalog")
	}
	mask, ok := legacyMasks[fingerprint]
	if !ok {
		return s, errors.New("unknown pre-ledger schema in arclet_core; restore a known backup or inspect the drift")
	}
	s.legacy = 1 | mask<<1
	return s, nil
}

func verifyCurrentCatalog(ctx context.Context, tx pgx.Tx) error {
	var fingerprint string
	if err := tx.QueryRow(ctx, catalogSQL).Scan(&fingerprint); err != nil {
		return errors.New("cannot inspect current Arclet catalog")
	}
	if fingerprint != currentCatalog {
		return fmt.Errorf("Arclet catalog drift after schema_version (measured %s); restore a known backup or inspect the drift", fingerprint)
	}
	return nil
}

// SchemaReady is a read-only snapshot for serve and doctor. It never upgrades.
func SchemaReady(ctx context.Context, pool *pgxpool.Pool) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		s, err := inspectSchema(ctx, tx)
		if err != nil {
			return err
		}
		if !s.ledger || s.version != len(migrations) {
			return errors.New("Arclet schema is not ready; run arclet migrate --plan, then arclet migrate (or arclet init for a new install)")
		}
		return nil
	})
}

// Migrate reports pending work. With plan=true it only reads a snapshot.
// initInstall is supplied only by init, and runs before committing a fresh schema.
func Migrate(ctx context.Context, pool *pgxpool.Pool, plan bool, initInstall func() error) ([]string, error) {
	var steps []string
	// Take the snapshot AFTER waiting for the lock: repeatable read would
	// otherwise retain the catalog from before another migrator committed.
	opts := pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}
	if plan {
		opts = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	}
	err := pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
		if !plan {
			// ponytail: one lock and one transaction per database; use a
			// separately reviewed online path for DDL beyond the preview timeouts.
			if _, err := tx.Exec(ctx, migrationLock); err != nil {
				return errors.New("cannot acquire Arclet migration lock; retry after the other migration finishes")
			}
		}
		s, err := inspectSchema(ctx, tx)
		if err != nil {
			return err
		}
		if initInstall != nil && (s.ledger || s.legacy != 0) {
			return errors.New("Arclet database is already initialized; use arclet migrate for schema upgrades")
		}
		for i := s.version; i < len(migrations); i++ {
			action := "apply"
			if s.legacy&(1<<i) != 0 {
				action = "adopt"
			}
			steps = append(steps, action+" "+migrationFile(i))
			if plan {
				continue
			}
			data := migrationBytes(i)
			if action == "apply" {
				if _, err := tx.Exec(ctx, string(data), pgx.QueryExecModeSimpleProtocol); err != nil {
					return fmt.Errorf("Arclet migration %s failed; no migrations committed (check database permissions and existing rows)", migrationFile(i))
				}
			}
			if i == 0 {
				if _, err := tx.Exec(ctx, createLedger); err != nil {
					return errors.New("cannot create Arclet schema_version ledger")
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO arclet_core.schema_version (version, checksum) VALUES ($1, $2)`, i+1, fmt.Sprintf("%x", sha256.Sum256(data))); err != nil {
				return errors.New("cannot record Arclet schema migration")
			}
		}
		if !plan && len(steps) > 0 {
			if err := verifyCurrentCatalog(ctx, tx); err != nil {
				return err
			}
		}
		if initInstall != nil {
			return initInstall()
		}
		return nil
	})
	return steps, err
}
