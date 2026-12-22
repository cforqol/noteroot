package httpapi

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"syscall"

	"noteroot/internal/diskspace"
	"noteroot/internal/objstore"
	"noteroot/internal/storecfg"
	"noteroot/internal/storemigrate"
)

// Moving the notes from the object store back to this server's disks (#359,
// ADR 0007). The store this server's notes live in is the source, read only
// and narrowed to the notes, the trash and the attachments the notebooks
// reference; the notebooks' own directories are the destination, written in
// place (temp file, fsync, rename), so the move needs no second copy. Writes
// are paused while it runs, the store is never written or deleted from, and
// when every object is verified a pending change with the notes mode "local"
// is queued: the owner restarts to switch. The store stays this server's, as
// the backup target.

const (
	codeToLocalUnavailable = "to_local_unavailable"
	codeNotExternal        = "not_external"
	// codeInsufficientSpace refuses a plan or start whose bytes do not fit the
	// free space; as a migration reason it stops a resumed run.
	codeInsufficientSpace = "insufficient_space"
	// codeReplaceConfirmRequired refuses a start that would overwrite local
	// files the owner has not agreed to replace.
	codeReplaceConfirmRequired = "replace_confirm_required"
)

// localSink is the notebooks' directories as the destination of a move under
// the id of a migration; a record's books limit it.
func (s *Server) localSink(id string, only []string) *storemigrate.LocalStore {
	sink := &storemigrate.LocalStore{ID: id, Sink: true, Books: s.localBooks()}
	if len(only) > 0 {
		return sink.Only(only)
	}
	return sink
}

// toLocalView is the object store raw (store id srcID) as the source of a move
// into sink: notes, trash and the live attachments of every notebook (or of
// the books given), minus what no notebook directory could hold.
func (s *Server) toLocalView(raw objstore.Store, srcID string, only []string, sink *storemigrate.LocalStore) *storemigrate.ToLocalView {
	keep := map[string]bool{}
	for _, b := range only {
		keep[b] = true
	}
	slugs := func() []string {
		var out []string
		for _, nb := range s.reg.List() {
			if slug := nb.Manifest.Slug; len(keep) == 0 || keep[slug] {
				out = append(out, slug)
			}
		}
		return out
	}
	accept := func(key string) bool {
		rest, ok := strings.CutPrefix(key, srcID+"/")
		if !ok {
			return false
		}
		if slug, _, _ := strings.Cut(rest, "/"); len(keep) > 0 && !keep[slug] {
			return false
		}
		_, err := sink.DirOf(sink.ID + "/" + rest)
		return err == nil
	}
	return storemigrate.ToLocalSource(raw, srcID, slugs, s.liveBlobs, accept)
}

// asToLocal gives a refusal shared with the other direction this route's code.
func asToLocal(f *refusal) *refusal {
	if f.body["code"] == codeToExternalUnavailable {
		f.body["code"] = codeToLocalUnavailable
	}
	return f
}

// spaceCheck measures what the move still has to write against the free space
// of every filesystem it writes to. A nil refusal means it fits (or that the
// platform cannot measure, which is logged).
func (s *Server) spaceCheck(ctx context.Context, src objstore.Store, srcID string, sink *storemigrate.LocalStore) (storemigrate.Need, diskspace.Result, *refusal) {
	need, err := storemigrate.NeedToLocal(ctx, src, srcID, sink)
	if err != nil {
		return need, diskspace.Result{}, asToLocal(storeRefusal503(err))
	}
	needs := make([]diskspace.Need, 0, len(need.ByDir))
	for dir, n := range need.ByDir {
		needs = append(needs, diskspace.Need{Path: dir, Bytes: n})
	}
	probe := s.diskProbe
	if probe == nil {
		probe = diskspace.Probe
	}
	res, err := diskspace.Check(probe, needs)
	if err != nil {
		s.log.Error("storage move back to disk: free space could not be measured", "cause", errCause(err))
		return need, res, refuse(http.StatusInternalServerError, "space_check_failed", "the free space could not be measured")
	}
	if res.Skipped {
		s.log.Warn("storage move back to disk: free space cannot be measured on this platform; the check is skipped")
	}
	if !res.Enough {
		f := refuse(http.StatusConflict, codeInsufficientSpace,
			"there is not enough free space on this server's disk for the notes; free some space and try again")
		f.body["needBytes"], f.body["freeBytes"], f.body["requiredBytes"] = res.NeedBytes, res.FreeBytes, res.RequiredBytes
		return need, res, f
	}
	return need, res, nil
}

func (s *Server) spaceRefusal(ctx context.Context, src objstore.Store, srcID string, sink *storemigrate.LocalStore) *refusal {
	_, _, f := s.spaceCheck(ctx, src, srcID, sink)
	return f
}

type toLocalPrep struct {
	raw          objstore.Store
	srcID, dstID string
	plan         storemigrate.Plan
	need         storemigrate.Need
	space        diskspace.Result
	skipped      int64
	scope        moveScope
	books        []bookPlan
}

// prepareToLocal checks everything a move back needs, builds its plan and
// measures the room. It reads the store and the disks and writes nothing.
func (s *Server) prepareToLocal(ctx context.Context, requested []string) (toLocalPrep, *refusal) {
	var p toLocalPrep
	if !s.cfg.S3Enabled() {
		return p, refuse(http.StatusConflict, "storage_not_configured", "object storage is not configured (NOTEROOT_S3_*)")
	}
	var f *refusal
	if p.scope, f = s.resolveScope(requested, false); f != nil {
		return p, f
	}
	if _, busy := s.migrationSnapshot(); busy {
		return p, refuse(http.StatusConflict, "migration_exists", "a migration is already recorded")
	}
	if _, pending, _ := storecfg.ReadPending(s.cfg.DataDir); pending {
		return p, refuse(http.StatusConflict, "change_pending", "a storage change is already queued; cancel it first")
	}
	if r := s.conversionRefusal(p.scope.slugs); r != nil {
		return p, asToLocal(r)
	}
	// the start check, read only: the marker must be this server's own store
	ob := s.openOffsiteReadOnly(ctx)
	if ob.err != nil {
		return p, asToLocal(storeRefusal503(ob.err))
	}
	var err error
	if p.dstID, err = storemigrate.NewStoreID(); err != nil {
		return p, refuse(http.StatusInternalServerError, "prepare_failed", "the move could not be prepared")
	}
	p.raw, p.srcID = ob.store, ob.id
	sink := s.localSink(p.dstID, p.scope.only)
	view := s.toLocalView(p.raw, p.srcID, p.scope.only, sink)
	deps := s.migrationDeps(view, sink)
	if len(p.scope.only) > 0 {
		deps.Notebooks = func() []string { return p.scope.only }
	}
	if p.plan, err = storemigrate.BuildPlan(ctx, deps, p.srcID); err != nil {
		return p, asToLocal(storeRefusal503(err))
	}
	p.books = s.backBookPlans(ctx, p)
	if p.need, p.space, f = s.spaceCheck(ctx, view, p.srcID, sink); f != nil {
		return p, f
	}
	p.skipped = view.Skipped()
	return p, nil
}

// backBookPlans is the plan per notebook of the move back, so the owner sees
// where the bytes are (#360).
func (s *Server) backBookPlans(ctx context.Context, p toLocalPrep) []bookPlan {
	out := []bookPlan{}
	for _, slug := range p.scope.slugs {
		sink := s.localSink(p.dstID, []string{slug})
		deps := s.migrationDeps(s.toLocalView(p.raw, p.srcID, []string{slug}, sink), sink)
		deps.Notebooks = func() []string { return []string{slug} }
		bp := bookPlan{Slug: slug}
		if plan, err := storemigrate.BuildPlan(ctx, deps, p.srcID); err == nil {
			bp.Objects, bp.Bytes = plan.Objects, plan.Bytes
		}
		out = append(out, bp)
	}
	return out
}

// errCause is the class of an error for a log line: the OS reason without the
// path an error of a file call carries.
func errCause(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno.Error()
	}
	return "unknown"
}

func planBody(p toLocalPrep) map[string]any {
	return map[string]any{
		"objects": p.plan.Objects, "bytes": p.plan.Bytes, "estimateSeconds": p.plan.EstimateSeconds,
		"needObjects": p.need.Objects, "needBytes": p.need.Bytes,
		"newObjects": p.need.New, "replacedObjects": p.need.Replaced,
		"freeBytes": p.space.FreeBytes, "requiredBytes": p.space.RequiredBytes,
		"spaceChecked": !p.space.Skipped && p.need.Bytes > 0, "skippedObjects": p.skipped,
		"notebooks": p.books, "whole": p.scope.only == nil,
	}
}

func (s *Server) answerBack(w http.ResponseWriter, r *http.Request, f *refusal) {
	s.log.Info("storage move back to disk refused", "code", f.body["code"], "reason", f.body["reason"],
		"request_id", requestIDFrom(r.Context()))
	writeJSON(w, f.status, f.body)
}

// toLocalPlan handles POST /api/v1/storage/to-local/plan: what a move back
// would write, whether it fits, or why it cannot. It writes nothing.
func (s *Server) toLocalPlan(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeToExternal(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storageChangeTimeout)
	defer cancel()
	p, f := s.prepareToLocal(ctx, req.Notebooks)
	if f != nil {
		s.answerBack(w, r, f)
		return
	}
	writeJSON(w, http.StatusOK, planBody(p))
}

// toLocalStart handles POST /api/v1/storage/to-local/start. A failed run of the
// same kind is resumed, after the room it still needs is measured again.
func (s *Server) toLocalStart(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeToExternal(w, r)
	if !ok {
		return
	}
	if !req.Confirm {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "confirm is required: the writes are paused while the notes are copied", "code": "confirm_required"})
		return
	}
	storageChangeMu.Lock()
	defer storageChangeMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), storageChangeTimeout)
	defer cancel()
	rid := requestIDFrom(r.Context())

	if cur, busy := s.migrationSnapshot(); busy && cur.Kind == storecfg.KindToLocal && cur.State == storecfg.MigrationFailed &&
		sameBooks(cur.Books, req.Notebooks) {
		src, dst, _, err := s.migrationEnds(cur)
		if err != nil {
			s.answerBack(w, r, asToLocal(storeRefusal503(err)))
			return
		}
		if f := s.spaceRefusal(ctx, src, cur.SrcID, dst.(*storemigrate.LocalStore)); f != nil {
			s.answerBack(w, r, f)
			return
		}
		cur.State, cur.Reason = storecfg.MigrationRunning, ""
		if err := s.launchMigration(cur); err != nil {
			s.answerBack(w, r, asToLocal(storeRefusal503(err)))
			return
		}
		s.log.Info("storage move back to disk resumed", "request_id", rid)
		writeJSON(w, http.StatusAccepted, map[string]any{"migrating": true, "resumed": true, "migration": migrationProgress(cur)})
		return
	}
	p, f := s.prepareToLocal(ctx, req.Notebooks)
	if f != nil {
		s.answerBack(w, r, f)
		return
	}
	if p.need.Replaced > 0 && !req.Replace {
		// the store copy overwrites local files that differ: the owner says so first
		body := planBody(p)
		body["error"] = "some files on this server's disk differ from the object store copy and would be replaced; " +
			"confirm with replace to copy and replace them"
		body["code"] = codeReplaceConfirmRequired
		s.answerBack(w, r, &refusal{status: http.StatusBadRequest, body: body})
		return
	}
	deps := s.migrationDeps(nil, nil)
	m, err := storemigrate.StartKind(deps, storecfg.KindToLocal, p.scope.only, s.configuredLocation(), p.srcID, p.dstID, p.plan)
	if err != nil {
		s.log.Error("storage move back to disk could not be recorded", "request_id", rid)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the move could not be recorded"})
		return
	}
	if err := s.launchMigration(m); err != nil {
		s.answerBack(w, r, asToLocal(storeRefusal503(err)))
		return
	}
	s.askCache.drop()
	s.log.Info("storage move back to disk started", "objects", p.plan.Objects, "bytes", p.plan.Bytes,
		"need_bytes", p.need.Bytes, "free_bytes", p.space.FreeBytes, "request_id", rid)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"migrating": true, "migration": migrationProgress(m), "plan": planBody(p),
		"message": "Writes are paused while the notes are copied to this server's disk. The object store is never changed or deleted; " +
			"when the copy is verified, restart NoteRoot to switch. The store stays the target of offsite backups.",
	})
}

// reverseStatus is the availability of the move back, shown in the mode route.
func (s *Server) reverseStatus() map[string]any {
	switch {
	case !s.cfg.S3Enabled():
		return map[string]any{"available": false, "reason": "storage_not_configured"}
	case !s.noteRemoteEnabled():
		return map[string]any{"available": false, "reason": codeNotExternal}
	case s.changeRecorded():
		return map[string]any{"available": false, "reason": "change_recorded"}
	}
	return map[string]any{"available": true}
}
