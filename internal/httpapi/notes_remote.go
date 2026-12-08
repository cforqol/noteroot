package httpapi

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"noteroot/internal/notebooks"
	"noteroot/internal/objstore"
	"noteroot/internal/vault"
)

// notesRemote is the object store that holds notes when the owner opted in
// (NOTEROOT_S3_NOTES, #251). The store start check (#228) runs on the first
// write and its result is kept; a refusal is never kept, so the owner's fix
// takes effect on the next write.
type notesRemote struct {
	mu    sync.Mutex
	store objstore.Store
	id    string
}

// noteRemoteEnabled reports whether notes are written to the object store:
// S3 is configured and the opt-in is set. Otherwise no note ever causes an
// object-store call.
func (s *Server) noteRemoteEnabled() bool {
	return s.cfg.S3Notes && s.cfg.S3Enabled()
}

// remoteStore returns the store and its id after the start check. The
// remembered id is the file the offsite backups use, so notes and backups
// always refer to one store.
func (s *Server) remoteStore(ctx context.Context) (objstore.Store, string, error) {
	s.notesRemote.mu.Lock()
	defer s.notesRemote.mu.Unlock()
	if s.notesRemote.store != nil {
		return s.notesRemote.store, s.notesRemote.id, nil
	}
	st, err := s.openOffsiteStore()
	if err != nil {
		s.log.Error("note storage: the object store could not be opened", "reason", offsiteReason(err),
			"request_id", requestIDFrom(ctx))
		return nil, "", err
	}
	id := objstore.FileIdentity(filepath.Join(s.cfg.DataDir, storeIDFile))
	// The check runs under the lock, so it is bounded: a hung endpoint must
	// not hold every other note write for longer than one store call.
	cctx, cancel := context.WithTimeout(ctx, objstore.DefaultWriteTimeout)
	defer cancel()
	m, err := objstore.Resolve(cctx, st, id, objstore.ResolveOptions{})
	if err != nil {
		if _, _, refusal := storeRefusal(err); !refusal {
			err = objstore.Typed(err) // a class, never the error's own text
		}
		s.log.Warn("note storage: the object store was refused", "reason", offsiteReason(err),
			"request_id", requestIDFrom(ctx))
		return nil, "", err
	}
	s.notesRemote.store, s.notesRemote.id = st, m.StoreID
	return st, m.StoreID, nil
}

// isStorageError reports whether err is an object store failure (a class
// from objstore or a start check refusal), as opposed to a local one.
func isStorageError(err error) bool {
	if _, _, ok := storeRefusal(err); ok {
		return true
	}
	for _, c := range []error{objstore.ErrUnavailable, objstore.ErrTimeout, objstore.ErrAccessDenied, objstore.ErrBadKey, context.Canceled} {
		if errors.Is(err, c) {
			return true
		}
	}
	return false
}

// vaultForWrite opens the notebook's vault for writing notes: with the
// opt-in every write reaches the notebook's keyspace in the object store
// before the local file changes, bounded by ctx. Without it the vault is
// local only. The error is typed (a store refusal or an objstore class) and
// goes to vaultError.
func (s *Server) vaultForWrite(ctx context.Context, nb *notebooks.Notebook) (*vault.Vault, error) {
	v := vault.Open(nb.Layout.Vault())
	if !s.noteRemoteEnabled() {
		return v, nil
	}
	st, id, err := s.remoteStore(ctx)
	if err != nil {
		return nil, err
	}
	ks, err := objstore.NewKeyspace(id, nb.Manifest.Slug)
	if err != nil {
		return nil, err
	}
	return v.WithRemote(ctx, &vault.Remote{Store: st, Keys: ks}), nil
}
