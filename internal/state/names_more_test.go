package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

func TestLockedDatabaseRefusesEveryPathReader(t *testing.T) {
	ctx := context.Background()
	db, _ := openNamed(t, nil)
	db.locked = true
	v := newTestVault(t)
	checks := map[string]error{}
	_, err := db.SyncIdentityFromVault(ctx, v)
	checks["SyncIdentityFromVault"] = err
	_, err = db.SyncIdentityPaths(ctx, map[string]string{"a.md": idA}, nil)
	checks["SyncIdentityPaths"] = err
	_, err = db.IdentityMap(ctx)
	checks["IdentityMap"] = err
	_, _, err = db.PathByUID(ctx, idA)
	checks["PathByUID"] = err
	checks["DeleteIdentity"] = db.DeleteIdentity(ctx, "a.md")
	checks["RenameIdentity"] = db.RenameIdentity(ctx, "a.md", "b.md")
	checks["RenameIdentityPrefix"] = db.RenameIdentityPrefix(ctx, "a", "b")
	checks["SetLockConfig"] = db.SetLockConfig(ctx, "a/", KindFolder, "h", "s")
	_, _, err = db.GetLockConfig(ctx, "a/")
	checks["GetLockConfig"] = err
	checks["DeleteLockConfig"] = db.DeleteLockConfig(ctx, "a/")
	_, err = db.LockConfigs(ctx)
	checks["LockConfigs"] = err
	_, err = db.CreateSession(ctx, "a/", "tok")
	checks["CreateSession"] = err
	_, err = db.SessionPaths(ctx, nil)
	checks["SessionPaths"] = err
	_, _, _, err = db.Lock(ctx, "a.md")
	checks["Lock"] = err
	checks["ReleaseLock"] = db.ReleaseLock(ctx, "a.md", "h")
	for name, err := range checks {
		if !errors.Is(err, crypt.ErrLocked) {
			t.Errorf("%s on a locked database: %v, want ErrLocked", name, err)
		}
	}
}

func TestSealedIdentityFromVaultAndPaths(t *testing.T) {
	ctx := context.Background()
	db, p := openNamed(t, testNames(t))
	v := newTestVault(t)
	writeVaultFile(t, v, nameMarker+"/a.md", "---\nid: "+idA+"\n---\nbody\n")
	writeVaultFile(t, v, "b.md", "---\nid: "+idB+"\n---\nbody\n")
	if n, err := db.SyncIdentityFromVault(ctx, v); err != nil || n != 2 {
		t.Fatalf("sync = %d %v", n, err)
	}
	if n, err := db.SyncIdentityFromVault(ctx, v); err != nil || n != 0 {
		t.Fatalf("second sync wrote %d %v", n, err)
	}
	if uid, ok, _ := db.UIDByPath(ctx, nameMarker+"/a.md"); !ok || uid != idA {
		t.Fatal("sealed identity not found by path")
	}
	if rawHasMarker(t, db, p) {
		t.Fatal("vault sync wrote a plain path")
	}
	if err := os.Remove(filepath.Join(v.Root(), "b.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SyncIdentityFromVault(ctx, v); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.PathByUID(ctx, idB); ok {
		t.Fatal("gone path survived the prune")
	}
	if n, err := db.SyncIdentityPaths(ctx, map[string]string{"c.md": "01ARZ3NDEKTSV4RRFFQ69G5FAV19", "d.md": ""}, []string{nameMarker + "/a.md"}); err != nil || n != 1 {
		t.Fatalf("paths = %d %v", n, err)
	}
	if _, ok, _ := db.UIDByPath(ctx, nameMarker+"/a.md"); ok {
		t.Fatal("deleted sealed identity still resolves")
	}
}

// A rename whose target already exists is skipped, sealed or not.
func TestRenameIdentityPrefixSkipsExistingTargetWhenSealed(t *testing.T) {
	ctx := context.Background()
	db, _ := openNamed(t, testNames(t))
	_ = db.UpsertIdentity(ctx, "old/a.md", idA)
	_ = db.UpsertIdentity(ctx, "new/a.md", idB)
	_ = db.UpsertIdentity(ctx, "other/x.md", "01ARZ3NDEKTSV4RRFFQ69G5FAV17")
	if err := db.RenameIdentityPrefix(ctx, "old", "new"); err != nil {
		t.Fatal(err)
	}
	m, _ := db.IdentityMap(ctx)
	if m[idA] != "old/a.md" || m[idB] != "new/a.md" {
		t.Fatalf("existing target overwritten: %v", m)
	}
}

func TestConvertNamesNeedsAKeyAndFailsOnForeignRows(t *testing.T) {
	ctx := context.Background()
	db, _ := openNamed(t, nil)
	if _, err := db.ConvertNames(ctx, true); err == nil {
		t.Fatal("conversion without a codec succeeded")
	}
	// A row sealed under another key cannot be turned back to plain.
	var other crypt.Key
	other[0] = 99
	_ = db.UpsertIdentity(ctx, "a.md", idA)
	db.UseNames(crypt.NewPathCodec(other))
	if _, err := db.ConvertNames(ctx, true); err != nil {
		t.Fatal(err)
	}
	db.UseNames(testNames(t))
	if _, err := db.ConvertNames(ctx, false); err == nil {
		t.Fatal("a row sealed under a different key was decoded")
	}
}

func TestDecKeepsUnreadableValues(t *testing.T) {
	db, _ := openNamed(t, testNames(t))
	if got := db.dec("nrn1:garbage"); got != "nrn1:garbage" {
		t.Errorf("unreadable sealed value = %q", got)
	}
	if got := db.dec("plain.md"); got != "plain.md" {
		t.Errorf("plain value = %q", got)
	}
}

func TestSealedEditLocksAndContentLockReplace(t *testing.T) {
	ctx := context.Background()
	db, p := openNamed(t, testNames(t))
	if _, err := db.AcquireLock(ctx, nameMarker+".md", "tab", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AcquireLock(ctx, nameMarker+".md", "tab", time.Minute); err != nil {
		t.Fatalf("refresh by the same holder: %v", err)
	}
	// Setting a lock twice replaces it, sealed or not.
	_ = db.SetLockConfig(ctx, nameMarker+"/", KindFolder, "h1", "s1")
	_ = db.SetLockConfig(ctx, nameMarker+"/", KindFolder, "h2", "s2")
	c, ok, _ := db.GetLockConfig(ctx, nameMarker+"/")
	all, _ := db.LockConfigs(ctx)
	if !ok || c.Hash != "h2" || len(all) != 1 {
		t.Fatalf("replace: %+v %v rows=%d", c, ok, len(all))
	}
	if _, ok, _ := db.GetLockConfig(ctx, "missing/"); ok {
		t.Fatal("missing lock found")
	}
	if rawHasMarker(t, db, p) {
		t.Fatal("marker in file")
	}
}

// Every path operation reports a database failure instead of hiding it.
func TestSealedOperationsReportDatabaseFailures(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"plain", "sealed"} {
		var names Names
		if mode == "sealed" {
			names = testNames(t)
		}
		db, _ := openNamed(t, names)
		_ = db.Close()
		fails := map[string]bool{}
		fails["UpsertIdentity"] = db.UpsertIdentity(ctx, "a.md", idA) != nil
		_, _, err := db.UIDByPath(ctx, "a.md")
		fails["UIDByPath"] = err != nil
		_, _, err = db.PathByUID(ctx, idA)
		fails["PathByUID"] = err != nil
		_, err = db.IdentityMap(ctx)
		fails["IdentityMap"] = err != nil
		fails["DeleteIdentity"] = db.DeleteIdentity(ctx, "a.md") != nil
		fails["RenameIdentity"] = db.RenameIdentity(ctx, "a.md", "b.md") != nil
		fails["RenameIdentityPrefix"] = db.RenameIdentityPrefix(ctx, "a", "b") != nil
		_, err = db.SyncIdentityFromVault(ctx, newTestVault(t))
		fails["SyncIdentityFromVault"] = err != nil
		_, err = db.SyncIdentityPaths(ctx, map[string]string{"a.md": idA}, nil)
		fails["SyncIdentityPaths"] = err != nil
		fails["SetLockConfig"] = db.SetLockConfig(ctx, "a/", KindFolder, "h", "s") != nil
		_, _, err = db.GetLockConfig(ctx, "a/")
		fails["GetLockConfig"] = err != nil
		fails["DeleteLockConfig"] = db.DeleteLockConfig(ctx, "a/") != nil
		_, err = db.LockConfigs(ctx)
		fails["LockConfigs"] = err != nil
		_, err = db.LocksFor(ctx, "a/b.md")
		fails["LocksFor"] = err != nil
		_, err = db.CreateSession(ctx, "a/", "t")
		fails["CreateSession"] = err != nil
		_, err = db.SessionPaths(ctx, []string{"t"})
		fails["SessionPaths"] = err != nil
		_, err = db.AcquireLock(ctx, "a.md", "h", 0)
		fails["AcquireLock"] = err != nil
		_, _, _, err = db.Lock(ctx, "a.md")
		fails["Lock"] = err != nil
		fails["ReleaseLock"] = db.ReleaseLock(ctx, "a.md", "h") != nil
		if mode == "sealed" {
			_, err = db.ConvertNames(ctx, true)
			fails["ConvertNames"] = err != nil
		}
		for name, failed := range fails {
			if !failed {
				t.Errorf("%s/%s: no error from a closed database", mode, name)
			}
		}
	}
}
