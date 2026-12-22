package httpapi

import (
	"context"
	"net/http"
	"time"

	"noteroot/internal/storecfg"
	"noteroot/internal/storemigrate"
)

// The verified local cleanup (#358, decision D2). After the notes moved to the
// object store the owner may remove the local attachment copies, once the
// store provably holds the same bytes (storemigrate.CleanBlobs). Vault notes,
// .git, the trash, the databases and the store itself are never touched.

const (
	codeCleanupUnavailable = "cleanup_unavailable"
	// cleanupTimeout bounds one run; what it did not reach is left for the
	// owner's next request.
	cleanupTimeout    = 30 * time.Minute
	cleanupObjTimeout = 2 * time.Minute
)

func cleanupRefusal(reason, msg string) *refusal {
	r := refuse(http.StatusConflict, codeCleanupUnavailable, msg)
	r.body["reason"] = reason
	return r
}

// cleanupGate says why a cleanup may not run now, or nil.
func (s *Server) cleanupGate(mode storecfg.Mode) *refusal {
	switch {
	case !s.noteRemoteEnabled():
		return cleanupRefusal("mode_not_external", "the notes do not live in the object store")
	case mode.CleanupOffer == nil:
		return refuse(http.StatusConflict, "cleanup_not_offered", "no cleanup is offered")
	case s.changeRecorded():
		return cleanupRefusal("change_recorded", "a storage move is recorded or queued; finish or cancel it first")
	}
	if ro, _ := s.storeHealth.ReadOnly(); ro {
		return cleanupRefusal("store_read_only", "the object store is not working; try again when it is back")
	}
	if r := s.conversionRefusal(nil); r != nil {
		r.body["code"] = codeCleanupUnavailable
		return r
	}
	return nil
}

// externalBooks is the directories of the notebooks whose notes live in the
// object store: the only ones a cleanup may touch (#360). A notebook kept on
// this server's disk holds the only copy of its attachments.
func (s *Server) externalBooks() []storemigrate.LocalBook {
	return s.localBooksWhere(s.noteRemoteFor)
}

// cleanupStatus is the offer as GET /api/v1/storage/mode shows it: what would
// be removed, counted from the disks as they are now.
func (s *Server) cleanupStatus() map[string]any {
	files, size, err := storemigrate.LocalBlobTotals(context.Background(), s.externalBooks())
	out := map[string]any{"offered": true, "files": files, "bytes": size}
	if err != nil {
		out["error"] = "the attachment directories could not be read"
	}
	return out
}

// cleanupRun handles POST /api/v1/storage/cleanup {"confirm":true}.
func (s *Server) cleanupRun(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeToExternal(w, r)
	if !ok {
		return
	}
	if !req.Confirm {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "confirm is required: local attachment copies are removed", "code": "confirm_required"})
		return
	}
	storageChangeMu.Lock()
	defer storageChangeMu.Unlock()
	rid := requestIDFrom(r.Context())
	mode, _, err := storecfg.ReadMode(s.cfg.DataDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the storage mode is unreadable"})
		return
	}
	if f := s.cleanupGate(mode); f != nil {
		s.log.Info("storage cleanup refused", "code", f.body["code"], "reason", f.body["reason"], "request_id", rid)
		writeJSON(w, f.status, f.body)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), cleanupTimeout)
	defer cancel()
	// the start check, read only: a store that is not this server's is not a
	// proof of anything
	ob := s.openOffsiteReadOnly(ctx)
	if ob.err != nil {
		f := storeRefusal503(ob.err)
		s.log.Info("storage cleanup refused", "code", f.body["code"], "reason", f.body["reason"], "request_id", rid)
		writeJSON(w, f.status, f.body)
		return
	}
	s.askCache.drop()
	s.log.Info("storage cleanup started", "request_id", rid)
	res := storemigrate.CleanBlobs(ctx, storemigrate.CleanupDeps{
		Store: ob.store, Books: s.externalBooks(), ObjTimeout: cleanupObjTimeout, Log: s.log,
	})
	body := map[string]any{
		"removed": res.Removed, "removedBytes": res.RemovedBytes, "skipped": res.Skipped,
		"failed": res.Failed, "left": res.Left, "done": res.Left == 0 && !res.Aborted,
	}
	if res.Left == 0 && !res.Aborted {
		if mode.CleanupOffer = nil; storecfg.WriteMode(s.cfg.DataDir, mode) != nil {
			s.log.Warn("storage cleanup: the offer could not be cleared", "request_id", rid)
			body["offerKept"] = true
		}
	}
	if res.Aborted {
		body["error"] = "the cleanup stopped early; what was verified is removed, run it again to carry on"
		body["code"] = "cleanup_incomplete"
		body["reason"] = "unavailable"
		if ctx.Err() != nil {
			body["reason"] = "timeout"
		}
		writeJSON(w, http.StatusBadGateway, body)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// cleanupDecline handles POST /api/v1/storage/cleanup/decline: the owner keeps
// the local copies and is not asked again. Idempotent.
func (s *Server) cleanupDecline(w http.ResponseWriter, r *http.Request) {
	storageChangeMu.Lock()
	defer storageChangeMu.Unlock()
	mode, _, err := storecfg.ReadMode(s.cfg.DataDir)
	if err == nil && mode.CleanupOffer != nil {
		mode.CleanupOffer = nil
		err = storecfg.WriteMode(s.cfg.DataDir, mode)
	}
	if err != nil {
		s.log.Error("storage cleanup: the answer could not be saved", "request_id", requestIDFrom(r.Context()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the answer could not be saved"})
		return
	}
	s.log.Info("storage cleanup offer declined", "request_id", requestIDFrom(r.Context()))
	writeJSON(w, http.StatusOK, map[string]any{"declined": true})
}
