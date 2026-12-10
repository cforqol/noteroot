package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore/objstoretest"
)

// Restore drill against the offsite copy (#272, part of #46).

// offsiteDrillServer is a server with S3 on and one shipped backup.
func offsiteDrillServer(t *testing.T) (*Server, *bytes.Buffer) {
	t.Helper()
	srv, logs := drillServer(t)
	fakes.Store(srv, withFakeS3(t, srv))
	srv.runBackupSweep()
	return srv, logs
}

// fakes remembers the fake S3 of a server made by offsiteDrillServer.
var fakes sync.Map

func (s *Server) fakeS3(t *testing.T) *objstoretest.FakeS3 {
	t.Helper()
	f, ok := fakes.Load(s)
	if !ok {
		t.Fatal("no fake S3 for this server")
	}
	return f.(*objstoretest.FakeS3)
}

// drillAs runs the drill on demand for the work notebook and decodes it.
func drillAs(t *testing.T, srv *Server, source string) (int, DrillResult) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/n/work/backup/drill?source="+source, nil)
	rr := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rr, req)
	var r DrillResult
	_ = json.Unmarshal(rr.Body.Bytes(), &r)
	if strings.Contains(rr.Body.String(), offsiteSecret) {
		t.Fatalf("the answer carries a credential: %s", rr.Body)
	}
	return rr.Code, r
}

func TestDrillOffsite_onDemandChecksTheOffsiteCopyAndSaysSo(t *testing.T) {
	srv, logs := offsiteDrillServer(t)
	code, r := drillAs(t, srv, "offsite")
	if code != http.StatusOK || r.Status != drillPass || r.Source != "offsite" || r.Checks == 0 || r.Files == 0 {
		t.Fatalf("%d %+v", code, r)
	}
	if !strings.Contains(r.Backup, "-manifest.json") {
		t.Errorf("backup = %q", r.Backup)
	}
	if got := srv.drills.get("work"); got.Source != "offsite" {
		t.Fatalf("the status does not show the offsite run: %+v", got)
	}
	code, r = drillAs(t, srv, "local")
	if code != http.StatusOK || r.Status != drillPass || r.Source != "local" {
		t.Fatalf("local %d %+v", code, r)
	}
	if !strings.Contains(logs.String(), "source=offsite") {
		t.Errorf("the log does not name the source:\n%s", logs)
	}
}

func TestDrillOffsite_theSweepAlternatesTheCopiesWhenS3IsOn(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	var got []string
	for i := 0; i < 3; i++ {
		srv.runDrillSweep(context.Background())
		r := srv.drills.get("work")
		if r.Status != drillPass {
			t.Fatalf("sweep %d: %+v", i, r)
		}
		got = append(got, r.Source)
	}
	if strings.Join(got, ",") != "local,offsite,local" {
		t.Fatalf("sources %v", got)
	}
}

func TestDrillOffsite_withoutS3TheSweepStaysLocal(t *testing.T) {
	srv, _ := drillServer(t)
	srv.runBackupSweep()
	for i := 0; i < 2; i++ {
		srv.runDrillSweep(context.Background())
		if r := srv.drills.get("work"); r.Status != drillPass || r.Source != "local" {
			t.Fatalf("sweep %d: %+v", i, r)
		}
	}
	if code, r := drillAs(t, srv, "offsite"); code != http.StatusConflict || r.Status == drillPass {
		t.Fatalf("offsite without S3: %d %+v", code, r)
	}
}

func TestDrillOffsite_aBadSourceIsRefused(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	if code, _ := drillAs(t, srv, "elsewhere"); code != http.StatusBadRequest {
		t.Fatalf("status %d", code)
	}
}

func TestDrillOffsite_noOffsiteBackupIsNotAPass(t *testing.T) {
	srv, _ := drillServer(t)
	withFakeS3(t, srv)
	code, r := drillAs(t, srv, "offsite")
	if code != http.StatusOK || r.Status != drillNoBackup || r.Reason != "no_offsite_backup" || r.Source != "offsite" {
		t.Fatalf("%d %+v", code, r)
	}
}

func TestDrillOffsite_anIncompleteShipmentAndDamageAreFailures(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	st := srv.offsiteTestStore(t)
	keys := remoteKeys(srv.fakeS3(t))
	var manifestKey, bundleKey string
	for _, k := range keys {
		switch {
		case strings.HasSuffix(k, "-manifest.json"):
			manifestKey = k
		case strings.HasSuffix(k, "-vault.bundle"):
			bundleKey = k
		}
	}
	if manifestKey == "" || bundleKey == "" {
		t.Fatalf("setup: %v", keys)
	}
	// a corrupted object
	raw, _ := srv.fakeS3(t).Object(bundleKey)
	bad := append([]byte{raw[0] ^ 0xff}, raw[1:]...)
	if err := st.Put(t.Context(), bundleKey, bytes.NewReader(bad), int64(len(bad))); err != nil {
		t.Fatal(err)
	}
	if _, r := drillAs(t, srv, "offsite"); r.Status != drillFail || r.Reason != "hash_mismatch" {
		t.Fatalf("corrupted: %+v", r)
	}
	if err := st.Put(t.Context(), bundleKey, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	// the manifest never arrived
	if err := st.Delete(t.Context(), manifestKey); err != nil {
		t.Fatal(err)
	}
	if _, r := drillAs(t, srv, "offsite"); r.Status != drillFail || r.Reason != "offsite_manifest_missing" {
		t.Fatalf("incomplete: %+v", r)
	}
}

func TestDrillOffsite_aDeadStoreIsARemoteErrorWithoutDetail(t *testing.T) {
	srv, logs := offsiteDrillServer(t)
	f := srv.fakeS3(t)
	endpoint := f.URL
	f.Close()
	_, r := drillAs(t, srv, "offsite")
	if r.Status != drillFail || r.Reason == "" || r.Source != "offsite" {
		t.Fatalf("%+v", r)
	}
	for _, leak := range []string{endpoint, offsiteSecret, "bkt"} {
		if strings.Contains(logs.String(), leak) {
			t.Errorf("the log carries %q", leak)
		}
	}
}

func TestDrillOffsite_readsOnlyAndRemovesItsTemporaryFiles(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	f := srv.fakeS3(t)
	before := f.Keys()
	objs := map[string]string{}
	for _, k := range before {
		b, _ := f.Object(k)
		objs[k] = string(b)
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if _, r := drillAs(t, srv, "offsite"); r.Status != drillPass {
		t.Fatalf("%+v", r)
	}
	after := f.Keys()
	if strings.Join(before, ",") != strings.Join(after, ",") {
		t.Fatalf("keys changed: %v -> %v", before, after)
	}
	for k, v := range objs {
		if b, _ := f.Object(k); string(b) != v {
			t.Fatalf("object %s changed", k)
		}
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("%d temporary entries left", len(left))
	}
}

func TestDrillOffsite_aLockedEncryptedNotebookIsSkipped(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	vaultWithHistory(t, srv)
	enableEnc(t, srv)
	withFakeS3(t, srv)
	backupOnce(t, srv)
	srv.runBackupSweep()
	nb, _ := srv.reg.Get("work")
	if code, r := drillAs(t, srv, "offsite"); code != http.StatusOK || r.Status != drillPass {
		t.Fatalf("unlocked: %d %+v", code, r)
	}
	for _, root := range nb.Layout.CryptRoots() {
		crypt.Keys.Disable(root)
	}
	// the on-demand route is closed to a locked notebook like every other
	if code, _ := drillAs(t, srv, "offsite"); code != http.StatusLocked {
		t.Fatalf("locked on demand: %d", code)
	}
	// the scheduled variant skips it with the reason
	srv.drills.set("work", DrillResult{Source: "local"})
	srv.runDrillSweep(context.Background())
	if r := srv.drills.get("work"); r.Status != drillSkipped || r.Reason != "notebook_locked" || r.Source != "offsite" {
		t.Fatalf("locked sweep: %+v", r)
	}
}

func TestDrillOffsite_anOversizedOffsiteBackupIsSkipped(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	srv.drills.maxBytes = 1
	if _, r := drillAs(t, srv, "offsite"); r.Status != drillSkipped || r.Reason != "too_large" {
		t.Fatalf("%+v", r)
	}
}

func TestDrillOffsite_anOverlappingRunIsRefused(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	srv.drills.run.Lock()
	defer srv.drills.run.Unlock()
	if code, _ := drillAs(t, srv, "offsite"); code != http.StatusConflict {
		t.Fatalf("status %d", code)
	}
}

func TestDrillOffsite_aRefusedStoreIsReportedByReason(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	// the remembered store id no longer matches the marker
	if err := os.WriteFile(srv.cfg.DataDir+"/"+storeIDFile, []byte(strings.Repeat("0", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, r := drillAs(t, srv, "offsite")
	if r.Status != drillFail || r.Reason == "" || r.Source != "offsite" {
		t.Fatalf("%+v", r)
	}
}
