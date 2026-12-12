package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/core"
)

// recordedLayoutPath is the layout a kernel-only database has at a kernel
// version. Layouts are written once, when their version is new: set
// ACORN_RECORD_SCHEMA=1 and run TestOpenCreatesTheRecordedLayout.
func recordedLayoutPath(version int) string {
	return filepath.Join("testdata", "schema", fmt.Sprintf("kernel-v%d.sql", version))
}

// layoutStatements lists the CREATE statements of a database in creation
// order, leaving out SQLite's own objects and the shadow tables FTS5 creates
// for each virtual table.
func layoutStatements(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT type,name,sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
 ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END, name`)
	if err != nil {
		t.Fatal(err)
	}
	type object struct{ kind, name, sql string }
	var objects []object
	var virtual []string
	if err := scanRows(rows, func(scan func(...any) error) error {
		var o object
		if err := scan(&o.kind, &o.name, &o.sql); err != nil {
			return err
		}
		if strings.HasPrefix(strings.ToUpper(o.sql), "CREATE VIRTUAL TABLE") {
			virtual = append(virtual, o.name)
		}
		objects = append(objects, o)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, o := range objects {
		shadow := false
		for _, v := range virtual {
			shadow = shadow || strings.HasPrefix(o.name, v+"_")
		}
		if !shadow {
			out = append(out, o.sql+";")
		}
	}
	return out
}

func readLayout(t *testing.T, version int) string {
	t.Helper()
	data, err := os.ReadFile(recordedLayoutPath(version))
	if err != nil {
		t.Fatalf("recorded layout kernel-v%d: %v", version, err)
	}
	return string(data)
}

func openRaw(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "acorn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestOpenCreatesTheRecordedLayout(t *testing.T) {
	s := openTestStore(t)
	var version, kernel int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version=%d err=%v, want %d", version, err, schemaVersion)
	}
	if err := s.db.QueryRow(`SELECT version FROM schema_modules WHERE module = 'kernel'`).Scan(&kernel); err != nil || kernel != kernelModule.Version() {
		t.Fatalf("kernel schema version=%d err=%v, want %d", kernel, err, kernelModule.Version())
	}
	layout := strings.Join(layoutStatements(t, s.db), "\n") + "\n"
	path := recordedLayoutPath(kernelModule.Version())
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && os.Getenv("ACORN_RECORD_SCHEMA") == "1" {
		if err := os.WriteFile(path, []byte(layout), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if recorded := readLayout(t, kernelModule.Version()); layout != recorded {
		t.Fatalf("the kernel schema differs from %s; a layout change needs a kernel migration and the new layout recorded", path)
	}
}

// A database at every recorded kernel version upgrades to the layout of a
// new one.
func TestEveryRecordedKernelVersionUpgradesToTheNewLayout(t *testing.T) {
	for version := 1; version < kernelModule.Version(); version++ {
		t.Run(fmt.Sprintf("kernel-v%d", version), func(t *testing.T) {
			dir := t.TempDir()
			raw := openRaw(t, dir)
			setup := readLayout(t, version) + fmt.Sprintf("PRAGMA user_version = %d; INSERT INTO schema_modules(module, version) VALUES('kernel', %d);", schemaVersion, version)
			if _, err := raw.Exec(setup); err != nil {
				t.Fatalf("build kernel v%d: %v", version, err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(dir)
			if err != nil {
				t.Fatalf("open kernel v%d: %v", version, err)
			}
			t.Cleanup(func() { _ = s.Close() })
			if layout := strings.Join(layoutStatements(t, s.db), "\n") + "\n"; layout != readLayout(t, kernelModule.Version()) {
				t.Fatalf("kernel v%d upgraded to a layout that differs from a new database's", version)
			}
		})
	}
}

func TestOpenRefusesDatabasesItCannotRead(t *testing.T) {
	for name, setup := range map[string]string{
		"no schema modules": `CREATE TABLE sessions(session_id TEXT PRIMARY KEY); PRAGMA user_version = 42;`,
		"newer kernel":      fmt.Sprintf(`CREATE TABLE schema_modules (module TEXT PRIMARY KEY, version INTEGER NOT NULL); INSERT INTO schema_modules VALUES('kernel', %d);`, kernelModule.Version()+1),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			raw := openRaw(t, dir)
			if _, err := raw.Exec(setup); err != nil {
				t.Fatal(err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(dir); !errors.Is(err, core.ErrUnsupportedStorageSchema) {
				t.Fatalf("Open = %v, want unsupported schema", err)
			}
		})
	}
}

// A module is laid out once; an upgrade commits each step with its version,
// so a failed step leaves the module at the version before it and the next
// open resumes there.
func TestOpenModuleCommitsEachStepWithItsVersion(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	notes := Module{Name: "notes", Create: `CREATE TABLE notes(id INTEGER PRIMARY KEY);`}
	if err := s.OpenModule(ctx, notes); err != nil {
		t.Fatal(err)
	}
	var applied []int
	step := func(version int, fail bool) func(context.Context, *sql.Tx) error {
		return func(ctx context.Context, tx *sql.Tx) error {
			applied = append(applied, version)
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE notes ADD COLUMN c%d TEXT NOT NULL DEFAULT ''`, version)); err != nil {
				return err
			}
			if fail {
				return errors.New("step failed")
			}
			return nil
		}
	}
	notes.Migrations = []func(context.Context, *sql.Tx) error{step(1, false), step(2, true), step(3, false)}
	err := s.OpenModule(ctx, notes)
	if err == nil || !strings.Contains(err.Error(), "migrate notes schema 2 to 3") {
		t.Fatalf("open = %v, want the failing step named", err)
	}
	version := func() int {
		var v int
		if err := s.db.QueryRow(`SELECT version FROM schema_modules WHERE module = 'notes'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got := version(); got != 2 {
		t.Fatalf("notes schema at %d, want 2 after the first step", got)
	}
	var c2 int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('notes') WHERE name='c2'`).Scan(&c2); err != nil || c2 != 0 {
		t.Fatalf("failed step left column c2: %d %v", c2, err)
	}
	applied = nil
	notes.Migrations[1] = step(2, false)
	if err := s.OpenModule(ctx, notes); err != nil {
		t.Fatal(err)
	}
	if got := version(); got != 4 || fmt.Sprint(applied) != "[2 3]" {
		t.Fatalf("resumed upgrade: version=%d applied=%v", got, applied)
	}
	notes.Migrations = notes.Migrations[:1]
	if err := s.OpenModule(ctx, notes); !errors.Is(err, core.ErrUnsupportedStorageSchema) {
		t.Fatalf("open a newer module = %v, want unsupported schema", err)
	}
}

func TestOpenModuleRejectsBrokenForeignKeys(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	family := Module{Name: "family", Create: `CREATE TABLE parent(id INTEGER PRIMARY KEY); CREATE TABLE child(parent_id INTEGER REFERENCES parent(id));`}
	if err := s.OpenModule(ctx, family); err != nil {
		t.Fatal(err)
	}
	family.Migrations = []func(context.Context, *sql.Tx) error{func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO child(parent_id) VALUES(7)`)
		return err
	}}
	if err := s.OpenModule(ctx, family); err == nil || !strings.Contains(err.Error(), "broken foreign keys") {
		t.Fatalf("open = %v, want broken foreign keys", err)
	}
}

func TestSchemaUpgradeWaitsForOtherProcessesToClose(t *testing.T) {
	dir := t.TempDir()
	first, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.lockForUpgrade(); err == nil || !strings.Contains(err.Error(), "storage is in use") {
		t.Fatalf("upgrade lock with another store open = %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.lockForUpgrade(); err != nil {
		t.Fatal(err)
	}
	if err := first.releaseUpgradeLock(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyDatabaseRequiresTheCurrentVersions(t *testing.T) {
	ctx := context.Background()
	notes := Module{Name: "notes", Create: `CREATE TABLE notes(id INTEGER PRIMARY KEY);`}
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.OpenModule(ctx, notes); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "acorn.db")
	if err := VerifyDatabase(ctx, path, notes); err != nil {
		t.Fatalf("verify the current versions = %v", err)
	}
	for name, modules := range map[string][]Module{
		"an unknown module": nil,
		"an older module":   {{Name: "notes", Migrations: []func(context.Context, *sql.Tx) error{nil}}},
		"a missing module":  {notes, {Name: "todos"}},
	} {
		if err := VerifyDatabase(ctx, path, modules...); err == nil || !strings.Contains(err.Error(), "schema") {
			t.Errorf("verify against %s = %v, want a schema mismatch", name, err)
		}
	}
	raw := openRaw(t, dir)
	if _, err := raw.Exec(fmt.Sprintf(`PRAGMA user_version = %d;`, schemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := VerifyDatabase(ctx, path, notes); err == nil || !strings.Contains(err.Error(), "schema version") {
		t.Fatalf("verify = %v, want a version mismatch", err)
	}
}
