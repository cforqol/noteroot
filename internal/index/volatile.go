package index

import (
	"database/sql"
	"os"
	"path/filepath"
	"sync"

	"noteroot/internal/state"
)

// Volatile indexes. index.db holds note titles, tags, links and the full
// text of every note, so for an encrypted notebook it must never reach
// disk. A path registered here is served from one shared in-memory
// SQLite database instead: it survives between requests, vanishes on
// lock or restart, and is rebuilt by the next Update (the index is
// derived data, ADR 0002).

var vol = struct {
	mu    sync.Mutex
	paths map[string]*state.DB // registered path -> live memory db, or nil
}{paths: map[string]*state.DB{}}

// SetVolatile switches dbPath between disk and memory. Turning it on
// deletes any index file left on disk (and its WAL/SHM), so no plaintext
// survives; turning it off drops the in-memory copy.
func SetVolatile(dbPath string, on bool) {
	vol.mu.Lock()
	defer vol.mu.Unlock()
	dbPath = filepath.Clean(dbPath)
	if cur := vol.paths[dbPath]; cur != nil {
		_ = cur.Close()
	}
	if !on {
		delete(vol.paths, dbPath)
		return
	}
	vol.paths[dbPath] = nil
	for _, suffix := range []string{"", "-wal", "-shm", ".corrupt"} {
		_ = os.Remove(dbPath + suffix)
	}
}

// DropVolatile forgets the in-memory contents of a volatile index (on
// lock) but keeps the path volatile. It is a no-op for other paths.
func DropVolatile(dbPath string) {
	vol.mu.Lock()
	defer vol.mu.Unlock()
	dbPath = filepath.Clean(dbPath)
	if cur, ok := vol.paths[dbPath]; ok && cur != nil {
		_ = cur.Close()
		vol.paths[dbPath] = nil
	}
}

// volatileDB returns the shared in-memory database for dbPath, creating
// it on first use, and whether dbPath is volatile at all.
func volatileDB(dbPath string, migrate func(*sql.DB) error) (*state.DB, bool, error) {
	vol.mu.Lock()
	defer vol.mu.Unlock()
	dbPath = filepath.Clean(dbPath)
	cur, registered := vol.paths[dbPath]
	if !registered {
		return nil, false, nil
	}
	if cur != nil {
		return cur, true, nil
	}
	raw, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, true, err
	}
	// One connection: every request shares it, and its closing would
	// discard the database, so it is never allowed to idle out.
	raw.SetMaxOpenConns(1)
	raw.SetMaxIdleConns(1)
	raw.SetConnMaxLifetime(0)
	raw.SetConnMaxIdleTime(0)
	if err := migrate(raw); err != nil {
		_ = raw.Close()
		return nil, true, err
	}
	db := &state.DB{DB: raw}
	vol.paths[dbPath] = db
	return db, true, nil
}
