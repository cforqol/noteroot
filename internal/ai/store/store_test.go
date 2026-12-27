package store

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ai")
	s, err := Open(dir, "work")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}

func chunk(path string, ord int, hash string, vec ...float32) Chunk {
	return Chunk{
		Path: path, Ordinal: ord, ByteStart: ord * 100, ByteEnd: ord*100 + 50, LineStart: ord*5 + 1, LineEnd: ord*5 + 3,
		Breadcrumb: path + " > H", Title: "T", Tags: []string{"a", "b"}, Text: "text of " + hash, Hash: hash,
		ETag: "etag-" + path, Model: "m1", Vec: vec,
	}
}

func fstate(path string, n int) FileState {
	return FileState{Path: path, ETag: "etag-" + path, Size: 10, MTime: 20, Status: StatusIndexed, Chunks: n, ModelID: "m1"}
}

func TestOpen_layoutPermissionsAndSchemaVersion(t *testing.T) {
	s, dir := open(t)
	if _, err := s.ReplaceFile(fstate("a.md", 1), []Chunk{chunk("a.md", 0, "h1", 1, 2)}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v %v", fi, err)
	}
	for _, name := range []string{"ai-work.db", "ai-work.db-wal"} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v", name, fi.Mode().Perm())
		}
	}
	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q %v", mode, err)
	}
	var v int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != SchemaVersion {
		t.Errorf("user_version = %d %v", v, err)
	}
	for _, tbl := range []string{"chunk", "file_state", "run", "ledger"} {
		var n int
		if err := s.db.QueryRow("SELECT count(*) FROM " + tbl).Scan(&n); err != nil {
			t.Errorf("table %s: %v", tbl, err)
		}
	}
}

func TestOpen_refusesNewerSchemaAndBadSlug(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ai")
	s, err := Open(dir, "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, err := Open(dir, "work"); !errors.Is(err, ErrNewerSchema) {
		t.Errorf("newer schema: %v", err)
	}
	for _, slug := range []string{"", "../x", "a/b", ".hidden", "a b", "x\x00"} {
		if _, err := Open(dir, slug); err == nil {
			t.Errorf("slug %q accepted", slug)
		}
	}
}

func TestReplaceFile_roundTripAndReplacement(t *testing.T) {
	s, _ := open(t)
	got, err := s.ReplaceFile(fstate("a.md", 2), []Chunk{chunk("a.md", 0, "h0", 1, 0), chunk("a.md", 1, "h1", 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID == 0 || got[0].ID == got[1].ID {
		t.Fatalf("ids = %+v", got)
	}
	back, err := s.ChunksByID([]int64{got[1].ID, got[0].ID, 999})
	if err != nil || len(back) != 2 {
		t.Fatalf("ChunksByID = %v %v", back, err)
	}
	c := back[got[1].ID]
	want := chunk("a.md", 1, "h1", 0, 1)
	want.ID = got[1].ID
	if !reflect.DeepEqual(c, want) {
		t.Errorf("chunk = %+v\nwant  %+v", c, want)
	}
	// Replacing the file leaves only the new chunks, in one transaction.
	if _, err := s.ReplaceFile(fstate("a.md", 1), []Chunk{chunk("a.md", 0, "h9", 5, 5)}); err != nil {
		t.Fatal(err)
	}
	files, chunks, err := s.Counts()
	if err != nil || files != 1 || chunks != 1 {
		t.Errorf("counts = %d %d %v", files, chunks, err)
	}
	st, err := s.States()
	if err != nil || st["a.md"].Chunks != 1 || st["a.md"].Status != StatusIndexed || st["a.md"].ModelID != "m1" {
		t.Errorf("states = %+v %v", st, err)
	}
}

func TestReplaceFile_failureRollsBack(t *testing.T) {
	s, _ := open(t)
	if _, err := s.ReplaceFile(fstate("a.md", 1), []Chunk{chunk("a.md", 0, "h0", 1, 0)}); err != nil {
		t.Fatal(err)
	}
	dup := []Chunk{chunk("a.md", 0, "same", 1, 1), chunk("a.md", 0, "same", 1, 1)}
	if _, err := s.ReplaceFile(fstate("a.md", 2), dup); err == nil {
		t.Fatal("duplicate (path, byte_start, hash) accepted")
	}
	if _, n, _ := s.Counts(); n != 1 {
		t.Errorf("rolled back state has %d chunks", n)
	}
}

func TestReplaceFile_skipStateDropsChunks(t *testing.T) {
	s, _ := open(t)
	if _, err := s.ReplaceFile(fstate("a.md", 1), []Chunk{chunk("a.md", 0, "h0", 1, 0)}); err != nil {
		t.Fatal(err)
	}
	skip := FileState{Path: "a.md", ETag: "e2", Size: 3, MTime: 4, Status: "skip:ai_generated"}
	if _, err := s.ReplaceFile(skip, nil); err != nil {
		t.Fatal(err)
	}
	files, chunks, _ := s.Counts()
	if files != 1 || chunks != 0 {
		t.Errorf("counts = %d %d", files, chunks)
	}
}

func TestVectorsByHashAndLoadVectors(t *testing.T) {
	s, _ := open(t)
	if _, err := s.ReplaceFile(fstate("a.md", 2), []Chunk{chunk("a.md", 0, "h0", 1, 2, 3), chunk("a.md", 1, "h1", 4, 5, 6)}); err != nil {
		t.Fatal(err)
	}
	m, err := s.VectorsByHash("a.md", "m1")
	if err != nil || len(m) != 2 || !reflect.DeepEqual(m["h1"], []float32{4, 5, 6}) {
		t.Errorf("VectorsByHash = %v %v", m, err)
	}
	if m, _ := s.VectorsByHash("a.md", "other-model"); len(m) != 0 {
		t.Errorf("vectors of another model reused: %v", m)
	}
	var seen int
	err = s.LoadVectors(func(c Chunk) error {
		seen++
		if c.ID == 0 || c.Path != "a.md" || c.Model != "m1" || len(c.Vec) != 3 || c.Text != "" {
			t.Errorf("loaded %+v", c)
		}
		return nil
	})
	if err != nil || seen != 2 {
		t.Errorf("LoadVectors seen=%d err=%v", seen, err)
	}
	stop := errors.New("stop")
	if err := s.LoadVectors(func(Chunk) error { return stop }); !errors.Is(err, stop) {
		t.Errorf("callback error lost: %v", err)
	}
}

func TestDeletePath_removesChunksStateAndCitingRunsButKeepsLedger(t *testing.T) {
	s, _ := open(t)
	for _, p := range []string{"a.md", "b.md"} {
		if _, err := s.ReplaceFile(fstate(p, 1), []Chunk{chunk(p, 0, "h-"+p, 1, 1)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PutRun(Run{ID: "r1", CreatedAt: 1, Status: "done", QuestionLen: 9, Answer: "text"}, []string{"a.md", "b.md"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRun(Run{ID: "r2", CreatedAt: 2, Status: "done"}, []string{"b.md"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddLedger(Ledger{RunID: "r1", At: 1, Model: "m", TokensIn: 5, TokensOut: 6, USD: 0.01}); err != nil {
		t.Fatal(err)
	}
	n, err := s.DeletePath("a.md")
	if err != nil || n != 1 {
		t.Fatalf("DeletePath = %d %v", n, err)
	}
	files, chunks, _ := s.Counts()
	if files != 1 || chunks != 1 {
		t.Errorf("counts = %d %d", files, chunks)
	}
	if runs, _ := s.RunCount(); runs != 1 {
		t.Errorf("runs = %d, want only r2 left", runs)
	}
	if l, _ := s.LedgerCount(); l != 1 {
		t.Errorf("ledger = %d", l)
	}
	if n, err := s.DeletePath("missing.md"); err != nil || n != 0 {
		t.Errorf("missing path: %d %v", n, err)
	}
}

func TestDeleteAllKeepsLedgerOnly(t *testing.T) {
	s, _ := open(t)
	_, _ = s.ReplaceFile(fstate("a.md", 1), []Chunk{chunk("a.md", 0, "h", 1, 1)})
	_ = s.PutRun(Run{ID: "r1", CreatedAt: 1, Status: "done"}, []string{"a.md"})
	_ = s.AddLedger(Ledger{RunID: "r1", At: 1})
	if err := s.DeleteAll(); err != nil {
		t.Fatal(err)
	}
	f, c, _ := s.Counts()
	r, _ := s.RunCount()
	l, _ := s.LedgerCount()
	if f != 0 || c != 0 || r != 0 || l != 1 {
		t.Errorf("after DeleteAll files=%d chunks=%d runs=%d ledger=%d", f, c, r, l)
	}
}

func TestRemove_deletesEveryFileOfTheNotebook(t *testing.T) {
	s, dir := open(t)
	_, _ = s.ReplaceFile(fstate("a.md", 1), []Chunk{chunk("a.md", 0, "h", 1, 1)})
	_ = s.Close()
	if err := Remove(dir, "work"); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(dir, "ai-work.db*"))
	if len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if err := Remove(dir, "work"); err != nil {
		t.Errorf("second Remove: %v", err)
	}
	if err := Remove(dir, "../x"); err == nil {
		t.Error("bad slug accepted")
	}
}

func TestVectorCodec(t *testing.T) {
	in := []float32{1.5, -2, 0, 3.25e-3}
	if out, err := decodeVec(encodeVec(in)); err != nil || !reflect.DeepEqual(in, out) {
		t.Errorf("codec = %v %v", out, err)
	}
	if _, err := decodeVec([]byte{1, 2, 3}); err == nil {
		t.Error("ragged blob accepted")
	}
	if v, err := decodeVec(nil); err != nil || v != nil {
		t.Errorf("empty blob = %v %v", v, err)
	}
}

func TestOpen_refusesBadDirectories(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "afile")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(file, "work"); err == nil {
		t.Error("a file as data dir accepted")
	}
	open755 := filepath.Join(base, "open")
	if err := os.Mkdir(open755, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(open755, "work"); err == nil {
		t.Error("a world-readable data dir accepted")
	}
	if _, err := Open(filepath.Join(file, "sub"), "work"); err == nil {
		t.Error("an uncreatable data dir accepted")
	}
	dir := filepath.Join(base, "ok")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "ai-work.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, "work"); err == nil {
		t.Error("a directory in place of the database accepted")
	}
	if err := Remove(dir, "work"); err != nil {
		// an empty directory named like the db is removable; a full one is not
		t.Logf("Remove: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "ai-x.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ai-x.db", "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Remove(dir, "x"); err == nil {
		t.Error("Remove of an undeletable path reported success")
	}
}

func TestClosedStoreErrors(t *testing.T) {
	s, _ := open(t)
	_ = s.Close()
	if _, err := s.VectorsByHash("a", "m"); err == nil {
		t.Error("VectorsByHash on a closed store")
	}
	if err := s.LoadVectors(func(Chunk) error { return nil }); err == nil {
		t.Error("LoadVectors on a closed store")
	}
	if _, err := s.ChunksByID([]int64{1}); err == nil {
		t.Error("ChunksByID on a closed store")
	}
	if err := s.PutRun(Run{ID: "r"}, nil); err == nil {
		t.Error("PutRun on a closed store")
	}
	if err := s.AddLedger(Ledger{}); err == nil {
		t.Error("AddLedger on a closed store")
	}
	if _, err := s.RunCount(); err == nil {
		t.Error("RunCount on a closed store")
	}
	if _, err := s.States(); err == nil {
		t.Error("States on a closed store")
	}
	if _, err := s.ReplaceFile(fstate("a.md", 0), nil); err == nil {
		t.Error("ReplaceFile on a closed store")
	}
	if _, err := s.DeletePath("a.md"); err == nil {
		t.Error("DeletePath on a closed store")
	}
	if err := s.DeleteAll(); err == nil {
		t.Error("DeleteAll on a closed store")
	}
	if _, _, err := s.Counts(); err == nil {
		t.Error("Counts on a closed store")
	}
	if err := s.scrub(); err == nil {
		t.Error("scrub on a closed store")
	}
}

func TestCorruptRowsAreReported(t *testing.T) {
	s, _ := open(t)
	if _, err := s.db.Exec(`INSERT INTO chunk(path,ordinal,byte_start,byte_end,line_start,line_end,breadcrumb,title,tags,text,content_hash,etag,model_id,vec)
		VALUES('a.md',0,0,1,1,1,'','','','','h','e','m',x'010203')`); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadVectors(func(Chunk) error { return nil }); err == nil {
		t.Error("LoadVectors accepted a ragged vector")
	}
	if _, err := s.VectorsByHash("a.md", "m"); err == nil {
		t.Error("VectorsByHash accepted a ragged vector")
	}
	if _, err := s.ChunksByID([]int64{1}); err == nil {
		t.Error("ChunksByID accepted a ragged vector")
	}
	_ = sql.ErrNoRows
}

func TestTouchState(t *testing.T) {
	s, _ := open(t)
	if _, err := s.ReplaceFile(fstate("a.md", 1), []Chunk{chunk("a.md", 0, "h", 1, 1)}); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchState("a.md", 77, 88); err != nil {
		t.Fatal(err)
	}
	st, _ := s.States()
	if st["a.md"].Size != 77 || st["a.md"].MTime != 88 || st["a.md"].Chunks != 1 || st["a.md"].ETag != "etag-a.md" {
		t.Errorf("state = %+v", st["a.md"])
	}
	_ = s.Close()
	if err := s.TouchState("a.md", 1, 1); err == nil {
		t.Error("TouchState on a closed store")
	}
}

func TestState(t *testing.T) {
	s, _ := open(t)
	if _, ok, err := s.State("a.md"); ok || err != nil {
		t.Errorf("missing: %v %v", ok, err)
	}
	if _, err := s.ReplaceFile(fstate("a.md", 1), []Chunk{chunk("a.md", 0, "h", 1, 1)}); err != nil {
		t.Fatal(err)
	}
	fs, ok, err := s.State("a.md")
	if err != nil || !ok || fs.ETag != "etag-a.md" || fs.Chunks != 1 {
		t.Errorf("state = %+v %v %v", fs, ok, err)
	}
	_ = s.Close()
	if _, _, err := s.State("a.md"); err == nil {
		t.Error("State on a closed store")
	}
}

// scan reports whether marker is in the db, wal or shm bytes of the store.
func scan(t *testing.T, dir, marker string) bool {
	t.Helper()
	found := false
	for _, n := range []string{"ai-work.db", "ai-work.db-wal"} {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		if bytes.Contains(b, []byte(marker)) {
			t.Logf("marker still in %s", n)
			found = true
		}
	}
	return found
}

func TestPurge_leavesNoTextInDbOrWal(t *testing.T) {
	for _, name := range []string{"DeletePath", "DeleteAll"} {
		t.Run(name, func(t *testing.T) {
			s, dir := open(t)
			marker := "ZEBRA-MARKER-" + strings.Repeat("q", 20)
			c := chunk("a.md", 0, "h", 1, 2)
			c.Text = marker
			if _, err := s.ReplaceFile(fstate("a.md", 1), []Chunk{c}); err != nil {
				t.Fatal(err)
			}
			if !scan(t, dir, marker) {
				t.Fatal("test setup: marker should be on disk before the purge")
			}
			var err error
			if name == "DeletePath" {
				_, err = s.DeletePath("a.md")
			} else {
				err = s.DeleteAll()
			}
			if err != nil {
				t.Fatal(err)
			}
			if scan(t, dir, marker) {
				t.Error("purged text is still in the database files")
			}
		})
	}
}

func TestPurge_reportsAFailingStatement(t *testing.T) {
	s, _ := open(t)
	if _, err := s.db.Exec("DROP TABLE run_cite"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeletePath("a.md"); err == nil {
		t.Error("DeletePath with a broken schema")
	}
	if _, err := s.db.Exec("DROP TABLE run"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAll(); err == nil {
		t.Error("DeleteAll with a broken schema")
	}
}
