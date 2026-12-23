package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"time"

	"database/sql"
	"path/filepath"

	_ "modernc.org/sqlite"

	"github.com/ycvk/acorn/core"
)

// Compile-time assertions that *Store implements the core capability interfaces.
var (
	_ core.SessionStore  = (*Store)(nil)
	_ core.ArtifactStore = (*Store)(nil)
	_ core.SourceStore   = (*Store)(nil)
	_ core.ThreadFiles   = (*Store)(nil)
)

type Store struct {
	dir       string
	lock      *os.File
	exclusive bool
	// process names this store's process in run_processes; processLock is its
	// lock file in processesDir.
	process     string
	processLock *os.File
	db          *sql.DB
	// read serves memory recall and candidate reads. WAL lets these readers run
	// beside the single serialized writer connection in db.
	read        *sql.DB
	artifactDir string
	artifactSvc *ArtifactService
	filesDir    string
	ext         Extension
}

const fixedTimestampLayout = "2006-01-02T15:04:05.000000000Z07:00"

func FormatTimestamp(value time.Time) string {
	return value.UTC().Format(fixedTimestampLayout)
}

type OpenOptions struct {
	Exclusive bool
	// Extension is the layer above the kernel; opening already upgrades
	// through it.
	Extension Extension
	// UpgradeLegacy brings a database from before schema modules to version
	// 43; without it such a database is refused.
	UpgradeLegacy func(context.Context, *Store) error
}

func Open(dir string, options ...OpenOptions) (*Store, error) {
	var opts OpenOptions
	if len(options) > 1 {
		return nil, fmt.Errorf("store.Open accepts one options value")
	}
	if len(options) == 1 {
		opts = options[0]
	}
	exclusive := opts.Exclusive
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create storage dir: %w", err)
	}
	lock, err := lockStorage(dir, exclusive)
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			_ = lock.Close()
		}
	}()
	process, processLock, err := holdProcessLock(dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !success {
			_ = os.Remove(processLockPath(dir, process))
			_ = processLock.Close()
		}
	}()
	db, err := sql.Open("sqlite", writerDSN(filepath.Join(dir, "acorn.db")))
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	defer func() {
		if !success {
			_ = db.Close()
		}
	}()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	artifactDir := filepath.Join(dir, "artifacts")
	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		return nil, fmt.Errorf("create artifact dir: %w", err)
	}
	filesDir := filepath.Join(dir, threadFilesDir)
	if err := os.MkdirAll(filesDir, 0o700); err != nil {
		return nil, fmt.Errorf("create thread files dir: %w", err)
	}
	store := &Store{dir: dir, lock: lock, exclusive: exclusive, process: process, processLock: processLock, db: db, artifactDir: artifactDir, filesDir: filesDir, ext: opts.Extension}
	artifactSvc, err := NewArtifactService(artifactDir, store)
	if err != nil {
		return nil, fmt.Errorf("create artifact service: %w", err)
	}
	store.artifactSvc = artifactSvc
	if err := store.configure(); err != nil {
		return nil, err
	}
	if err := store.openSchema(context.Background(), opts.UpgradeLegacy); err != nil {
		return nil, err
	}
	read, err := openReadPool(filepath.Join(dir, "acorn.db"))
	if err != nil {
		return nil, err
	}
	store.read = read
	success = true
	return store, nil
}

func (s *Store) Close() error {
	return errors.Join(s.read.Close(), s.db.Close(), s.releaseProcessLock(), s.lock.Close())
}

// writerDSN sets the writer's pragmas on every connection the pool opens,
// so a connection database/sql replaces keeps foreign keys, the busy timeout
// and NORMAL sync. WAL is a property of the file, set once by configure.
// Transactions take the write lock as they begin: one that read first could
// not wait for it once another process wrote, and would fail at once.
func writerDSN(path string) string {
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{"_txlock": {"immediate"}, "_pragma": {"busy_timeout(5000)", "synchronous(NORMAL)", "foreign_keys(1)"}}.Encode()}
	return dsn.String()
}

const readConnections = 4

func openReadPool(path string) (*sql.DB, error) {
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{"_pragma": {"busy_timeout(5000)", "query_only(1)"}}.Encode()}
	read, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open sqlite read pool: %w", err)
	}
	read.SetMaxOpenConns(readConnections)
	read.SetMaxIdleConns(readConnections)
	if err := read.PingContext(context.Background()); err != nil {
		_ = read.Close()
		return nil, fmt.Errorf("open sqlite read pool: %w", err)
	}
	return read, nil
}

// ParseTimestamp reads a stored timestamp. Acorn writes them with
// FormatTimestamp; RFC 3339 also reads those written with fewer fraction
// digits.
func ParseTimestamp(value, field string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse %s timestamp %q: %w", field, value, err)
	}
	return t, nil
}

func parseOptionalTimestamp(value, field string) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	parsed, err := ParseTimestamp(value, field)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

// Writer is the single connection every write goes through.
func (s *Store) Writer() *sql.DB { return s.db }

// Reader is the read-only pool beside the writer.
func (s *Store) Reader() *sql.DB { return s.read }
