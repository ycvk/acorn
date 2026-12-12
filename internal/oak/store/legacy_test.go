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

// layoutStatements lists the CREATE statements of a database in creation
// order, leaving out SQLite's own objects and the shadow tables FTS5 creates
// for each virtual table.
func layoutStatements(t *testing.T, db *sql.DB) string {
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
	return strings.Join(out, "\n") + "\n"
}

// checkRecordedLayout compares a layout with the one recorded in
// testdata/schema/name. Layouts are written once, when their version is new:
// set ACORN_RECORD_SCHEMA=1 and run the test that checks them.
func checkRecordedLayout(t *testing.T, name, layout string) {
	t.Helper()
	path := filepath.Join("testdata", "schema", name)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && os.Getenv("ACORN_RECORD_SCHEMA") == "1" {
		if err := os.WriteFile(path, []byte(layout), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	recorded, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("recorded layout %s: %v", name, err)
	}
	if layout != string(recorded) {
		t.Fatalf("the schema differs from %s; a layout change needs a migration of its module and the new layout recorded", path)
	}
}

// newLayout names the recorded layout of a database with the kernel and oak
// modules at the versions it has.
func newLayout(t *testing.T, db *sql.DB) string {
	t.Helper()
	versions := map[string]int{}
	rows, err := db.Query(`SELECT module, version FROM schema_modules`)
	if err != nil {
		t.Fatal(err)
	}
	if err := scanRows(rows, func(scan func(...any) error) error {
		var name string
		var version int
		if err := scan(&name, &version); err != nil {
			return err
		}
		versions[name] = version
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(versions) != 2 || versions["kernel"] == 0 || versions["oak"] != Schema.Version() {
		t.Fatalf("schema modules = %v, want the kernel and oak at %d", versions, Schema.Version())
	}
	return fmt.Sprintf("kernel-v%d-oak-v%d.sql", versions["kernel"], versions["oak"])
}

func TestOpenCreatesTheRecordedLayout(t *testing.T) {
	s := openTestStore(t)
	checkRecordedLayout(t, newLayout(t, s.db), layoutStatements(t, s.db))
}

// The legacy migrations bring version 42 to the recorded version 43, the
// last version of the single schema.
func TestLegacyMigrationsEndAtTheRecordedVersion43(t *testing.T) {
	if got := len(legacyMigrations(nil)); got != legacyVersion-1 {
		t.Fatalf("%d legacy migrations for version %d", got, legacyVersion)
	}
	raw := openRaw(t, t.TempDir())
	raw.SetMaxOpenConns(1)
	if _, err := raw.Exec(readLayout(t, 42) + `PRAGMA user_version = 42;`); err != nil {
		t.Fatalf("build v42: %v", err)
	}
	if err := migrateSchema(context.Background(), raw, 42, legacyMigrations(nil)); err != nil {
		t.Fatal(err)
	}
	checkRecordedLayout(t, "v43.sql", layoutStatements(t, raw))
}

// A database at every recorded version of the single schema upgrades to the
// layout of a new database.
func TestEveryRecordedVersionUpgradesToTheNewLayout(t *testing.T) {
	for version := 1; version <= legacyVersion; version++ {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			dir := t.TempDir()
			raw := openRaw(t, dir)
			setup := readLayout(t, version) + fmt.Sprintf("PRAGMA user_version = %d;", version)
			if version == legacyVersion {
				setup += `INSERT INTO schema_modules(module,version) VALUES('kernel',1),('oak',1);`
			}
			if _, err := raw.Exec(setup); err != nil {
				t.Fatalf("build v%d: %v", version, err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(dir)
			if err != nil {
				t.Fatalf("open v%d: %v", version, err)
			}
			t.Cleanup(func() { _ = s.Close() })
			checkRecordedLayout(t, newLayout(t, s.db), layoutStatements(t, s.db))
		})
	}
}

// A database at every recorded layout of the kernel and product modules
// upgrades to the layout of a new database.
func TestEveryRecordedModuleLayoutUpgradesToTheNewLayout(t *testing.T) {
	recorded, err := filepath.Glob(filepath.Join("testdata", "schema", "kernel-v*-oak-v*.sql"))
	if err != nil || len(recorded) == 0 {
		t.Fatalf("recorded module layouts = %v, %v", recorded, err)
	}
	for _, path := range recorded {
		var kernelVersion, oakVersion int
		if _, err := fmt.Sscanf(filepath.Base(path), "kernel-v%d-oak-v%d.sql", &kernelVersion, &oakVersion); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		t.Run(filepath.Base(path), func(t *testing.T) {
			layout, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			raw := openRaw(t, dir)
			setup := string(layout) + fmt.Sprintf("PRAGMA user_version = %d; INSERT INTO schema_modules(module, version) VALUES('kernel', %d), ('oak', %d);", legacyVersion, kernelVersion, oakVersion)
			if _, err := raw.Exec(setup); err != nil {
				t.Fatalf("build %s: %v", path, err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(dir)
			if err != nil {
				t.Fatalf("open %s: %v", path, err)
			}
			t.Cleanup(func() { _ = s.Close() })
			checkRecordedLayout(t, newLayout(t, s.db), layoutStatements(t, s.db))
		})
	}
}

func TestOpenRefusesOldDatabasesItCannotUpgrade(t *testing.T) {
	for name, setup := range map[string]string{
		"no version":                     `CREATE TABLE sessions(session_id TEXT PRIMARY KEY);`,
		"version 43 without its modules": `CREATE TABLE sessions(session_id TEXT PRIMARY KEY); PRAGMA user_version = 43;`,
		"newer version without modules":  `CREATE TABLE sessions(session_id TEXT PRIMARY KEY); PRAGMA user_version = 44;`,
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

func TestMigrateSchemaCommitsEachStepWithItsVersion(t *testing.T) {
	raw := openRaw(t, t.TempDir())
	raw.SetMaxOpenConns(1)
	ctx := context.Background()
	if _, err := raw.Exec(`CREATE TABLE notes(id INTEGER PRIMARY KEY); PRAGMA user_version = 1;`); err != nil {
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
	err := migrateSchema(ctx, raw, 1, []func(context.Context, *sql.Tx) error{step(1, false), step(2, true), step(3, false)})
	if err == nil || !strings.Contains(err.Error(), "migrate schema 2 to 3") {
		t.Fatalf("migrate = %v, want the failing step named", err)
	}
	var version int
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("user_version=%d err=%v, want 2 after the first step", version, err)
	}
	var c2 int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('notes') WHERE name='c2'`).Scan(&c2); err != nil || c2 != 0 {
		t.Fatalf("failed step left column c2: %d %v", c2, err)
	}
	applied = nil
	if err := migrateSchema(ctx, raw, 2, []func(context.Context, *sql.Tx) error{step(1, false), step(2, false), step(3, false)}); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 4 || fmt.Sprint(applied) != "[2 3]" {
		t.Fatalf("resumed upgrade: version=%d applied=%v err=%v", version, applied, err)
	}
}

func TestMigrateSchemaRejectsBrokenForeignKeys(t *testing.T) {
	raw := openRaw(t, t.TempDir())
	raw.SetMaxOpenConns(1)
	if _, err := raw.Exec(`CREATE TABLE parent(id INTEGER PRIMARY KEY); CREATE TABLE child(parent_id INTEGER REFERENCES parent(id)); PRAGMA user_version = 1;`); err != nil {
		t.Fatal(err)
	}
	err := migrateSchema(context.Background(), raw, 1, []func(context.Context, *sql.Tx) error{func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO child(parent_id) VALUES(7)`)
		return err
	}})
	if err == nil || !strings.Contains(err.Error(), "broken foreign keys") {
		t.Fatalf("migrate = %v, want broken foreign keys", err)
	}
}

// Upgrading from version 37 keeps the story messages and marks the recorded
// briefings as pushed, with no pieces to start.
func TestUpgradeTo38MarksRecordedBriefingsDone(t *testing.T) {
	dir := t.TempDir()
	raw := openRaw(t, dir)
	seed := `INSERT INTO briefing_picks(run_id,briefed_at,unmatched) VALUES('run_b','2026-10-03T07:00:00Z',1);
INSERT INTO news_story_messages(message_id,session_id,story_id,intent,story,created_at) VALUES(7,'thread_s',3,'follow','{"title":"菲律宾央行意外加息"}','2026-10-03T08:00:00Z');
PRAGMA user_version = 37;`
	if _, err := raw.Exec(readLayout(t, 37) + seed); err != nil {
		t.Fatalf("build v37: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("open v37: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var piecesAt, pushedAt string
	var unmatched int
	if err := s.db.QueryRow(`SELECT pieces_at, pushed_at, unmatched FROM briefing_picks WHERE run_id = 'run_b'`).Scan(&piecesAt, &pushedAt, &unmatched); err != nil {
		t.Fatal(err)
	}
	if piecesAt != "2026-10-03T07:00:00Z" || pushedAt != "2026-10-03T07:00:00Z" || unmatched != 1 {
		t.Fatalf("recorded briefing after the upgrade: pieces_at %q, pushed_at %q, unmatched %d", piecesAt, pushedAt, unmatched)
	}
	var session, intent, story string
	if err := s.db.QueryRow(`SELECT session_id, intent, story FROM news_story_messages WHERE message_id = 7 AND story_id = 3`).Scan(&session, &intent, &story); err != nil {
		t.Fatal(err)
	}
	if session != "thread_s" || intent != "follow" || story != `{"title":"菲律宾央行意外加息"}` {
		t.Fatalf("story message after the upgrade: %s %s %s", session, intent, story)
	}
}
