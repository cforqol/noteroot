package store

import (
	"fmt"
	"testing"
)

func TestChunksByPaths_ordersByRequestedPathThenOrdinalAndSkipsUnknown(t *testing.T) {
	s, _ := open(t)
	for _, p := range []string{"a.md", "b.md"} {
		if _, err := s.ReplaceFile(fstate(p, 2), []Chunk{chunk(p, 1, "h"+p+"1", 1, 2), chunk(p, 0, "h"+p+"0", 1, 2)}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ChunksByPaths([]string{"b.md", "zzz.md", "a.md"})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, c := range got {
		order = append(order, c.Path+string(rune('0'+c.Ordinal)))
		if c.Text == "" || c.Vec != nil {
			t.Errorf("chunk %d: text must be set and the vector left out", c.ID)
		}
	}
	if len(order) != 4 || order[0] != "b.md0" || order[1] != "b.md1" || order[2] != "a.md0" || order[3] != "a.md1" {
		t.Fatalf("order = %v", order)
	}
	if got, err := s.ChunksByPaths(nil); err != nil || len(got) != 0 {
		t.Errorf("no paths: %v %v", got, err)
	}
}

func TestLedgerWindows_countDistinctRunsAndSumUSD(t *testing.T) {
	s, _ := open(t)
	for _, l := range []Ledger{
		{RunID: "r1", At: 100, USD: 0}, {RunID: "r1", At: 110, USD: 0.25},
		{RunID: "r2", At: 200, USD: 1}, {RunID: "old", At: 50, USD: 9},
	} {
		if err := s.AddLedger(l); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.LedgerRunsSince(100); err != nil || n != 2 {
		t.Errorf("runs = %d %v, want 2 (r1 reserved and settled counts once)", n, err)
	}
	if usd, err := s.LedgerUSDSince(100); err != nil || usd != 1.25 {
		t.Errorf("usd = %v %v, want 1.25", usd, err)
	}
	if usd, err := s.LedgerUSDSince(1000); err != nil || usd != 0 {
		t.Errorf("empty window usd = %v %v", usd, err)
	}
}

func TestRecentRuns_newestFirstAndClamped(t *testing.T) {
	s, _ := open(t)
	for i, id := range []string{"r1", "r2", "r3"} {
		if err := s.PutRun(Run{ID: id, CreatedAt: int64(10 * (i + 1)), Status: "ok", Retrieved: "[]"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.RecentRuns(2)
	if err != nil || len(got) != 2 || got[0].ID != "r3" || got[1].ID != "r2" {
		t.Fatalf("RecentRuns(2) = %v %v", got, err)
	}
	if got, _ := s.RecentRuns(0); len(got) != 1 {
		t.Errorf("limit 0 must clamp to 1, got %d", len(got))
	}
	if got, _ := s.RecentRuns(10_000); len(got) != 3 {
		t.Errorf("a huge limit must clamp, got %d", len(got))
	}
}

func TestChatQueriesReportAClosedStore(t *testing.T) {
	s, _ := open(t)
	_ = s.Close()
	if _, err := s.ChunksByPaths([]string{"a.md"}); err == nil {
		t.Error("ChunksByPaths")
	}
	if _, err := s.LedgerRunsSince(0); err == nil {
		t.Error("LedgerRunsSince")
	}
	if _, err := s.LedgerUSDSince(0); err == nil {
		t.Error("LedgerUSDSince")
	}
	if _, err := s.RecentRuns(5); err == nil {
		t.Error("RecentRuns")
	}
}

func TestChunksByPaths_boundsChunksPerNote(t *testing.T) {
	s, _ := open(t)
	var cs []Chunk
	for i := 0; i < MaxChunksPerPath+10; i++ {
		cs = append(cs, chunk("big.md", i, fmt.Sprintf("h%d", i), 1, 2))
	}
	if _, err := s.ReplaceFile(fstate("big.md", 2), cs); err != nil {
		t.Fatal(err)
	}
	got, err := s.ChunksByPaths([]string{"big.md"})
	if err != nil || len(got) != MaxChunksPerPath {
		t.Fatalf("got %d chunks, err %v; want %d", len(got), err, MaxChunksPerPath)
	}
}

func TestSettleLedger_replacesTheReservationAndKeepsOneRun(t *testing.T) {
	s, _ := open(t)
	if err := s.AddLedger(Ledger{RunID: "r1", At: 10, USD: 0.12}); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleLedger(Ledger{RunID: "r1", At: 11, TokensIn: 5, TokensOut: 6, USD: 0.01}); err != nil {
		t.Fatal(err)
	}
	if usd, _ := s.LedgerUSDSince(0); usd != 0.01 {
		t.Errorf("usd = %v, want the settled 0.01 only", usd)
	}
	if n, _ := s.LedgerRunsSince(0); n != 1 {
		t.Errorf("runs = %d", n)
	}
	_ = s.Close()
	if err := s.SettleLedger(Ledger{RunID: "r1"}); err == nil {
		t.Error("a closed store must report the failed settle")
	}
}

func TestDeletePath_removesARunThatOnlyRetrievedTheNote(t *testing.T) {
	s, _ := open(t)
	if err := s.PutRun(Run{ID: "r", Status: "ok", Retrieved: "[]", Answer: "text"}, []string{"a.md", "b.md"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeletePath("b.md"); err != nil {
		t.Fatal(err)
	}
	if rs, _ := s.RecentRuns(10); len(rs) != 0 {
		t.Errorf("a run linked to the purged note must go, got %d", len(rs))
	}
}

func TestGetRun_returnsTheRowOrNotFoundOrAClosedStoreError(t *testing.T) {
	s, _ := open(t)
	want := Run{ID: "r1", CreatedAt: 7, QuestionLen: 3, Status: "ok", Retrieved: `[{"path":"a.md"}]`, Answer: "text"}
	if err := s.PutRun(want, []string{"a.md"}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetRun("r1")
	if err != nil || !ok || got != want {
		t.Fatalf("got %+v ok=%v err=%v, want %+v", got, ok, err, want)
	}
	if _, ok, err := s.GetRun("nope"); ok || err != nil {
		t.Errorf("unknown run: ok=%v err=%v", ok, err)
	}
	_ = s.Close()
	if _, _, err := s.GetRun("r1"); err == nil {
		t.Error("a closed store must report the failure")
	}
}
