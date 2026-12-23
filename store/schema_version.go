package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ycvk/acorn/core"
)

// schemaVersion is the user_version of every database Acorn writes. The
// schema had a single version up to 43; since then the kernel and each layer
// above it version their own tables in schema_modules.
const schemaVersion = 43

// Module is a part of the schema that versions itself in schema_modules.
// Create lays the module out in a database without it; Migrations[i]
// upgrades it from version i+1 to version i+2. A layout change appends a
// migration and records the new layout under the module's testdata/schema.
type Module struct {
	Name       string
	Create     string
	Migrations []func(context.Context, *sql.Tx) error
}

// Version is the version of the module this build lays out and reads.
func (m Module) Version() int { return len(m.Migrations) + 1 }

const schemaModulesTable = `CREATE TABLE IF NOT EXISTS schema_modules (module TEXT PRIMARY KEY, version INTEGER NOT NULL);`

// kernelModule is the kernel's tables: threads, runs, events, skills, and
// the sources and exclusions memory is built on. Laying it out writes the
// database's user_version.
var kernelModule = Module{
	Name:   "kernel",
	Create: storeBootstrapTables + memorySchema + memorySourceTriggers + storeBootstrapIndexes + schemaModulesTable + fmt.Sprintf("\nPRAGMA user_version = %d;", schemaVersion),
	Migrations: []func(context.Context, *sql.Tx) error{
		addSessionWorkDir,
		addSessionAgent,
		addSessionAgentHandover,
	},
}

// addSessionWorkDir gives each thread the directory its commands run in;
// threads from before have none.
func addSessionWorkDir(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN work_dir TEXT NOT NULL DEFAULT ''`)
	return err
}

// addSessionAgent records which agent runs each thread and the agent's
// session for it; threads from before run on the kernel's own runtime.
func addSessionAgent(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []string{"agent", "agent_session"} {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN `+column+` TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return nil
}

// addSessionAgentHandover notes the threads whose agent took over from another
// executor and has yet to be told what was said.
func addSessionAgentHandover(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN agent_handover INTEGER NOT NULL DEFAULT 0`)
	return err
}

// openSchema brings a database from before schema modules to version 43
// through upgradeLegacy, then lays out or upgrades the kernel module. Without
// upgradeLegacy such a database is refused.
func (s *Store) openSchema(ctx context.Context, upgradeLegacy func(context.Context, *Store) error) error {
	tables, modules, err := schemaState(ctx, s.db)
	if err != nil {
		return err
	}
	if tables > 0 && !modules {
		if upgradeLegacy == nil {
			return fmt.Errorf("%w: the database predates schema modules and nothing upgrades it", core.ErrUnsupportedStorageSchema)
		}
		if err := s.lockForUpgrade(); err != nil {
			return err
		}
		if err := upgradeLegacy(ctx, s); err != nil {
			return err
		}
		if err := s.releaseUpgradeLock(); err != nil {
			return err
		}
	}
	return s.OpenModule(ctx, kernelModule)
}

// schemaState counts the database's tables and tells whether it versions
// modules.
func schemaState(ctx context.Context, db *sql.DB) (tables int, modules bool, err error) {
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`).Scan(&tables); err != nil {
		return 0, false, fmt.Errorf("count tables: %w", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) > 0 FROM sqlite_master WHERE type='table' AND name='schema_modules'`).Scan(&modules); err != nil {
		return 0, false, fmt.Errorf("find schema modules: %w", err)
	}
	return tables, modules, nil
}

// OpenModule lays out a module the database does not have and upgrades an
// older one under the exclusive storage lock, committing each step with the
// module's new version. It refuses a module newer than this build.
func (s *Store) OpenModule(ctx context.Context, m Module) error {
	version, err := moduleVersion(ctx, s.db, m.Name)
	if err != nil {
		return err
	}
	switch {
	case version == 0:
		return createModule(ctx, s.db, m)
	case version > m.Version():
		return fmt.Errorf("%w: the %s schema is at version %d and this build reads up to %d; install a newer version", core.ErrUnsupportedStorageSchema, m.Name, version, m.Version())
	case version < m.Version():
		if err := s.lockForUpgrade(); err != nil {
			return err
		}
		return errors.Join(migrateModule(ctx, s.db, m, version), s.releaseUpgradeLock())
	}
	return nil
}

// moduleVersion reads a module's version; 0 means the database does not have
// the module.
func moduleVersion(ctx context.Context, db *sql.DB, name string) (int, error) {
	_, modules, err := schemaState(ctx, db)
	if err != nil || !modules {
		return 0, err
	}
	var version int
	err = db.QueryRowContext(ctx, `SELECT version FROM schema_modules WHERE module = ?`, name).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read %s schema version: %w", name, err)
	}
	return version, nil
}

// createModule lays a module out and records its version in one
// transaction.
func createModule(ctx context.Context, db *sql.DB, m Module) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer RollbackOnErr(tx, &err, "create "+m.Name+" schema")
	if _, err := tx.ExecContext(ctx, m.Create); err != nil {
		return fmt.Errorf("create %s schema: %w", m.Name, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_modules(module, version) VALUES(?, ?)`, m.Name, m.Version()); err != nil {
		return fmt.Errorf("record %s schema version: %w", m.Name, err)
	}
	return tx.Commit()
}

// migrateModule applies m.Migrations[from-1:] in order with foreign keys off;
// each step must leave no broken foreign key.
func migrateModule(ctx context.Context, db *sql.DB, m Module, from int) (err error) {
	if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer func() {
		_, on := db.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
		err = errors.Join(err, on)
	}()
	for version := from; version < m.Version(); version++ {
		if err := migrateModuleStep(ctx, db, m.Name, version, m.Migrations[version-1]); err != nil {
			return fmt.Errorf("migrate %s schema %d to %d: %w", m.Name, version, version+1, err)
		}
	}
	return nil
}

func migrateModuleStep(ctx context.Context, db *sql.DB, module string, version int, step func(context.Context, *sql.Tx) error) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer RollbackOnErr(tx, &err, "migrate schema")
	if err := step(ctx, tx); err != nil {
		return err
	}
	broken, err := brokenForeignKeys(ctx, tx)
	if err != nil {
		return err
	}
	if broken {
		return fmt.Errorf("migration leaves broken foreign keys")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE schema_modules SET version = ? WHERE module = ?`, version+1, module); err != nil {
		return err
	}
	return tx.Commit()
}

func brokenForeignKeys(ctx context.Context, tx *sql.Tx) (bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	broken := rows.Next()
	return broken, rows.Err()
}
