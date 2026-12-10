package index

import (
	"context"
	"database/sql"
	"errors"

	"noteroot/internal/vault"
)

// NoteChanged reports whether the note rel on disk differs from its docs
// row, by the same mtime and size signal Update uses (#221). It stats one
// file and reads one row, so a request can ask it on every note open
// without walking the vault. A note that exists in neither place is not a
// change; one that exists in only one is.
func (x *Index) NoteChanged(ctx context.Context, v *vault.Vault, rel string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var mtime, size int64
	indexed := true
	switch err := x.db.QueryRowContext(ctx, `SELECT mtime, size FROM docs WHERE path = ?`, rel).Scan(&mtime, &size); {
	case errors.Is(err, sql.ErrNoRows):
		indexed = false
	case err != nil:
		return false, err
	}
	diskSize, diskTime, err := v.Stat(rel)
	switch {
	case errors.Is(err, vault.ErrNotFound):
		return indexed, nil
	case err != nil:
		return false, err
	}
	return !indexed || mtime != diskTime.Unix() || size != diskSize, nil
}
