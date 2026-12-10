package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/config"
)

// New hands its logger to the vault package, so a failure the vault
// swallows (here: a trash sidecar that is not JSON) reaches the server
// log and the recent-errors ring.
func TestNew_vaultFailuresReachTheServerLog(t *testing.T) {
	reg := notesFixture(t, map[string]string{"a.md": "a"})
	srv := newTestServer(t, config.AuthNone, reg)
	nb, _ := reg.Get("work")
	if err := os.MkdirAll(nb.Layout.Trash(), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"gone.md": "x", "gone.md.json": "{not json"} {
		if err := os.WriteFile(filepath.Join(nb.Layout.Trash(), name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if rec := get(t, srv, "/n/work/trash", nil); rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	for _, e := range srv.recentLogs.Snapshot() {
		if e.Message == "trash: unreadable sidecar" && e.Attrs["name"] == "gone.md" {
			return
		}
	}
	t.Errorf("no report in the server log: %+v", srv.recentLogs.Snapshot())
}

// New also hands its logger to the packages that trace at Debug, so
// NOTEROOT_LOG_LEVEL=debug shows what a request did below the handler:
// the index pass, the git commands, the S3 round trips.
func TestNew_debugTracesReachTheServerLog(t *testing.T) {
	f := newS3Fake(t)
	l, buf := captureLogger()
	cfg := config.Config{
		DataDir: t.TempDir(), ListenAddr: ":0", LogLevel: "debug", AuthMode: config.AuthNone,
		S3Endpoint: f.srv.URL, S3Bucket: "testbucket", S3Region: "us-east-1",
		S3AccessKey: "AKIDEXAMPLE", S3SecretKey: "SECRETKEY", S3PathStyle: true,
	}
	srv := stopBackgroundOnCleanup(t, New(cfg, l, notesFixture(t, map[string]string{"a.md": "about gardening"})))

	if rec := get(t, srv, "/n/work/search?q=gardening", nil); rec.Code != http.StatusOK {
		t.Fatalf("search = %d: %s", rec.Code, rec.Body)
	}
	get(t, srv, "/n/work/note/history?path=a.md", nil)
	if rec := postResource(t, srv, "work", "x.txt", "text/plain", []byte("to the bucket")); rec.Code >= 300 {
		t.Fatalf("upload = %d: %s", rec.Code, rec.Body)
	}

	assertLogged(t, buf, `"msg":"index: update"`, `"msg":"index: search"`, `"msg":"git"`, `"msg":"s3 request"`)
	assertNoLeak(t, "debug log", string(lockedBytes(buf)), "X-Amz-Signature", "AKIDEXAMPLE", "SECRETKEY", "gardening")
}
