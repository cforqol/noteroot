package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
)

func probeBody(t *testing.T, srv *Server) map[string]any {
	t.Helper()
	rr := httpDo(t, srv, http.MethodGet, "/api/v1/integrations/status", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status route = %d %s", rr.Code, rr.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestStorageProbe_recordsTheResultAndReportsItWithoutSecrets(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	f.IfNoneMatch = "honor"

	res, ok := srv.runStorageProbe(context.Background())
	if !ok {
		t.Fatal("probe did not run although S3 is configured")
	}
	for _, c := range objstore.AllCapabilities {
		if !res.Has(c) {
			t.Errorf("capability %s failed: %+v", c, res.Caps[c])
		}
	}
	if keys := f.Keys(); len(keys) != 0 {
		t.Fatalf("the probe left objects behind: %v", keys)
	}

	body := probeBody(t, srv)
	probe, _ := body["s3Probe"].(map[string]any)
	if probe == nil {
		t.Fatalf("integration status has no s3Probe: %v", body)
	}
	caps, _ := probe["caps"].(map[string]any)
	if len(caps) != len(objstore.AllCapabilities) {
		t.Fatalf("caps = %v", caps)
	}
	raw := rrBody(t, srv)
	for _, secret := range []string{srv.cfg.S3Endpoint, srv.cfg.S3SecretKey, srv.cfg.S3AccessKey, srv.cfg.S3Bucket} {
		if strings.Contains(raw, secret) || strings.Contains(logs.String(), secret) {
			t.Fatalf("the probe result or its log carries %q", secret)
		}
	}
	if !strings.Contains(logs.String(), "storage capability probe") || strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("want one INFO line when everything passes:\n%s", logs.String())
	}
}

func rrBody(t *testing.T, srv *Server) string {
	t.Helper()
	return httpDo(t, srv, http.MethodGet, "/api/v1/integrations/status", "", nil).Body.String()
}

func TestStorageProbe_aMissingCapabilityIsAWarningAndTurnsTheFeatureOff(t *testing.T) {
	srv, logs := drillServer(t)
	withFakeS3(t, srv) // honours no If-None-Match: no conditional writes

	res, _ := srv.runStorageProbe(context.Background())
	if res.Has(objstore.CapConditionalWrites) {
		t.Fatal("the fake does not honour conditional writes, the probe must see that")
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "conditional-writes=FAIL") {
		t.Fatalf("want a WARN naming the missing capability:\n%s", logs.String())
	}
	err := srv.requireCapability(objstore.CapConditionalWrites, "creating the store marker atomically")
	if !errors.Is(err, objstore.ErrCapability) || !strings.Contains(err.Error(), "creating the store marker atomically") {
		t.Fatalf("require = %v", err)
	}
	if err := srv.requireCapability(objstore.CapPut, "notes"); err != nil {
		t.Fatalf("a passed capability must not be gated: %v", err)
	}
}

func TestStorageProbe_withConditionalWritesTheMarkerIsCreatedConditionally(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	f.IfNoneMatch = "honor"
	srv.cfg.S3Notes = true
	srv.runStorageProbe(context.Background())
	if !srv.capabilityOK(objstore.CapConditionalWrites) {
		t.Fatal("capability not recorded")
	}
	var sawConditional atomic.Bool
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut && r.Header.Get("If-None-Match") == "*" {
			sawConditional.Store(true)
		}
		return 0
	}
	if rr := putNoteReq(t, srv, "a.md", "# a"); rr.Code >= 300 {
		t.Fatalf("write = %d %s", rr.Code, rr.Body)
	}
	if !sawConditional.Load() {
		t.Fatal("the marker was not created with a conditional write although the probe passed")
	}
}

func TestStorageProbe_withoutAPassingProbeNothingIsConditional(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	f.IfNoneMatch = "honor"
	srv.cfg.S3Notes = true // no probe has run
	var sawConditional atomic.Bool
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut && r.Header.Get("If-None-Match") == "*" {
			sawConditional.Store(true)
		}
		return 0
	}
	if rr := putNoteReq(t, srv, "a.md", "# a"); rr.Code >= 300 {
		t.Fatalf("write = %d %s", rr.Code, rr.Body)
	}
	if sawConditional.Load() {
		t.Fatal("a conditional write was used without a passing probe")
	}
}

func TestStorageProbe_notConfiguredProbesNothing(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	if _, ok := srv.runStorageProbe(context.Background()); ok {
		t.Fatal("probed although S3 is not configured")
	}
	srv.startStorageProbe() // must not start anything
	if probeBody(t, srv)["s3Probe"] != nil {
		t.Fatal("a result is shown without a probe")
	}
	rr := httpDo(t, srv, http.MethodPost, "/api/v1/integrations/s3/probe", "", map[string]string{"Origin": "http://example.com", "Content-Type": "application/json"})
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"ok":false`) {
		t.Fatalf("re-probe without S3 = %d %s", rr.Code, rr.Body)
	}
}

func TestStorageProbe_anUnreachableStoreFailsFastAndLeavesNothing(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	f.Close()
	start := time.Now()
	res, ok := srv.runStorageProbe(context.Background())
	if !ok || res.Has(objstore.CapPut) {
		t.Fatalf("an unreachable store must be recorded as failing: ok=%v %+v", ok, res.Caps)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("the probe was not bounded")
	}
	if strings.Contains(logs.String(), f.URL) {
		t.Fatalf("the log names the endpoint:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("a failing probe must warn:\n%s", logs.String())
	}
}

func TestStorageProbe_startDoesNotBlockAndTheRouteReprobes(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	f.IfNoneMatch = "honor"
	done := make(chan struct{})
	go func() { srv.startStorageProbe(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("startStorageProbe blocked")
	}
	srv.encWG.Wait() // the background probe ends
	if !srv.capabilityOK(objstore.CapPut) {
		t.Fatal("the start probe recorded nothing")
	}
	hdr := map[string]string{"Origin": "http://example.com", "Content-Type": "application/json"}
	rr := httpDo(t, srv, http.MethodPost, "/api/v1/integrations/s3/probe", "", hdr)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"ok":true`) || !strings.Contains(rr.Body.String(), "conditional-writes") {
		t.Fatalf("re-probe = %d %s", rr.Code, rr.Body)
	}
}

func TestStorageProbe_aStoreThatCannotBeOpenedIsRecordedAsFailingWithoutItsText(t *testing.T) {
	srv, logs := drillServer(t)
	withFakeS3(t, srv)
	srv.cfg.S3Endpoint = "://bad endpoint"
	res, ok := srv.runStorageProbe(context.Background())
	if !ok || res.Has(objstore.CapPut) || len(res.Caps) != len(objstore.AllCapabilities) {
		t.Fatalf("result = %v %+v", ok, res.Caps)
	}
	if strings.Contains(logs.String(), "bad endpoint") || !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("log = %s", logs.String())
	}
}

func TestRequireCapability_beforeAnyProbeNothingIsSupported(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	err := srv.requireCapability(objstore.CapConditionalWrites, "the atomic marker")
	if !errors.Is(err, objstore.ErrCapability) || !strings.Contains(err.Error(), "not probed") {
		t.Fatalf("err = %v", err)
	}
	if srv.capabilityOK(objstore.CapPut) {
		t.Fatal("a capability counted before the probe ran")
	}
}

func TestStorageProbe_aCancelledProbeNeverReplacesAGoodResult(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	f.IfNoneMatch = "honor"
	srv.runStorageProbe(context.Background())
	if !srv.capabilityOK(objstore.CapConditionalWrites) {
		t.Fatal("setup: no good result")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the client left
	res, ran := srv.runStorageProbe(ctx)
	if !ran || !res.Has(objstore.CapConditionalWrites) {
		t.Fatalf("a cancelled probe must hand back the previous result: ran=%v %+v", ran, res.Caps)
	}
	if !srv.capabilityOK(objstore.CapConditionalWrites) || !srv.capabilityOK(objstore.CapPut) {
		t.Fatal("a cancelled probe erased the recorded capabilities")
	}
}

func TestStorageProbe_theFirstWriteAfterStartSeesTheStartProbe(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	t.Cleanup(f.Close)
	f.IfNoneMatch = "honor"
	var conditional atomic.Bool
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut && r.Header.Get("If-None-Match") == "*" && strings.HasSuffix(r.URL.Path, "/"+objstore.MarkerKey) {
			conditional.Store(true)
		}
		return 0
	}
	cfg := config.Config{
		DataDir: t.TempDir(), ListenAddr: ":0", LogLevel: "info", AuthMode: config.AuthNone,
		S3Endpoint: f.URL, S3Bucket: f.Bucket, S3Region: "us-east-1", S3AccessKey: "AKIDEXAMPLE",
		S3SecretKey: "secret-key-1", S3PathStyle: true, S3Notes: true,
	}
	srv := New(cfg, newTestLogger(), notesFixture(t, map[string]string{"index.md": "# x"}))
	stopBackgroundOnCleanup(t, srv)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	// A write straight after New: the marker must wait for the probe result.
	if rr := putNoteReq(t, srv, "a.md", "# a"); rr.Code >= 300 {
		t.Fatalf("write = %d %s", rr.Code, rr.Body)
	}
	if !conditional.Load() {
		t.Fatal("the marker was created without a conditional write although the start probe passes")
	}
}
