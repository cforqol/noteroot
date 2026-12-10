package userprefs

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newStore(path string) *Store { return New(path, nil) }

func TestHiddenSections_defaultsToNone(t *testing.T) {
	s := newStore(filepath.Join(t.TempDir(), "user-prefs.json"))
	got, err := s.HiddenSections("alice")
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v; want empty", got, err)
	}
}

func TestSetHiddenSections_roundTripsPerUser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-prefs.json")
	s := newStore(path)
	if _, err := s.SetHiddenSections("alice", []string{"tags", "daily-notes"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetHiddenSections("bob", []string{"collections"}); err != nil {
		t.Fatal(err)
	}
	// A fresh store on the same file sees the saved values: they are on disk.
	got, err := newStore(path).HiddenSections("alice")
	if err != nil || len(got) != 2 || got[0] != "daily-notes" || got[1] != "tags" {
		t.Fatalf("alice = %v, %v; want sorted [daily-notes tags]", got, err)
	}
	got, _ = newStore(path).HiddenSections("bob")
	if len(got) != 1 || got[0] != "collections" {
		t.Fatalf("bob = %v", got)
	}
}

func TestSetHiddenSections_refusesTrash(t *testing.T) {
	s := newStore(filepath.Join(t.TempDir(), "user-prefs.json"))
	_, err := s.SetHiddenSections("alice", []string{"tags", "trash"})
	if !errors.Is(err, ErrTrashPinned) {
		t.Fatalf("err = %v; want ErrTrashPinned", err)
	}
	got, _ := s.HiddenSections("alice")
	if len(got) != 0 {
		t.Fatalf("a refused write must change nothing, got %v", got)
	}
}

func TestSetHiddenSections_rejectsBadIDs(t *testing.T) {
	s := newStore(filepath.Join(t.TempDir(), "user-prefs.json"))
	for _, bad := range []string{"", "Tags", "a b", "../x", "x_y", "a-very-long-section-name-that-goes-on-and-on"} {
		if _, err := s.SetHiddenSections("alice", []string{bad}); !errors.Is(err, ErrBadSection) {
			t.Errorf("%q: err = %v; want ErrBadSection", bad, err)
		}
	}
	many := make([]string, MaxHidden+1)
	for i := range many {
		many[i] = "s" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	if _, err := s.SetHiddenSections("alice", many); !errors.Is(err, ErrBadSection) {
		t.Errorf("too many: err = %v; want ErrBadSection", err)
	}
}

func TestSetHiddenSections_dedupesAndKeepsUnknown(t *testing.T) {
	s := newStore(filepath.Join(t.TempDir(), "user-prefs.json"))
	got, err := s.SetHiddenSections("alice", []string{"tags", "tags", "future-section"})
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestHiddenSections_corruptFileDegradesToEmptyAndStripsTrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-prefs.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newStore(path)
	if got, err := s.HiddenSections("alice"); err != nil || len(got) != 0 {
		t.Fatalf("corrupt: %v, %v", got, err)
	}
	// A hand-edited file naming trash never hides it.
	if err := os.WriteFile(path, []byte(`{"alice":{"hiddenSections":["trash","tags"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ := s.HiddenSections("alice")
	if len(got) != 1 || got[0] != "tags" {
		t.Fatalf("got %v; want [tags]", got)
	}
}

func TestSetHiddenSections_concurrentUsersKeepBoth(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-prefs.json")
	users := make([]string, 40)
	for i := range users {
		users[i] = "user" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	var wg sync.WaitGroup
	for _, u := range users {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// one Store per call, as a handler that builds it per request does
			if _, err := New(path, nil).SetHiddenSections(u, []string{"tags"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for _, u := range users {
		if got, _ := newStore(path).HiddenSections(u); len(got) != 1 {
			t.Errorf("%s lost its write: %v", u, got)
		}
	}
}

func TestSetHiddenSections_writeFailureIsReported(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s := newStore(filepath.Join(blocker, "user-prefs.json"))
	if _, err := s.SetHiddenSections("alice", []string{"tags"}); err == nil {
		t.Fatal("want an error when the file cannot be written")
	}
}

func TestHiddenSections_unreadableFileIsAnError(t *testing.T) {
	dir := t.TempDir()
	// A directory where the file should be: not "missing", not corrupt JSON.
	path := filepath.Join(dir, "user-prefs.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := newStore(path).HiddenSections("alice"); err == nil {
		t.Fatal("want an error for an unreadable file")
	}
}

func TestSetHiddenSections_damagedFileIsKeptAsideAndLogged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-prefs.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	s := New(path, slog.New(slog.NewTextHandler(&buf, nil)))
	if _, err := s.SetHiddenSections("alice", []string{"tags"}); err != nil {
		t.Fatal(err)
	}
	asides, _ := filepath.Glob(path + ".damaged-*")
	if len(asides) != 1 {
		t.Fatalf("want one damaged copy, got %v", asides)
	}
	kept, err := os.ReadFile(asides[0])
	if err != nil || string(kept) != "{not json" {
		t.Fatalf("the damaged file was not kept: %q, %v", kept, err)
	}
	if !strings.Contains(buf.String(), "set aside") || strings.Contains(buf.String(), "alice") {
		t.Errorf("log = %s", buf.String())
	}
	if got, _ := s.HiddenSections("alice"); len(got) != 1 {
		t.Errorf("new value not saved: %v", got)
	}
}

func TestSetHiddenSections_damagedFileThatCannotBeMovedFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "user-prefs.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A non-empty directory is in the way of the rename target.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	if _, err := newStore(path).SetHiddenSections("alice", []string{"tags"}); err == nil {
		t.Fatal("want an error when the damaged file cannot be kept")
	}
}

func TestSetHiddenSections_twoDamagedFilesAreBothKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user-prefs.json")
	s := newStore(path)
	for i := 0; i < 2; i++ {
		if err := os.WriteFile(path, []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SetHiddenSections("alice", []string{"tags"}); err != nil {
			t.Fatal(err)
		}
	}
	if asides, _ := filepath.Glob(path + ".damaged-*"); len(asides) != 2 {
		t.Fatalf("want two damaged copies, got %v", asides)
	}
}
