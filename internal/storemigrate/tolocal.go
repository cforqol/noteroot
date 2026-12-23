package storemigrate

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"

	"noteroot/internal/objstore"
)

// ToLocalView is the object store as the source of the move back to disk
// (#359, ADR 0007). It is read only (Put and Delete are ErrUnsupported, so the
// copy cannot change the store) and shows just what moves:
//
//	<id>/<nb>/vault/...   the notes the notebook could hold on disk
//	<id>/<nb>/trash/...   the trash and its records
//	<id>/<nb>/blobs/<sha> the attachments the notebook references (live), read
//	                      through the scoped key with the bare-sha fallback the
//	                      live reader uses
//	.noteroot-store       the marker, so a run can check which store this is
//
// Git bundles, backups, platform snapshots, key fingerprints and meta/ stay
// where they are: they are rebuilt or belong to the store. The listing is a
// sorted snapshot, rebuilt when a listing starts over (empty token), so notes
// that changed in the store meanwhile show up. What the rebuild does not repeat
// is the one HEAD per attachment: a view lives for one run (a new run opens a
// new view), and an attachment is looked up once in it, so the requests grow
// with the attachments, not with the units of the run times the attachments.
type ToLocalView struct {
	raw    objstore.Store
	view   objstore.Store
	id     string
	slugs  func() []string
	live   func(ctx context.Context, slug string) (map[string]bool, error)
	accept func(key string) bool

	mu      sync.Mutex
	built   bool
	snap    []objstore.Info
	skipped int64
	heads   map[string]headResult
	// orphans: objects of the store's attachment space that no notebook
	// references; counted once per view, the listing is not repeated
	orphans     int64
	orphansDone bool
}

// headResult is what one attachment HEAD answered: found with its info, or
// never uploaded.
type headResult struct {
	info  objstore.Info
	found bool
}

// ToLocalSource wraps st (the store with marker id). slugs names the
// notebooks whose attachments are shown, live gives the shas a notebook
// references, and accept, when given, drops the keys no notebook directory
// could hold (the app never shows them either: hydration rejects them).
func ToLocalSource(st objstore.Store, id string, slugs func() []string,
	live func(ctx context.Context, slug string) (map[string]bool, error), accept func(key string) bool) *ToLocalView {
	raw := ReadOnly(st)
	return &ToLocalView{raw: raw, view: NotesOnly(raw, id), id: id, slugs: slugs, live: live, accept: accept}
}

// Skipped is how many objects the move leaves in the store: those no notebook
// directory could hold, attachments a notebook references that were never
// uploaded, and attachments no notebook references (orphans).
func (v *ToLocalView) Skipped() int64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.skipped
}

func (v *ToLocalView) build(ctx context.Context) ([]objstore.Info, int64, error) {
	var out []objstore.Info
	var skipped int64
	keep := func(key string) bool { return v.accept == nil || v.accept(key) }
	err := listAll(ctx, v.view, "", func(it objstore.Info) error {
		if it.Key != objstore.MarkerKey && !keep(it.Key) {
			skipped++
			return nil
		}
		out = append(out, it)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	slugs := append([]string(nil), v.slugs()...)
	sort.Strings(slugs)
	lives := map[string]map[string]bool{}
	for _, slug := range slugs {
		ks, err := objstore.NewKeyspace(v.id, slug)
		if err != nil || v.live == nil {
			continue
		}
		live, err := v.live(ctx, slug)
		if err != nil {
			// the references are what says which attachments move: not knowing
			// them must stop the plan, never shrink it
			return nil, 0, objstore.ErrUnavailable
		}
		lives[slug] = live
		blobs := objstore.NewBlobs(v.raw, ks)
		for sha := range live {
			if !shaRE.MatchString(sha) {
				continue
			}
			if !keep(ks.Blob(sha)) {
				skipped++
				continue
			}
			h, err := v.head(ctx, blobs, ks.Blob(sha), sha)
			if err != nil {
				return nil, 0, err
			}
			if !h.found {
				skipped++ // referenced, never uploaded: nothing to bring back
				continue
			}
			out = append(out, objstore.Info{Key: ks.Blob(sha), Size: h.info.Size, ModTime: h.info.ModTime})
		}
	}
	if !v.orphansDone {
		n, err := v.countOrphans(ctx, lives)
		if err != nil {
			return nil, 0, err
		}
		v.orphans, v.orphansDone = n, true
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, skipped + v.orphans, nil
}

// head is the one HEAD per attachment of the view's life.
func (v *ToLocalView) head(ctx context.Context, blobs *objstore.Blobs, key, sha string) (headResult, error) {
	if h, ok := v.heads[key]; ok {
		return h, nil
	}
	info, err := blobs.Head(ctx, sha)
	if err != nil && !errors.Is(err, objstore.ErrNotFound) {
		return headResult{}, objstore.Typed(err)
	}
	h := headResult{info: info, found: err == nil}
	if v.heads == nil {
		v.heads = map[string]headResult{}
	}
	v.heads[key] = h
	return h, nil
}

// countOrphans counts the attachments of the store that no notebook
// references: the scoped ones of each notebook and the bare-sha ones of the
// legacy space. They stay in the store (they are what a clean-up would reclaim
// there, never a note's attachment).
func (v *ToLocalView) countOrphans(ctx context.Context, lives map[string]map[string]bool) (int64, error) {
	var n int64
	liveAny := map[string]bool{}
	for slug, live := range lives {
		for sha := range live {
			liveAny[sha] = true
		}
		prefix := v.id + "/" + slug + "/blobs/"
		err := listAll(ctx, v.raw, prefix, func(it objstore.Info) error {
			if sha := strings.TrimPrefix(it.Key, prefix); !live[sha] {
				n++
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
	}
	err := listAll(ctx, v.raw, "", func(it objstore.Info) error {
		if shaRE.MatchString(it.Key) && !liveAny[it.Key] {
			n++
		}
		return nil
	})
	return n, err
}

func (v *ToLocalView) snapshot(ctx context.Context, fresh bool) ([]objstore.Info, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if fresh || !v.built {
		snap, skipped, err := v.build(ctx)
		if err != nil {
			return nil, err
		}
		v.snap, v.skipped, v.built = snap, skipped, true
	}
	return v.snap, nil
}

func (v *ToLocalView) List(ctx context.Context, prefix, token string, limit int) (objstore.Page, error) {
	if err := objstore.ValidPrefix(prefix); err != nil {
		return objstore.Page{}, err
	}
	snap, err := v.snapshot(ctx, token == "")
	if err != nil {
		return objstore.Page{}, err
	}
	if limit <= 0 {
		limit = pageSize
	}
	i := sort.Search(len(snap), func(i int) bool { return snap[i].Key > token && snap[i].Key >= prefix })
	var p objstore.Page
	for ; i < len(snap) && strings.HasPrefix(snap[i].Key, prefix); i++ {
		if len(p.Items) == limit {
			p.Next = p.Items[limit-1].Key
			break
		}
		p.Items = append(p.Items, snap[i])
	}
	return p, nil
}

// blobKey recognizes the scoped attachment keys of the view.
func (v *ToLocalView) blobKey(key string) (*objstore.Blobs, string, bool) {
	slug, rest, ok := inBook(v.id, key)
	if !ok {
		return nil, "", false
	}
	sha, ok := strings.CutPrefix(rest, "blobs/")
	if !ok || !shaRE.MatchString(sha) {
		return nil, "", false
	}
	ks, err := objstore.NewKeyspace(v.id, slug)
	if err != nil {
		return nil, "", false
	}
	return objstore.NewBlobs(v.raw, ks), sha, true
}

func (v *ToLocalView) Head(ctx context.Context, key string) (objstore.Info, error) {
	if b, sha, ok := v.blobKey(key); ok {
		info, err := b.Head(ctx, sha)
		info.Key = key
		return info, err
	}
	return v.raw.Head(ctx, key)
}

func (v *ToLocalView) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if b, sha, ok := v.blobKey(key); ok {
		return b.Get(ctx, sha)
	}
	return v.raw.Get(ctx, key)
}

func (v *ToLocalView) Put(context.Context, string, io.Reader, int64) error {
	return objstore.ErrUnsupported
}

func (v *ToLocalView) Delete(context.Context, string) error { return objstore.ErrUnsupported }

// Need is what a move back to disk has to write: the objects of the source
// that are missing locally or differ from the local file in size, in bytes,
// in total and per notebook directory (a free-space check measures each).
// Objects splits into New (no local file yet) and Replaced (a local file of
// another size that the store copy overwrites).
type Need struct {
	Objects  int64
	Bytes    int64
	New      int64
	Replaced int64
	ByDir    map[string]int64
}

// NeedToLocal lists src (the objects of store srcID) and asks the sink, key by
// key, what it holds. A file of the same size counts as present: a copy
// replaces it through a temp file, so it needs room for one file at a time,
// which the safety margin of the free-space check covers.
func NeedToLocal(ctx context.Context, src objstore.Store, srcID string, sink *LocalStore) (Need, error) {
	n := Need{ByDir: map[string]int64{}}
	prefix := srcID + "/"
	err := listAll(ctx, src, prefix, func(it objstore.Info) error {
		key := sink.ID + "/" + strings.TrimPrefix(it.Key, prefix)
		have, err := sink.Head(ctx, key)
		if err == nil && have.Size == it.Size {
			return nil
		}
		dir, derr := sink.DirOf(key)
		if derr != nil {
			return nil // not a file this notebook can hold; the view hides these
		}
		n.Objects++
		if err == nil {
			n.Replaced++
		} else {
			n.New++
		}
		n.Bytes += it.Size
		n.ByDir[dir] += it.Size
		return nil
	})
	return n, err
}
