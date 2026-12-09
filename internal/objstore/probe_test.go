package objstore_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
)

func probeS3(t *testing.T, mode string, inject func(*http.Request) int) (objstore.Result, *objstoretest.FakeS3) {
	t.Helper()
	f := objstoretest.NewFakeS3("bkt")
	t.Cleanup(f.Close)
	f.IfNoneMatch = mode
	f.Inject = inject
	return objstore.Probe(context.Background(), newS3(t, f), objstore.ProbeOptions{Addressing: "path"}), f
}

func TestProbeFullyCapableBackend(t *testing.T) {
	res, f := probeS3(t, "honor", nil)
	for _, c := range objstore.AllCapabilities {
		if !res.Has(c) {
			t.Errorf("%s: want ok, got %+v", c, res.Caps[c])
		}
	}
	if res.Addressing != "path" || res.ProbedAt.IsZero() {
		t.Fatalf("addressing/time not recorded: %+v", res)
	}
	if k := f.Keys(); len(k) != 0 {
		t.Fatalf("probe left objects behind: %v", k)
	}
}

func TestProbeBackendThatIgnoresConditionalWrites(t *testing.T) {
	res, f := probeS3(t, "", nil)
	if !res.Has(objstore.CapPut) || !res.Has(objstore.CapListV2) {
		t.Fatalf("basics should pass: %+v", res.Caps)
	}
	if res.Has(objstore.CapConditionalWrites) {
		t.Fatal("a backend that overwrites on If-None-Match must not pass")
	}
	if len(f.Keys()) != 0 {
		t.Fatalf("left behind: %v", f.Keys())
	}
}

func TestProbeBackendThatRejectsConditionalWrites(t *testing.T) {
	res, _ := probeS3(t, "501", nil)
	if res.Has(objstore.CapConditionalWrites) || !res.Has(objstore.CapDelete) {
		t.Fatalf("caps: %+v", res.Caps)
	}
}

func TestProbeStoreWithoutConditionalSupport(t *testing.T) {
	fs, err := objstore.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res := objstore.Probe(context.Background(), fs, objstore.ProbeOptions{})
	if res.Has(objstore.CapConditionalWrites) || !res.Has(objstore.CapPut) {
		t.Fatalf("caps: %+v", res.Caps)
	}
	if !strings.Contains(res.Caps[objstore.CapConditionalWrites].Reason, "not implemented") {
		t.Fatalf("reason: %q", res.Caps[objstore.CapConditionalWrites].Reason)
	}
}

func TestProbeListFailureOnlyFailsList(t *testing.T) {
	res, f := probeS3(t, "honor", func(r *http.Request) int {
		if r.URL.Query().Get("list-type") != "" {
			return http.StatusForbidden
		}
		return 0
	})
	if res.Has(objstore.CapListV2) || !res.Has(objstore.CapPut) || !res.Has(objstore.CapDelete) {
		t.Fatalf("caps: %+v", res.Caps)
	}
	if len(f.Keys()) != 0 {
		t.Fatalf("left behind: %v", f.Keys())
	}
}

func TestProbeDeniedPutFailsEverythingThatNeedsIt(t *testing.T) {
	res, _ := probeS3(t, "honor", func(r *http.Request) int {
		if r.Method == http.MethodPut {
			return http.StatusForbidden
		}
		return 0
	})
	for _, c := range []objstore.Capability{objstore.CapPut, objstore.CapGet, objstore.CapHead, objstore.CapConditionalWrites} {
		if res.Has(c) {
			t.Errorf("%s should fail without a working PUT", c)
		}
	}
	if !strings.Contains(res.Caps[objstore.CapPut].Reason, "access denied") {
		t.Fatalf("reason: %q", res.Caps[objstore.CapPut].Reason)
	}
}

func TestProbeResultNeverCarriesCredentialsOrURLs(t *testing.T) {
	res, f := probeS3(t, "honor", func(*http.Request) int { return http.StatusServiceUnavailable })
	b, _ := json.Marshal(res)
	for _, bad := range []string{"secret-do-not-leak", "AKIDEXAMPLE", "X-Amz", "http://", f.URL} {
		if strings.Contains(string(b), bad) || strings.Contains(res.String(), bad) {
			t.Fatalf("result leaks %q: %s", bad, b)
		}
	}
}

func TestProbeCleansUpEvenWhenTheContextIsCancelledMidway(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	f.IfNoneMatch = "honor"
	ctx, cancel := context.WithCancel(context.Background())
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodHead {
			cancel()
		}
		return 0
	}
	objstore.Probe(ctx, newS3(t, f), objstore.ProbeOptions{})
	if k := f.Keys(); len(k) != 0 {
		t.Fatalf("left behind after cancel: %v", k)
	}
}

func TestProbeLogsItsOutcomeWithoutSecrets(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	probeS3(t, "", nil)
	out := buf.String()
	for _, want := range []string{"objstore probe finished", "level=INFO", "capability missing", "level=WARN", "conditional-writes", "capability ok", "level=DEBUG"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"secret-do-not-leak", "AKIDEXAMPLE", "X-Amz", "http://"} {
		if strings.Contains(out, bad) {
			t.Errorf("log leaks %q", bad)
		}
	}
}

func TestRequireNamesTheFeatureAndCapability(t *testing.T) {
	res, _ := probeS3(t, "", nil)
	err := res.Require(objstore.CapConditionalWrites, "multi-instance locking")
	if !errors.Is(err, objstore.ErrCapability) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "multi-instance locking") || !strings.Contains(err.Error(), string(objstore.CapConditionalWrites)) {
		t.Fatalf("message not clear: %v", err)
	}
	if err := res.Require(objstore.CapPut, "anything"); err != nil {
		t.Fatalf("supported capability refused: %v", err)
	}
}

func TestProbeIsSafeToRunTwiceAndConcurrently(t *testing.T) {
	m := objstore.NewMem()
	done := make(chan objstore.Result, 4)
	for i := 0; i < 4; i++ {
		go func() { done <- objstore.Probe(context.Background(), m, objstore.ProbeOptions{}) }()
	}
	for i := 0; i < 4; i++ {
		if r := <-done; !r.Has(objstore.CapConditionalWrites) {
			t.Fatalf("caps: %+v", r.Caps)
		}
	}
	pg, _ := m.List(context.Background(), "", "", 0)
	if len(pg.Items) != 0 {
		t.Fatalf("left behind: %v", pg.Items)
	}
}

func TestS3PutIfAbsent(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	f.IfNoneMatch = "honor"
	s := newS3(t, f)
	ctx := context.Background()
	if err := s.PutIfAbsent(ctx, "a/b", strings.NewReader("one"), 3); err != nil {
		t.Fatal(err)
	}
	if err := s.PutIfAbsent(ctx, "a/b", strings.NewReader("two"), 3); !errors.Is(err, objstore.ErrExists) {
		t.Fatalf("second put: %v", err)
	}
	f.IfNoneMatch = "501"
	if err := s.PutIfAbsent(ctx, "a/c", strings.NewReader("x"), 1); !errors.Is(err, objstore.ErrUnsupported) {
		t.Fatalf("501: %v", err)
	}
}

func TestMemPutIfAbsent(t *testing.T) {
	m := objstore.NewMem()
	ctx := context.Background()
	if err := m.PutIfAbsent(ctx, "k", strings.NewReader("a"), 1); err != nil {
		t.Fatal(err)
	}
	if err := m.PutIfAbsent(ctx, "k", strings.NewReader("b"), 1); !errors.Is(err, objstore.ErrExists) {
		t.Fatalf("second: %v", err)
	}
	if err := m.PutIfAbsent(ctx, "", strings.NewReader("b"), 1); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("bad key: %v", err)
	}
	if err := m.PutIfAbsent(ctx, "z", strings.NewReader("b"), 5); err == nil {
		t.Fatal("short body accepted")
	}
}

func TestProbeReasonsAreClassified(t *testing.T) {
	cases := map[int]string{
		http.StatusForbidden:          "access denied",
		http.StatusServiceUnavailable: "unavailable",
		http.StatusBadRequest:         "unexpected response",
	}
	for status, want := range cases {
		res, _ := probeS3(t, "honor", func(r *http.Request) int {
			if r.Method == http.MethodPut {
				return status
			}
			return 0
		})
		if got := res.Caps[objstore.CapPut].Reason; got != want {
			t.Errorf("status %d: reason %q, want %q", status, got, want)
		}
	}
}

type noDelete struct{ objstore.Store }

func (noDelete) Delete(context.Context, string) error { return objstore.ErrAccessDenied }

func TestProbe_leftoverObjectsAreReported(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)

	res := objstore.Probe(context.Background(), noDelete{objstore.NewMem()}, objstore.ProbeOptions{})
	if res.Has(objstore.CapDelete) {
		t.Fatal("delete must be reported missing")
	}
	if !strings.Contains(buf.String(), "test objects could not be removed") || !strings.Contains(buf.String(), "prefix=probe") {
		t.Fatalf("no warning about leftovers:\n%s", buf.String())
	}
}
