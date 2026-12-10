package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"noteroot/internal/notebooks"
	"noteroot/internal/objstore"
)

// storeCleanupFile remembers, in the data directory, the notebook prefixes
// whose objects a rename or delete could not all remove (#279, #280). The
// copies are good; what is left is garbage that a notebook created later
// under the old slug would otherwise read back. The list is retried at
// start and before a prefix is used again.
const storeCleanupFile = "store-cleanup.json"

type storeCleanup struct{ mu sync.Mutex }

type cleanupList struct {
	Prefixes []string `json:"prefixes"`
}

func (s *Server) cleanupPath() string { return filepath.Join(s.cfg.DataDir, storeCleanupFile) }

func (s *Server) cleanupLoad() []string {
	b, err := os.ReadFile(s.cleanupPath())
	if err != nil {
		return nil
	}
	var l cleanupList
	if json.Unmarshal(b, &l) != nil {
		// keep the damaged file for the owner; a later save must not hide it
		s.log.Warn("store cleanup: the pending list is damaged and was set aside")
		_ = os.Rename(s.cleanupPath(), s.cleanupPath()+".damaged")
		return nil
	}
	return l.Prefixes
}

func (s *Server) cleanupSave(prefixes []string) {
	if len(prefixes) == 0 {
		_ = os.Remove(s.cleanupPath())
		return
	}
	b, _ := json.Marshal(cleanupList{Prefixes: prefixes})
	tmp := s.cleanupPath() + ".tmp"
	if err := writeSynced(tmp, b); err == nil {
		if err = os.Rename(tmp, s.cleanupPath()); err == nil {
			return
		}
	}
	s.log.Warn("store cleanup: the pending list could not be saved")
}

// writeSynced writes the file and flushes it to disk before the rename that
// publishes it.
func writeSynced(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// noteCleanupAdd records a prefix whose leftovers are to be removed later.
func (s *Server) noteCleanupAdd(prefix string) {
	s.cleanup.mu.Lock()
	defer s.cleanup.mu.Unlock()
	list := s.cleanupLoad()
	for _, p := range list {
		if p == prefix {
			return
		}
	}
	s.cleanupSave(append(list, prefix))
}

// runStoreCleanup removes the objects under every recorded prefix. Without
// the opt-in or without a record it makes no store call. A prefix whose
// notebook is registered again is dropped from the list untouched: live
// data is never cleaned. A failure keeps the entry and returns the typed
// error, so the caller does not reuse the slug over leftovers.
func (s *Server) runStoreCleanup(ctx context.Context) error {
	if !s.noteRemoteEnabled() {
		return nil
	}
	s.cleanup.mu.Lock()
	defer s.cleanup.mu.Unlock()
	list := s.cleanupLoad()
	if len(list) == 0 {
		return nil
	}
	st, id, err := s.remoteStore(ctx)
	if err != nil {
		return err
	}
	var keep []string
	var first error
	for _, prefix := range list {
		// only the whole prefix of one notebook slug is ever emptied: never
		// a sub prefix, the store root or the archive of deleted notebooks
		slug, ok := strings.CutSuffix(strings.TrimPrefix(prefix, id+"/"), "/")
		if !ok || !strings.HasPrefix(prefix, id+"/") || !notebooks.ValidSlug(slug) {
			s.log.Warn("store cleanup: an entry that is not a notebook prefix was dropped from the list")
			continue
		}
		if _, live := s.reg.Get(slug); live {
			s.log.Warn("store cleanup: a prefix of a notebook in use was dropped from the list", "notebook", slug)
			continue
		}
		if err := removePrefix(ctx, st, prefix); err != nil {
			err = storeClass(err)
			s.log.Warn("store cleanup: leftovers could not be removed", "notebook", slug, "reason", offsiteReason(err))
			keep = append(keep, prefix)
			if first == nil {
				first = err
			}
			continue
		}
		s.log.Info("store cleanup: leftovers removed", "notebook", slug)
	}
	s.cleanupSave(keep)
	return first
}

// removePrefix deletes every object under prefix, page by page.
func removePrefix(ctx context.Context, st objstore.Store, prefix string) error {
	for {
		cctx, cancel := context.WithTimeout(ctx, objstore.DefaultWriteTimeout)
		pg, err := st.List(cctx, prefix, "", 0)
		cancel()
		if err != nil {
			return err
		}
		for _, it := range pg.Items {
			dctx, cancel := context.WithTimeout(ctx, objstore.DefaultWriteTimeout)
			err := st.Delete(dctx, it.Key)
			cancel()
			if err != nil {
				return err
			}
		}
		if pg.Next == "" {
			return nil
		}
	}
}
