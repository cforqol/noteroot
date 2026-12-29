package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"noteroot/internal/git"
)

func TestNoteAt_readsOnlyANoteBlobBehindItsLocks(t *testing.T) {
	c := newLockClient(t, map[string]string{
		"d/secret.md": "FOLDER-SECRET-BODY\n",
		"open.md":     "open\n",
	})
	dir := vaultWithHistory(t, c.srv)
	commits, _, err := git.LogFile(context.Background(), dir, "open.md", 1, "")
	if err != nil || len(commits) != 1 {
		t.Fatalf("log = %v %v", commits, err)
	}
	h := commits[0].Hash
	at := func(p string) string {
		return "/n/work/note/at?hash=" + h + "&path=" + url.QueryEscape(p)
	}
	if rec := c.do(http.MethodGet, at("open.md"), "", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "open") {
		t.Fatalf("plain read = %d %s", rec.Code, rec.Body)
	}
	if rec := c.setLock("d", "folder", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("lock = %d", rec.Code)
	}
	for name, p := range map[string]string{
		"folder name":      "d",
		"folder slash":     "d/",
		"locked note":      "d/secret.md",
		"dotdot to locked": "open/../d/secret.md",
		"dot to locked":    "./d/secret.md",
		"root":             ".",
		"colon":            ":d/secret.md",
		"dash":             "-p",
		"git dir":          ".git/config",
	} {
		rec := c.do(http.MethodGet, at(p), "", nil)
		if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "FOLDER-SECRET") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestNoteDiff_aFolderPathDoesNotLeakALockedFolder(t *testing.T) {
	c := newLockClient(t, map[string]string{"d/secret.md": "FOLDER-SECRET-BODY\n", "open.md": "open\n"})
	dir := vaultWithHistory(t, c.srv)
	commits, _, _ := git.LogFile(context.Background(), dir, "open.md", 1, "")
	h := commits[0].Hash
	if rec := c.setLock("d", "folder", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("lock = %d", rec.Code)
	}
	for _, p := range []string{"d", "d/", "./d", "open/../d"} {
		rec := c.do(http.MethodGet, "/n/work/note/diff?from="+h+"%5E&to="+h+"&path="+url.QueryEscape(p), "", nil)
		if strings.Contains(rec.Body.String(), "FOLDER-SECRET") {
			t.Errorf("diff %q leaks a locked folder: %d %s", p, rec.Code, rec.Body)
		}
		rec = c.do(http.MethodGet, "/n/work/note/history?path="+url.QueryEscape(p), "", nil)
		if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"hash"`) {
			t.Errorf("history %q of a locked folder: %d %s", p, rec.Code, rec.Body)
		}
	}
}
