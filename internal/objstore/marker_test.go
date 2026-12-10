package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
)

// opSpy records every call and can run a hook just before a conditional or
// plain put, to stage a competing writer.
type opSpy struct {
	*objstore.Mem
	mu        sync.Mutex
	ops       []string
	beforePut func()
	afterPut  func()
	afterGet  func()
}

func newSpy() *opSpy { return &opSpy{Mem: objstore.NewMem()} }

func (s *opSpy) rec(op, key string) {
	s.mu.Lock()
	s.ops = append(s.ops, op+" "+key)
	s.mu.Unlock()
}

func (s *opSpy) writes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var w []string
	for _, o := range s.ops {
		if strings.HasPrefix(o, "put") || strings.HasPrefix(o, "putifabsent") || strings.HasPrefix(o, "delete") {
			w = append(w, o)
		}
	}
	return w
}

func (s *opSpy) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	s.rec("put", key)
	if s.beforePut != nil {
		s.beforePut()
	}
	err := s.Mem.Put(ctx, key, r, size)
	if s.afterPut != nil {
		s.afterPut()
	}
	return err
}

func (s *opSpy) PutIfAbsent(ctx context.Context, key string, r io.Reader, size int64) error {
	s.rec("putifabsent", key)
	if s.beforePut != nil {
		s.beforePut()
	}
	return s.Mem.PutIfAbsent(ctx, key, r, size)
}

func (s *opSpy) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	s.rec("get", key)
	rc, err := s.Mem.Get(ctx, key)
	if s.afterGet != nil {
		s.afterGet()
	}
	return rc, err
}

func (s *opSpy) Head(ctx context.Context, key string) (objstore.Info, error) {
	s.rec("head", key)
	return s.Mem.Head(ctx, key)
}

func (s *opSpy) Delete(ctx context.Context, key string) error {
	s.rec("delete", key)
	return s.Mem.Delete(ctx, key)
}

// noCond hides PutIfAbsent, like a backend that failed the probe.
type noCond struct{ objstore.Store }

type memID struct {
	id    string
	saves int
}

func (m *memID) Load() (string, error) { return m.id, nil }
func (m *memID) Save(id string) error  { m.id = id; m.saves++; return nil }

var hex32 = regexp.MustCompile(`^[0-9a-f]{32}$`)

func opts() objstore.ResolveOptions {
	return objstore.ResolveOptions{
		Conditional: true,
		Now:         func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) },
	}
}

func putMarker(t *testing.T, st objstore.Store, body string) {
	t.Helper()
	if err := st.Put(context.Background(), objstore.MarkerKey, strings.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
}

func TestResolve_freshStoreWritesMarkerOnceAndRemembersId(t *testing.T) {
	st, id := newSpy(), &memID{}
	m, err := objstore.Resolve(context.Background(), st, id, opts())
	if err != nil {
		t.Fatal(err)
	}
	if !hex32.MatchString(m.StoreID) || id.id != m.StoreID {
		t.Fatalf("store id %q, remembered %q", m.StoreID, id.id)
	}
	if m.FormatVersion != 1 || !m.CreatedAt.Equal(opts().Now()) {
		t.Fatalf("marker = %+v", m)
	}
	if w := st.writes(); len(w) != 1 || w[0] != "putifabsent "+objstore.MarkerKey {
		t.Fatalf("writes = %v, want one conditional put of the marker", w)
	}

	st.ops = nil
	m2, err := objstore.Resolve(context.Background(), st, id, opts())
	if err != nil || m2.StoreID != m.StoreID {
		t.Fatalf("second start: %+v, %v", m2, err)
	}
	if w := st.writes(); len(w) != 0 {
		t.Fatalf("second start wrote %v", w)
	}
	if id.saves != 1 {
		t.Fatalf("local id saved %d times", id.saves)
	}
}

func TestResolve_readOnlyNeverInitializesAStore(t *testing.T) {
	st, id := newSpy(), &memID{}
	o := opts()
	o.ReadOnly = true
	_, err := objstore.Resolve(context.Background(), st, id, o)
	if !errors.Is(err, objstore.ErrMarkerMissing) {
		t.Fatalf("want ErrMarkerMissing, got %v", err)
	}
	if w := st.writes(); len(w) != 0 || id.saves != 0 {
		t.Fatalf("a read only resolve wrote %v, saved %d ids", w, id.saves)
	}
	// an existing, matching store resolves as usual
	if _, err := objstore.Resolve(context.Background(), st, id, opts()); err != nil {
		t.Fatal(err)
	}
	if _, err := objstore.Resolve(context.Background(), st, id, o); err != nil {
		t.Fatalf("read only on an existing store: %v", err)
	}
}

func TestResolve_raceLoserUsesWinnersMarker(t *testing.T) {
	st, id := newSpy(), &memID{}
	winner := `{"store_id":"` + strings.Repeat("ab", 16) + `","format_version":1,"created_at":"2026-12-07T09:00:00Z"}`
	st.beforePut = func() { st.beforePut = nil; putMarker(t, st.Mem, winner) }
	m, err := objstore.Resolve(context.Background(), st, id, opts())
	if err != nil {
		t.Fatal(err)
	}
	if m.StoreID != strings.Repeat("ab", 16) || id.id != m.StoreID {
		t.Fatalf("got %q, remembered %q", m.StoreID, id.id)
	}
	rc, _ := st.Mem.Get(context.Background(), objstore.MarkerKey)
	b, _ := io.ReadAll(rc)
	if string(b) != winner {
		t.Fatalf("winner's marker was overwritten: %s", b)
	}
}

func TestResolve_withoutConditionalWritesHeadsPutsAndReadsBack(t *testing.T) {
	spy, id := newSpy(), &memID{}
	m, err := objstore.Resolve(context.Background(), noCond{spy}, id, opts())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(spy.ops, ";"); got != "get "+objstore.MarkerKey+";head "+objstore.MarkerKey+";put "+objstore.MarkerKey+";get "+objstore.MarkerKey {
		t.Fatalf("ops = %s", got)
	}
	if id.id != m.StoreID {
		t.Fatal("id not remembered")
	}
}

func TestResolve_conditionalOffInOptionsUsesFallbackEvenWhenSupported(t *testing.T) {
	st, id := newSpy(), &memID{}
	o := opts()
	o.Conditional = false
	if _, err := objstore.Resolve(context.Background(), st, id, o); err != nil {
		t.Fatal(err)
	}
	if w := st.writes(); len(w) != 1 || !strings.HasPrefix(w[0], "put ") {
		t.Fatalf("writes = %v, want a plain put", w)
	}
}

func TestResolve_fallbackReadBackFindsOverwriteByOtherWriter(t *testing.T) {
	spy, id := newSpy(), &memID{}
	other := `{"store_id":"` + strings.Repeat("cd", 16) + `","format_version":1,"created_at":"2026-12-07T09:00:00Z"}`
	// another writer lands right after our put and wins the final state
	spy.afterPut = func() { spy.afterPut = nil; putMarker(t, spy.Mem, other) }
	m, err := objstore.Resolve(context.Background(), noCond{spy}, id, opts())
	if err != nil {
		t.Fatal(err)
	}
	if m.StoreID != strings.Repeat("cd", 16) || id.id != m.StoreID {
		t.Fatalf("expected the marker that is actually stored, got %q / %q", m.StoreID, id.id)
	}
}

func TestResolve_matchWritesNothing(t *testing.T) {
	st := newSpy()
	id := &memID{}
	m, _ := objstore.Resolve(context.Background(), st, id, opts())
	st.ops = nil
	got, err := objstore.Resolve(context.Background(), st, &memID{id: m.StoreID}, opts())
	if err != nil || got.StoreID != m.StoreID {
		t.Fatal(got, err)
	}
	if len(st.writes()) != 0 {
		t.Fatalf("writes = %v", st.writes())
	}
}

func TestResolve_refusalsTouchNothing(t *testing.T) {
	other := `{"store_id":"` + strings.Repeat("ef", 16) + `","format_version":1,"created_at":"2026-12-07T09:00:00Z"}`
	cases := []struct {
		name   string
		marker string // "" = none
		local  string
		want   error
	}{
		{"other store", other, strings.Repeat("11", 16), objstore.ErrStoreMismatch},
		{"no local id but a marker", other, "", objstore.ErrStoreMismatch},
		{"marker gone", "", strings.Repeat("11", 16), objstore.ErrMarkerMissing},
		{"not json", "garbage", strings.Repeat("11", 16), objstore.ErrMarkerCorrupt},
		{"empty id", `{"store_id":"","format_version":1}`, strings.Repeat("11", 16), objstore.ErrMarkerCorrupt},
		{"bad id chars", `{"store_id":"../etc","format_version":1}`, strings.Repeat("11", 16), objstore.ErrMarkerCorrupt},
		{"version zero", `{"store_id":"` + strings.Repeat("ef", 16) + `","format_version":0}`, strings.Repeat("ef", 16), objstore.ErrMarkerCorrupt},
		{"newer version", `{"store_id":"` + strings.Repeat("ef", 16) + `","format_version":2}`, strings.Repeat("ef", 16), objstore.ErrMarkerUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, id := newSpy(), &memID{id: tc.local}
			if tc.marker != "" {
				putMarker(t, st.Mem, tc.marker)
			}
			// legacy bare-sha blob: never touched
			_ = st.Mem.Put(context.Background(), strings.Repeat("a", 64), strings.NewReader("x"), 1)
			var buf bytes.Buffer
			restore := logTo(&buf)
			defer restore()

			_, err := objstore.Resolve(context.Background(), st, id, opts())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if w := st.writes(); len(w) != 0 {
				t.Fatalf("a refusal wrote %v", w)
			}
			for _, o := range st.ops {
				if o != "get "+objstore.MarkerKey && o != "head "+objstore.MarkerKey {
					t.Fatalf("a refusal touched %q", o)
				}
			}
			if id.id != tc.local || id.saves != 0 {
				t.Fatalf("local id changed to %q", id.id)
			}
			out := buf.String()
			if !strings.Contains(out, "level=WARN") {
				t.Errorf("refusal not logged at WARN: %s", out)
			}
			for _, leak := range []string{strings.Repeat("ef", 16), "garbage", "etc"} {
				if strings.Contains(out, leak) || strings.Contains(err.Error(), leak) {
					t.Errorf("log or error leaks %q: %s / %v", leak, out, err)
				}
			}
		})
	}
}

func TestResolve_legacyBlobsDoNotCountAsMarkerAndStayUntouched(t *testing.T) {
	st, id := newSpy(), &memID{}
	sha := strings.Repeat("a", 64)
	_ = st.Mem.Put(context.Background(), sha, strings.NewReader("x"), 1)
	if _, err := objstore.Resolve(context.Background(), st, id, opts()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Mem.Head(context.Background(), sha); err != nil {
		t.Fatalf("legacy blob changed: %v", err)
	}
	if w := st.writes(); len(w) != 1 {
		t.Fatalf("writes = %v", w)
	}
}

func TestResolve_storeFailureIsTypedAndCreatesNothing(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	f.Inject = func(*http.Request) int { return http.StatusServiceUnavailable }
	id := &memID{}
	_, err := objstore.Resolve(context.Background(), s, id, opts())
	if !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if id.id != "" || len(f.Keys()) != 0 {
		t.Fatal("state changed on failure")
	}
}

func TestResolve_againstFakeS3WritesOneMarkerObject(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	f.IfNoneMatch = "honor"
	defer f.Close()
	s := newS3(t, f)
	id := &memID{}
	m, err := objstore.Resolve(context.Background(), s, id, opts())
	if err != nil {
		t.Fatal(err)
	}
	if keys := f.Keys(); len(keys) != 1 || keys[0] != objstore.MarkerKey {
		t.Fatalf("keys = %v", keys)
	}
	// a second server with a different local state is refused, store untouched
	_, err = objstore.Resolve(context.Background(), s, &memID{id: strings.Repeat("11", 16)}, opts())
	if !errors.Is(err, objstore.ErrStoreMismatch) {
		t.Fatalf("err = %v", err)
	}
	got, err := objstore.ReadMarker(context.Background(), s)
	if err != nil || got.StoreID != m.StoreID {
		t.Fatalf("marker changed: %+v %v", got, err)
	}
}

func TestResolve_localIdMustLookLikeAnId(t *testing.T) {
	st := newSpy()
	_, err := objstore.Resolve(context.Background(), st, &memID{id: "../x"}, opts())
	if err == nil {
		t.Fatal("garbage local id accepted")
	}
}

func TestFileIdentity(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "store-id")
	fi := objstore.FileIdentity(p)
	if got, err := fi.Load(); got != "" || err != nil {
		t.Fatalf("missing file: %q %v", got, err)
	}
	if err := fi.Save("zz"); err == nil {
		t.Fatal("bad id saved")
	}
	id := strings.Repeat("0a", 16)
	if err := fi.Save(id); err != nil {
		t.Fatal(err)
	}
	if got, err := fi.Load(); got != id || err != nil {
		t.Fatalf("load = %q %v", got, err)
	}
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("stat %v %v", st, err)
	}
	if err := os.WriteFile(p, []byte("not an id\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fi.Load(); err == nil {
		t.Fatal("corrupt local id file accepted")
	}
}

func TestMarkerKey_isFixedAtRoot(t *testing.T) {
	if objstore.MarkerKey != ".noteroot-store" {
		t.Fatal(objstore.MarkerKey)
	}
	if objstore.ValidKey(objstore.MarkerKey) != nil {
		t.Fatal("marker key invalid")
	}
}

func TestResolve_logsMarkerCreationAtInfoWithoutBody(t *testing.T) {
	var buf bytes.Buffer
	defer logTo(&buf)()
	st := newSpy()
	m, _ := objstore.Resolve(context.Background(), st, &memID{}, opts())
	out := buf.String()
	if !strings.Contains(out, "level=INFO") || !strings.Contains(out, "store marker created") {
		t.Fatalf("log = %s", out)
	}
	if strings.Contains(out, m.StoreID) && strings.Contains(out, "created_at") {
		t.Fatalf("marker body logged: %s", out)
	}
}

func logTo(buf *bytes.Buffer) func() {
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return func() { slog.SetDefault(old) }
}

type failID struct{ loadErr, saveErr error }

func (f failID) Load() (string, error) { return "", f.loadErr }
func (f failID) Save(string) error     { return f.saveErr }

// unsupportedCond answers PutIfAbsent like a backend that rejected the header.
type unsupportedCond struct{ *opSpy }

func (unsupportedCond) PutIfAbsent(context.Context, string, io.Reader, int64) error {
	return objstore.ErrUnsupported
}

// failing makes one operation fail with err.
type failing struct {
	*opSpy
	op  string
	err error
}

func (f failing) Head(ctx context.Context, k string) (objstore.Info, error) {
	if f.op == "head" {
		return objstore.Info{}, f.err
	}
	return f.opSpy.Head(ctx, k)
}

func (f failing) Put(ctx context.Context, k string, r io.Reader, n int64) error {
	if f.op == "put" {
		return f.err
	}
	return f.opSpy.Put(ctx, k, r, n)
}

func (f failing) PutIfAbsent(ctx context.Context, k string, r io.Reader, n int64) error {
	if f.op == "putifabsent" {
		return f.err
	}
	return f.opSpy.PutIfAbsent(ctx, k, r, n)
}

type shortRand struct{}

func (shortRand) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestResolve_createFailuresAreTypedAndLeaveNoIdBehind(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		st   func() objstore.Store
		o    func(*objstore.ResolveOptions)
		want error
	}{
		{"conditional put unavailable", func() objstore.Store { return failing{newSpy(), "putifabsent", objstore.ErrUnavailable} }, nil, objstore.ErrUnavailable},
		{"head denied", func() objstore.Store { return failing{newSpy(), "head", objstore.ErrAccessDenied} }, func(o *objstore.ResolveOptions) { o.Conditional = false }, objstore.ErrAccessDenied},
		{"plain put timeout", func() objstore.Store { return failing{newSpy(), "put", objstore.ErrTimeout} }, func(o *objstore.ResolveOptions) { o.Conditional = false }, objstore.ErrTimeout},
		{"no randomness", func() objstore.Store { return newSpy() }, func(o *objstore.ResolveOptions) { o.Rand = shortRand{} }, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := opts()
			if tc.o != nil {
				tc.o(&o)
			}
			id := &memID{}
			_, err := objstore.Resolve(ctx, tc.st(), id, o)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if id.id != "" {
				t.Fatal("id remembered after a failed create")
			}
		})
	}
}

func TestResolve_unsupportedConditionalFallsBackToHeadAndPut(t *testing.T) {
	spy := newSpy()
	id := &memID{}
	if _, err := objstore.Resolve(context.Background(), unsupportedCond{spy}, id, opts()); err != nil || id.id == "" {
		t.Fatalf("%v %q", err, id.id)
	}
	if w := spy.writes(); len(w) != 1 || w[0] != "put "+objstore.MarkerKey {
		t.Fatalf("writes = %v", w)
	}
}

func TestResolve_fallbackNeverOverwritesAMarkerThatAppearedMeanwhile(t *testing.T) {
	spy := newSpy()
	winner := `{"store_id":"` + strings.Repeat("ab", 16) + `","format_version":1}`
	// the marker appears between our first read and our HEAD
	spy.afterGet = func() { spy.afterGet = nil; putMarker(t, spy.Mem, winner) }
	id := &memID{}
	m, err := objstore.Resolve(context.Background(), noCond{spy}, id, opts())
	if err != nil || m.StoreID != strings.Repeat("ab", 16) || id.id != m.StoreID {
		t.Fatalf("%+v %v", m, err)
	}
	if w := spy.writes(); len(w) != 0 { // the staging write bypasses the spy
		t.Fatalf("writes = %v", w)
	}
	rc, _ := spy.Mem.Get(context.Background(), objstore.MarkerKey)
	b, _ := io.ReadAll(rc)
	if string(b) != winner {
		t.Fatalf("marker overwritten: %s", b)
	}
}

func TestResolve_localIdErrorsAreReturned(t *testing.T) {
	boom := errors.New("disk")
	if _, err := objstore.Resolve(context.Background(), newSpy(), failID{loadErr: boom}, opts()); !errors.Is(err, boom) {
		t.Fatalf("load: %v", err)
	}
	st := newSpy()
	if _, err := objstore.Resolve(context.Background(), st, failID{saveErr: boom}, opts()); !errors.Is(err, boom) {
		t.Fatalf("save: %v", err)
	}
}

func TestReadMarker_oversizeAndBackendErrors(t *testing.T) {
	st := newSpy()
	putMarker(t, st.Mem, strings.Repeat(" ", 5000))
	if _, err := objstore.ReadMarker(context.Background(), st); !errors.Is(err, objstore.ErrMarkerCorrupt) {
		t.Fatalf("oversize: %v", err)
	}
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	f.Inject = func(*http.Request) int { return http.StatusForbidden }
	if _, err := objstore.ReadMarker(context.Background(), s); !errors.Is(err, objstore.ErrAccessDenied) {
		t.Fatalf("denied: %v", err)
	}
}

func TestFileIdentity_ioErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := objstore.FileIdentity(dir).Load(); err == nil {
		t.Fatal("a directory read as an id file")
	}
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := objstore.FileIdentity(filepath.Join(blocker, "x", "id")).Save(strings.Repeat("0a", 16)); err == nil {
		t.Fatal("saved under a file")
	}
	// the target path is a directory: rename fails and no temp file stays
	target := filepath.Join(dir, "id")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := objstore.FileIdentity(target).Save(strings.Repeat("0a", 16)); err == nil {
		t.Fatal("renamed over a directory")
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".store-id-") {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
}
