package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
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
	var out []storemigrate.LocalBook
	for _, nb := range s.reg.List() {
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
	plan    storemigrate.Plan
	books   []bookPlan
	have    string
	changed bool
}

// conversionRefusal names why a notebook cannot be copied now: a conversion
// is running, or one was left unfinished (files of both layouts on disk).
func (s *Server) conversionRefusal() *refusal {
	var running, pending []string
	for _, nb := range s.reg.List() {
		slug := nb.Manifest.Slug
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
func (s *Server) prepareToExternal(ctx context.Context) (toExternalPrep, *refusal) {
	var p toExternalPrep
	if !s.cfg.S3Enabled() {
		return p, refuse(http.StatusConflict, "storage_not_configured", "object storage is not configured (NOTEROOT_S3_*)")
	}
	if s.noteRemoteEnabled() {
		return p, refuse(http.StatusConflict, "already_external", "the notes already live in the object store")
	}
	if _, busy := s.migrationSnapshot(); busy {
		return p, refuse(http.StatusConflict, "migration_exists", "a migration is already recorded")
	}
	if _, pending, _ := storecfg.ReadPending(s.cfg.DataDir); pending {
		return p, refuse(http.StatusConflict, "change_pending", "a storage change is already queued; cancel it first")
	}
	if r := s.conversionRefusal(); r != nil {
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
	src := s.localSource(p.srcID, nil)
	conflicts, err := src.BlobConflicts(ctx)
	if err != nil {
		return p, storeRefusal503(err)
	}
	if len(conflicts) > 0 {
		return p, unavailable("blob_conflict", "attachments with one name differ between notebooks; they cannot be copied faithfully", conflicts)
	}
	if p.plan, err = storemigrate.BuildPlan(ctx, s.migrationDeps(src, nil), p.srcID); err != nil {
		return p, storeRefusal503(err)
	}
	p.books = s.bookPlans(ctx, p.srcID)
	p.dst = dst
	p.have, _ = id.Load()
	return p, nil
}

// bookPlans is the plan per notebook, so the owner sees where the bytes are.
func (s *Server) bookPlans(ctx context.Context, srcID string) []bookPlan {
	out := []bookPlan{}
	for _, nb := range s.reg.List() {
		slug := nb.Manifest.Slug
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
	if _, ok := decodeToExternal(w, r); !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storageChangeTimeout)
	defer cancel()
	p, f := s.prepareToExternal(ctx)
	if f != nil {
		s.answer(w, r, f)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"objects": p.plan.Objects, "bytes": p.plan.Bytes, "estimateSeconds": p.plan.EstimateSeconds,
		"notebooks": p.books, "reusesStore": p.reuses,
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

	if cur, busy := s.migrationSnapshot(); busy && cur.Kind == storecfg.KindToExternal && cur.State == storecfg.MigrationFailed {
		cur.State, cur.Reason = storecfg.MigrationRunning, ""
		if err := s.launchMigration(cur); err != nil {
			s.answer(w, r, storeRefusal503(err))
			return
		}
		s.log.Info("storage move to the object store resumed", "request_id", requestIDFrom(r.Context()))
		writeJSON(w, http.StatusAccepted, map[string]any{"migrating": true, "resumed": true, "migration": migrationProgress(cur)})
		return
	}
	p, f := s.prepareToExternal(ctx)
	if f != nil {
		s.answer(w, r, f)
		return
	}
	m, err := storemigrate.StartKind(s.migrationDeps(s.localSource(p.srcID, nil), p.dst), storecfg.KindToExternal, nil,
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

// storageModeStatus handles GET /api/v1/storage/mode.
func (s *Server) storageModeStatus(w http.ResponseWriter, r *http.Request) {
	mode, _, err := storecfg.ReadMode(s.cfg.DataDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "the storage mode is unreadable"})
		return
	}
	effective := storecfg.ModeLocal
	if s.noteRemoteEnabled() {
		effective = storecfg.ModeExternal
	}
	out := map[string]any{
		"effective": effective, "mode": mode.Mode, "s3Configured": s.cfg.S3Enabled(),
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
