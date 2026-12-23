package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
)

// The fake decodes the URL path once and stores by the decoded name, like a
// real S3 server: a key must come back out under exactly the name it went
// in with (#370).

var awkwardKeys = []string{
	"p/my%20note.md", // an already percent-encoded segment (Keyspace.VaultPath)
	"p/sp ace.md",
	"p/é/ünï.md",
	"p/100%.md",
	"p/a+b.md",
	"p/h#x.md",
	"p/q?x=1&y=2.md",
	"p/semi;col,on=eq@at.md",
	"p/(paren)!*'.md",
	"p/%2F%25.md",
}

func putS(t *testing.T, s objstore.Store, key, body string) {
	t.Helper()
	if err := s.Put(context.Background(), key, bytes.NewReader([]byte(body)), int64(len(body))); err != nil {
		t.Fatalf("put %q: %v", key, err)
	}
}

func getS(t *testing.T, s objstore.Store, key string) (string, error) {
	t.Helper()
	rc, err := s.Get(context.Background(), key)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	b, _ := io.ReadAll(rc)
	return string(b), nil
}

func TestS3_namesRoundTripAndAreStoredUnderTheExactKey(t *testing.T) {
	ctx := context.Background()
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)

	for _, k := range awkwardKeys {
		putS(t, s, k, "body of "+k)
	}
	want := append([]string(nil), awkwardKeys...)
	got := f.Keys()
	if len(got) != len(want) {
		t.Fatalf("stored %q, want %d keys", got, len(want))
	}
	for _, k := range want {
		if _, ok := f.Object(k); !ok {
			t.Errorf("not stored under the exact name %q (have %q)", k, got)
		}
	}
	for _, k := range awkwardKeys {
		if b, err := getS(t, s, k); err != nil || b != "body of "+k {
			t.Errorf("get %q = %q, %v", k, b, err)
		}
		info, err := s.Head(ctx, k)
		if err != nil || info.Key != k || info.Size != int64(len("body of "+k)) {
			t.Errorf("head %q = %+v, %v", k, info, err)
		}
	}
	listed := map[string]bool{}
	pg, err := s.List(ctx, "p/", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range pg.Items {
		listed[it.Key] = true
		if _, err := s.Head(ctx, it.Key); err != nil {
			t.Errorf("a listed key %q does not head: %v", it.Key, err)
		}
	}
	for _, k := range awkwardKeys {
		if !listed[k] {
			t.Errorf("%q missing from the listing %v", k, listed)
		}
	}
	// a prefix that needs escaping lists by its decoded form
	pg, err = s.List(ctx, "p/my%20", "", 0)
	if err != nil || len(pg.Items) != 1 || pg.Items[0].Key != "p/my%20note.md" {
		t.Errorf("prefix list = %+v, %v", pg, err)
	}
	for _, k := range awkwardKeys {
		if err := s.Delete(ctx, k); err != nil {
			t.Errorf("delete %q: %v", k, err)
		}
		if _, err := s.Head(ctx, k); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("%q survived its delete: %v", k, err)
		}
	}
	if left := f.Keys(); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}

func TestS3_distinctSpellingsAreDistinctObjects(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	putS(t, s, "p/a%20b.md", "encoded")
	if _, err := getS(t, s, "p/a b.md"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("a b.md answered for a%%20b.md: %v", err)
	}
	putS(t, s, "p/a b.md", "plain")
	if b, _ := getS(t, s, "p/a%20b.md"); b != "encoded" {
		t.Fatalf("got %q", b)
	}
	if b, _ := getS(t, s, "p/a b.md"); b != "plain" {
		t.Fatalf("got %q", b)
	}
}

func TestS3_vaultKeysRoundTrip(t *testing.T) {
	ks, err := objstore.NewKeyspace("0000000000000000000000000000000a", "work")
	if err != nil {
		t.Fatal(err)
	}
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	for _, rel := range []string{"sub dir/my note.md", "ünï/100%.md", "a%20b.md", "x#y?z+w.md"} {
		k, err := ks.VaultPath(rel)
		if err != nil {
			t.Fatal(err)
		}
		putS(t, s, k, rel)
		if _, ok := f.Object(k); !ok {
			t.Errorf("%q not stored as %q: %q", rel, k, f.Keys())
		}
		if b, err := getS(t, s, k); err != nil || b != rel {
			t.Errorf("%q: %q %v", rel, b, err)
		}
	}
}

// --- legacy names -------------------------------------------------------

// legacy stores an object the way releases before #370 did: the encoded key
// went into the URL unescaped, so the server kept its decoded form.
func legacy(t *testing.T, s objstore.Store, decoded, body string) {
	t.Helper()
	putS(t, s, decoded, body)
}

func TestS3_legacyDecodedObjectIsStillReadable(t *testing.T) {
	ctx := context.Background()
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	legacy(t, s, "p/my note é.md", "old")

	const key = "p/my%20note%20%C3%A9.md"
	if b, err := getS(t, s, key); err != nil || b != "old" {
		t.Fatalf("get fell back to %q, %v", b, err)
	}
	info, err := s.Head(ctx, key)
	if err != nil || info.Size != 3 || info.Key != key {
		t.Fatalf("head %+v, %v", info, err)
	}
	// the exact key wins when both exist
	putS(t, s, key, "new")
	if b, _ := getS(t, s, key); b != "new" {
		t.Fatalf("exact key lost to the legacy copy: %q", b)
	}
}

func TestS3_rewriteGoesToTheExactKeyAndRetiresTheLegacyCopy(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	legacy(t, s, "p/my note.md", "old")
	putS(t, s, "p/my%20note.md", "new")
	keys := f.Keys()
	if len(keys) != 1 || keys[0] != "p/my%20note.md" {
		t.Fatalf("keys %q, want only the exact key", keys)
	}
	if b, _ := getS(t, s, "p/my%20note.md"); b != "new" {
		t.Fatalf("got %q", b)
	}
}

func TestS3_aFailedRewriteKeepsTheLegacyCopyAsTheOnlyCopy(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	legacy(t, s, "p/my note.md", "old")
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	if err := s.Put(context.Background(), "p/my%20note.md", strings.NewReader("new"), 3); err == nil {
		t.Fatal("put succeeded")
	}
	f.Inject = nil
	if b, err := getS(t, s, "p/my%20note.md"); err != nil || b != "old" {
		t.Fatalf("the legacy copy was lost: %q %v", b, err)
	}
}

func TestS3_deleteRemovesBothSoADeletedNoteDoesNotReturn(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	legacy(t, s, "p/my note.md", "old")
	putS(t, s, "p/my%20note.md", "new")
	legacy(t, s, "p/my note.md", "old again") // a stale copy reappears
	if err := s.Delete(context.Background(), "p/my%20note.md"); err != nil {
		t.Fatal(err)
	}
	if k := f.Keys(); len(k) != 0 {
		t.Fatalf("left %q", k)
	}
	if _, err := getS(t, s, "p/my%20note.md"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("a deleted note came back: %v", err)
	}
}

func TestS3_noFallbackWithoutAPercentEscape(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	var reqs atomic.Int32
	f.Inject = func(*http.Request) int { reqs.Add(1); return 0 }
	for _, k := range []string{"p/plain.md", "p/with space.md", "p/100%zz.md", "p/trailing%"} {
		reqs.Store(0)
		if _, err := getS(t, s, k); !errors.Is(err, objstore.ErrNotFound) {
			t.Fatalf("%q: %v", k, err)
		}
		if n := reqs.Load(); n != 1 {
			t.Errorf("%q cost %d requests, want 1 (no legacy lookup)", k, n)
		}
	}
	// a miss on an escaped key costs exactly one more request
	reqs.Store(0)
	if _, err := getS(t, s, "p/a%20b.md"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatal(err)
	}
	if n := reqs.Load(); n != 2 {
		t.Errorf("escaped miss cost %d requests, want 2", n)
	}
}

func TestS3_fallbackSkipsKeysThatDoNotDecodeToADifferentValidKey(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	// %00 would decode to a NUL and %5C to a backslash: neither is a valid
	// key, so no legacy name exists and there is no second lookup.
	var reqs atomic.Int32
	f.Inject = func(*http.Request) int { reqs.Add(1); return 0 }
	for _, k := range []string{"p/a%00b.md", "p/a%5Cb.md"} {
		reqs.Store(0)
		if _, err := s.Head(context.Background(), k); !errors.Is(err, objstore.ErrNotFound) {
			t.Fatalf("%q: %v", k, err)
		}
		if n := reqs.Load(); n != 1 {
			t.Errorf("%q cost %d requests, want 1", k, n)
		}
	}
}

// --- legacy fallback must never alias two current notes -----------------

func vaultKey(t *testing.T, rel string) string {
	t.Helper()
	ks, err := objstore.NewKeyspace("0000000000000000000000000000000a", "work")
	if err != nil {
		t.Fatal(err)
	}
	k, err := ks.VaultPath(rel)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestS3_deleteOrOverwriteOfOneNoteLeavesTheLookalikeIntact(t *testing.T) {
	ctx := context.Background()
	spaced, pct := vaultKey(t, "a b.md"), vaultKey(t, "a%20b.md")
	for _, victim := range []string{"spaced", "pct"} {
		for _, op := range []string{"delete", "put"} {
			f := objstoretest.NewFakeS3("bkt")
			s := newS3(t, f)
			putS(t, s, spaced, "SPACED")
			putS(t, s, pct, "PCT")
			vk, other, otherBody := spaced, pct, "PCT"
			if victim == "pct" {
				vk, other, otherBody = pct, spaced, "SPACED"
			}
			if op == "delete" {
				if err := s.Delete(ctx, vk); err != nil {
					t.Fatal(err)
				}
			} else {
				putS(t, s, vk, "NEW")
			}
			if b, err := getS(t, s, other); err != nil || b != otherBody {
				t.Errorf("%s %s: the other note is %q, %v", op, victim, b, err)
			}
			f.Close()
		}
	}
}

func TestS3_absentNoteDoesNotAnswerWithTheLookalike(t *testing.T) {
	ctx := context.Background()
	spaced, pct := vaultKey(t, "a b.md"), vaultKey(t, "a%20b.md")
	for _, c := range []struct{ have, ask string }{{spaced, pct}, {pct, spaced}} {
		f := objstoretest.NewFakeS3("bkt")
		s := newS3(t, f)
		putS(t, s, c.have, "x")
		if _, err := getS(t, s, c.ask); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("get %q: %v", c.ask, err)
		}
		if _, err := s.Head(ctx, c.ask); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("head %q: %v", c.ask, err)
		}
		f.Close()
	}
}

func TestS3_legacyReadOfAnOldDecodedNameViaVaultKey(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	k := vaultKey(t, "my note.md")
	old, _ := url.PathUnescape(k)
	legacy(t, s, old, "old")
	if b, err := getS(t, s, k); err != nil || b != "old" {
		t.Fatalf("got %q, %v", b, err)
	}
}

func TestS3_noTwoDistinctNotesEverAlias(t *testing.T) {
	ctx := context.Background()
	names := []string{
		"a b.md", "a%20b.md", "a%2520b.md", "a+b.md", "a%2Bb.md", "é.md", "%C3%A9.md",
		"h#x.md", "h%23x.md", "q?x.md", "q%3Fx.md", "100%.md", "100%25.md",
		"dots..md", "dots.", "dots..", "d/a b.md", "d/a%20b.md", "d%2Fa b.md", "%.md", "%%.md",
	}
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	keys := map[string]string{}
	for _, n := range names {
		keys[n] = vaultKey(t, n)
	}
	for _, n := range names {
		putS(t, s, keys[n], "body:"+n)
	}
	// absent ones answer not-found: probe every spelling before it is written
	f2 := objstoretest.NewFakeS3("bkt")
	defer f2.Close()
	s2 := newS3(t, f2)
	for i, n := range names {
		putS(t, s2, keys[n], "body:"+n)
		for _, m := range names[i+1:] {
			if _, err := getS(t, s2, keys[m]); !errors.Is(err, objstore.ErrNotFound) {
				t.Errorf("%q answered for absent %q: %v", n, m, err)
			}
			if _, err := s2.Head(ctx, keys[m]); !errors.Is(err, objstore.ErrNotFound) {
				t.Errorf("%q headed for absent %q: %v", n, m, err)
			}
		}
	}
	// deleting each note leaves every other one intact
	for _, victim := range names {
		if err := s.Delete(ctx, keys[victim]); err != nil {
			t.Fatal(err)
		}
		delete(keys, victim)
		for n, k := range keys {
			if b, err := getS(t, s, k); err != nil || b != "body:"+n {
				t.Fatalf("deleting %q damaged %q: %q %v", victim, n, b, err)
			}
		}
	}
}

func TestS3_aFailedLegacyDeleteDoesNotFailADeleteThatSucceeded(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	k := vaultKey(t, "my note.md")
	putS(t, s, k, "new")
	var n atomic.Int32
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodDelete && n.Add(1) == 2 {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	if err := s.Delete(context.Background(), k); err != nil {
		t.Fatalf("delete failed after the exact key went: %v", err)
	}
	if n.Load() != 2 {
		t.Fatalf("legacy delete not attempted: %d", n.Load())
	}
}
