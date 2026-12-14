// Package db owns the embedded SQLite database used by Drydock.
//
// Two pools are kept open for the lifetime of the process:
//
//   - a single-connection writer pool, so writes never contend with each other
//     and SQLITE_BUSY errors are effectively eliminated;
//   - a read-only pool that serves dashboard queries and log pagination while
//     the writer holds a transaction (WAL mode makes this safe).
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("db: not found")

// DefaultBusyTimeout is how long SQLite waits for a conflicting lock.
const DefaultBusyTimeout = 5 * time.Second

// defaultCacheSizeKiB keeps the per-connection page cache bounded. Negative
// values are interpreted by SQLite as KiB.
const defaultCacheSizeKiB = -8000

// Options configures Open.
type Options struct {
	// Path is the SQLite database file. Parent directories are created.
	Path string

	// ReadMaxConns caps the read-only pool. Zero selects a sensible default
	// (min(8, NumCPU*2), at least 2).
	ReadMaxConns int

	// BusyTimeout overrides DefaultBusyTimeout when non-zero.
	BusyTimeout time.Duration
}

// DB holds the writer and reader pools.
type DB struct {
	path    string
	writer  *sql.DB
	reader  *sql.DB
	tuning  Tuning
	busy    time.Duration
	readMax int

	mutMu sync.RWMutex
	hooks []MutationHook
}

// MutationHook runs after a topology mutation has committed.
type MutationHook func(context.Context)

// Tuning records the process-wide SQLite switches that were applied.
type Tuning struct {
	OFDLocking bool
	Fdatasync  bool
}

// Open configures platform tuning, opens the writer, applies migrations and
// then opens the read-only pool.
func Open(ctx context.Context, opts Options) (*DB, error) {
	if strings.TrimSpace(opts.Path) == "" {
		return nil, errors.New("db: path is required")
	}
	path, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("db: resolve path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("db: create data directory: %w", err)
	}

	// OFDLocking must be enabled before the first database file is opened in
	// this process. tunePlatform is a no-op off Linux.
	tuning, err := tunePlatform()
	if err != nil {
		return nil, fmt.Errorf("db: platform tuning: %w", err)
	}

	busy := opts.BusyTimeout
	if busy <= 0 {
		busy = DefaultBusyTimeout
	}
	readMax := opts.ReadMaxConns
	if readMax <= 0 {
		readMax = runtime.NumCPU() * 2
		if readMax < 2 {
			readMax = 2
		}
		if readMax > 8 {
			readMax = 8
		}
	}

	writer, err := sql.Open("sqlite", writerDSN(path, busy))
	if err != nil {
		return nil, fmt.Errorf("db: open writer: %w", err)
	}
	// A single connection serialises every write and keeps BEGIN IMMEDIATE
	// transactions free of intra-process lock contention.
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	writer.SetConnMaxLifetime(0)
	writer.SetConnMaxIdleTime(0)

	if err := writer.PingContext(ctx); err != nil {
		writer.Close()
		return nil, fmt.Errorf("db: ping writer: %w", err)
	}
	if err := verifyPragmas(ctx, writer, busy); err != nil {
		writer.Close()
		return nil, err
	}
	if err := migrate(ctx, writer); err != nil {
		writer.Close()
		return nil, err
	}

	reader, err := sql.Open("sqlite", readerDSN(path, busy))
	if err != nil {
		writer.Close()
		return nil, fmt.Errorf("db: open reader: %w", err)
	}
	reader.SetMaxOpenConns(readMax)
	reader.SetMaxIdleConns(readMax)
	reader.SetConnMaxLifetime(0)
	reader.SetConnMaxIdleTime(0)
	if err := reader.PingContext(ctx); err != nil {
		reader.Close()
		writer.Close()
		return nil, fmt.Errorf("db: ping reader: %w", err)
	}

	return &DB{
		path:    path,
		writer:  writer,
		reader:  reader,
		tuning:  tuning,
		busy:    busy,
		readMax: readMax,
	}, nil
}

// Path returns the absolute database path.
func (d *DB) Path() string { return d.path }

// Writer returns the single-connection write pool. Callers should keep
// transactions short and must never hold one open while waiting on the network.
func (d *DB) Writer() *sql.DB { return d.writer }

// Reader returns the read-only pool.
func (d *DB) Reader() *sql.DB { return d.reader }

// Tuning reports which platform-specific durability switches are active.
func (d *DB) Tuning() Tuning { return d.tuning }

// BusyTimeout reports the configured lock wait.
func (d *DB) BusyTimeout() time.Duration { return d.busy }

// OnMutate registers a hook for topology mutations. Hooks run synchronously
// after commit, outside any writer transaction. They must not mutate the DB.
func (d *DB) OnMutate(h MutationHook) {
	if h == nil {
		return
	}
	d.mutMu.Lock()
	d.hooks = append(d.hooks, h)
	d.mutMu.Unlock()
}

func (d *DB) notify(ctx context.Context) {
	d.mutMu.RLock()
	hooks := append([]MutationHook(nil), d.hooks...)
	d.mutMu.RUnlock()
	if len(hooks) == 0 {
		return
	}
	// The mutation already committed. Do not let a canceled request context
	// skip the declarative mirror update.
	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for _, h := range hooks {
		h(hctx)
	}
}

// Ping verifies both pools are usable.
func (d *DB) Ping(ctx context.Context) error {
	if err := d.writer.PingContext(ctx); err != nil {
		return fmt.Errorf("db: writer ping: %w", err)
	}
	if err := d.reader.PingContext(ctx); err != nil {
		return fmt.Errorf("db: reader ping: %w", err)
	}
	return nil
}

// Close closes both pools.
func (d *DB) Close() error {
	var errs []error
	if d.reader != nil {
		if err := d.reader.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if d.writer != nil {
		if err := d.writer.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func writerDSN(path string, busy time.Duration) string {
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	q.Set("_txlock", "immediate")
	q.Set("_busy_timeout", fmt.Sprintf("%d", busy.Milliseconds()))
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", fmt.Sprintf("cache_size(%d)", defaultCacheSizeKiB))
	u.RawQuery = q.Encode()
	return u.String()
}

func readerDSN(path string, busy time.Duration) string {
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Set("_txlock", "deferred")
	q.Set("_busy_timeout", fmt.Sprintf("%d", busy.Milliseconds()))
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", fmt.Sprintf("cache_size(%d)", defaultCacheSizeKiB))
	q.Add("_pragma", "query_only(1)")
	u.RawQuery = q.Encode()
	return u.String()
}

func verifyPragmas(ctx context.Context, conn *sql.DB, busy time.Duration) error {
	var journal string
	if err := conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journal); err != nil {
		return fmt.Errorf("db: read journal_mode: %w", err)
	}
	if !strings.EqualFold(journal, "wal") {
		return fmt.Errorf("db: journal_mode is %q, expected wal", journal)
	}
	var sync int
	if err := conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&sync); err != nil {
		return fmt.Errorf("db: read synchronous: %w", err)
	}
	if sync != 1 { // NORMAL
		return fmt.Errorf("db: synchronous is %d, expected 1 (NORMAL)", sync)
	}
	var fk int
	if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
		return fmt.Errorf("db: read foreign_keys: %w", err)
	}
	if fk != 1 {
		return fmt.Errorf("db: foreign_keys is %d, expected 1", fk)
	}
	var timeout int
	if err := conn.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&timeout); err != nil {
		return fmt.Errorf("db: read busy_timeout: %w", err)
	}
	if timeout != int(busy.Milliseconds()) {
		return fmt.Errorf("db: busy_timeout is %d, expected %d", timeout, busy.Milliseconds())
	}
	var tempStore int
	if err := conn.QueryRowContext(ctx, `PRAGMA temp_store`).Scan(&tempStore); err != nil {
		return fmt.Errorf("db: read temp_store: %w", err)
	}
	if tempStore != 2 { // MEMORY
		return fmt.Errorf("db: temp_store is %d, expected 2 (MEMORY)", tempStore)
	}
	var cacheSize int
	if err := conn.QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
		return fmt.Errorf("db: read cache_size: %w", err)
	}
	if cacheSize != defaultCacheSizeKiB {
		return fmt.Errorf("db: cache_size is %d, expected %d", cacheSize, defaultCacheSizeKiB)
	}
	return nil
}
