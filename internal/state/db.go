package state

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
)

const dsnPrefix = "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout("

// busyTimeoutMS is how long SQLite waits for a lock another connection holds.
var busyTimeoutMS atomic.Int64

func init() { busyTimeoutMS.Store(5000) }

// SetBusyTimeout changes the busy timeout of databases opened from now on
// (tests shorten it; the default is 5 s).
func SetBusyTimeout(d time.Duration) { busyTimeoutMS.Store(d.Milliseconds()) }

func dsn(path string) string {
	return "file:" + path + dsnPrefix + strconv.FormatInt(busyTimeoutMS.Load(), 10) + ")"
}

var pkgLog atomic.Pointer[slog.Logger]

// SetLogger installs the logger OpenDB reports a corrupt-database
// quarantine through. It is package-level because most callers throw
// away Open's `rebuilt` flag, which made losing identities, locks and
// journal data a completely silent event. nil disables reporting.
func SetLogger(l *slog.Logger) { pkgLog.Store(l) }

// openLocks serializes Open per database path. Two concurrent opens of
// the same file race the migration transactions: a deferred read
// transaction cannot upgrade to a write in WAL mode, and the loser
// gets SQLITE_BUSY regardless of busy_timeout (the corrupt-quarantine
// path would then rename the other's live file out from under it).
// Openers of *different* paths never wait on each other. The wait honours
// the caller's context (SEC-19.1): a queue of opens must not outlive its
// requests.
var (
	openLocksMu sync.Mutex
	openLocks   = map[string]chan struct{}{}

	// verified holds the paths whose integrity check passed in this process.
	// The check reads the whole file, so it runs once per path (SEC-19.2), not
	// per request; a failed open forgets the path so the next open checks again.
	verifiedMu sync.Mutex
	verified   = map[string]bool{}
)

// integrityRuns counts the integrity checks that actually ran; tests read it.
var integrityRuns atomic.Int64

func lockOpen(ctx context.Context, path string) (unlock func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	openLocksMu.Lock()
	ch, ok := openLocks[path]
	if !ok {
		ch = make(chan struct{}, 1)
		openLocks[path] = ch
	}
	openLocksMu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func isVerified(path string) bool {
	verifiedMu.Lock()
	defer verifiedMu.Unlock()
	return verified[path]
}

func setVerified(path string, ok bool) {
	verifiedMu.Lock()
	defer verifiedMu.Unlock()
	if ok {
		verified[path] = true
	} else {
		delete(verified, path)
	}
}

// Open creates or opens the durable database. A corrupt file is
// quarantined rather than repaired, then rebuilt from scratch.
func Open(ctx context.Context, path string) (*DB, bool, error) {
	return OpenDB(ctx, path, Migrate)
}

// OpenDB is Open with a caller-supplied migration set, so derived
// databases like the search index reuse the quarantine behavior.
func OpenDB(ctx context.Context, path string, migrate func(context.Context, *sql.DB) error) (*DB, bool, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, false, err
		}
	}
	unlock, err := lockOpen(ctx, path)
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	wasVerified := isVerified(path)
	db, rebuilt, err := openLocked(ctx, path, migrate)
	if err != nil {
		setVerified(path, false)
		if wasVerified && isCorruption(err) {
			// the file went bad after it was verified (an overwrite behind our
			// back): check it now rather than on the next request
			db, rebuilt, err = openLocked(ctx, path, migrate)
		}
	}
	return db, rebuilt, err
}

func openLocked(ctx context.Context, path string, migrate func(context.Context, *sql.DB) error) (*DB, bool, error) {
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, false, err
	}
	out := &DB{DB: db}
	out.SetMaxOpenConns(1)

	rebuilt := false
	ok := true
	if !isVerified(path) {
		var ierr error
		ok, ierr = integrityOK(ctx, out)
		if ierr != nil {
			// A transient failure (cancelled context, busy, IO) says nothing
			// about the file: never quarantine on it, or one aborted request
			// would wipe every lock and session (SEC-18.1).
			_ = out.Close()
			return nil, false, ierr
		}
	}
	if !ok {
		_ = out.Close()
		if err := os.Rename(path, path+".corrupt"); err != nil && !os.IsNotExist(err) {
			return nil, false, err
		}
		raw, err := sql.Open("sqlite", dsn(path))
		if err != nil {
			return nil, false, err
		}
		out = &DB{DB: raw}
		rebuilt = true
		if l := pkgLog.Load(); l != nil {
			l.Error("database failed its integrity check; quarantined and rebuilt empty",
				"db", path, "quarantined_to", path+".corrupt")
		}
	}
	if err := migrate(ctx, out.DB); err != nil {
		_ = out.Close()
		return nil, rebuilt, err
	}
	setVerified(path, true)
	return out, rebuilt, nil
}

// integrityOK reports whether the file passes its integrity check. A non-nil
// error means the check could not run (context, busy, IO): the caller must not
// treat that as corruption. Only a failing result or a CORRUPT/NOTADB error
// from SQLite counts as a damaged file.
func integrityOK(ctx context.Context, db *DB) (bool, error) {
	integrityRuns.Add(1)
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		if isCorruption(err) {
			return false, nil
		}
		return false, err
	}
	return res == "ok", nil
}

const (
	sqliteCorrupt = 11
	sqliteNotADB  = 26
)

func isCorruption(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() & 0xff {
	case sqliteCorrupt, sqliteNotADB:
		return true
	}
	return false
}

// NeedsRebuild is the rebuildability guard: a database that opens fine
// but has silently lost rows is more dangerous than one that fails.
// An empty identity map only counts as lost rows while the full identity
// pass has not run against this database: a vault where no note carries
// an id legitimately has an empty map (#256).
func NeedsRebuild(ctx context.Context, db *DB, notesOnDisk int) (bool, string) {
	var ids int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM note_identity`).Scan(&ids); err != nil {
		return true, "identity table unreadable"
	}
	if notesOnDisk == 0 || ids > 0 {
		return false, ""
	}
	done, err := db.IdentityPassDone(ctx)
	if err != nil {
		return true, "identity pass marker unreadable"
	}
	if !done {
		return true, "notes exist on disk but identity map is empty"
	}
	return false, ""
}

// Rebuildable is implemented by each derived table.
type Rebuildable interface {
	Rebuild(ctx context.Context) error
}
