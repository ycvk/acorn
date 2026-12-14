package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// SnapshotDatabase writes a consistent copy of the database in storageDir to
// dest. It reads through a read-only connection, so a running Acorn keeps
// writing meanwhile.
func SnapshotDatabase(ctx context.Context, storageDir, dest string) error {
	source := filepath.Join(storageDir, "acorn.db")
	if _, err := os.Stat(source); err != nil {
		return fmt.Errorf("database to back up: %w", err)
	}
	dsn := url.URL{Scheme: "file", Path: source, RawQuery: url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(5000)"}}.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return fmt.Errorf("open database to back up: %w", err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dest); err != nil {
		return fmt.Errorf("snapshot database: %w", err)
	}
	return nil
}

// VerifyDatabase checks that a database copy is intact, at the schema
// version this build writes, and holds exactly the kernel module and modules
// at the versions this build reads.
func VerifyDatabase(ctx context.Context, path string, modules ...Module) error {
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("database copy: %w", err)
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{"mode": {"ro"}}.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return fmt.Errorf("open database copy: %w", err)
	}
	defer db.Close()
	var result string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result); err != nil {
		return fmt.Errorf("check database copy: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("database copy %s fails its integrity check: %s", path, result)
	}
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("read database copy version: %w", err)
	}
	if version != schemaVersion {
		return fmt.Errorf("database copy %s is at schema version %d; this build reads %d", path, version, schemaVersion)
	}
	want := map[string]int{kernelModule.Name: kernelModule.Version()}
	for _, m := range modules {
		want[m.Name] = m.Version()
	}
	rows, err := db.QueryContext(ctx, `SELECT module, version FROM schema_modules`)
	if err != nil {
		return fmt.Errorf("read database copy schema modules: %w", err)
	}
	found := map[string]int{}
	if err := scanRows(rows, func(scan func(...any) error) error {
		var name string
		var v int
		if err := scan(&name, &v); err != nil {
			return err
		}
		found[name] = v
		return nil
	}); err != nil {
		return fmt.Errorf("read database copy schema modules: %w", err)
	}
	for name, v := range found {
		if _, ok := want[name]; !ok {
			return fmt.Errorf("database copy %s has the %s schema, which this build does not read", path, name)
		}
		if v != want[name] {
			return fmt.Errorf("database copy %s has the %s schema at version %d; this build reads %d", path, name, v, want[name])
		}
	}
	for name := range want {
		if _, ok := found[name]; !ok {
			return fmt.Errorf("database copy %s lacks the %s schema", path, name)
		}
	}
	return nil
}

// RestoreStorage replaces the database in storageDir with a copy verified
// to hold modules and then runs restoreFiles, all under the exclusive storage
// lock, so no Acorn process may have the storage open.
func RestoreStorage(ctx context.Context, storageDir, copyPath string, modules []Module, restoreFiles func() error) error {
	if err := VerifyDatabase(ctx, copyPath, modules...); err != nil {
		return err
	}
	lock, err := lockStorage(storageDir, true)
	if err != nil {
		return fmt.Errorf("restore needs the app stopped: %w", err)
	}
	defer lock.Close()
	target := filepath.Join(storageDir, "acorn.db")
	staged := target + ".restore"
	if err := copyFile(copyPath, staged); err != nil {
		return err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(target + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", target+suffix, err)
		}
	}
	if err := os.Rename(staged, target); err != nil {
		return fmt.Errorf("install restored database: %w", err)
	}
	return restoreFiles()
}

func copyFile(from, to string) (err error) {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
	}()
	if _, err := out.ReadFrom(in); err != nil {
		return fmt.Errorf("copy %s: %w", from, err)
	}
	return out.Sync()
}
