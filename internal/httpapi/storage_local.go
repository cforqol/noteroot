package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"noteroot/internal/notebooks"
	"noteroot/internal/objstore"
	"noteroot/internal/storecfg"
	"noteroot/internal/storemigrate"
)

// Moving the notes from this server's disks to the object store (#358,
// ADR 0007). The configured location is the destination and the notebooks on
// disk are the source, presented as a store by storemigrate.LocalStore; the
// copy, its verification, the write pause and the resume are the migration of
// #253. Nothing local is changed or deleted: when the copy is verified a
// pending change with the notes mode "external" is queued, and the owner
// restarts to switch.

const (
	codeToExternalUnavailable = "to_external_unavailable"
	// modeProbeTimeout bounds the connection test behind the ask state and
	// the fresh-install rule: neither may hold a request or the start for long.
	modeProbeTimeout = 10 * time.Second
	// probeStoreID names a LocalStore only listed for existence, never copied.
	probeStoreID = "00000000000000000000000000000000"
	// askCacheTTL is how long the answer of the two expensive checks behind
	// the ask state (a walk of every notebook, a request to the store) is
	// reused: the mode route is polled by the UI.
	askCacheTTL = 15 * time.Second
)

// askCache remembers whether there is local data to move and the location is
// usable. The zero value is ready; now is injectable for tests. Only the ask
// state reads it: the fresh-install rule always checks the disks and the store.
type askCache struct {
	mu  sync.Mutex
	now func() time.Time
	at  time.Time
	val *bool
}

func (c *askCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *askCache) get() (v, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.val == nil || c.clock().Sub(c.at) >= askCacheTTL {
		return false, false
	}
	return *c.val, true
}

func (c *askCache) set(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at, c.val = c.clock(), &v
}

// drop forgets the answer: the state it describes changed (a decline, a
// start, a cleanup).
func (c *askCache) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.val = nil
}

// movable is anyLocalData && locationOK, cached.
func (s *Server) movable() bool {
	if v, ok := s.askCache.get(); ok {
		return v
	}
	v := s.anyLocalData() && s.locationOK()
	s.askCache.set(v)
	return v
}

func (s *Server) configuredLocation() storecfg.Location {
	return storecfg.Location{Endpoint: s.cfg.S3Endpoint, Bucket: s.cfg.S3Bucket, Region: s.cfg.S3Region, PathStyle: s.cfg.S3PathStyle}
}

// localBooks lists the registered notebooks' directories.
func (s *Server) localBooks() []storemigrate.LocalBook {
	return s.localBooksWhere(func(*notebooks.Notebook) bool { return true })
}

// localBooksWhere lists the directories of the registered notebooks keep accepts.
func (s *Server) localBooksWhere(keep func(*notebooks.Notebook) bool) []storemigrate.LocalBook {
	var out []storemigrate.LocalBook
	for _, nb := range s.reg.List() {
		if !keep(nb) {
			continue
		}
		out = append(out, storemigrate.LocalBook{
			Slug: nb.Manifest.Slug, Vault: nb.Layout.Vault(), Trash: nb.Layout.Trash(), Resources: nb.Layout.Resources(),
			Encrypted: nb.Manifest.Encrypted(),
		})
	}
	return out
}

// localSource is the notebooks as a store under the id of a migration; a
// record's books limit it (empty means every notebook).
func (s *Server) localSource(id string, only []string) *storemigrate.LocalStore {
	src := &storemigrate.LocalStore{ID: id, Books: s.localBooks()}
	if len(only) > 0 {
		return src.Only(only)
	}
	return src
}

// localHasData reports whether the notebook holds anything on disk that a
// move would copy: a file in the vault, a trashed note or an attachment.
func localHasData(nb *notebooks.Notebook) bool {
	if localHasNotes(nb) {
		return true
	}
	src := &storemigrate.LocalStore{ID: probeStoreID, Books: []storemigrate.LocalBook{{
		Slug: nb.Manifest.Slug, Trash: nb.Layout.Trash(), Resources: nb.Layout.Resources(),
	}}}
	page, err := src.List(context.Background(), "", "", 1)
	return err != nil || len(page.Items) > 0 // unreadable: keep what is there, never call it empty
}

func (s *Server) anyLocalData() bool {
	for _, nb := range s.reg.List() {
		if localHasData(nb) {
			return true
		}
	}
	return false
}

// refusal is an answer that stops a request before anything is recorded.
type refusal struct {
	status int
	body   map[string]any
}

func refuse(status int, code, msg string) *refusal {
	return &refusal{status: status, body: map[string]any{"error": msg, "code": code}}
}

func unavailable(reason, msg string, slugs []string) *refusal {
	r := refuse(http.StatusConflict, codeToExternalUnavailable, msg)
	r.body["reason"] = reason
	if len(slugs) > 0 {
		r.body["slugs"] = slugs
	}
	return r
}

// moveScope is the notebooks one move covers. only is what the migration
// record carries: nil means the whole server (the mode itself changes at the
// switch), otherwise the slugs whose own mode changes (#360).
type moveScope struct {
	slugs []string
	only  []string
}

// resolveScope turns the notebooks a request names into the scope of a move
// in one direction. No names means every notebook that is not yet where the
// move goes. An unknown name is 404, a notebook already at the target 409.
// A selection of all notebooks is the whole-server move unless some notebook
// has a mode of its own, which a global switch would contradict.
func (s *Server) resolveScope(requested []string, toExternal bool) (moveScope, *refusal) {
	atTarget, atTargetCode, atTargetMsg := s.noteRemoteFor, "already_external", "the notes already live in the object store"
	if !toExternal {
		atTarget = func(nb *notebooks.Notebook) bool { return !s.noteRemoteFor(nb) }
		atTargetCode, atTargetMsg = codeNotExternal, "the notes already live on this server's disks"
	}
	all := s.reg.List()
	if len(all) == 0 && len(requested) == 0 {
		// nothing to select: the answer follows the server-wide default
		if (toExternal && s.noteRemoteEnabled()) || (!toExternal && !s.noteRemoteEnabled()) {
			return moveScope{}, refuse(http.StatusConflict, atTargetCode, atTargetMsg)
		}
		return moveScope{}, nil
	}
	var picked []*notebooks.Notebook
	if len(requested) == 0 {
		for _, nb := range all {
			if !atTarget(nb) {
				picked = append(picked, nb)
			}
		}
		if len(picked) == 0 {
			return moveScope{}, refuse(http.StatusConflict, atTargetCode, atTargetMsg)
		}
	} else {
		seen := map[string]bool{}
		var unknown, there []string
		for _, slug := range requested {
			if seen[slug] {
				continue
			}
			seen[slug] = true
			switch nb, ok := s.reg.Get(slug); {
			case !ok:
				unknown = append(unknown, slug)
			case atTarget(nb):
				there = append(there, slug)
			default:
				picked = append(picked, nb)
			}
		}
		if len(unknown) > 0 {
			f := refuse(http.StatusNotFound, "no_such_notebook", "a notebook of the request does not exist")
			f.body["slugs"] = unknown
			return moveScope{}, f
		}
		if len(there) > 0 {
			f := refuse(http.StatusConflict, atTargetCode, atTargetMsg)
			f.body["slugs"] = there
			return moveScope{}, f
		}
	}
	sc := moveScope{}
	for _, nb := range picked {
		sc.slugs = append(sc.slugs, nb.Manifest.Slug)
	}
	sort.Strings(sc.slugs)
	if len(picked) < len(all) || s.anyOwnMode() {
		sc.only = sc.slugs
	}
	return sc, nil
}

type bookPlan struct {
	Slug    string `json:"slug"`
	Objects int64  `json:"objects"`
	Bytes   int64  `json:"bytes"`
}

// toExternalPrep is everything a start needs once the move is allowed.
type toExternalPrep struct {
	dst     objstore.Store
	srcID   string
	dstID   string
	reuses  bool
	scope   moveScope
	plan    storemigrate.Plan
	books   []bookPlan
	have    string
	changed bool
}

// conversionRefusal names why a notebook cannot be copied now: a conversion
// is running, or one was left unfinished (files of both layouts on disk).
func (s *Server) conversionRefusal(only []string) *refusal {
	var running, pending []string
	for _, nb := range s.reg.List() {
		slug := nb.Manifest.Slug
		if len(only) > 0 && !slices.Contains(only, slug) {
			continue
		}
		switch {
		case s.enc.busy(slug):
			running = append(running, slug)
		case nb.Manifest.Encryption != nil && nb.Manifest.Encryption.Pending != "":
			pending = append(pending, slug)
		}
	}
	if len(running) > 0 {
		return unavailable("conversion_running", "a notebook is being encrypted or decrypted; try again when it is done", running)
	}
	if len(pending) > 0 {
		return unavailable("conversion_pending", "a notebook has an unfinished encryption conversion; finish or cancel it first", pending)
	}
	return nil
}

// locationRefusal answers a location the move may not use. The configured
// location may be empty (a new store is made) or hold this server's own store
// (its id is kept, so backups and attachments stay in one store); anything
// else is refused with what the start check saw.
func locationRefusal(state objstore.TargetState) *refusal {
	return unavailable("location_"+string(state), "the object store location holds data that is not this server's store; use an empty location", nil)
}

// prepareToExternal checks everything a move needs and builds its plan. It
// reads the store and the disks and writes nothing.
func (s *Server) prepareToExternal(ctx context.Context, requested []string) (toExternalPrep, *refusal) {
	var p toExternalPrep
	if !s.cfg.S3Enabled() {
		return p, refuse(http.StatusConflict, "storage_not_configured", "object storage is not configured (NOTEROOT_S3_*)")
	}
	var f *refusal
	if p.scope, f = s.resolveScope(requested, true); f != nil {
		return p, f
	}
	if _, busy := s.migrationSnapshot(); busy {
		return p, refuse(http.StatusConflict, "migration_exists", "a migration is already recorded")
	}
	if _, pending, _ := storecfg.ReadPending(s.cfg.DataDir); pending {
		return p, refuse(http.StatusConflict, "change_pending", "a storage change is already queued; cancel it first")
	}
	if r := s.conversionRefusal(p.scope.slugs); r != nil {
		return p, r
	}
	dst, err := s.openOffsiteStore()
	if err != nil {
		return p, storeRefusal503(err)
	}
	id := objstore.FileIdentity(filepath.Join(s.cfg.DataDir, storecfg.StoreIDFile))
	in, err := objstore.Inspect(ctx, dst, id)
	if err != nil {
		return p, storeRefusal503(err)
	}
	switch in.State {
	case objstore.StateEmpty:
		if p.dstID, err = storemigrate.NewStoreID(); err != nil {
			return p, refuse(http.StatusInternalServerError, "prepare_failed", "the move could not be prepared")
		}
	case objstore.StateSame:
		p.dstID, p.reuses = in.Marker.StoreID, true
	default:
		return p, locationRefusal(in.State)
	}
	if p.srcID, err = storemigrate.NewStoreID(); err != nil {
		return p, refuse(http.StatusInternalServerError, "prepare_failed", "the move could not be prepared")
	}
	src := s.localSource(p.srcID, p.scope.only)
	conflicts, err := src.BlobConflicts(ctx)
	if err != nil {
		return p, storeRefusal503(err)
	}
	if len(conflicts) > 0 {
		return p, unavailable("blob_conflict", "attachments with one name differ between notebooks; they cannot be copied faithfully", conflicts)
	}
	deps := s.migrationDeps(src, nil)
	if len(p.scope.only) > 0 {
		deps.Notebooks = func() []string { return p.scope.only }
	}
	if p.plan, err = storemigrate.BuildPlan(ctx, deps, p.srcID); err != nil {
		return p, storeRefusal503(err)
	}
	p.books = s.bookPlans(ctx, p.srcID, p.scope.slugs)
	p.dst = dst
	p.have, _ = id.Load()
	return p, nil
}

// bookPlans is the plan per notebook, so the owner sees where the bytes are.
func (s *Server) bookPlans(ctx context.Context, srcID string, slugs []string) []bookPlan {
	out := []bookPlan{}
	for _, nb := range s.reg.List() {
		slug := nb.Manifest.Slug
		if len(slugs) > 0 && !slices.Contains(slugs, slug) {
			continue
		}
		d := s.migrationDeps(s.localSource(srcID, []string{slug}), nil)
		d.Notebooks = func() []string { return []string{slug} }
		bp := bookPlan{Slug: slug}
		if p, err := storemigrate.BuildPlan(ctx, d, srcID); err == nil {
			bp.Objects, bp.Bytes = p.Objects, p.Bytes
		}
		out = append(out, bp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

// storeRefusal503 turns a failure of the store or the disks into the same
// classified answer every storage route gives: a reason, never a detail.
func storeRefusal503(err error) *refusal {
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, objstore.ErrTimeout):
		status = http.StatusGatewayTimeout
	case errors.Is(err, objstore.ErrUnavailable):
		status = http.StatusServiceUnavailable
	}
	r := refuse(status, codeToExternalUnavailable, "the location could not be reached or refused access")
	r.body["reason"] = offsiteReason(err)
	return r
}

func (s *Server) answer(w http.ResponseWriter, r *http.Request, f *refusal) {
	s.log.Info("storage move to the object store refused", "code", f.body["code"], "reason", f.body["reason"],
		"request_id", requestIDFrom(r.Context()))
	writeJSON(w, f.status, f.body)
}

type toExternalRequest struct {
	Confirm bool `json:"confirm"`
	// Notebooks limits the move to these slugs (#360); none means every
	// notebook that is not yet where the move goes.
	Notebooks []string `json:"notebooks"`
	// Replace (the move back to disk only) confirms that local files the store
	// copy overwrites are replaced.
	Replace bool `json:"replace"`
}

func decodeToExternal(w http.ResponseWriter, r *http.Request) (toExternalRequest, bool) {
	var req toExternalRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxChangeBody)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad JSON"})
		return req, false
	}
	return req, true
}

// toExternalPlan handles POST /api/v1/storage/to-external/plan: what a move
// would copy, or why it cannot. It writes nothing.
func (s *Server) toExternalPlan(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeToExternal(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storageChangeTimeout)
	defer cancel()
	p, f := s.prepareToExternal(ctx, req.Notebooks)
	if f != nil {
		s.answer(w, r, f)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"objects": p.plan.Objects, "bytes": p.plan.Bytes, "estimateSeconds": p.plan.EstimateSeconds,
		"notebooks": p.books, "reusesStore": p.reuses, "whole": p.scope.only == nil,
	})
}

// toExternalStart handles POST /api/v1/storage/to-external/start. A failed
// run of the same kind is resumed.
func (s *Server) toExternalStart(w http.ResponseWriter, r *http.Request) {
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

	if cur, busy := s.migrationSnapshot(); busy && cur.Kind == storecfg.KindToExternal && cur.State == storecfg.MigrationFailed &&
		sameBooks(cur.Books, req.Notebooks) {
		cur.State, cur.Reason = storecfg.MigrationRunning, ""
		if err := s.launchMigration(cur); err != nil {
			s.answer(w, r, storeRefusal503(err))
			return
		}
		s.log.Info("storage move to the object store resumed", "request_id", requestIDFrom(r.Context()))
		writeJSON(w, http.StatusAccepted, map[string]any{"migrating": true, "resumed": true, "migration": migrationProgress(cur)})
		return
	}
	p, f := s.prepareToExternal(ctx, req.Notebooks)
	if f != nil {
		s.answer(w, r, f)
		return
	}
	m, err := storemigrate.StartKind(s.migrationDeps(s.localSource(p.srcID, p.scope.only), p.dst), storecfg.KindToExternal, p.scope.only,
		s.configuredLocation(), p.srcID, p.dstID, p.plan)
	if err != nil {
		s.log.Error("storage move could not be recorded", "request_id", requestIDFrom(r.Context()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the move could not be recorded"})
		return
	}
	if err := s.launchMigration(m); err != nil {
		s.answer(w, r, storeRefusal503(err))
		return
	}
	s.clearDecline()
	s.askCache.drop()
	s.log.Info("storage move to the object store started", "objects", p.plan.Objects, "bytes", p.plan.Bytes,
		"reuses_store", p.reuses, "request_id", requestIDFrom(r.Context()))
	writeJSON(w, http.StatusAccepted, map[string]any{
		"migrating": true, "migration": migrationProgress(m),
		"plan": map[string]any{"objects": p.plan.Objects, "bytes": p.plan.Bytes, "estimateSeconds": p.plan.EstimateSeconds, "notebooks": p.books},
		"message": "Writes are paused while the notes are copied. Nothing on this server is changed or deleted; " +
			"when the copy is verified, restart NoteRoot to switch. History ships in the background afterwards.",
	})
}

// sameBooks reports whether a request for these notebooks continues the run
// recorded for books: no names continue any run, names must be its own.
func sameBooks(recorded, requested []string) bool {
	if len(requested) == 0 {
		return true
	}
	want := slices.Clone(requested)
	sort.Strings(want)
	want = slices.Compact(want)
	have := slices.Clone(recorded)
	sort.Strings(have)
	return slices.Equal(have, want)
}

// clearDecline forgets an earlier "not now": the owner chose to move after all.
func (s *Server) clearDecline() {
	m, ok, err := storecfg.ReadMode(s.cfg.DataDir)
	if err != nil || !ok || m.DeclinedAt.IsZero() {
		return
	}
	m.DeclinedAt = time.Time{}
	if err := storecfg.WriteMode(s.cfg.DataDir, m); err != nil {
		s.log.Warn("storage mode: the earlier answer could not be cleared")
	}
}

// toExternalDecline handles POST /api/v1/storage/to-external/decline: the
// owner answered "not now" to the offer; it is not asked again.
func (s *Server) toExternalDecline(w http.ResponseWriter, r *http.Request) {
	storageChangeMu.Lock()
	defer storageChangeMu.Unlock()
	s.askCache.drop()
	m, _, err := storecfg.ReadMode(s.cfg.DataDir)
	if err == nil && m.DeclinedAt.IsZero() {
		m.DeclinedAt = time.Now().UTC()
		err = storecfg.WriteMode(s.cfg.DataDir, m)
	}
	if err != nil {
		s.log.Error("storage mode: the answer could not be saved", "request_id", requestIDFrom(r.Context()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the answer could not be saved"})
		return
	}
	s.log.Info("storage move offer declined", "request_id", requestIDFrom(r.Context()))
	writeJSON(w, http.StatusOK, map[string]any{"declined": true})
}

// locationOK is the connection test of the ask state and the fresh-install
// rule: the configured location answers and is empty or this server's store.
func (s *Server) locationOK() bool {
	st, err := s.openOffsiteStore()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), modeProbeTimeout)
	defer cancel()
	in, err := objstore.Inspect(ctx, st, objstore.FileIdentity(filepath.Join(s.cfg.DataDir, storecfg.StoreIDFile)))
	return err == nil && (in.State == objstore.StateEmpty || in.State == objstore.StateSame)
}

// changeRecorded: a migration or a queued change exists, in memory or on disk.
func (s *Server) changeRecorded() bool {
	if _, busy := s.migrationSnapshot(); busy {
		return true
	}
	if _, ok, _ := storecfg.ReadMigration(s.cfg.DataDir); ok {
		return true
	}
	_, ok, _ := storecfg.ReadPending(s.cfg.DataDir)
	return ok
}

// shouldAsk derives the offer to move the notes. Only the owner's answer is
// stored; everything else is read from the present state.
func (s *Server) shouldAsk(mode storecfg.Mode) bool {
	return s.cfg.S3Enabled() && !s.noteRemoteEnabled() && mode.Mode == "" && mode.DeclinedAt.IsZero() &&
		!s.changeRecorded() && s.movable()
}

// bookStorage is one notebook's effective storage as the mode route shows it.
type bookStorage struct {
	Slug    string `json:"slug"`
	Storage string `json:"storage"`
}

// effectiveStorage is where the notes live: external or local when every
// notebook agrees (and the default when there is none), "mixed" otherwise,
// with each notebook's own answer (#360).
func (s *Server) effectiveStorage() (string, []bookStorage) {
	books := []bookStorage{}
	ext, loc := 0, 0
	for _, nb := range s.reg.List() {
		st := storecfg.ModeLocal
		if s.noteRemoteFor(nb) {
			st = storecfg.ModeExternal
			ext++
		} else {
			loc++
		}
		books = append(books, bookStorage{Slug: nb.Manifest.Slug, Storage: st})
	}
	sort.Slice(books, func(i, j int) bool { return books[i].Slug < books[j].Slug })
	switch {
	case ext > 0 && loc > 0:
		return "mixed", books
	case ext > 0:
		return storecfg.ModeExternal, books
	case loc > 0:
		return storecfg.ModeLocal, books
	case s.noteRemoteEnabled():
		return storecfg.ModeExternal, books
	}
	return storecfg.ModeLocal, books
}

// storageModeStatus handles GET /api/v1/storage/mode.
func (s *Server) storageModeStatus(w http.ResponseWriter, r *http.Request) {
	mode, _, err := storecfg.ReadMode(s.cfg.DataDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the storage mode is unreadable"})
		return
	}
	effective, books := s.effectiveStorage()
	out := map[string]any{
		"effective": effective, "notebooks": books, "mode": mode.Mode, "s3Configured": s.cfg.S3Enabled(),
		"declined": !mode.DeclinedAt.IsZero(), "ask": s.shouldAsk(mode), "cleanupOffer": mode.CleanupOffer != nil,
		"reverse": s.reverseStatus(),
	}
	if mode.CleanupOffer != nil {
		out["cleanup"] = s.cleanupStatus()
	}
	if m, busy := s.migrationSnapshot(); busy {
		out["migration"] = migrationProgress(m)
	}
	writeJSON(w, http.StatusOK, out)
}

// pruneBooks drops the mode entries of notebooks that no longer exist, from
// the mode file only (the running configuration ignores them already). A file
// that cannot be rewritten is logged and left: the entries are harmless, and a
// delete must not fail over them.
func (s *Server) pruneBooks(deleted string) {
	storageChangeMu.Lock()
	defer storageChangeMu.Unlock()
	known := map[string]bool{}
	for _, nb := range s.reg.List() {
		known[nb.Manifest.ID] = true
	}
	// The registry is the evidence of what exists, but only when it loaded
	// everything: a notebook it skipped (broken manifest, unreadable
	// directory) is not a deleted one, so then only the id just deleted goes.
	healthy := s.reg.Healthy()
	if !healthy && deleted == "" {
		s.log.Warn("storage mode: not pruning mode entries while some notebooks could not be loaded")
		return
	}
	keep := func(id string) bool {
		if id == deleted {
			return false
		}
		return !healthy || known[id]
	}
	n, err := storecfg.PruneBooks(s.cfg.DataDir, keep)
	switch {
	case err != nil:
		s.log.Warn("storage mode: the mode entries of deleted notebooks could not be dropped")
	case n > 0:
		s.log.Info("storage mode: mode entries of deleted notebooks dropped", "count", n)
	}
}

// initStorageMode is the fresh-install rule, run once before the server
// first asks where the notes live: with S3 configured, nothing answered yet
// and no note, trashed note or attachment on disk, the notes go to the object
// store from the start (nothing local is there to protect, so no restart).
// The mode file is written first; the flag follows only when it is saved, so
// what the server does and what the next start does cannot differ.
func (s *Server) initStorageMode() {
	if !s.cfg.S3Enabled() || s.noteRemoteEnabled() {
		return
	}
	mode, _, err := storecfg.ReadMode(s.cfg.DataDir)
	if err != nil || mode.Mode != "" || !mode.DeclinedAt.IsZero() || s.changeRecorded() || s.anyLocalData() || !s.locationOK() {
		return
	}
	mode.Mode = storecfg.ModeExternal
	if err := storecfg.WriteMode(s.cfg.DataDir, mode); err != nil {
		s.log.Warn("storage mode: a fresh install could not be set to the object store; notes stay local")
		return
	}
	s.notesFresh.Store(true)
	s.log.Info("storage mode: fresh install, the notes live in the object store")
}
