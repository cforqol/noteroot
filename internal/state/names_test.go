package state

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

const (
	nameMarker = "q4-layoffs-plan"
	idA        = "01ARZ3NDEKTSV4RRFFQ69G5FAV11"
	idB        = "01ARZ3NDEKTSV4RRFFQ69G5FAV12"
)

func testNames(t *testing.T) Names {
	t.Helper()
	var k crypt.Key
	k[0], k[31] = 7, 9
	return crypt.NewPathCodec(k)
}

func openNamed(t *testing.T, names Names) (*DB, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "state.db")
	db, _, err := Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if names != nil {
		db.UseNames(names)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, p
}

// rawHasMarker flushes the WAL and reports whether the file bytes contain
// the marker anywhere.
func rawHasMarker(t *testing.T, db *DB, p string) bool {
	t.Helper()
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{p, p + "-wal"} {
		if b, err := os.ReadFile(f); err == nil && bytes.Contains(b, []byte(nameMarker)) {
			return true
		}
	}
	return false
}

// The same operations behave identically sealed and plain; only the file
// contents differ.
func TestSealedNamesBehaveLikePlainOnes(t *testing.T) {
	for _, mode := range []string{"plain", "sealed"} {
		t.Run(mode, func(t *testing.T) {
			var names Names
			if mode == "sealed" {
				names = testNames(t)
			}
			ctx := context.Background()
			db, p := openNamed(t, names)
			folder := "clients/" + nameMarker
			note := folder + "/a.md"

			// identity
			if err := db.UpsertIdentity(ctx, note, idA); err != nil {
				t.Fatal(err)
			}
			if uid, ok, err := db.UIDByPath(ctx, note); err != nil || !ok || uid != idA {
				t.Fatalf("UIDByPath = %q %v %v", uid, ok, err)
			}
			if got, ok, _ := db.PathByUID(ctx, idA); !ok || got != note {
				t.Fatalf("PathByUID = %q %v", got, ok)
			}
			if m, _ := db.IdentityMap(ctx); m[idA] != note {
				t.Fatalf("IdentityMap = %v", m)
			}
			if err := db.RenameIdentity(ctx, note, folder+"/b.md"); err != nil {
				t.Fatal(err)
			}
			if got, ok, _ := db.PathByUID(ctx, idA); !ok || got != folder+"/b.md" {
				t.Fatalf("after rename: %q %v", got, ok)
			}
			if err := db.UpsertIdentity(ctx, folder+"/c.md", idB); err != nil {
				t.Fatal(err)
			}
			if err := db.RenameIdentityPrefix(ctx, folder, "moved"); err != nil {
				t.Fatal(err)
			}
			m, _ := db.IdentityMap(ctx)
			if m[idA] != "moved/b.md" || m[idB] != "moved/c.md" {
				t.Fatalf("prefix rename: %v", m)
			}
			if err := db.DeleteIdentity(ctx, "moved/c.md"); err != nil {
				t.Fatal(err)
			}
			if _, ok, _ := db.UIDByPath(ctx, "moved/c.md"); ok {
				t.Fatal("deleted identity still resolves")
			}

			// edit locks
			if _, err := db.AcquireLock(ctx, note, "tab1", 0); err != nil {
				t.Fatal(err)
			}
			if _, err := db.AcquireLock(ctx, note, "tab2", 0); !errors.Is(err, ErrLocked) {
				t.Fatalf("second holder: %v", err)
			}
			if h, _, ok, _ := db.Lock(ctx, note); !ok || h != "tab1" {
				t.Fatalf("Lock = %q %v", h, ok)
			}
			if err := db.ReleaseLock(ctx, note, "tab1"); err != nil {
				t.Fatal(err)
			}

			// content locks
			if err := db.SetLockConfig(ctx, folder+"/", KindFolder, "h", "s"); err != nil {
				t.Fatal(err)
			}
			if err := db.SetLockConfig(ctx, "", KindNotebook, "h0", "s0"); err != nil {
				t.Fatal(err)
			}
			if c, ok, err := db.GetLockConfig(ctx, folder+"/"); err != nil || !ok || c.Path != folder+"/" || c.Hash != "h" {
				t.Fatalf("GetLockConfig = %+v %v %v", c, ok, err)
			}
			all, err := db.LockConfigs(ctx)
			if err != nil || len(all) != 2 || all[0].Path != "" || all[1].Path != folder+"/" {
				t.Fatalf("LockConfigs = %+v %v", all, err)
			}
			for_, err := db.LocksFor(ctx, note)
			if err != nil || len(for_) != 2 || for_[0].Path != "" || for_[1].Path != folder+"/" {
				t.Fatalf("LocksFor = %+v %v", for_, err)
			}
			if _, err := db.CreateSession(ctx, folder+"/", "tok1"); err != nil {
				t.Fatal(err)
			}
			if ps, err := db.SessionPaths(ctx, []string{"tok1"}); err != nil || len(ps) != 1 || ps[0] != folder+"/" {
				t.Fatalf("SessionPaths = %v %v", ps, err)
			}
			if err := db.DeleteLockConfig(ctx, folder+"/"); err != nil {
				t.Fatal(err)
			}
			if ps, _ := db.SessionPaths(ctx, []string{"tok1"}); len(ps) != 0 {
				t.Fatalf("session of a removed lock survived: %v", ps)
			}
			if err := db.DeleteLockConfig(ctx, folder+"/"); !errors.Is(err, ErrNoLockConfig) {
				t.Fatalf("second delete: %v", err)
			}

			// What the file shows.
			_ = db.SetLockConfig(ctx, folder+"/", KindFolder, "h", "s")
			_ = db.UpsertIdentity(ctx, folder+"/d.md", "01ARZ3NDEKTSV4RRFFQ69G5FAV13")
			_, _ = db.AcquireLock(ctx, folder+"/d.md", "tab1", time.Minute)
			_, _ = db.CreateSession(ctx, folder+"/", "tok2")
			if leaked := rawHasMarker(t, db, p); leaked != (mode == "plain") {
				t.Fatalf("%s: marker in the database file = %v", mode, leaked)
			}
		})
	}
}

// A lock stored in plain form (conversion not reached it yet) still applies.
func TestSealedLookupsStillSeePlainRows(t *testing.T) {
	ctx := context.Background()
	db, _ := openNamed(t, nil)
	if err := db.SetLockConfig(ctx, "secret/", KindFolder, "h", "s"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertIdentity(ctx, "secret/a.md", idA); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateSession(ctx, "secret/", "tok"); err != nil {
		t.Fatal(err)
	}
	db.UseNames(testNames(t)) // the key loads before the rows are converted
	if got, err := db.LocksFor(ctx, "secret/a.md"); err != nil || len(got) != 1 || got[0].Path != "secret/" {
		t.Fatalf("plain lock missed: %+v %v", got, err)
	}
	if _, ok, _ := db.GetLockConfig(ctx, "secret/"); !ok {
		t.Fatal("GetLockConfig missed a plain row")
	}
	if uid, ok, _ := db.UIDByPath(ctx, "secret/a.md"); !ok || uid != idA {
		t.Fatal("UIDByPath missed a plain row")
	}
	if ps, _ := db.SessionPaths(ctx, []string{"tok"}); len(ps) != 1 || ps[0] != "secret/" {
		t.Fatalf("plain session path = %v", ps)
	}
}

func TestConvertNamesBothWaysIsIdempotent(t *testing.T) {
	ctx := context.Background()
	db, p := openNamed(t, nil)
	folder := nameMarker + "/"
	_ = db.UpsertIdentity(ctx, folder+"a.md", idA)
	_ = db.SetLockConfig(ctx, folder, KindFolder, "h", "s")
	_, _ = db.AcquireLock(ctx, folder+"a.md", "tab", time.Hour)
	_, _ = db.CreateSession(ctx, folder, "tok")
	_, _ = db.Exec(`INSERT INTO upload_journal(id, filename, size, mime, sha, state, created_at, updated_at)
		VALUES ('j1', '` + nameMarker + `.pdf', 1, 'application/pdf', '', 'pending', 1, 1)`)
	if !rawHasMarker(t, db, p) {
		t.Fatal("precondition: plain database shows the marker")
	}

	db.UseNames(testNames(t))
	n, err := db.ConvertNames(ctx, true)
	if err != nil || n != 5 {
		t.Fatalf("encrypt: %d %v, want 5 rows", n, err)
	}
	if n, err := db.ConvertNames(ctx, true); err != nil || n != 0 {
		t.Fatalf("second encrypt: %d %v", n, err)
	}
	if rawHasMarker(t, db, p) {
		t.Fatal("marker still in the file after conversion")
	}
	if uid, ok, _ := db.UIDByPath(ctx, folder+"a.md"); !ok || uid != idA {
		t.Fatal("identity lost across conversion")
	}
	var fn string
	_ = db.QueryRow(`SELECT filename FROM upload_journal WHERE id='j1'`).Scan(&fn)
	if !crypt.IsSealedName(fn) {
		t.Fatalf("journal filename = %q", fn)
	}
	if got := db.OpenName(fn); got != nameMarker+".pdf" {
		t.Fatalf("OpenName = %q", got)
	}

	if n, err := db.ConvertNames(ctx, false); err != nil || n != 5 {
		t.Fatalf("decrypt: %d %v", n, err)
	}
	if n, err := db.ConvertNames(ctx, false); err != nil || n != 0 {
		t.Fatalf("second decrypt: %d %v", n, err)
	}
	_ = db.QueryRow(`SELECT filename FROM upload_journal WHERE id='j1'`).Scan(&fn)
	if fn != nameMarker+".pdf" {
		t.Fatalf("journal filename after decrypt = %q", fn)
	}
}

func TestLockedDatabaseRefusesPathOperations(t *testing.T) {
	ctx := context.Background()
	db, _ := openNamed(t, nil)
	db.locked = true
	if err := db.UpsertIdentity(ctx, "a.md", idA); !errors.Is(err, crypt.ErrLocked) {
		t.Errorf("UpsertIdentity: %v", err)
	}
	if _, _, err := db.UIDByPath(ctx, "a.md"); !errors.Is(err, crypt.ErrLocked) {
		t.Errorf("UIDByPath: %v", err)
	}
	if _, err := db.AcquireLock(ctx, "a.md", "h", 0); !errors.Is(err, crypt.ErrLocked) {
		t.Errorf("AcquireLock: %v", err)
	}
	if _, err := db.LocksFor(ctx, "a.md"); !errors.Is(err, crypt.ErrLocked) {
		t.Errorf("LocksFor: %v", err)
	}
	if _, err := db.ConvertNames(ctx, true); !errors.Is(err, crypt.ErrLocked) {
		t.Errorf("ConvertNames: %v", err)
	}
	if _, err := db.SealName("x.pdf"); !errors.Is(err, crypt.ErrLocked) {
		t.Errorf("SealName: %v", err)
	}
}

func TestOpenForPicksTheModeFromTheKeyring(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	statePath := filepath.Join(t.TempDir(), "state.db")
	t.Cleanup(func() { crypt.Keys.Disable(root) })

	plain, _, err := OpenFor(ctx, statePath, root)
	if err != nil || plain.names != nil || plain.locked {
		t.Fatalf("plain: %+v %v", plain, err)
	}
	_ = plain.Close()

	crypt.Keys.Enable(root) // encrypted, still locked
	locked, _, err := OpenFor(ctx, statePath, root)
	if err != nil || !locked.locked {
		t.Fatalf("locked: %+v %v", locked, err)
	}
	_ = locked.Close()

	var k crypt.Key
	k[1] = 5
	crypt.Keys.Unlock(root, k)
	open, _, err := OpenFor(ctx, statePath, root)
	if err != nil || open.names == nil || open.locked {
		t.Fatalf("unlocked: %+v %v", open, err)
	}
	if err := open.UpsertIdentity(ctx, nameMarker+".md", idA); err != nil {
		t.Fatal(err)
	}
	if rawHasMarker(t, open, statePath) {
		t.Fatal("OpenFor on an unlocked root still wrote a plain path")
	}
	_ = open.Close()
}
