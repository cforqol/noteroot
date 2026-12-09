package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// shippedBackup takes a real backup, optionally signs it, ships it to the
// fake remote and returns its manifest name.
func shippedBackup(t *testing.T, r *fakeRemote, signer *Signer) (Manifest, string) {
	t.Helper()
	m, dir := drillFixture(t)
	signer.Sign(&m)
	mp, err := SaveManifest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp); err != nil {
		t.Fatal(err)
	}
	return m, filepath.Base(mp)
}

func offDrill(t *testing.T, r objstore.Store, signer *Signer) (Report, error) {
	t.Helper()
	var buf bytes.Buffer
	return OffsiteDrill(context.Background(), OffsiteDrillOptions{
		Store: r, Keys: testKeys(t), Signer: signer, Log: newTestLogger(&buf),
	})
}

func TestOffsiteDrill_aGoodOffsiteBackupPassesEveryCheckAndWritesNothing(t *testing.T) {
	r := newRemote()
	shippedBackup(t, r, nil)
	puts, deletes := len(r.puts), len(r.deletes)
	rep, err := offDrill(t, r, nil)
	if err != nil || !rep.OK() {
		t.Fatalf("report %+v err %v", rep.Checks, err)
	}
	if rep.Source != SourceOffsite {
		t.Fatalf("source %q", rep.Source)
	}
	if rep.Files != 1 {
		t.Fatalf("files %d", rep.Files)
	}
	if len(r.puts) != puts || len(r.deletes) != deletes {
		t.Fatal("the drill wrote to the object store")
	}
}

func TestOffsiteDrill_theLocalDrillSaysItChecked_theLocalCopy(t *testing.T) {
	m, dir := drillFixture(t)
	rep, err := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m})
	if err != nil || rep.Source != SourceLocal {
		t.Fatalf("source %q err %v", rep.Source, err)
	}
}

func TestOffsiteDrill_theNewestBackupIsTheOneDrilled(t *testing.T) {
	r := newRemote()
	_, dir := drillFixture(t)
	m, mp := localBackup(t, dir, "20260101T000000Z") // an old, broken backup (fake content)
	if _, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp); err != nil {
		t.Fatal(err)
	}
	shippedBackup(t, r, nil) // now-stamped, real
	rep, err := offDrill(t, r, nil)
	if err != nil || !rep.OK() {
		t.Fatalf("the newest (good) backup must be drilled: %+v %v", rep.Checks, err)
	}
}

func TestOffsiteDrill_noOffsiteBackup(t *testing.T) {
	rep, err := offDrill(t, newRemote(), nil)
	if err != nil || rep.OK() || failedWith(rep, "offsite-list") != ReasonOffsiteNone {
		t.Fatalf("%+v %v", rep.Checks, err)
	}
}

func TestOffsiteDrill_aMissingManifestIsReportedAndNeverAPass(t *testing.T) {
	r := newRemote()
	_, name := shippedBackup(t, r, nil)
	if err := r.Mem.Delete(context.Background(), testKeys(t).BackupPrefix()+name); err != nil {
		t.Fatal(err)
	}
	rep, err := offDrill(t, r, nil)
	if err != nil || rep.OK() || failedWith(rep, "offsite-manifest") != ReasonOffsiteManifestMissing {
		t.Fatalf("%+v %v", rep.Checks, err)
	}
}

func TestOffsiteDrill_aMissingObjectIsReported(t *testing.T) {
	for _, kind := range []string{"bundle", "state"} {
		r := newRemote()
		m, _ := shippedBackup(t, r, nil)
		name := m.BundlePath
		if kind == "state" {
			name = m.StatePath
		}
		if err := r.Mem.Delete(context.Background(), testKeys(t).BackupPrefix()+name); err != nil {
			t.Fatal(err)
		}
		rep, err := offDrill(t, r, nil)
		if err != nil || rep.OK() || failedWith(rep, "offsite-"+kind) != ReasonOffsiteObjectMissing {
			t.Fatalf("%s: %+v %v", kind, rep.Checks, err)
		}
	}
}

func TestOffsiteDrill_aCorruptedRemoteObjectFailsTheHashCheck(t *testing.T) {
	r := newRemote()
	m, _ := shippedBackup(t, r, nil)
	r.corruptGet[testKeys(t).BackupPrefix()+m.BundlePath] = 1
	rep, err := offDrill(t, r, nil)
	if err != nil || rep.OK() || failedWith(rep, "bundle-hash") != ReasonHashMismatch {
		t.Fatalf("%+v %v", rep.Checks, err)
	}
}

// getFails fails Get for keys with the suffix.
type getFails struct {
	objstore.Store
	suffix string
	err    error
}

func (g getFails) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if strings.HasSuffix(key, g.suffix) {
		return nil, g.err
	}
	return g.Store.Get(ctx, key)
}

func TestOffsiteDrill_remoteFailuresHaveTheirOwnReasonsAndNoDetail(t *testing.T) {
	r := newRemote()
	shippedBackup(t, r, nil)
	cases := []struct {
		name  string
		store objstore.Store
		check string
		want  string
	}{
		{"list unavailable", listFails{r, errors.New("dial tcp 10.0.0.1: https://bkt.example/key?X-Amz-Signature=SECRET")}, "offsite-list", ReasonRemoteError},
		{"list denied", listFails{r, objstore.ErrAccessDenied}, "offsite-list", ReasonAccessDenied},
		{"manifest get fails", getFails{r, "-manifest.json", objstore.ErrUnavailable}, "offsite-manifest", ReasonRemoteError},
		{"manifest denied", getFails{r, "-manifest.json", objstore.ErrAccessDenied}, "offsite-manifest", ReasonAccessDenied},
		{"bundle get fails", getFails{r, "-vault.bundle", objstore.ErrTimeout}, "offsite-bundle", ReasonRemoteError},
		{"state denied", getFails{r, "-state.db", objstore.ErrAccessDenied}, "offsite-state", ReasonAccessDenied},
	}
	for _, c := range cases {
		rep, err := offDrill(t, c.store, nil)
		if err != nil || rep.OK() || failedWith(rep, c.check) != c.want {
			t.Errorf("%s: %+v %v", c.name, rep.Checks, err)
		}
		for _, ch := range rep.Checks {
			if strings.Contains(ch.Reason, "SECRET") || strings.Contains(ch.Reason, "bkt") {
				t.Errorf("%s: detail leaked in %q", c.name, ch.Reason)
			}
		}
	}
}

type listFails struct {
	objstore.Store
	err error
}

func (l listFails) List(context.Context, string, string, int) (objstore.Page, error) {
	return objstore.Page{}, l.err
}

func TestOffsiteDrill_signatureStatesAsInTheLocalDrill(t *testing.T) {
	key := bytes.Repeat([]byte("k"), 32)
	signer, err := NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	r := newRemote()
	shippedBackup(t, r, signer)
	if rep, err := offDrill(t, r, signer); err != nil || !rep.OK() || rep.Auth != AuthSigned {
		t.Fatalf("signed: %+v %v", rep, err)
	}
	if rep, err := offDrill(t, r, nil); err != nil || !rep.OK() || rep.Auth != AuthUnverified {
		t.Fatalf("unverified: %+v %v", rep, err)
	}
	other, _ := NewSigner(bytes.Repeat([]byte("z"), 32))
	if rep, _ := offDrill(t, r, other); rep.OK() || failedWith(rep, "manifest-signature") != ReasonSignatureMismatch {
		t.Fatalf("mismatch: %+v", rep.Checks)
	}
	r2 := newRemote()
	shippedBackup(t, r2, nil)
	if rep, err := offDrill(t, r2, nil); err != nil || rep.Auth != AuthUnauthenticated {
		t.Fatalf("unauthenticated: %+v %v", rep, err)
	}
}

func TestOffsiteDrill_removesItsTemporaryFilesOnEveryPath(t *testing.T) {
	r := newRemote()
	m, _ := shippedBackup(t, r, nil)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if rep, err := offDrill(t, r, nil); err != nil || !rep.OK() {
		t.Fatal(rep.Checks, err)
	}
	r.corruptGet[testKeys(t).BackupPrefix()+m.BundlePath] = 1
	if rep, _ := offDrill(t, r, nil); rep.OK() {
		t.Fatal("want a failure")
	}
	_ = r.Mem.Delete(context.Background(), testKeys(t).BackupPrefix()+m.StatePath)
	if rep, _ := offDrill(t, r, nil); rep.OK() {
		t.Fatal("want a failure")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = OffsiteDrill(ctx, OffsiteDrillOptions{Store: r, Keys: testKeys(t)})
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("%d entries left in the temp directory", len(left))
	}
}

func TestOffsiteDrill_aCancelledContextIsAnError(t *testing.T) {
	r := newRemote()
	shippedBackup(t, r, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := OffsiteDrill(ctx, OffsiteDrillOptions{Store: r, Keys: testKeys(t)}); err == nil {
		t.Fatal("want an error")
	}
}

func TestOffsiteDrill_aBackupOverTheSizeLimitIsRefusedBeforeAnyDownload(t *testing.T) {
	r := newRemote()
	shippedBackup(t, r, nil)
	_, err := OffsiteDrill(context.Background(), OffsiteDrillOptions{Store: r, Keys: testKeys(t), MaxBytes: 1})
	if !errors.Is(err, ErrDrillTooLarge) {
		t.Fatalf("want ErrDrillTooLarge, got %v", err)
	}
}

func TestOffsiteDrill_aManifestNamingForeignObjectsIsRefused(t *testing.T) {
	r := newRemote()
	m, name := shippedBackup(t, r, nil)
	m.BundlePath = "../x"
	buf, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Mem.Put(context.Background(), testKeys(t).BackupPrefix()+name, bytes.NewReader(buf), int64(len(buf))); err != nil {
		t.Fatal(err)
	}
	rep, err := offDrill(t, r, nil)
	if err != nil || rep.OK() || failedWith(rep, "offsite-manifest") != ReasonManifestIncomplete {
		t.Fatalf("%+v %v", rep.Checks, err)
	}
}

func TestOffsiteDrill_reportAndLogsCarryNoKeysOrEndpoints(t *testing.T) {
	r := newRemote()
	shippedBackup(t, r, nil)
	var buf bytes.Buffer
	rep, err := OffsiteDrill(context.Background(), OffsiteDrillOptions{
		Store: r, Keys: testKeys(t), Log: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil || !rep.OK() {
		t.Fatal(rep.Checks, err)
	}
	for _, leak := range []string{strings.Repeat("ab", 16), "backups/", ".bundle", "state.db"} {
		if strings.Contains(buf.String(), leak) {
			t.Errorf("the log carries %q:\n%s", leak, buf.String())
		}
	}
}

func TestOffsiteDrill_aSealedOffsiteBackupNeedsTheKeyAndNeverLeavesCiphertextBehind(t *testing.T) {
	m, dir, k := sealedFixture(t)
	if err := Seal(&m, dir, k); err != nil {
		t.Fatal(err)
	}
	mp, err := SaveManifest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	r := newRemote()
	if _, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp); err != nil {
		t.Fatal(err)
	}
	rep, _ := offDrill(t, r, nil)
	if rep.OK() || failedWith(rep, "bundle-decrypt") != ReasonNeedsKey {
		t.Fatalf("without a key: %+v", rep.Checks)
	}
	rep, err = OffsiteDrill(context.Background(), OffsiteDrillOptions{Store: r, Keys: testKeys(t), Key: &k})
	if err != nil || !rep.OK() {
		t.Fatalf("with the key: %v %+v", err, rep.Checks)
	}
	// what the remote holds is still the ciphertext
	b, _ := r.Mem.Get(context.Background(), testKeys(t).BackupPrefix()+m.BundlePath)
	head := make([]byte, 16)
	n, _ := io.ReadFull(b, head)
	_ = b.Close()
	if !crypt.IsEncrypted(head[:n]) {
		t.Fatal("the remote copy is not ciphertext")
	}
}

func TestOffsiteDrill_anOversizedManifestIsRefused(t *testing.T) {
	r := newRemote()
	_, name := shippedBackup(t, r, nil)
	big := bytes.Repeat([]byte(" "), maxRemoteManifest+10)
	if err := r.Mem.Put(context.Background(), testKeys(t).BackupPrefix()+name, bytes.NewReader(big), int64(len(big))); err != nil {
		t.Fatal(err)
	}
	rep, err := offDrill(t, r, nil)
	if err != nil || rep.OK() || failedWith(rep, "offsite-manifest") != ReasonManifestIncomplete {
		t.Fatalf("%+v %v", rep.Checks, err)
	}
}

func TestOffsiteDrill_aManifestNamingAnUnlistedFileIsAMissingObject(t *testing.T) {
	r := newRemote()
	m, name := shippedBackup(t, r, nil)
	m.StatePath = strings.Replace(m.StatePath, "-state.db", "-1-state.db", 1) // same stamp, not shipped
	buf, _ := json.Marshal(m)
	if err := r.Mem.Put(context.Background(), testKeys(t).BackupPrefix()+name, bytes.NewReader(buf), int64(len(buf))); err != nil {
		t.Fatal(err)
	}
	rep, _ := offDrill(t, r, nil)
	// a name of another backup group is refused outright
	if rep.OK() || failedWith(rep, "offsite-manifest") != ReasonManifestIncomplete {
		t.Fatalf("%+v", rep.Checks)
	}
}

// lyingHead reports a tiny size for every object (or fails), so only the
// cap on the download protects the temporary directory.
type lyingHead struct {
	objstore.Store
	fail bool
}

func (l lyingHead) Head(ctx context.Context, key string) (objstore.Info, error) {
	if l.fail {
		return objstore.Info{}, objstore.ErrUnavailable
	}
	return objstore.Info{Key: key, Size: 1}, nil
}

func TestOffsiteDrill_theSizeLimitHoldsWhateverTheRemoteSaysAnObjectWeighs(t *testing.T) {
	r := newRemote()
	shippedBackup(t, r, nil)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	for _, fail := range []bool{false, true} {
		_, err := OffsiteDrill(context.Background(), OffsiteDrillOptions{
			Store: lyingHead{r, fail}, Keys: testKeys(t), MaxBytes: 100,
		})
		if !errors.Is(err, ErrDrillTooLarge) {
			t.Fatalf("head fail=%v: want ErrDrillTooLarge, got %v", fail, err)
		}
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("%d entries left in the temp directory", len(left))
	}
	// within the limit it passes, and the budget is shared by both files
	rep, err := OffsiteDrill(context.Background(), OffsiteDrillOptions{Store: r, Keys: testKeys(t), MaxBytes: 1 << 20})
	if err != nil || !rep.OK() {
		t.Fatalf("%+v %v", rep.Checks, err)
	}
}

// cancelOnList cancels the drill's context when the listing is asked for.
type cancelOnList struct {
	objstore.Store
	cancel context.CancelFunc
}

func (c cancelOnList) List(ctx context.Context, p, t string, n int) (objstore.Page, error) {
	c.cancel()
	return c.Store.List(ctx, p, t, n)
}

func TestOffsiteDrill_aCancelDuringTheListingIsAnErrorNotAFailedBackup(t *testing.T) {
	r := newRemote()
	shippedBackup(t, r, nil)
	ctx, cancel := context.WithCancel(context.Background())
	rep, err := OffsiteDrill(ctx, OffsiteDrillOptions{Store: cancelOnList{r, cancel}, Keys: testKeys(t)})
	if err == nil {
		t.Fatalf("want an error, got %+v", rep.Checks)
	}
}

// cancelOnGet cancels when the bundle is read.
type cancelOnGet struct {
	objstore.Store
	cancel context.CancelFunc
}

func (c cancelOnGet) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if strings.HasSuffix(key, "-vault.bundle") {
		c.cancel()
		return nil, context.Canceled
	}
	return c.Store.Get(ctx, key)
}

func TestOffsiteDrill_aCancelDuringADownloadIsAnError(t *testing.T) {
	r := newRemote()
	shippedBackup(t, r, nil)
	ctx, cancel := context.WithCancel(context.Background())
	_, err := OffsiteDrill(ctx, OffsiteDrillOptions{Store: cancelOnGet{r, cancel}, Keys: testKeys(t)})
	if err == nil {
		t.Fatal("want an error")
	}
}

func TestOffsiteDrill_aStateOnlyBackupLeavesTheBundleToTheLocalChecks(t *testing.T) {
	r := newRemote()
	m, name := shippedBackup(t, r, nil)
	m.BundlePath, m.BundleSHA = "", ""
	buf, _ := json.Marshal(m)
	if err := r.Mem.Put(context.Background(), testKeys(t).BackupPrefix()+name, bytes.NewReader(buf), int64(len(buf))); err != nil {
		t.Fatal(err)
	}
	rep, err := offDrill(t, r, nil)
	if err != nil || rep.OK() || failedWith(rep, "bundle-file") != ReasonManifestIncomplete {
		t.Fatalf("%+v %v", rep.Checks, err)
	}
}
