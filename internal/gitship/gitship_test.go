package gitship

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/objstore"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary missing:", err)
	}
}

func gitc(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@l", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// repo is a vault with a git repo; commit adds one commit.
type repo struct {
	t   *testing.T
	dir string
	n   int
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	requireGit(t)
	dir := t.TempDir()
	gitc(t, dir, "init", "-q")
	return &repo{t: t, dir: dir}
}

func (r *repo) commit() string {
	r.t.Helper()
	r.n++
	name := fmt.Sprintf("n%d.md", r.n)
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte("body "+name+" in "+r.dir), 0o600); err != nil {
		r.t.Fatal(err)
	}
	gitc(r.t, r.dir, "add", "-A")
	gitc(r.t, r.dir, "commit", "-q", "-m", "noteroot: test write")
	return gitc(r.t, r.dir, "rev-parse", "HEAD")
}

func newOpts(t *testing.T, st objstore.Store, logs *bytes.Buffer) Options {
	t.Helper()
	ks, err := objstore.NewKeyspace("store1", "nb1")
	if err != nil {
		t.Fatal(err)
	}
	var log *slog.Logger
	if logs != nil {
		log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return Options{
		Store:   st,
		Keys:    ks,
		TempDir: t.TempDir(),
		Sleep:   func(context.Context, time.Duration) error { return nil },
		Log:     log,
	}
}

func readManifest(t *testing.T, st objstore.Store, o Options) Manifest {
	t.Helper()
	r, err := st.Get(context.Background(), o.Keys.GitManifest())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	var m Manifest
	if err := json.NewDecoder(r).Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func gitKeys(t *testing.T, st objstore.Store, o Options) []string {
	t.Helper()
	p, err := st.List(context.Background(), o.Keys.GitPrefix(), "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, it := range p.Items {
		keys = append(keys, it.Key)
	}
	return keys
}

// restoreInto restores into a fresh repo and returns its directory.
func restoreInto(t *testing.T, o Options) (string, Result, error) {
	t.Helper()
	dir := t.TempDir()
	res, err := Restore(context.Background(), o, dir)
	return dir, res, err
}

func TestShipFirstBundleIsFullAndRestores(t *testing.T) {
	r := newRepo(t)
	r.commit()
	head := r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)

	res, err := Ship(context.Background(), o, r.dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Noop || res.Head != head || !res.Full {
		t.Fatalf("result = %+v", res)
	}
	m := readManifest(t, mem, o)
	if len(m.Bundles) != 1 || m.Bundles[0].Base != "" || m.Bundles[0].Head != head {
		t.Fatalf("manifest = %+v", m)
	}
	dir, _, err := restoreInto(t, o)
	if err != nil {
		t.Fatal(err)
	}
	if got := gitc(t, dir, "rev-parse", "HEAD"); got != head {
		t.Errorf("restored head %s, want %s", got, head)
	}
	if got := gitc(t, dir, "rev-list", "--count", "HEAD"); got != "2" {
		t.Errorf("restored commits = %s", got)
	}
}

func TestShipIsIncrementalAndRestoreAppliesTheChain(t *testing.T) {
	r := newRepo(t)
	first := r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	r.commit()
	head := r.commit()
	res, err := Ship(context.Background(), o, r.dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Full {
		t.Error("the second bundle should be incremental")
	}
	m := readManifest(t, mem, o)
	if len(m.Bundles) != 2 || m.Bundles[1].Base != first || m.Bundles[1].Seq != 2 {
		t.Fatalf("manifest = %+v", m)
	}
	// The incremental bundle is smaller than a full one: it holds two commits.
	if m.Bundles[1].Size >= 1<<20 {
		t.Errorf("incremental bundle is %d bytes", m.Bundles[1].Size)
	}
	dir, rres, err := restoreInto(t, o)
	if err != nil {
		t.Fatal(err)
	}
	if rres.Bundles != 2 || gitc(t, dir, "rev-parse", "HEAD") != head || gitc(t, dir, "rev-list", "--count", "HEAD") != "3" {
		t.Errorf("restore = %+v", rres)
	}
}

// putCounter counts Put calls per key.
type putCounter struct {
	objstore.Store
	mu   sync.Mutex
	puts []string
}

func (p *putCounter) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	p.mu.Lock()
	p.puts = append(p.puts, key)
	p.mu.Unlock()
	return p.Store.Put(ctx, key, r, size)
}

func TestShipWithNothingNewUploadsNothing(t *testing.T) {
	r := newRepo(t)
	r.commit()
	pc := &putCounter{Store: objstore.NewMem()}
	o := newOpts(t, pc, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	n := len(pc.puts)
	res, err := Ship(context.Background(), o, r.dir, false)
	if err != nil || !res.Noop {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if len(pc.puts) != n {
		t.Errorf("a no-op shipped %d objects", len(pc.puts)-n)
	}
}

func TestShipOfAnEmptyRepoIsReported(t *testing.T) {
	r := newRepo(t)
	o := newOpts(t, objstore.NewMem(), nil)
	if _, err := Ship(context.Background(), o, r.dir, false); !errors.Is(err, ErrNoHistory) {
		t.Fatalf("err = %v, want ErrNoHistory", err)
	}
}

func TestCompactionReplacesTheChainAndKeepsHistory(t *testing.T) {
	r := newRepo(t)
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	o.MaxChain = 3
	var head string
	for i := 0; i < 4; i++ {
		head = r.commit()
		if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
			t.Fatal(err)
		}
	}
	m := readManifest(t, mem, o)
	if len(m.Bundles) != 1 || m.Bundles[0].Base != "" {
		t.Fatalf("manifest = %+v", m.Bundles)
	}
	// Whatever the chain shape, only the manifest's bundles remain.
	want := map[string]bool{o.Keys.GitManifest(): true}
	for _, b := range m.Bundles {
		want[o.Keys.GitBundle(b.Seq, b.Head)] = true
	}
	for _, k := range gitKeys(t, mem, o) {
		if !want[k] {
			t.Errorf("orphan object %s", k)
		}
	}
	dir, _, err := restoreInto(t, o)
	if err != nil {
		t.Fatal(err)
	}
	if gitc(t, dir, "rev-parse", "HEAD") != head || gitc(t, dir, "rev-list", "--count", "HEAD") != "4" {
		t.Error("history lost by the compaction")
	}
}

func TestCompactionEndsWithASingleFullBundle(t *testing.T) {
	r := newRepo(t)
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	o.MaxChain = 2
	for i := 0; i < 3; i++ {
		r.commit()
		if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
			t.Fatal(err)
		}
	}
	m := readManifest(t, mem, o)
	if len(m.Bundles) != 1 || m.Bundles[0].Base != "" {
		t.Fatalf("manifest = %+v", m.Bundles)
	}
	if m.Bundles[0].Seq != 3 {
		t.Errorf("seq = %d, want 3 (sequence never restarts)", m.Bundles[0].Seq)
	}
}

// outage fails Puts of the keys it is told to.
type outage struct {
	objstore.Store
	mu        sync.Mutex
	failBundl int // remaining bundle Puts to fail
	failMan   int // remaining manifest Puts to fail
	manKey    string
}

func (f *outage) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	f.mu.Lock()
	fail := false
	if key == f.manKey && f.failMan > 0 {
		f.failMan--
		fail = true
	} else if key != f.manKey && f.failBundl > 0 {
		f.failBundl--
		fail = true
	}
	f.mu.Unlock()
	if fail {
		return fmt.Errorf("down: %w", objstore.ErrUnavailable)
	}
	return f.Store.Put(ctx, key, r, size)
}

func TestFailedBundleUploadLeavesTheManifestAndResumesLater(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	before := readManifest(t, mem, o)

	head := r.commit()
	var logs bytes.Buffer
	down := &outage{Store: mem, failBundl: 100, manKey: o.Keys.GitManifest()}
	o2 := newOpts(t, down, &logs)
	if _, err := Ship(context.Background(), o2, r.dir, false); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	after := readManifest(t, mem, o)
	if len(after.Bundles) != len(before.Bundles) {
		t.Fatal("a failed upload changed the manifest")
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("retry (WARN) and failure (ERROR) missing: %s", logs.String())
	}
	// The earlier state is still restorable while S3 is down for writes.
	if _, _, err := restoreInto(t, o); err != nil {
		t.Fatal(err)
	}
	// Recovery: the next ship carries everything.
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	dir, _, err := restoreInto(t, o)
	if err != nil {
		t.Fatal(err)
	}
	if gitc(t, dir, "rev-parse", "HEAD") != head {
		t.Error("shipping did not resume")
	}
}

func TestBundleRetriedThenSucceeds(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	flaky := &outage{Store: mem, failBundl: 2, manKey: newOpts(t, mem, nil).Keys.GitManifest()}
	o := newOpts(t, flaky, nil)
	res, err := Ship(context.Background(), o, r.dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Retries != 2 {
		t.Errorf("retries = %d, want 2", res.Retries)
	}
}

func TestManifestFailureLeavesAnOrphanThatIsCleanedNextTime(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	r.commit()
	down := &outage{Store: mem, failMan: 100, manKey: o.Keys.GitManifest()}
	o2 := newOpts(t, down, nil)
	if _, err := Ship(context.Background(), o2, r.dir, false); err == nil {
		t.Fatal("expected a failure")
	}
	m := readManifest(t, mem, o)
	if len(m.Bundles) != 1 {
		t.Fatal("manifest moved without its write succeeding")
	}
	if n := len(gitKeys(t, mem, o)); n != 3 { // manifest, bundle, orphan
		t.Fatalf("objects = %d, want 3", n)
	}
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	m = readManifest(t, mem, o)
	if len(m.Bundles) != 2 || len(gitKeys(t, mem, o)) != 3 {
		t.Errorf("manifest %+v, objects %v", m.Bundles, gitKeys(t, mem, o))
	}
}

// corruptOnce returns damaged bytes for the first Get of a bundle.
type corruptOnce struct {
	objstore.Store
	mu   sync.Mutex
	done bool
}

func (c *corruptOnce) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	r, err := c.Store.Get(ctx, key)
	if err != nil || !strings.HasSuffix(key, ".bundle") {
		return r, err
	}
	c.mu.Lock()
	first := !c.done
	c.done = true
	c.mu.Unlock()
	if !first {
		return r, nil
	}
	b, _ := io.ReadAll(r)
	_ = r.Close()
	b[len(b)/2] ^= 0xff
	return io.NopCloser(bytes.NewReader(b)), nil
}

func TestUploadThatReadsBackWrongIsRetried(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, &corruptOnce{Store: mem}, nil)
	res, err := Ship(context.Background(), o, r.dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Retries != 1 {
		t.Errorf("retries = %d, want 1", res.Retries)
	}
}

func TestDivergedHistoryIsRefusedUnlessRebased(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	old := readManifest(t, mem, o)

	// A history that does not contain the shipped head (a rebuilt repo).
	other := newRepo(t)
	other.commit()
	head := other.commit()
	if _, err := Ship(context.Background(), o, other.dir, false); !errors.Is(err, ErrDiverged) {
		t.Fatalf("err = %v, want ErrDiverged", err)
	}
	if got := readManifest(t, mem, o); len(got.Bundles) != 1 || got.Bundles[0].Head != old.Bundles[0].Head {
		t.Fatal("a refused ship changed the store")
	}

	res, err := Ship(context.Background(), o, other.dir, true)
	if err != nil || !res.Full {
		t.Fatalf("rebase: %+v %v", res, err)
	}
	m := readManifest(t, mem, o)
	if len(m.Bundles) != 1 || m.Bundles[0].Head != head {
		t.Fatalf("manifest = %+v", m.Bundles)
	}
	for _, k := range gitKeys(t, mem, o) {
		if strings.Contains(k, old.Bundles[0].Head) {
			t.Errorf("the old history is still in the store: %s", k)
		}
	}
}

func TestACorruptManifestIsNeverOverwritten(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	junk := []byte("{not json")
	if err := mem.Put(context.Background(), o.Keys.GitManifest(), bytes.NewReader(junk), int64(len(junk))); err != nil {
		t.Fatal(err)
	}
	if _, err := Ship(context.Background(), o, r.dir, false); !errors.Is(err, ErrManifest) {
		t.Fatalf("err = %v, want ErrManifest", err)
	}
	rc, _ := mem.Get(context.Background(), o.Keys.GitManifest())
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(b, junk) {
		t.Error("the manifest was overwritten")
	}
}

func putManifest(t *testing.T, st objstore.Store, o Options, m Manifest) {
	t.Helper()
	b, _ := json.Marshal(m)
	if err := st.Put(context.Background(), o.Keys.GitManifest(), bytes.NewReader(b), int64(len(b))); err != nil {
		t.Fatal(err)
	}
}

func TestManifestValidation(t *testing.T) {
	good := strings.Repeat("a", 40)
	other := strings.Repeat("b", 40)
	sum := strings.Repeat("c", 64)
	cases := map[string]Manifest{
		"version":      {Version: 9, Branch: "main", Bundles: []Entry{{Seq: 1, Head: good, SHA256: sum}}},
		"branch":       {Version: 1, Branch: "a b", Bundles: []Entry{{Seq: 1, Head: good, SHA256: sum}}},
		"empty":        {Version: 1, Branch: "main"},
		"head":         {Version: 1, Branch: "main", Bundles: []Entry{{Seq: 1, Head: "../x", SHA256: sum}}},
		"sum":          {Version: 1, Branch: "main", Bundles: []Entry{{Seq: 1, Head: good, SHA256: "zz"}}},
		"first":        {Version: 1, Branch: "main", Bundles: []Entry{{Seq: 1, Head: good, Base: other, SHA256: sum}}},
		"link":         {Version: 1, Branch: "main", Bundles: []Entry{{Seq: 1, Head: good, SHA256: sum}, {Seq: 2, Head: other, Base: other, SHA256: sum}}},
		"seq":          {Version: 1, Branch: "main", Bundles: []Entry{{Seq: 2, Head: good, SHA256: sum}, {Seq: 2, Head: other, Base: good, SHA256: sum}}},
		"negative":     {Version: 1, Branch: "main", Bundles: []Entry{{Seq: 1, Head: good, SHA256: sum, Size: -1}}},
		"huge":         {Version: 1, Branch: "main", Bundles: []Entry{{Seq: 1, Head: good, SHA256: sum, Size: bundleLimit + 1}}},
		"seq zero":     {Version: 1, Branch: "main", Bundles: []Entry{{Seq: 0, Head: good, SHA256: sum}}},
		"branch dots":  {Version: 1, Branch: "a..b", Bundles: []Entry{{Seq: 1, Head: good, SHA256: sum}}},
		"branch dash":  {Version: 1, Branch: "-x", Bundles: []Entry{{Seq: 1, Head: good, SHA256: sum}}},
		"branch empty": {Version: 1, Branch: "", Bundles: []Entry{{Seq: 1, Head: good, SHA256: sum}}},
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			if err := m.validate(); !errors.Is(err, ErrManifest) {
				t.Errorf("validate = %v, want ErrManifest", err)
			}
		})
	}
	ok := Manifest{Version: 1, Branch: "feature/x", Bundles: []Entry{{Seq: 1, Head: good, SHA256: sum}, {Seq: 2, Head: other, Base: good, SHA256: sum}}}
	if err := ok.validate(); err != nil {
		t.Errorf("a valid manifest was rejected: %v", err)
	}
}

func TestRestoreRefusesToReplaceLocalHistory(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	local := newRepo(t)
	mine := local.commit()
	if _, err := Restore(context.Background(), o, local.dir); !errors.Is(err, ErrLocalExists) {
		t.Fatalf("err = %v, want ErrLocalExists", err)
	}
	if gitc(t, local.dir, "rev-parse", "HEAD") != mine {
		t.Error("local history changed")
	}
}

func TestRestoreWithoutManifest(t *testing.T) {
	requireGit(t)
	o := newOpts(t, objstore.NewMem(), nil)
	if _, _, err := restoreInto(t, o); !errors.Is(err, ErrNoManifest) {
		t.Fatalf("err = %v, want ErrNoManifest", err)
	}
}

func TestRestoreRejectsATamperedBundleAndLeavesNoHistory(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	m := readManifest(t, mem, o)
	key := o.Keys.GitBundle(m.Bundles[0].Seq, m.Bundles[0].Head)
	bad := []byte("not a bundle at all")
	if err := mem.Put(context.Background(), key, bytes.NewReader(bad), int64(len(bad))); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := Restore(context.Background(), o, dir); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err = %v, want ErrCorrupt", err)
	}
	if exec.Command("git", "-C", dir, "rev-parse", "--verify", "-q", "HEAD").Run() == nil {
		t.Error("a failed restore left a HEAD")
	}
}

func TestRestoreMissingBundleIsCorrupt(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	m := readManifest(t, mem, o)
	if err := mem.Delete(context.Background(), o.Keys.GitBundle(m.Bundles[0].Seq, m.Bundles[0].Head)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := restoreInto(t, o); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err = %v, want ErrCorrupt", err)
	}
}

func TestRestoreStoreOutageIsNotCorruption(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	o.Store = &getDown{Store: mem}
	if _, _, err := restoreInto(t, o); !errors.Is(err, objstore.ErrUnavailable) || errors.Is(err, ErrCorrupt) {
		t.Fatalf("err = %v, want a plain ErrUnavailable", err)
	}
}

type getDown struct{ objstore.Store }

func (g *getDown) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, fmt.Errorf("down: %w", objstore.ErrUnavailable)
}

func TestShipWhenTheManifestCannotBeReadFails(t *testing.T) {
	r := newRepo(t)
	r.commit()
	o := newOpts(t, &getDown{Store: objstore.NewMem()}, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestLogsCarryReasonCodesNotContent(t *testing.T) {
	r := newRepo(t)
	r.commit()
	var logs bytes.Buffer
	mem := objstore.NewMem()
	o := newOpts(t, mem, &logs)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "git history shipped") {
		t.Errorf("no completion event: %s", logs.String())
	}
	if _, _, err := restoreInto(t, o); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "git history restored") {
		t.Errorf("no restore event: %s", logs.String())
	}
	for _, leak := range []string{"noteroot: test write", "n1.md", "body n1"} {
		if strings.Contains(logs.String(), leak) {
			t.Errorf("log leaks %q: %s", leak, logs.String())
		}
	}
	down := newOpts(t, &getDown{Store: mem}, &logs)
	_, _ = Ship(context.Background(), down, r.dir, false)
	if !strings.Contains(logs.String(), "reason=unavailable") {
		t.Errorf("no reason code: %s", logs.String())
	}
}

func TestShipStopsWhenTheContextEndsDuringBackoff(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	down := &outage{Store: mem, failBundl: 100, manKey: newOpts(t, mem, nil).Keys.GitManifest()}
	o := newOpts(t, down, nil)
	ctx, cancel := context.WithCancel(context.Background())
	o.Sleep = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	if _, err := Ship(ctx, o, r.dir, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestCleanStaleRemovesTemporaryDirs(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{".gitship-1", ".gitrestore-2"} {
		if err := os.MkdirAll(filepath.Join(dir, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	keep := filepath.Join(dir, "vault")
	_ = os.MkdirAll(keep, 0o700)
	if n := CleanStale(dir); n != 2 {
		t.Fatalf("removed %d, want 2", n)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("an unrelated directory was removed")
	}
}

func TestReasonCodes(t *testing.T) {
	for err, want := range map[error]string{
		ErrNoHistory:                   "no_history",
		ErrDiverged:                    "diverged",
		ErrManifest:                    "bad_manifest",
		ErrNoManifest:                  "no_manifest",
		ErrLocalExists:                 "local_exists",
		ErrCorrupt:                     "corrupt",
		errVerify:                      "verify_failed",
		objstore.ErrAccessDenied:       "access_denied",
		objstore.ErrTimeout:            "timeout",
		context.DeadlineExceeded:       "timeout",
		context.Canceled:               "canceled",
		objstore.ErrUnavailable:        "unavailable",
		errors.New("anything else"):    "error",
		fmt.Errorf("w: %w", errVerify): "verify_failed",
	} {
		if got := Reason(err); got != want {
			t.Errorf("Reason(%v) = %q, want %q", err, got, want)
		}
	}
}

func TestSleepCtxWaitsAndHonoursCancel(t *testing.T) {
	if err := sleepCtx(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestOversizedOrUnknownManifestIsRefused(t *testing.T) {
	requireGit(t)
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	for name, body := range map[string][]byte{
		"large":   bytes.Repeat([]byte(" "), manifestLimit+10),
		"unknown": []byte(`{"version":1,"branch":"main","bundles":[],"extra":1}`),
	} {
		if err := mem.Put(context.Background(), o.Keys.GitManifest(), bytes.NewReader(body), int64(len(body))); err != nil {
			t.Fatal(err)
		}
		if _, _, err := o.withDefaults().readManifest(context.Background()); !errors.Is(err, ErrManifest) {
			t.Errorf("%s: err = %v, want ErrManifest", name, err)
		}
	}
}

func TestRebaseReplacesAnUnusableManifest(t *testing.T) {
	r := newRepo(t)
	head := r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	junk := []byte("garbage")
	if err := mem.Put(context.Background(), o.Keys.GitManifest(), bytes.NewReader(junk), int64(len(junk))); err != nil {
		t.Fatal(err)
	}
	if _, err := Ship(context.Background(), o, r.dir, true); err != nil {
		t.Fatal(err)
	}
	if m := readManifest(t, mem, o); m.Bundles[0].Head != head {
		t.Errorf("manifest = %+v", m)
	}
}

func TestManifestWriteIsRetried(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	flaky := &outage{Store: mem, failMan: 2, manKey: newOpts(t, mem, nil).Keys.GitManifest()}
	o := newOpts(t, flaky, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	if len(readManifest(t, mem, o).Bundles) != 1 {
		t.Error("manifest missing after retries")
	}
	// A cancelled context ends the manifest retries too.
	r.commit()
	flaky.failMan = 100
	ctx, cancel := context.WithCancel(context.Background())
	o.Sleep = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	if _, err := Ship(ctx, o, r.dir, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestRestoreIntoARepoWithoutCommits(t *testing.T) {
	r := newRepo(t)
	head := r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	empty := newRepo(t) // initialised, no commit: what a booting server has
	if _, err := Restore(context.Background(), o, empty.dir); err != nil {
		t.Fatal(err)
	}
	if gitc(t, empty.dir, "rev-parse", "HEAD") != head {
		t.Error("head not restored")
	}
}

type listDown struct{ objstore.Store }

func (l *listDown) List(context.Context, string, string, int) (objstore.Page, error) {
	return objstore.Page{}, fmt.Errorf("down: %w", objstore.ErrUnavailable)
}

type deleteDown struct{ objstore.Store }

func (d *deleteDown) Delete(context.Context, string) error {
	return fmt.Errorf("down: %w", objstore.ErrUnavailable)
}

func TestCleanupFailureDoesNotFailTheShip(t *testing.T) {
	for name, wrap := range map[string]func(objstore.Store) objstore.Store{
		"list":   func(s objstore.Store) objstore.Store { return &listDown{s} },
		"delete": func(s objstore.Store) objstore.Store { return &deleteDown{s} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			r.commit()
			mem := objstore.NewMem()
			var logs bytes.Buffer
			o := newOpts(t, wrap(mem), &logs)
			o.MaxChain = 1
			if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
				t.Fatal(err)
			}
			r.commit()
			res, err := Ship(context.Background(), o, r.dir, false) // compacts: seq 1 becomes an orphan
			if err != nil {
				t.Fatal(err)
			}
			if res.PruneErr == nil || !strings.Contains(logs.String(), "cleanup incomplete") {
				t.Errorf("prune error not reported: %+v", res)
			}
			if _, _, err := restoreInto(t, newOpts(t, mem, nil)); err != nil {
				t.Errorf("history unusable after a failed cleanup: %v", err)
			}
		})
	}
}

// shortBody serves a bundle that ends early or runs long.
type shortBody struct {
	objstore.Store
	mode string
}

func (s *shortBody) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	r, err := s.Store.Get(ctx, key)
	if err != nil || !strings.HasSuffix(key, ".bundle") {
		return r, err
	}
	b, _ := io.ReadAll(r)
	_ = r.Close()
	if s.mode == "short" {
		b = b[:len(b)-5]
	} else {
		b = append(b, "trailing"...)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func TestRestoreRejectsABundleOfTheWrongSize(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"short", "long"} {
		o.Store = &shortBody{Store: mem, mode: mode}
		if _, _, err := restoreInto(t, o); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: err = %v, want ErrCorrupt", mode, err)
		}
	}
}

func TestRestoreFailsWhenTheHeadDoesNotMatchTheManifest(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	m := readManifest(t, mem, o)
	genuine := o.Keys.GitBundle(1, m.Bundles[0].Head)
	m.Bundles[0].Head = strings.Repeat("1", 40)
	// Serve the genuine bundle under the forged head's key.
	rc, _ := mem.Get(context.Background(), genuine)
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if err := mem.Put(context.Background(), o.Keys.GitBundle(1, m.Bundles[0].Head), bytes.NewReader(b), int64(len(b))); err != nil {
		t.Fatal(err)
	}
	putManifest(t, mem, o, m)
	if _, _, err := restoreInto(t, o); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err = %v, want ErrCorrupt", err)
	}
}

func TestShipAndRestoreFailWithoutATempDir(t *testing.T) {
	r := newRepo(t)
	r.commit()
	mem := objstore.NewMem()
	o := newOpts(t, mem, nil)
	if _, err := Ship(context.Background(), o, r.dir, false); err != nil {
		t.Fatal(err)
	}
	o.TempDir = filepath.Join(t.TempDir(), "missing")
	r.commit()
	if _, err := Ship(context.Background(), o, r.dir, false); err == nil {
		t.Fatal("ship: expected an error")
	}
	if _, err := Restore(context.Background(), o, t.TempDir()); err == nil {
		t.Fatal("restore: expected an error")
	}
}

func TestShipOfADirectoryThatIsNoRepositoryFails(t *testing.T) {
	requireGit(t)
	o := newOpts(t, objstore.NewMem(), nil)
	if _, err := Ship(context.Background(), o, t.TempDir(), false); err == nil || errors.Is(err, ErrNoHistory) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
}
