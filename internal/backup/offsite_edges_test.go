package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/objstore"
)

func TestSleepCtx(t *testing.T) {
	if err := sleepCtx(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("a short sleep: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled sleep: %v", err)
	}
}

func TestReasonOf_namesTheClassAndNothingElse(t *testing.T) {
	cases := map[string]error{
		"canceled":              context.Canceled,
		"access denied":         objstore.ErrAccessDenied,
		"bad key":               objstore.ErrBadKey,
		"not found":             objstore.ErrNotFound,
		"timeout":               context.DeadlineExceeded,
		"remote copy mismatch":  ErrRemoteMismatch,
		"local file unreadable": errLocal,
		"unavailable":           errors.New("PUT https://host/?X-Amz-Signature=SECRETSIG failed"),
	}
	for want, err := range cases {
		if got := reasonOf(err); got != want {
			t.Errorf("reasonOf(%v) = %q, want %q", err, got, want)
		}
	}
	if got := classify(errors.New("anything at all")); got != objstore.ErrUnavailable {
		t.Errorf("an unknown error classifies as %v", got)
	}
}

func TestShipOffsite_aTimeoutAndAReadBackErrorAreRetried(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	r := newRemote()
	r.putErr = func(key string, n int) error {
		if n == 1 && strings.HasSuffix(key, "-state.db") {
			return context.DeadlineExceeded
		}
		return nil
	}
	flaky := &getFailsOnce{fakeRemote: r}
	res, err := ShipOffsite(context.Background(), offsiteOpts(t, flaky, &sleeps{}), dir, m, mp)
	if err != nil || res.Retries != 2 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

type getFailsOnce struct {
	*fakeRemote
	done bool
}

func (g *getFailsOnce) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if !g.done && strings.HasSuffix(key, "-vault.bundle") {
		g.done = true
		return nil, objstore.ErrUnavailable
	}
	return g.fakeRemote.Get(ctx, key)
}

func TestShipOffsite_aReadThatFailsMidStreamIsClassifiedNotQuoted(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	r := &brokenBody{fakeRemote: newRemote()}
	o := offsiteOpts(t, r, &sleeps{})
	o.Attempts = 1
	_, err := ShipOffsite(context.Background(), o, dir, m, mp)
	if !errors.Is(err, objstore.ErrUnavailable) || strings.Contains(err.Error(), "SECRETSIG") {
		t.Fatalf("err = %v", err)
	}
}

type brokenBody struct{ *fakeRemote }

func (b *brokenBody) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	return io.NopCloser(errReader{}), nil
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset: SECRETSIG") }

func TestPlanShip_refusesWhatCannotBeShipped(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	if _, err := planShip(dir, m, filepath.Join(dir, "20260301T100000Z-nope-manifest.json")); err == nil {
		t.Error("a missing manifest file must be refused")
	}
	empty := Manifest{}
	if _, err := planShip(dir, empty, mp); err == nil {
		t.Error("a manifest naming no files must be refused")
	}
	noHash := m
	noHash.BundleSHA = ""
	if _, err := planShip(dir, noHash, mp); err == nil {
		t.Error("a file without a recorded hash must be refused")
	}
	wrongKind := m
	wrongKind.BundlePath = m.StatePath
	if _, err := planShip(dir, wrongKind, mp); err == nil {
		t.Error("a state file named as the bundle must be refused")
	}
	if _, err := planShip(dir, m, mp); err != nil {
		t.Errorf("a good backup: %v", err)
	}
}

func TestShipOffsite_aLocalFileThatVanishesAfterPlanningIsNotRetried(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	r := newRemote()
	sl := &sleeps{}
	o := offsiteOpts(t, r, sl)
	files, err := planShip(dir, m, mp)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(files[0].path)
	retries, err := o.withDefaults().putVerified(context.Background(), files[0])
	if !errors.Is(err, errLocal) || retries != 0 || len(sl.got) != 0 {
		t.Fatalf("retries=%d sleeps=%v err=%v", retries, sl.got, err)
	}
}

func TestDeleteGroup_aFailedManifestDeleteLeavesTheFilesOfAStillWholeBackup(t *testing.T) {
	ks := testKeys(t)
	r := newRemote()
	seed(t, r, ks, "20260101T000000Z")
	r.deleteErr = func(key string) error {
		if strings.HasSuffix(key, "-manifest.json") {
			return objstore.ErrUnavailable
		}
		return nil
	}
	o := OffsiteOptions{Store: r, Keys: ks}.withDefaults()
	groups, err := o.listGroups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := o.deleteGroup(context.Background(), groups["20260101T000000Z"]); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if got := r.keys(t, ks.BackupPrefix()); len(got) != 3 {
		t.Fatalf("the backup must stay whole when its manifest cannot be removed: %v", got)
	}
}

func TestListGroups_skipsWhatIsNotABackup(t *testing.T) {
	ks := testKeys(t)
	r := newRemote()
	seed(t, r, ks, "20260101T000000Z")
	for _, k := range []string{
		ks.BackupPrefix() + "20269999T999999Z-manifest.json", // looks like one, is not a date
		ks.BackupPrefix() + "notes.txt",
		ks.BackupPrefix() + "sub/20260101T000000Z-manifest.json",
	} {
		_ = r.Mem.Put(context.Background(), k, strings.NewReader("x"), 1)
	}
	o := OffsiteOptions{Store: r, Keys: ks}.withDefaults()
	groups, err := o.listGroups(context.Background())
	if err != nil || len(groups) != 1 {
		t.Fatalf("groups=%v err=%v", groups, err)
	}
}

func TestPrune_withoutAValidShippedNameKeepsTheLeftoversAlone(t *testing.T) {
	ks := testKeys(t)
	r := newRemote()
	_ = r.Mem.Put(context.Background(), ks.BackupPrefix()+"20260101T000000Z-vault.bundle", strings.NewReader("x"), 1)
	o := OffsiteOptions{Store: r, Keys: ks}.withDefaults()
	if _, pruned, err := o.prune(context.Background(), "junk"); err != nil || pruned != 0 {
		t.Fatalf("pruned=%d err=%v", pruned, err)
	}
}

func TestShipOffsite_pagesThroughALongListing(t *testing.T) {
	ks := testKeys(t)
	r := newRemote()
	for i := 0; i < 1200; i++ { // more than one page of 1000 objects
		stamp := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Hour).Format("20060102T150405Z")
		_ = r.Mem.Put(context.Background(), ks.BackupPrefix()+stamp+"-manifest.json", strings.NewReader("x"), 1)
	}
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	res, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp)
	if err != nil || res.PruneErr != nil {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := len(r.keys(t, ks.BackupPrefix())); got > 11*3 {
		t.Fatalf("%d objects left after pruning 1200 backups", got)
	}
}
