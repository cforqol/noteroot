package index

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/frontmatter"
	"noteroot/internal/vault"
)

// linkFixture writes n notes, each linking to a shared hub and to its
// successor, and returns the built index.
func linkFixture(t *testing.T, n int) (string, *vault.Vault, *Index) {
	t.Helper()
	root := t.TempDir()
	writeNote(t, root, "hub.md", "---\ntitle: Hub\n---\nhub\n")
	for i := 0; i < n; i++ {
		writeNote(t, root, fmt.Sprintf("n%d.md", i),
			fmt.Sprintf("---\ntitle: Note %d\n---\nsee [[Hub]] and [[Note %d]]\n", i, (i+1)%n))
	}
	v := vault.Open(root)
	idx := openTestIndex(t)
	if _, err := idx.Build(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	return root, v, idx
}

func touch(t *testing.T, root, rel, content string) {
	t.Helper()
	time.Sleep(5 * time.Millisecond)
	writeNote(t, root, rel, content)
}

func updateExamined(t *testing.T, idx *Index, v *vault.Vault) int {
	t.Helper()
	st, err := idx.Update(context.Background(), v)
	if err != nil {
		t.Fatal(err)
	}
	return st.linksExamined
}

func TestUpdate_reconcileExaminesOnlyAffectedRows_independentOfTotalLinks(t *testing.T) {
	var got []int
	for _, n := range []int{50, 100, 200} {
		root, v, idx := linkFixture(t, n)
		// a body-only edit of an unrelated note: same title, same links
		touch(t, root, "n7.md", "---\ntitle: Note 7\n---\nsee [[Hub]] and [[Note 8]] edited\n")
		got = append(got, updateExamined(t, idx, v))
	}
	if got[0] != got[1] || got[1] != got[2] {
		t.Fatalf("rows examined depend on vault size: %v", got)
	}
	// own two links plus the one link whose target is this note's title
	if got[0] > 4 {
		t.Fatalf("examined %d rows for a one-note edit, want a handful", got[0])
	}
}

func TestUpdate_reconcileTitleChangeReResolvesOnlyItsLinks(t *testing.T) {
	ctx := context.Background()
	root, v, idx := linkFixture(t, 100)
	touch(t, root, "n7.md", "---\ntitle: Seven\n---\nsee [[Hub]] and [[Note 8]]\n")
	if ex := updateExamined(t, idx, v); ex > 8 {
		t.Fatalf("examined %d rows", ex)
	}
	out, err := idx.Outgoing(ctx, "n6.md")
	if err != nil {
		t.Fatal(err)
	}
	dead := 0
	for _, l := range out {
		if l.Target == "Note 7" && l.Path == "" {
			dead++
		}
	}
	if dead != 1 {
		t.Fatalf("link to the old title must go dead: %+v", out)
	}
}

func TestUpdate_reconcileDeleteAndRenameMatchFreshBuild(t *testing.T) {
	root, v, idx := linkFixture(t, 30)
	if err := os.Remove(filepath.Join(root, "n3.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "n9.md"), filepath.Join(root, "moved.md")); err != nil {
		t.Fatal(err)
	}
	updateExamined(t, idx, v)
	assertLinksMatchFreshBuild(t, v, idx)
}

func dumpLinks(t *testing.T, idx *Index) []string {
	t.Helper()
	rows, err := idx.db.Query(`SELECT from_path, target, to_path, label FROM links ORDER BY from_path, target`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var a, b, c, d string
		if err := rows.Scan(&a, &b, &c, &d); err != nil {
			t.Fatal(err)
		}
		out = append(out, a+"|"+b+"|"+c+"|"+d)
	}
	return out
}

func assertLinksMatchFreshBuild(t *testing.T, v *vault.Vault, idx *Index) {
	t.Helper()
	fresh := openTestIndex(t)
	if _, err := fresh.Build(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	want, got := dumpLinks(t, fresh), dumpLinks(t, idx)
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("incremental links differ from a fresh build\nwant %v\n got %v", want, got)
	}
}

// A seeded random walk over writes, title and alias changes, id changes,
// renames and deletes: after every Update the stored links must equal
// those of a from-scratch build.
func TestUpdate_reconcileRandomEditsLeaveNoDrift(t *testing.T) {
	rng := rand.New(rand.NewSource(220))
	root := t.TempDir()
	v := vault.Open(root)
	titles := []string{"Alpha", "Beta", "Gamma", "Delta"} // few, so duplicates happen
	aliases := []string{"a1", "a2", "a3"}
	pool := []string{frontmatter.NewID(), frontmatter.NewID(), frontmatter.NewID()} // few, so duplicates happen
	live := map[string]bool{}
	name := func() string { return fmt.Sprintf("d%d/n%d.md", rng.Intn(3), rng.Intn(12)) }
	body := func() string {
		fm := fmt.Sprintf("---\ntitle: %s\n", titles[rng.Intn(len(titles))])
		if rng.Intn(3) == 0 {
			fm += fmt.Sprintf("aliases: [%s]\n", aliases[rng.Intn(len(aliases))])
		}
		if rng.Intn(3) == 0 {
			fm += "id: " + pool[rng.Intn(len(pool))] + "\n"
		}
		fm += "---\n"
		links := ""
		for i := 0; i < 1+rng.Intn(3); i++ {
			switch rng.Intn(5) {
			case 4:
				links += fmt.Sprintf("[[%s]] ", pool[rng.Intn(len(pool))])
			case 0:
				links += fmt.Sprintf("[[%s]] ", titles[rng.Intn(len(titles))])
			case 1:
				links += fmt.Sprintf("[[%s]] ", aliases[rng.Intn(len(aliases))])
			case 2:
				links += fmt.Sprintf("[[d%d/n%d]] ", rng.Intn(3), rng.Intn(12))
			default:
				links += fmt.Sprintf("[[n%d]] ", rng.Intn(12))
			}
		}
		return fm + links + "\n"
	}
	idx := openTestIndex(t)
	for step := 0; step < 120; step++ {
		switch op := rng.Intn(5); {
		case op <= 2:
			p := name()
			touch(t, root, p, body())
			live[p] = true
		case op == 3 && len(live) > 0:
			p := pick(rng, live)
			_ = os.Remove(filepath.Join(root, filepath.FromSlash(p)))
			delete(live, p)
		case len(live) > 0:
			p, q := pick(rng, live), name()
			if live[q] {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(filepath.Join(root, filepath.FromSlash(q))), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(root, filepath.FromSlash(p)), filepath.Join(root, filepath.FromSlash(q))); err != nil {
				t.Fatal(err)
			}
			delete(live, p)
			live[q] = true
		}
		if _, err := idx.Update(context.Background(), v); err != nil {
			t.Fatal(err)
		}
		assertNoLinkDrift(t, idx)
	}
}

// assertNoLinkDrift is the oracle of the old full reconcile: every stored
// row must equal what a resolver built from all docs and the identity map
// of the same index yields. (A fresh build is not an oracle once ids moved:
// the durable identity map remembers bindings a fresh one never saw.)
func assertNoLinkDrift(t *testing.T, idx *Index) {
	t.Helper()
	ctx := context.Background()
	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	docs, err := idx.loadAllDocs(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	idMap, err := idx.st.IdentityMap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resolver := buildResolver(docs, idMap)
	rows, err := tx.QueryContext(ctx, `SELECT from_path, target, to_path FROM links`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var from, target, cur string
		if err := rows.Scan(&from, &target, &cur); err != nil {
			t.Fatal(err)
		}
		if want := resolver[target]; want != cur {
			t.Fatalf("drift: %s -> [[%s]] stored %q, resolver says %q", from, target, cur, want)
		}
	}
}

func pick(rng *rand.Rand, m map[string]bool) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys[rng.Intn(len(keys))]
}

func TestUpdate_reconcileConcurrentReadersDuringUpdates(t *testing.T) {
	ctx := context.Background()
	root, v, idx := linkFixture(t, 40)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for r := 0; r < 3; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_, _ = idx.Backlinks(ctx, "hub.md")
					_, _ = idx.Outgoing(ctx, "n1.md")
				}
			}
		}()
	}
	for i := 0; i < 10; i++ {
		touch(t, root, "n2.md", fmt.Sprintf("---\ntitle: Note 2\n---\nsee [[Hub]] rev %d\n", i))
		updateExamined(t, idx, v)
	}
	close(stop)
	wg.Wait()
	assertLinksMatchFreshBuild(t, v, idx)
}

func TestMigrate_linksIndexesExist(t *testing.T) {
	idx := openTestIndex(t)
	for _, name := range []string{"links_target", "links_to_path"} {
		var n int
		if err := idx.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("index %s missing (n=%d err=%v)", name, n, err)
		}
	}
}

func TestUpdate_reconcileImportLargerThanOneChunkMatchesFreshBuild(t *testing.T) {
	root, v, idx := linkFixture(t, 20)
	for i := 0; i < 2*linkChunk; i++ {
		writeNote(t, root, fmt.Sprintf("bulk/b%d.md", i),
			fmt.Sprintf("---\ntitle: Bulk %d\n---\n[[Hub]] [[Bulk %d]] [[Note 3]]\n", i, (i+7)%(2*linkChunk)))
	}
	if ex := updateExamined(t, idx, v); ex < 2*linkChunk {
		t.Fatalf("examined %d rows, want at least the %d imported notes' links", ex, 2*linkChunk)
	}
	assertLinksMatchFreshBuild(t, v, idx)
}

func TestUpdate_reconcileSurfacesStorageErrors(t *testing.T) {
	for _, tc := range []struct{ name, breakIt string }{
		{"links table gone", `DROP TABLE links`},
		{"docs table gone", `ALTER TABLE docs RENAME TO docs_gone`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, v, idx := linkFixture(t, 5)
			touch(t, root, "n1.md", "---\ntitle: Note 1\n---\nchanged [[Hub]]\n")
			if _, err := idx.db.Exec(tc.breakIt); err != nil {
				t.Fatal(err)
			}
			if _, err := idx.Update(context.Background(), v); err == nil {
				t.Fatal("expected an error, got none")
			}
		})
	}
}

func TestUpdate_reconcileRewriteFailureRollsBack(t *testing.T) {
	root, v, idx := linkFixture(t, 5)
	touch(t, root, "n2.md", "---\ntitle: Renamed Two\n---\nbody\n") // makes n1's link row drift
	if _, err := idx.db.Exec(`CREATE TRIGGER no_rewrite BEFORE UPDATE ON links BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.Update(context.Background(), v); err == nil {
		t.Fatal("expected the rewrite failure to surface")
	}
	var title string
	if err := idx.db.QueryRow(`SELECT title FROM docs WHERE path = 'n2.md'`).Scan(&title); err != nil || title != "Note 2" {
		t.Fatalf("update must roll back as a whole: title=%q err=%v", title, err)
	}
}

func TestTrace_updateReportsLinksExamined(t *testing.T) {
	root, v, idx := linkFixture(t, 10)
	buf := traceLog(t, slog.LevelDebug)
	touch(t, root, "n4.md", "---\ntitle: Note 4\n---\nsee [[Hub]] edited\n")
	st, err := idx.Update(context.Background(), v)
	if err != nil {
		t.Fatal(err)
	}
	line := traceLine(t, buf, "index: update")
	if line["links_examined"] != float64(st.linksExamined) || st.linksExamined == 0 {
		t.Fatalf("log line = %v, stats = %+v", line, st)
	}
	if strings.Contains(buf.String(), "Note 4") {
		t.Fatalf("note titles must not be logged: %s", buf)
	}
}

// writeNoIDNotes fills a vault with notes that carry no frontmatter id.
func writeNoIDNotes(t *testing.T, root string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		writeNote(t, root, fmt.Sprintf("p%d.md", i), fmt.Sprintf("---\ntitle: Plain %d\n---\nbody %d\n", i, i))
	}
}

func updateStats(t *testing.T, idx *Index, v *vault.Vault) Stats {
	t.Helper()
	st, err := idx.Update(context.Background(), v)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestUpdate_noIDVaultRunsFullIdentityPassOnce(t *testing.T) {
	root := t.TempDir()
	writeNoIDNotes(t, root, 20)
	v := vault.Open(root)
	idx := openTestIndex(t)

	if st := updateStats(t, idx, v); !st.identityFullPass {
		t.Fatal("first Update must run the full identity pass")
	}
	if st := updateStats(t, idx, v); st.identityFullPass {
		t.Fatal("unchanged vault without ids re-ran the full identity pass")
	}
	touch(t, root, "p3.md", "---\ntitle: Plain 3\n---\nedited\n")
	if st := updateStats(t, idx, v); st.identityFullPass {
		t.Fatalf("edit in a vault without ids re-ran the full identity pass: %+v", st)
	}
}

func TestUpdate_idsAddedLaterAreSyncedWithoutFullPass(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeNoIDNotes(t, root, 5)
	v := vault.Open(root)
	idx := openTestIndex(t)
	updateStats(t, idx, v)

	id := frontmatter.NewID()
	touch(t, root, "p2.md", "---\nid: "+id+"\ntitle: Plain 2\n---\nnow with an id\n")
	if st := updateStats(t, idx, v); st.identityFullPass {
		t.Fatal("a gained id must go through the incremental path")
	}
	if uid, ok, err := idx.st.UIDByPath(ctx, "p2.md"); err != nil || !ok || uid != id {
		t.Fatalf("UIDByPath = %q,%v,%v want %q,true,nil", uid, ok, err, id)
	}
}

func TestUpdate_recreatedStateDBRunsFullPassAgain(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	id := frontmatter.NewID()
	writeNote(t, root, "a.md", "---\nid: "+id+"\n---\nhas an id\n")
	writeNoIDNotes(t, root, 3)
	v := vault.Open(root)
	dir := t.TempDir()
	ipath, spath := filepath.Join(dir, "index.db"), filepath.Join(dir, "state.db")

	idx, _, err := Open(ctx, ipath, spath)
	if err != nil {
		t.Fatal(err)
	}
	updateStats(t, idx, v)
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(spath + s)
	}
	idx, _, err = Open(ctx, ipath, spath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	if st := updateStats(t, idx, v); !st.identityFullPass {
		t.Fatal("recreated state.db must trigger the full identity pass")
	}
	if uid, ok, err := idx.st.UIDByPath(ctx, "a.md"); err != nil || !ok || uid != id {
		t.Fatalf("identity not backfilled: %q,%v,%v", uid, ok, err)
	}
	if st := updateStats(t, idx, v); st.identityFullPass {
		t.Fatal("full pass repeated after recovery")
	}
}

func TestUpdate_clearedIndexMarkerRunsFullPass(t *testing.T) {
	root := t.TempDir()
	writeNoIDNotes(t, root, 3)
	v := vault.Open(root)
	idx := openTestIndex(t)
	updateStats(t, idx, v)
	if _, err := idx.db.Exec(`DELETE FROM meta WHERE key = ?`, metaIdentitySynced); err != nil {
		t.Fatal(err)
	}
	if st := updateStats(t, idx, v); !st.identityFullPass {
		t.Fatal("missing index marker must trigger the full identity pass")
	}
}

func TestTrace_updateReportsIdentityPass(t *testing.T) {
	root := t.TempDir()
	writeNoIDNotes(t, root, 2)
	v := vault.Open(root)
	idx := openTestIndex(t)
	buf := traceLog(t, slog.LevelDebug)
	updateStats(t, idx, v)
	if line := traceLine(t, buf, "index: update"); line["identity_full_pass"] != true {
		t.Fatalf("log line = %v", line)
	}
	updateStats(t, idx, v)
	if line := traceLine(t, buf, "index: update"); line["identity_full_pass"] != false {
		t.Fatalf("log line = %v", line)
	}
}

func TestUpdate_identityMarkerFailuresSurface(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeNoIDNotes(t, root, 2)
	v := vault.Open(root)
	idx := openTestIndex(t)
	updateStats(t, idx, v)
	// With the index marker set, a state.db that cannot answer the second
	// marker must fail the Update instead of silently skipping the pass.
	_ = idx.st.Close()
	touch(t, root, "p0.md", "---\ntitle: Plain 0\n---\nedited\n")
	if _, err := idx.Update(ctx, v); err == nil {
		t.Fatal("Update must report an unreadable identity marker")
	}
}
