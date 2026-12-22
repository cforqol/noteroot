// Package diskspace answers one question before a copy to local disks starts
// (#359): is there room for it on every filesystem it will write to? The
// measurement (statfs) is behind a Prober so tests inject it, and platforms
// without it report ErrUnsupported, which Check turns into a skipped check
// the caller logs once.
package diskspace

import (
	"errors"
	"sort"
)

const (
	// MinMarginBytes and MarginPercent are the headroom kept free on top of
	// what a copy needs: the larger of the two applies.
	MinMarginBytes = 256 << 20
	MarginPercent  = 5
)

// ErrUnsupported: this platform cannot tell how much space is free.
var ErrUnsupported = errors.New("diskspace: free space cannot be measured on this platform")

// Usage is what a Prober knows about the filesystem holding a path: the bytes
// an unprivileged writer may still use and an id of the filesystem (the
// device), so two directories on one volume are counted once.
type Usage struct {
	FreeBytes uint64
	Device    uint64
}

// Prober measures the filesystem that holds (or would hold) path.
type Prober func(path string) (Usage, error)

// Need is bytes that will be written under Path.
type Need struct {
	Path  string
	Bytes int64
}

// Result is the verdict. NeedBytes, FreeBytes and RequiredBytes are the
// figures of one filesystem, so they can be read together: the one that falls
// short by most, or, when every one has room, the one with the least headroom.
// Skipped means the platform cannot measure and Enough is true by default
// (NeedBytes is then the total).
type Result struct {
	Enough        bool
	Skipped       bool
	NeedBytes     int64
	FreeBytes     int64
	RequiredBytes int64
}

// Required is what must be free to write need bytes: the need plus the
// larger of 5 % of it and 256 MiB.
func Required(need int64) int64 {
	if need <= 0 {
		return 0
	}
	margin := need / 100 * MarginPercent
	if margin < MinMarginBytes {
		margin = MinMarginBytes
	}
	return need + margin
}

func clamp(u uint64) int64 {
	const max = 1<<63 - 1
	if u > max {
		return max
	}
	return int64(u)
}

// Check compares the needs, summed per filesystem, with the free space of
// each. A need of nothing is always enough and measures nothing.
func Check(probe Prober, needs []Need) (Result, error) {
	var total int64
	for _, n := range needs {
		if n.Bytes > 0 {
			total += n.Bytes
		}
	}
	if total == 0 {
		return Result{Enough: true}, nil
	}
	type fsys struct{ need, free int64 }
	byDev := map[uint64]*fsys{}
	var devs []uint64
	for _, n := range needs {
		if n.Bytes <= 0 {
			continue
		}
		u, err := probe(n.Path)
		if errors.Is(err, ErrUnsupported) {
			return Result{Enough: true, Skipped: true, NeedBytes: total}, nil
		}
		if err != nil {
			return Result{}, err
		}
		f := byDev[u.Device]
		if f == nil {
			f = &fsys{free: clamp(u.FreeBytes)}
			byDev[u.Device] = f
			devs = append(devs, u.Device)
		}
		f.need += n.Bytes
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i] < devs[j] })
	res := Result{Enough: true}
	var worst int64 // the largest shortfall seen
	var tight *fsys // the filesystem with the least headroom
	var tightReq int64
	for _, d := range devs {
		f := byDev[d]
		req := Required(f.need)
		if short := req - f.free; short > 0 && short > worst {
			worst = short
			res.Enough, res.NeedBytes, res.FreeBytes, res.RequiredBytes = false, f.need, f.free, req
		}
		if tight == nil || f.free-req < tight.free-tightReq {
			tight, tightReq = f, req
		}
	}
	if res.Enough {
		// one filesystem's figures, so free and required can be read together
		res.NeedBytes, res.FreeBytes, res.RequiredBytes = tight.need, tight.free, tightReq
	}
	return res, nil
}
