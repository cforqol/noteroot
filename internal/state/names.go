package state

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"noteroot/internal/crypt"
)

// Names seals and opens the note paths and file names this database stores
// for an encrypted notebook (ADR 0006, #212). crypt.PathCodec implements it.
type Names interface {
	Seal(name string) string
	Open(sealed string) (string, error)
}

// pathColumns lists every column holding a note path, which a conversion
// rewrites and which the sealed form must never leave readable.
var pathColumns = []struct{ table, column string }{
	{"note_identity", "path"},
	{"locks", "path"},
	{"locks_config", "path"},
	{"lock_sessions", "path"},
}

// OpenFor opens the database at path for the notebook whose files live
// under root. When root is encrypted the returned DB seals every path it
// writes and opens every path it reads; while the notebook is locked those
// operations fail with crypt.ErrLocked instead of touching a name.
func OpenFor(ctx context.Context, path, root string) (*DB, bool, error) {
	db, rebuilt, err := Open(ctx, path)
	if err != nil {
		return nil, rebuilt, err
	}
	st := crypt.Keys.Lookup(root)
	switch {
	case !st.Enabled:
	case st.Key == nil:
		db.locked = true
	default:
		db.names = crypt.NewPathCodec(*st.Key)
		st.Key.Zero()
	}
	return db, rebuilt, nil
}

// UseNames makes the database seal names with n. Call it before first use.
func (db *DB) UseNames(n Names) { db.names, db.locked = n, false }

// enc is the stored form of p.
func (db *DB) enc(p string) (string, error) {
	if db.locked {
		return "", crypt.ErrLocked
	}
	if db.names == nil {
		return p, nil
	}
	return db.names.Seal(p), nil
}

// forms lists the stored forms a lookup of p must match: the sealed one
// and, for rows an interrupted conversion has not reached yet, the plain
// one. A lookup that missed a plain row would let a content lock be
// bypassed for the length of a conversion.
func (db *DB) forms(p string) ([]any, error) {
	e, err := db.enc(p)
	if err != nil {
		return nil, err
	}
	if db.names == nil {
		return []any{p}, nil
	}
	return []any{e, p}, nil
}

// dec is the name behind a stored value. A value that is not sealed (a row
// a conversion has not reached) is returned as it is.
func (db *DB) dec(s string) string {
	if db.names == nil || !crypt.IsSealedName(s) {
		return s
	}
	if p, err := db.names.Open(s); err == nil {
		return p
	}
	return s
}

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// ConvertNames rewrites every stored path (and, through SealNameColumn, the
// upload journal's file names) to the sealed form (encrypt) or back to
// plain. It is idempotent and resumable: rows already in the target form
// are left alone. The database must have its names codec set.
func (db *DB) ConvertNames(ctx context.Context, encrypt bool) (int, error) {
	if db.locked {
		return 0, crypt.ErrLocked
	}
	if db.names == nil {
		return 0, fmt.Errorf("state: convert names without a key")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	changed := 0
	for _, c := range pathColumns {
		n, err := db.convertColumn(ctx, tx, c.table, c.column, "", encrypt)
		if err != nil {
			return 0, err
		}
		changed += n
	}
	// upload_journal is keyed by a random id, not by the name.
	n, err := db.convertColumn(ctx, tx, "upload_journal", "filename", "id", encrypt)
	if err != nil {
		return 0, err
	}
	changed += n
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if changed > 0 {
		// UPDATE leaves the old value in unused page space and in the WAL;
		// rewriting the file is what actually removes the old form.
		if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
			return changed, fmt.Errorf("state: vacuum after conversion: %w", err)
		}
		if _, err := db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			return changed, fmt.Errorf("state: checkpoint after conversion: %w", err)
		}
	}
	return changed, nil
}

func (db *DB) convertColumn(ctx context.Context, tx *sql.Tx, table, column, key string, encrypt bool) (int, error) {
	if key == "" {
		key = column
	}
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT %s, %s FROM %s`, key, column, table))
	if err != nil {
		return 0, err
	}
	type change struct{ key, to string }
	var todo []change
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			_ = rows.Close()
			return 0, err
		}
		sealed := crypt.IsSealedName(v)
		switch {
		case encrypt && !sealed:
			todo = append(todo, change{k, db.names.Seal(v)})
		case !encrypt && sealed:
			p, err := db.names.Open(v)
			if err != nil {
				_ = rows.Close()
				return 0, fmt.Errorf("state: %s.%s: %w", table, column, err)
			}
			todo = append(todo, change{k, p})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	for _, c := range todo {
		// OR REPLACE: a plain duplicate of an already sealed row (written
		// between the key loading and this pass) loses to the newer row.
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE OR REPLACE %s SET %s = ? WHERE %s = ?`, table, column, key), c.to, c.key); err != nil {
			return 0, err
		}
	}
	return len(todo), nil
}

// SealName and OpenName let other packages that share this database (the
// upload journal) store file names in the same form as the paths here.
func (db *DB) SealName(s string) (string, error) { return db.enc(s) }

// OpenName is the inverse of SealName; plain values pass through.
func (db *DB) OpenName(s string) string { return db.dec(s) }
