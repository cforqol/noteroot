package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/backup"
	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
)

const (
	offsiteSecret = "secret-do-not-leak"
	offsiteStamp  = "20260301T100000Z"
)

// withFakeS3 points the server at a fake S3 endpoint and removes the real
// waiting between tries.
func withFakeS3(t *testing.T, srv *Server) *objstoretest.FakeS3 {
	t.Helper()
	f := objstoretest.NewFakeS3("bkt")
	t.Cleanup(f.Close)
	stopBackgroundOnCleanup(t, srv) // runs before f.Close
	srv.cfg.S3Endpoint = f.URL
	srv.cfg.S3Bucket = f.Bucket
	srv.cfg.S3Region = "us-east-1"
	srv.cfg.S3AccessKey = "AKIDEXAMPLE"
	srv.cfg.S3SecretKey = offsiteSecret
	srv.cfg.S3PathStyle = true
	srv.offsite.sleep = func(context.Context, time.Duration) error { return nil }
	return f
}

// offsiteTestStore opens the same remote the sweep uses, to read and seed it.
func (s *Server) offsiteTestStore(t *testing.T) objstore.Store {
	t.Helper()
	st, err := s.openOffsiteStore()
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func getOffsite(t *testing.T, srv *Server) OffsiteStatus {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/n/work/backup/offsite", nil)
	rr := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	var st OffsiteStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rr.Body.String(), offsiteSecret) {
		t.Fatalf("the status carries a credential: %s", rr.Body)
	}
	return st
}

// remoteKeys lists the fake bucket's keys that are not the store marker.
func remoteKeys(f *objstoretest.FakeS3) []string {
	var out []string
	for _, k := range f.Keys() {
		if k != objstore.MarkerKey {
			out = append(out, k)
		}
	}
	return out
}

func TestBackupSweep_shipsToTheStoreAndNotebookKeyspaceAndVerifies(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.runBackupSweep()

	st := getOffsite(t, srv)
	if st.Status != "ok" || st.Files != 3 || st.Kept != 1 || st.Backup == "" || st.At.IsZero() {
		t.Fatalf("status = %+v", st)
	}
	marker, err := objstore.ReadMarker(context.Background(), srv.offsiteTestStore(t))
	if err != nil {
		t.Fatalf("the store marker was not created: %v", err)
	}
	prefix := marker.StoreID + "/work/backups/"
	keys := remoteKeys(f)
	if len(keys) != 3 {
		t.Fatalf("remote keys = %v", keys)
	}
	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) {
			t.Errorf("key %q is outside the notebook's backup prefix %q", k, prefix)
		}
	}
	for _, k := range keys { // nothing under the old shared prefix
		if strings.HasPrefix(k, "backups/") {
			t.Errorf("the legacy shared prefix is used: %q", k)
		}
	}
	// The remembered id is the store's.
	raw, err := os.ReadFile(filepath.Join(srv.cfg.DataDir, "s3-store-id"))
	if err != nil || strings.TrimSpace(string(raw)) != marker.StoreID {
		t.Fatalf("remembered id %q, err %v", raw, err)
	}
	for _, leak := range []string{offsiteSecret, "SECRET-TITLE"} {
		if strings.Contains(logs.String(), leak) {
			t.Errorf("the log carries %q", leak)
		}
	}
	if !strings.Contains(logs.String(), "offsite backup") {
		t.Errorf("no offsite log line:\n%s", logs)
	}
}

func TestBackupSweep_withoutS3NothingIsShipped(t *testing.T) {
	srv, _ := drillServer(t)
	srv.runBackupSweep()
	if st := getOffsite(t, srv); st.Status != "not_run" {
		t.Fatalf("status = %+v", st)
	}
}

func TestCreateBackup_aManualBackupIsNotShippedOffsite(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	backupOnce(t, srv)
	if keys := f.Keys(); len(keys) != 0 {
		t.Fatalf("a manual backup reached the remote: %v", keys)
	}
}

func TestBackupSweep_aFailingStoreIsRetriedReportedAndNeverFailsTheLocalBackup(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	var puts atomic.Int32
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "-vault.bundle") {
			puts.Add(1)
			return http.StatusServiceUnavailable
		}
		return 0
	}
	srv.runBackupSweep()

	st := getOffsite(t, srv)
	if st.Status != "failed" || st.Reason != "unavailable" {
		t.Fatalf("status = %+v", st)
	}
	if n := puts.Load(); n != 3 {
		t.Fatalf("%d tries, want 3", n)
	}
	nb, _ := srv.reg.Get("work")
	if m := latestManifest(t, nb.Layout.Backups()); m.BundlePath == "" {
		t.Fatalf("the local backup is gone: %+v", m)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "offsite backup failed") {
		t.Fatalf("no ERROR for the failed upload:\n%s", logs)
	}
	if strings.Contains(logs.String(), offsiteSecret) {
		t.Fatalf("the log carries a credential:\n%s", logs)
	}
	for _, k := range remoteKeys(f) {
		if strings.HasSuffix(k, "-manifest.json") {
			t.Fatalf("a manifest was published for a failed upload: %s", k)
		}
	}
}

func TestBackupSweep_aTransientFailureIsRetriedAndSucceeds(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	var puts atomic.Int32
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "-state.db") && puts.Add(1) <= 2 {
			return http.StatusInternalServerError
		}
		return 0
	}
	srv.runBackupSweep()
	if st := getOffsite(t, srv); st.Status != "ok" || st.Retries != 2 {
		t.Fatalf("status = %+v", st)
	}
}

func TestBackupSweep_aRememberedStoreWhoseMarkerIsGoneIsRefusedAndNothingIsWritten(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	remembered := strings.Repeat("ab", 16)
	if err := os.MkdirAll(srv.cfg.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srv.cfg.DataDir, "s3-store-id"), []byte(remembered+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.runBackupSweep()
	if st := getOffsite(t, srv); st.Status != "failed" || st.Reason != "marker_missing" {
		t.Fatalf("status = %+v", st)
	}
	if keys := f.Keys(); len(keys) != 0 {
		t.Fatalf("something was written: %v", keys)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || strings.Contains(logs.String(), remembered) {
		t.Errorf("want an ERROR that does not name the store id:\n%s", logs)
	}
}

func TestBackupSweep_anotherStoreInTheBucketIsRefusedAndNeverMixed(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.runBackupSweep() // this server's store: marker and first backup
	before := f.Keys()

	// The bucket is now another store's: this server remembers a different id.
	other := strings.Repeat("cd", 16)
	if err := os.WriteFile(filepath.Join(srv.cfg.DataDir, "s3-store-id"), []byte(other+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nb, _ := srv.reg.Get("work")
	_ = os.RemoveAll(nb.Layout.Backups())
	srv.runBackupSweep()
	if st := getOffsite(t, srv); st.Status != "failed" || st.Reason != "store_mismatch" {
		t.Fatalf("status = %+v", st)
	}
	if after := f.Keys(); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Fatalf("the bucket changed:\n%v\n%v", before, after)
	}
}

func TestBackupSweep_encryptedNotebooksShipCiphertextAndLockedOnesShipNothing(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	f := withFakeS3(t, srv)
	vaultWithHistory(t, srv)
	enableEnc(t, srv)

	srv.runBackupSweep()
	if st := getOffsite(t, srv); st.Status != "ok" {
		t.Fatalf("unlocked: %+v", st)
	}
	var bundles int
	for _, k := range remoteKeys(f) {
		raw, ok := f.Object(k)
		if !ok {
			t.Fatalf("key %s vanished", k)
		}
		if bytes.Contains(raw, []byte("TOP-SECRET")) {
			t.Fatalf("plaintext in %s", k)
		}
		if strings.HasSuffix(k, "-vault.bundle") || strings.HasSuffix(k, "-state.db") {
			bundles++
			if !crypt.IsEncrypted(raw) {
				t.Fatalf("%s is not ciphertext", k)
			}
		}
	}
	if bundles != 2 {
		t.Fatalf("shipped %d data files, want 2", bundles)
	}

	before := len(remoteKeys(f))
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	srv.runBackupSweep()
	st := getOffsite(t, srv)
	if st.Status != "skipped" || st.Reason != "not_sealed" {
		t.Fatalf("locked: %+v", st)
	}
	if got := len(remoteKeys(f)); got != before {
		t.Fatalf("a locked notebook's backup was shipped: %d -> %d objects", before, got)
	}
}

func TestBackupSweep_appliesTheRetentionAfterTheVerifiedUpload(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.runBackupSweep() // creates the marker and the first backup
	store := srv.offsiteTestStore(t)
	marker, err := objstore.ReadMarker(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	ks, _ := objstore.NewKeyspace(marker.StoreID, "work")
	// Fifteen older backups, one a day.
	for d := 0; d < 15; d++ {
		stamp := time.Date(2025, 12, 1, 12, 0, 0, 0, time.UTC).AddDate(0, 0, d).Format("20060102T150405Z")
		for _, suffix := range []string{"-manifest.json", "-vault.bundle", "-state.db"} {
			if err := store.Put(context.Background(), ks.BackupPrefix()+stamp+suffix, strings.NewReader("x"), 1); err != nil {
				t.Fatal(err)
			}
		}
	}
	nb, _ := srv.reg.Get("work")
	if err := os.RemoveAll(nb.Layout.Backups()); err != nil { // a clean stamp for the next run
		t.Fatal(err)
	}
	srv.runBackupSweep()
	st := getOffsite(t, srv)
	if st.Status != "ok" || st.Pruned == 0 || st.PruneFailed {
		t.Fatalf("status = %+v", st)
	}
	var manifests int
	for _, k := range remoteKeys(f) {
		if strings.HasSuffix(k, "-manifest.json") {
			manifests++
		}
	}
	if manifests != st.Kept || manifests > 11 {
		t.Fatalf("%d manifests left, status says %d kept", manifests, st.Kept)
	}
}

func TestBackupSweep_aPruneFailureIsReportedWithoutFailingTheUpload(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.runBackupSweep()
	store := srv.offsiteTestStore(t)
	marker, _ := objstore.ReadMarker(context.Background(), store)
	ks, _ := objstore.NewKeyspace(marker.StoreID, "work")
	for d := 0; d < 12; d++ {
		stamp := time.Date(2025, 12, 1, 12, 0, 0, 0, time.UTC).AddDate(0, 0, d).Format("20060102T150405Z")
		_ = store.Put(context.Background(), ks.BackupPrefix()+stamp+"-manifest.json", strings.NewReader("x"), 1)
	}
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodDelete {
			return http.StatusInternalServerError
		}
		return 0
	}
	nb, _ := srv.reg.Get("work")
	_ = os.RemoveAll(nb.Layout.Backups())
	srv.runBackupSweep()
	st := getOffsite(t, srv)
	if st.Status != "ok" || !st.PruneFailed {
		t.Fatalf("status = %+v", st)
	}
	if !strings.Contains(logs.String(), "offsite backup prune incomplete") {
		t.Fatalf("the prune failure was not logged:\n%s", logs)
	}
}

func TestOffsiteReasons(t *testing.T) {
	cases := map[string]error{
		"store_mismatch":     objstore.ErrStoreMismatch,
		"marker_missing":     objstore.ErrMarkerMissing,
		"marker_corrupt":     objstore.ErrMarkerCorrupt,
		"marker_unsupported": objstore.ErrMarkerUnsupported,
		"access_denied":      objstore.ErrAccessDenied,
		"timeout":            objstore.ErrTimeout,
		"remote_mismatch":    backup.ErrRemoteMismatch,
		"bad_key":            objstore.ErrBadKey,
		"unavailable":        objstore.ErrUnavailable,
	}
	for want, err := range cases {
		if got := offsiteReason(err); got != want {
			t.Errorf("offsiteReason(%v) = %q, want %q", err, got, want)
		}
	}
}

func TestOffsiteStatus_unknownNotebookIs404(t *testing.T) {
	srv, _ := drillServer(t)
	req := httptest.NewRequest(http.MethodGet, "/n/nope/backup/offsite", nil)
	rr := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status %d", rr.Code)
	}
}

func TestSealedOnDisk(t *testing.T) {
	dir := t.TempDir()
	m := backup.Manifest{BundlePath: "b-vault.bundle", StatePath: "b-state.db"}
	if sealedOnDisk(dir, m) {
		t.Fatal("missing files are not sealed")
	}
	plain := filepath.Join(dir, m.BundlePath)
	if err := os.WriteFile(plain, []byte("plain bytes here"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sealedOnDisk(dir, backup.Manifest{BundlePath: m.BundlePath}) {
		t.Fatal("plaintext counted as sealed")
	}
	if !sealedOnDisk(dir, backup.Manifest{}) {
		t.Fatal("a manifest naming no data files has nothing readable")
	}
}

func TestBackupSweep_anUnreachableStoreIsReportedAsUnavailable(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	f.Close() // the endpoint is gone
	srv.runBackupSweep()
	st := getOffsite(t, srv)
	if st.Status != "failed" || st.Reason != "unavailable" {
		t.Fatalf("status = %+v", st)
	}
	if strings.Contains(logs.String(), offsiteSecret) {
		t.Fatalf("the log carries a credential:\n%s", logs)
	}
}

func TestBackupSweep_aBackupWhoseManifestWasNotSavedIsReportedFailed(t *testing.T) {
	srv, _ := drillServer(t)
	withFakeS3(t, srv)
	nb, _ := srv.reg.Get("work")
	ob := srv.openOffsite(context.Background())
	if ob.err != nil {
		t.Fatal(ob.err)
	}
	srv.shipOffsite(context.Background(), ob, nb, backup.Manifest{}, "")
	if st := getOffsite(t, srv); st.Status != "failed" || st.Reason != "manifest_not_saved" {
		t.Fatalf("status = %+v", st)
	}
}

func TestBackupSweep_aMalformedEndpointIsReportedAsUnavailableWithoutItsText(t *testing.T) {
	srv, logs := drillServer(t)
	srv.cfg.S3Endpoint = "://bad endpoint"
	srv.cfg.S3Bucket, srv.cfg.S3Region, srv.cfg.S3AccessKey, srv.cfg.S3SecretKey = "b", "r", "a", offsiteSecret
	srv.offsite.sleep = func(context.Context, time.Duration) error { return nil }
	srv.runBackupSweep()
	if st := getOffsite(t, srv); st.Status != "failed" || st.Reason != "unavailable" {
		t.Fatalf("status = %+v", st)
	}
	if strings.Contains(logs.String(), offsiteSecret) || strings.Contains(logs.String(), "bad endpoint") {
		t.Fatalf("the log carries configuration text:\n%s", logs)
	}
}

func TestShipSealed_aNotebookIdThatIsNotAKeySegmentIsRefused(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	nb, _ := srv.reg.Get("work")
	odd := *nb
	odd.Manifest.Slug = "not/a segment"
	ob := srv.openOffsite(context.Background())
	st := srv.shipSealed(context.Background(), ob, &odd, backup.Manifest{}, "x", OffsiteStatus{})
	if st.Status != "failed" || st.Reason != "bad_key" {
		t.Fatalf("status = %+v", st)
	}
	if got := remoteKeys(f); len(got) != 0 {
		t.Fatalf("something was written: %v", got)
	}
}

func TestOpenOffsite_anIncompleteConfigIsRefusedWithoutItsText(t *testing.T) {
	srv, logs := drillServer(t)
	srv.cfg.S3Bucket = "only-a-bucket"
	ob := srv.openOffsite(context.Background())
	if ob.err == nil || offsiteReason(ob.err) != "unavailable" {
		t.Fatalf("backend = %+v", ob)
	}
	if !strings.Contains(logs.String(), "level=ERROR") || strings.Contains(logs.String(), "only-a-bucket") {
		t.Fatalf("log:\n%s", logs)
	}
}

// Encrypting a notebook replaces its git history in the store; the plaintext
// offsite backups taken before must not outlive the conversion either.
func TestEncryption_plaintextOffsiteBackupsAreRemovedAfterTheNotebookIsEncrypted(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	f := withFakeS3(t, srv)
	vaultWithHistory(t, srv)

	srv.runBackupSweep() // plaintext backup leaves: the notebook is plain
	plain := remoteKeys(f)
	if len(plain) != 3 {
		t.Fatalf("precondition: %v", plain)
	}
	enableEnc(t, srv)
	for _, k := range remoteKeys(f) {
		for _, p := range plain {
			if k == p {
				t.Fatalf("plaintext backup object %s survived the encryption", k)
			}
		}
	}

	// A sealed backup after the conversion ships and stays.
	nb, _ := srv.reg.Get("work")
	_ = os.RemoveAll(nb.Layout.Backups())
	srv.runBackupSweep()
	if st := getOffsite(t, srv); st.Status != "ok" {
		t.Fatalf("status = %+v", st)
	}
	if got := len(remoteKeys(f)); got != 3 {
		t.Fatalf("remote keys after the sealed backup: %v", remoteKeys(f))
	}
}

// A purge that could not run at the conversion (store down) is kept as a
// marker and done by the next successful shipment, sparing the sealed backup.
func TestBackupSweep_aPendingPlaintextPurgeIsDoneByTheNextShipment(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	f := withFakeS3(t, srv)
	vaultWithHistory(t, srv)
	srv.runBackupSweep()
	plain := remoteKeys(f)

	enableEnc(t, srv) // purges at once
	nb, _ := srv.reg.Get("work")
	srv.markOffsitePurge(nb) // as if that purge had failed
	// Plaintext shipped again behind the marker's back (an older server).
	store := srv.offsiteTestStore(t)
	marker, _ := objstore.ReadMarker(context.Background(), store)
	ks, _ := objstore.NewKeyspace(marker.StoreID, "work")
	for _, k := range plain {
		name := strings.TrimPrefix(k, ks.BackupPrefix())
		if err := store.Put(context.Background(), ks.BackupPrefix()+name, strings.NewReader("plain bytes here"), 16); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.RemoveAll(nb.Layout.Backups())
	srv.runBackupSweep()
	if st := getOffsite(t, srv); st.Status != "ok" {
		t.Fatalf("status = %+v", st)
	}
	for _, k := range remoteKeys(f) {
		if raw, _ := f.Object(k); !strings.HasSuffix(k, "-manifest.json") && !crypt.IsEncrypted(raw) {
			t.Fatalf("plaintext object %s survived", k)
		}
	}
	if _, err := os.Stat(offsitePurgePath(nb)); err == nil {
		t.Fatal("the marker was not cleared")
	}
}

// A shipment that was already under way when its notebook was deleted must
// not write the backup of a notebook that is gone back into the store.
func TestShipOffsite_aNotebookDeletedMeanwhileIsNotShipped(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	nb, _ := srv.reg.Get("work")
	m, err := backup.Create(context.Background(), nb.Layout.Vault(), nb.Layout.StateDB(), nb.Layout.Backups())
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := srv.finishBackup(nb, &m, nil)
	ob := srv.openOffsite(context.Background())

	saved := map[string][]byte{}
	ents, _ := os.ReadDir(nb.Layout.Backups())
	for _, e := range ents {
		saved[e.Name()], _ = os.ReadFile(filepath.Join(nb.Layout.Backups(), e.Name()))
	}
	if rr := deleteNb(t, srv); rr.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body)
	}
	// The shipment had already read its files: they are still there for it.
	_ = os.MkdirAll(nb.Layout.Backups(), 0o750)
	for name, b := range saved {
		_ = os.WriteFile(filepath.Join(nb.Layout.Backups(), name), b, 0o600)
	}
	srv.shipOffsite(context.Background(), ob, nb, m, manifestPath)
	for _, k := range remoteKeys(f) {
		if strings.Contains(k, "/work/backups/") {
			t.Fatalf("a deleted notebook's backup was written: %s", k)
		}
	}
	st := srv.offsite.get("work")
	if st.Status != offsiteSkipped || st.Reason != "notebook_gone" {
		t.Fatalf("status = %+v", st)
	}
}

// A rename or delete waits for a shipment under way, so its objects are not
// moved while the shipment writes them.
func TestDeleteNotebook_waitsForAShipmentUnderWay(t *testing.T) {
	srv, _ := drillServer(t)
	withFakeS3(t, srv)
	if err := srv.offsite.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- deleteNb(t, srv).Code }()
	select {
	case code := <-done:
		t.Fatalf("the delete did not wait for the shipment (status %d)", code)
	case <-time.After(300 * time.Millisecond):
	}
	srv.offsite.release()
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Fatalf("delete: %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the delete never finished")
	}
}
