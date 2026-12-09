package objstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrTargetNotEmpty is a move refused because the target prefix already
// holds objects the source does not (another notebook's data).
var ErrTargetNotEmpty = errors.New("objstore: target prefix is not empty")

// Move relocates every object under one prefix to another (a notebook
// rename or archive, #279, #280). The Store interface has no server side
// copy, so each object is read and written. The order keeps the data safe:
// StartMove copies, the caller then does its local step, and Finish removes
// the originals, so a failure at any point leaves the source whole.
type Move struct {
	st       Store
	from, to string
	timeout  time.Duration
	keys     []string // source keys at StartMove, relative to from
}

func validMovePrefix(p string) error {
	if !strings.HasSuffix(p, "/") {
		return ErrBadKey
	}
	return ValidKey(strings.TrimSuffix(p, "/"))
}

// StartMove copies every object under from to the same relative key under
// to (both prefixes end in a slash). It refuses with ErrTargetNotEmpty when
// the target holds an object the source has no counterpart for; objects of
// a killed earlier run (same relative keys) are overwritten. On any failure
// the copies this call wrote are removed and the error returned. timeout
// bounds each store call (<= 0 means DefaultWriteTimeout). With requireEmpty
// any object at the target refuses the move (an archive never overwrites).
func StartMove(ctx context.Context, st Store, from, to string, timeout time.Duration, requireEmpty bool) (*Move, error) {
	if validMovePrefix(from) != nil || validMovePrefix(to) != nil ||
		strings.HasPrefix(from, to) || strings.HasPrefix(to, from) {
		return nil, fmt.Errorf("%w: invalid move prefixes", ErrBadKey)
	}
	if timeout <= 0 {
		timeout = DefaultWriteTimeout
	}
	m := &Move{st: st, from: from, to: to, timeout: timeout}
	src, err := m.list(ctx, from)
	if err != nil {
		return nil, err
	}
	have := make(map[string]bool, len(src))
	for _, it := range src {
		rel := strings.TrimPrefix(it.Key, from)
		have[rel] = true
		m.keys = append(m.keys, rel)
	}
	dst, err := m.list(ctx, to)
	if err != nil {
		return nil, err
	}
	for _, it := range dst {
		if requireEmpty || !have[strings.TrimPrefix(it.Key, to)] {
			return nil, ErrTargetNotEmpty
		}
	}
	for i, it := range src {
		if err := m.copyOne(ctx, it); err != nil {
			// the copies are removed with a fresh context: the caller's may be the reason
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.timeout*2)
			m.keys = m.keys[:i+1]
			_ = m.Abort(cctx)
			cancel()
			return nil, err
		}
	}
	return m, nil
}

func (m *Move) list(ctx context.Context, prefix string) ([]Info, error) {
	var out []Info
	token := ""
	for {
		cctx, cancel := context.WithTimeout(ctx, m.timeout)
		pg, err := m.st.List(cctx, prefix, token, 0)
		cancel()
		if err != nil {
			return nil, err
		}
		out = append(out, pg.Items...)
		if pg.Next == "" {
			return out, nil
		}
		token = pg.Next
	}
}

func (m *Move) copyOne(ctx context.Context, it Info) error {
	cctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	rc, err := m.st.Get(cctx, it.Key)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	return m.st.Put(cctx, m.to+strings.TrimPrefix(it.Key, m.from), rc, it.Size)
}

// Abort removes the copies (the target objects that have a source
// counterpart). The source is never touched.
func (m *Move) Abort(ctx context.Context) error {
	var first error
	for _, rel := range m.keys {
		cctx, cancel := context.WithTimeout(ctx, m.timeout)
		if err := m.st.Delete(cctx, m.to+rel); err != nil && first == nil {
			first = err
		}
		cancel()
	}
	return first
}

// From is the source prefix.
func (m *Move) From() string { return m.from }

// FinishResult counts what Finish could not do. CopyFailed originals are
// kept: they may be the only copy. DeleteFailed originals have a good copy
// and only need removing later.
type FinishResult struct{ CopyFailed, DeleteFailed int }

// Finish completes the move after the caller's local step: an original
// that is missing at the target, or newer than its copy (written while the
// move ran), is copied again; a target object newer than its original is
// kept; then every original whose copy is good is deleted. An original
// whose state at the target cannot be told (a Head error other than not
// found) or whose recopy failed is kept and counted in CopyFailed. Running
// Finish again retries. The error is only for a failed listing.
func (m *Move) Finish(ctx context.Context) (FinishResult, error) {
	var res FinishResult
	src, err := m.list(ctx, m.from)
	if err != nil {
		return res, err
	}
	for _, it := range src {
		dst := m.to + strings.TrimPrefix(it.Key, m.from)
		again, known := m.needsCopy(ctx, it, dst)
		if !known || (again && m.copyOne(ctx, it) != nil) {
			res.CopyFailed++
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, m.timeout)
		derr := m.st.Delete(cctx, it.Key)
		cancel()
		if derr != nil {
			res.DeleteFailed++
		}
	}
	return res, nil
}

// needsCopy reports whether the original must be copied again, and whether
// the state of the target is known at all.
func (m *Move) needsCopy(ctx context.Context, src Info, dst string) (again, known bool) {
	cctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	d, err := m.st.Head(cctx, dst)
	if errors.Is(err, ErrNotFound) {
		return true, true
	}
	if err != nil {
		return false, false
	}
	return src.ModTime.After(d.ModTime), true
}
