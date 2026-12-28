package diskspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const gib = 1 << 30

func fixed(m map[string]Usage) Prober {
	return func(p string) (Usage, error) {
		if u, ok := m[p]; ok {
			return u, nil
		}
		return Usage{}, errors.New("unknown path")
	}
}

func TestRequired_isTheNeedPlusTheLargerOfFivePercentAndTheMinimum(t *testing.T) {
	cases := []struct{ need, want int64 }{
		{0, 0},
		{-5, 0},
		{1, 1 + MinMarginBytes},
		{100 << 20, 100<<20 + MinMarginBytes}, // 5 % = 5 MiB < 256 MiB
		{10 * gib, 10*gib + 10*gib/100*5},     // 5 % = 512 MiB
	}
	for _, c := range cases {
		if got := Required(c.need); got != c.want {
			t.Errorf("Required(%d) = %d, want %d", c.need, got, c.want)
		}
	}
}

func TestCheck_matrix(t *testing.T) {
	a, b := Usage{FreeBytes: 10 * gib, Device: 1}, Usage{FreeBytes: 1 * gib, Device: 2}
	type tc struct {
		name    string
		needs   []Need
		usage   map[string]Usage
		enough  bool
		need    int64
		free    int64
		skipped bool
	}
	cases := []tc{
		{name: "nothing needed measures nothing", needs: []Need{{"/x", 0}}, enough: true},
		{name: "fits with margin", needs: []Need{{"/a", gib}}, usage: map[string]Usage{"/a": a}, enough: true, need: gib, free: 10 * gib},
		{name: "need alone fits but not the margin", needs: []Need{{"/a", 10*gib - 100<<20}}, usage: map[string]Usage{"/a": a}, enough: false, need: 10*gib - 100<<20, free: 10 * gib},
		{name: "exactly required is enough", needs: []Need{{"/a", gib}}, usage: map[string]Usage{"/a": {FreeBytes: uint64(Required(gib)), Device: 1}}, enough: true, need: gib, free: Required(gib)},
		{name: "one byte short", needs: []Need{{"/a", gib}}, usage: map[string]Usage{"/a": {FreeBytes: uint64(Required(gib) - 1), Device: 1}}, enough: false, need: gib, free: Required(gib) - 1},
		{name: "two directories on one volume are summed", needs: []Need{{"/a", 5 * gib}, {"/a2", 5 * gib}}, usage: map[string]Usage{"/a": a, "/a2": a}, enough: false, need: 10 * gib, free: 10 * gib},
		{name: "two volumes are checked apart", needs: []Need{{"/a", gib}, {"/b", gib}}, usage: map[string]Usage{"/a": a, "/b": b}, enough: false, need: gib, free: gib},
		{name: "the volume with the least headroom is reported when all fit", needs: []Need{{"/a", gib}, {"/b", 100 << 20}}, usage: map[string]Usage{"/a": a, "/b": {FreeBytes: 2 * gib, Device: 2}}, enough: true, need: 100 << 20, free: 2 * gib},
		{name: "unsupported platform skips", needs: []Need{{"/u", gib}}, enough: true, need: gib, skipped: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			probe := fixed(c.usage)
			if c.skipped {
				probe = func(string) (Usage, error) { return Usage{}, ErrUnsupported }
			}
			r, err := Check(probe, c.needs)
			if err != nil {
				t.Fatal(err)
			}
			if r.Enough != c.enough || r.Skipped != c.skipped || r.NeedBytes != c.need || (!c.skipped && r.FreeBytes != c.free) {
				t.Fatalf("%+v", r)
			}
			// the three figures are one filesystem's: what a verdict shows reads true
			if c.enough && !c.skipped && c.need > 0 && (r.FreeBytes < r.RequiredBytes || r.RequiredBytes != Required(r.NeedBytes)) {
				t.Fatalf("free %d, required %d, need %d", r.FreeBytes, r.RequiredBytes, r.NeedBytes)
			}
		})
	}
}

func TestCheck_aFailingProbeIsAnError(t *testing.T) {
	if _, err := Check(fixed(nil), []Need{{"/nowhere", gib}}); err == nil {
		t.Fatal("no error")
	}
}

func TestCheck_hugeFreeSpaceDoesNotOverflow(t *testing.T) {
	r, err := Check(fixed(map[string]Usage{"/a": {FreeBytes: ^uint64(0), Device: 1}}), []Need{{"/a", gib}})
	if err != nil || !r.Enough || r.FreeBytes <= 0 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestProbe_measuresARealDirectoryAndAMissingOneThroughItsParent(t *testing.T) {
	dir := t.TempDir()
	u, err := Probe(dir)
	if errors.Is(err, ErrUnsupported) {
		t.Skip("no statfs here")
	}
	if err != nil || u.FreeBytes == 0 {
		t.Fatalf("%+v %v", u, err)
	}
	m, err := Probe(filepath.Join(dir, "no", "such", "dir"))
	// Free space moves while other processes write: same device, near the same size.
	const drift = 64 << 20
	diff := m.FreeBytes - u.FreeBytes
	if u.FreeBytes > m.FreeBytes {
		diff = u.FreeBytes - m.FreeBytes
	}
	if err != nil || m.Device != u.Device || diff > drift {
		t.Fatalf("missing dir: %+v %v (parent %+v)", m, err, u)
	}
}

func TestProbe_aPathBelowAFileIsAnError(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Probe(filepath.Join(f, "child")); err == nil {
		t.Fatal("no error")
	}
}
