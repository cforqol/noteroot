package storecfg

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// notebook ids in the real format (frontmatter.NewID)
const (
	bkA = "0000000000000000000000000AAA"
	bkB = "0000000000000000000000000BBB"
	bkC = "0000000000000000000000000CCC"
)

var loc = Location{Endpoint: "https://s3.example.com", Bucket: "notes2", Region: "us-east-1", PathStyle: true}

func TestPendingRoundTripAndPermissions(t *testing.T) {
	dir := t.TempDir()
	if _, ok, err := ReadPending(dir); ok || err != nil {
		t.Fatalf("empty: %v %v", ok, err)
	}
	want := Pending{Location: loc, StoreID: strings.Repeat("ab", 16), Choice: ChoiceAttach}
	if err := WritePending(dir, want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadPending(dir)
	if err != nil || !ok || got.Location != loc || got.StoreID != want.StoreID || got.Choice != ChoiceAttach {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	st, _ := os.Stat(filepath.Join(dir, PendingFile))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
}

func TestApplyMovesPendingToTheActiveLocationAndId(t *testing.T) {
	dir := t.TempDir()
	if applied, err := Apply(dir, nil); applied || err != nil {
		t.Fatalf("nothing pending: %v %v", applied, err)
	}
	id := strings.Repeat("cd", 16)
	_ = WritePending(dir, Pending{Location: loc, StoreID: id, Choice: ChoiceStartFresh})
	var saved string
	applied, err := Apply(dir, func(s string) error { saved = s; return nil })
	if err != nil || !applied || saved != id {
		t.Fatalf("%v %v saved=%q", applied, err, saved)
	}
	got, ok, err := ReadLocation(dir)
	if err != nil || !ok || got != loc {
		t.Fatalf("location %+v %v %v", got, ok, err)
	}
	if _, ok, _ := ReadPending(dir); ok {
		t.Fatal("pending kept")
	}
}

func TestApplyFailureKeepsPendingSoItRunsAgain(t *testing.T) {
	dir := t.TempDir()
	_ = WritePending(dir, Pending{Location: loc, StoreID: strings.Repeat("cd", 16), Choice: ChoiceAttach})
	if _, err := Apply(dir, func(string) error { return os.ErrPermission }); err == nil {
		t.Fatal("no error")
	}
	if _, ok, _ := ReadPending(dir); !ok {
		t.Fatal("pending lost")
	}
	if applied, err := Apply(dir, func(string) error { return nil }); !applied || err != nil {
		t.Fatalf("retry: %v %v", applied, err)
	}
}

func TestInvalidFilesAreRefused(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, PendingFile), []byte("{"), 0o600)
	if _, _, err := ReadPending(dir); err == nil {
		t.Fatal("corrupt pending accepted")
	}
	_ = os.WriteFile(filepath.Join(dir, LocationFile), []byte(`{"bucket":"b"}`), 0o600)
	if _, _, err := ReadLocation(dir); err == nil {
		t.Fatal("location without endpoint accepted")
	}
	if err := WritePending(dir, Pending{Location: loc, StoreID: "nope", Choice: ChoiceAttach}); err == nil {
		t.Fatal("bad store id accepted")
	}
	if err := WritePending(dir, Pending{Location: loc, StoreID: strings.Repeat("ab", 16), Choice: "other"}); err == nil {
		t.Fatal("bad choice accepted")
	}
}

func TestLocationValidate(t *testing.T) {
	for _, l := range []Location{
		{}, {Endpoint: "ftp://x", Bucket: "b", Region: "r"}, {Endpoint: "https://x", Region: "r"},
		{Endpoint: "https://x", Bucket: "b"}, {Endpoint: "https://u:p@x", Bucket: "b", Region: "r"},
	} {
		if l.Validate() == nil {
			t.Errorf("%+v accepted", l)
		}
	}
	if err := loc.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestClearPendingIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	if err := ClearPending(dir); err != nil {
		t.Fatalf("nothing to clear: %v", err)
	}
	_ = WritePending(dir, Pending{Location: loc, StoreID: strings.Repeat("ab", 16), Choice: ChoiceAttach})
	if err := ClearPending(dir); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ReadPending(dir); ok {
		t.Fatal("still pending")
	}
}

func TestApplyKeepsTheActiveLocationWhenTheLocationFileCannotBeWritten(t *testing.T) {
	dir := t.TempDir()
	_ = WritePending(dir, Pending{Location: loc, StoreID: strings.Repeat("ab", 16), Choice: ChoiceAttach})
	if err := os.Mkdir(filepath.Join(dir, LocationFile), 0o755); err != nil { // a directory in the way
		t.Fatal(err)
	}
	if applied, err := Apply(dir, func(string) error { return nil }); applied || err == nil {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	if _, ok, _ := ReadPending(dir); !ok {
		t.Fatal("pending lost")
	}
}

func validMigration() Migration {
	return Migration{
		Dest:  Location{Endpoint: "http://new.example", Bucket: "b", Region: "r"},
		SrcID: "0000000000000000000000000000000a", DstID: "0000000000000000000000000000000b",
		Units: []string{"p:work"}, State: MigrationRunning,
	}
}

func TestMigration_roundTripsAndClears(t *testing.T) {
	dir := t.TempDir()
	if _, ok, err := ReadMigration(dir); ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	m := validMigration()
	m.Cursor, m.Verified = "k", 3
	if err := WriteMigration(dir, m); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadMigration(dir)
	if err != nil || !ok || got.Cursor != "k" || got.Verified != 3 || got.UpdatedAt.IsZero() {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	if err := ClearMigration(dir); err != nil {
		t.Fatal(err)
	}
	if err := ClearMigration(dir); err != nil {
		t.Fatal("clearing twice must be fine")
	}
	if _, ok, _ := ReadMigration(dir); ok {
		t.Fatal("still there")
	}
}

func TestMigration_rejectsInvalidRecords(t *testing.T) {
	bad := []func(*Migration){
		func(m *Migration) { m.State = "x" },
		func(m *Migration) { m.DstID = m.SrcID },
		func(m *Migration) { m.SrcID = "short" },
		func(m *Migration) { m.Unit = 5 },
		func(m *Migration) { m.Dest.Bucket = "" },
	}
	for i, f := range bad {
		m := validMigration()
		f(&m)
		if err := WriteMigration(t.TempDir(), m); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, MigrationFile), []byte("{"), 0o600)
	if _, _, err := ReadMigration(dir); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestApply_aMigrationEndsWhenItsResultBecomesActive(t *testing.T) {
	dir := t.TempDir()
	m := validMigration()
	m.State = MigrationComplete
	_ = WriteMigration(dir, m)
	_ = WritePending(dir, Pending{Location: m.Dest, StoreID: m.DstID, Choice: ChoiceMigrate})
	var saved string
	if ok, err := Apply(dir, func(id string) error { saved = id; return nil }); !ok || err != nil || saved != m.DstID {
		t.Fatalf("%v %v %q", ok, err, saved)
	}
	if _, ok, _ := ReadMigration(dir); ok {
		t.Fatal("the migration record outlived the switch")
	}
}

func TestMode_roundTripsAndKeepsTheFilePrivate(t *testing.T) {
	dir := t.TempDir()
	if m, ok, err := ReadMode(dir); ok || err != nil || m.Mode != "" {
		t.Fatalf("empty: %+v %v %v", m, ok, err)
	}
	want := Mode{
		Mode:         ModeExternal,
		Books:        map[string]string{bkA: ModeLocal, bkB: ModeExternal},
		DeclinedAt:   time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		CleanupOffer: &CleanupOffer{At: time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)},
	}
	if err := WriteMode(dir, want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadMode(dir)
	if err != nil || !ok || got.Mode != ModeExternal || got.Books[bkA] != ModeLocal ||
		!got.DeclinedAt.Equal(want.DeclinedAt) || got.CleanupOffer == nil || !got.CleanupOffer.At.Equal(want.CleanupOffer.At) {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	st, _ := os.Stat(filepath.Join(dir, ModeFile))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
}

func TestMode_zeroValueWritesNoOptionalFields(t *testing.T) {
	dir := t.TempDir()
	if err := WriteMode(dir, Mode{Mode: ModeLocal}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, ModeFile))
	if strings.Contains(string(b), "declinedAt") || strings.Contains(string(b), "cleanupOffer") || strings.Contains(string(b), "books") {
		t.Fatalf("optional fields written: %s", b)
	}
}

func TestMode_rejectsInvalidValues(t *testing.T) {
	for i, m := range []Mode{
		{Mode: "both"},
		{Books: map[string]string{bkA: "other"}},
		{Books: map[string]string{"": ModeLocal}},
	} {
		if err := WriteMode(t.TempDir(), m); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestMode_corruptOrInvalidFileIsAnErrorNotAFallback(t *testing.T) {
	for name, body := range map[string]string{
		"garbage": "{", "unknown mode": `{"mode":"cloud"}`, "unknown book mode": `{"books":{"a":"x"}}`,
	} {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, ModeFile), []byte(body), 0o600)
		if _, ok, err := ReadMode(dir); err == nil || ok {
			t.Errorf("%s accepted: %v %v", name, ok, err)
		}
	}
}

func TestPending_notesAndToLocalAreValidated(t *testing.T) {
	id := strings.Repeat("ab", 16)
	for _, n := range []string{"", ModeExternal, ModeLocal} {
		if err := WritePending(t.TempDir(), Pending{Location: loc, StoreID: id, Choice: ChoiceToLocal, Notes: n}); err != nil {
			t.Errorf("notes %q refused: %v", n, err)
		}
	}
	if err := WritePending(t.TempDir(), Pending{Location: loc, StoreID: id, Choice: ChoiceAttach, Notes: "cloud"}); err == nil {
		t.Fatal("unknown notes accepted")
	}
}

func TestPending_filesWithoutNotesStillLoad(t *testing.T) {
	dir := t.TempDir()
	old := `{"location":{"endpoint":"https://s3.example.com","bucket":"b","region":"r","pathStyle":true},` +
		`"storeId":"` + strings.Repeat("ab", 16) + `","choice":"attach","at":"2026-01-01T00:00:00Z"}`
	_ = os.WriteFile(filepath.Join(dir, PendingFile), []byte(old), 0o600)
	p, ok, err := ReadPending(dir)
	if err != nil || !ok || p.Notes != "" || p.Choice != ChoiceAttach {
		t.Fatalf("%+v %v %v", p, ok, err)
	}
	b, _ := json.Marshal(Pending{Location: loc, StoreID: p.StoreID, Choice: ChoiceAttach})
	if strings.Contains(string(b), `"notes"`) {
		t.Fatalf("notes must be omitted when empty: %s", b)
	}
}

func TestApply_writesTheModeFileOnlyWhenTheChangeCarriesNotes(t *testing.T) {
	id := strings.Repeat("cd", 16)
	for _, tc := range []struct{ notes, want string }{{"", ""}, {ModeExternal, ModeExternal}, {ModeLocal, ModeLocal}} {
		dir := t.TempDir()
		_ = WritePending(dir, Pending{Location: loc, StoreID: id, Choice: ChoiceToLocal, Notes: tc.notes})
		if ok, err := Apply(dir, func(string) error { return nil }); !ok || err != nil {
			t.Fatalf("%v %v", ok, err)
		}
		m, found, err := ReadMode(dir)
		if err != nil || found != (tc.want != "") || m.Mode != tc.want {
			t.Errorf("notes %q: %+v %v %v", tc.notes, m, found, err)
		}
	}
}

func TestApply_keepsPerNotebookChoicesAndTheDeclineWhenSettingTheMode(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	_ = WriteMode(dir, Mode{Books: map[string]string{bkA: ModeLocal}, DeclinedAt: at})
	_ = WritePending(dir, Pending{Location: loc, StoreID: strings.Repeat("cd", 16), Choice: ChoiceMigrate, Notes: ModeExternal})
	if ok, err := Apply(dir, func(string) error { return nil }); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	m, _, _ := ReadMode(dir)
	if m.Mode != ModeExternal || m.Books[bkA] != ModeLocal || !m.DeclinedAt.Equal(at) {
		t.Fatalf("%+v", m)
	}
}

func TestApply_repeatedAfterACrashConvergesOnTheSameState(t *testing.T) {
	dir := t.TempDir()
	id := strings.Repeat("cd", 16)
	_ = WritePending(dir, Pending{Location: loc, StoreID: id, Choice: ChoiceToLocal, Notes: ModeLocal})
	// crash after the mode file was written, before the pending file went: the
	// first run fails at the store id, the second succeeds
	calls := 0
	save := func(string) error {
		calls++
		if calls == 1 {
			return os.ErrPermission
		}
		return nil
	}
	if _, err := Apply(dir, save); err == nil {
		t.Fatal("no error")
	}
	if ok, err := Apply(dir, save); !ok || err != nil {
		t.Fatalf("retry: %v %v", ok, err)
	}
	if ok, err := Apply(dir, save); ok || err != nil {
		t.Fatalf("third run must find nothing: %v %v", ok, err)
	}
	if m, _, _ := ReadMode(dir); m.Mode != ModeLocal {
		t.Fatalf("%+v", m)
	}
}

func TestApply_aCorruptModeFileFailsAndKeepsThePending(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, ModeFile), []byte("{"), 0o600)
	_ = WritePending(dir, Pending{Location: loc, StoreID: strings.Repeat("cd", 16), Choice: ChoiceToLocal, Notes: ModeLocal})
	if ok, err := Apply(dir, func(string) error { return nil }); ok || err == nil {
		t.Fatalf("%v %v", ok, err)
	}
	if _, ok, _ := ReadPending(dir); !ok {
		t.Fatal("pending lost")
	}
}

func TestMigration_kindAndBooksAreValidatedAndRoundTrip(t *testing.T) {
	for _, k := range []string{"", KindToExternal, KindToLocal} {
		m := validMigration()
		m.Kind, m.Books = k, []string{"work", "home"}
		dir := t.TempDir()
		if err := WriteMigration(dir, m); err != nil {
			t.Fatalf("kind %q: %v", k, err)
		}
		got, ok, err := ReadMigration(dir)
		if err != nil || !ok || got.Kind != k || len(got.Books) != 2 || got.Books[1] != "home" {
			t.Fatalf("kind %q: %+v %v %v", k, got, ok, err)
		}
	}
	m := validMigration()
	m.Kind = "sideways"
	if err := WriteMigration(t.TempDir(), m); err == nil {
		t.Fatal("unknown kind accepted")
	}
	m = validMigration()
	m.Books = []string{""}
	if err := WriteMigration(t.TempDir(), m); err == nil {
		t.Fatal("empty slug accepted")
	}
}

func TestMigration_recordsWithoutKindStayLegacy(t *testing.T) {
	dir := t.TempDir()
	m := validMigration()
	_ = WriteMigration(dir, m)
	b, _ := os.ReadFile(filepath.Join(dir, MigrationFile))
	if strings.Contains(string(b), `"kind"`) || strings.Contains(string(b), `"books"`) {
		t.Fatalf("legacy record gained fields: %s", b)
	}
	got, ok, err := ReadMigration(dir)
	if err != nil || !ok || got.Kind != "" || got.Books != nil {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
}

func TestApply_aMoveToExternalOffersTheLocalCleanupAndAnyOtherChangeDoesNot(t *testing.T) {
	id := strings.Repeat("cd", 16)
	for _, tc := range []struct {
		notes string
		offer bool
	}{{ModeExternal, true}, {ModeLocal, false}, {"", false}} {
		dir := t.TempDir()
		_ = WritePending(dir, Pending{Location: loc, StoreID: id, Choice: ChoiceMigrate, Notes: tc.notes})
		if _, err := Apply(dir, func(string) error { return nil }); err != nil {
			t.Fatal(err)
		}
		m, _, _ := ReadMode(dir)
		if (m.CleanupOffer != nil) != tc.offer || (tc.offer && m.CleanupOffer.At.IsZero()) {
			t.Errorf("notes %q: offer %+v", tc.notes, m.CleanupOffer)
		}
	}
}

func TestApply_aMoveBackToLocalWithdrawsAnOpenOffer(t *testing.T) {
	dir := t.TempDir()
	_ = WriteMode(dir, Mode{Mode: ModeExternal, CleanupOffer: &CleanupOffer{At: time.Now()}})
	_ = WritePending(dir, Pending{Location: loc, StoreID: strings.Repeat("cd", 16), Choice: ChoiceToLocal, Notes: ModeLocal})
	if _, err := Apply(dir, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := ReadMode(dir); m.Mode != ModeLocal || m.CleanupOffer != nil {
		t.Fatalf("%+v", m)
	}
}

func TestApply_aRepeatedApplyKeepsTheFirstOfferTime(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	_ = WriteMode(dir, Mode{Mode: ModeExternal, CleanupOffer: &CleanupOffer{At: at}})
	_ = WritePending(dir, Pending{Location: loc, StoreID: strings.Repeat("cd", 16), Choice: ChoiceMigrate, Notes: ModeExternal})
	if _, err := Apply(dir, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := ReadMode(dir); m.CleanupOffer == nil || !m.CleanupOffer.At.Equal(at) {
		t.Fatalf("%+v", m)
	}
}

func TestApply_aMoveBackToLocalForgetsItsMigrationRecord(t *testing.T) {
	dir := t.TempDir()
	m := Migration{Kind: KindToLocal, Dest: loc, SrcID: strings.Repeat("ab", 16), DstID: strings.Repeat("cd", 16), State: MigrationComplete}
	if err := WriteMigration(dir, m); err != nil {
		t.Fatal(err)
	}
	_ = WritePending(dir, Pending{Location: loc, StoreID: m.SrcID, Choice: ChoiceToLocal, Notes: ModeLocal})
	if _, err := Apply(dir, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ReadMigration(dir); ok {
		t.Fatal("the record outlived the switch")
	}
}

func TestPending_booksAreValidated(t *testing.T) {
	id := strings.Repeat("cd", 16)
	ok := Pending{Location: loc, StoreID: id, Choice: ChoiceMigrate, Books: map[string]string{bkA: ModeExternal}}
	if err := WritePending(t.TempDir(), ok); err != nil {
		t.Fatal(err)
	}
	for _, books := range []map[string]string{{"": ModeExternal}, {"nb1": "elsewhere"}, {"nb1": ""}} {
		bad := ok
		bad.Books = books
		if err := WritePending(t.TempDir(), bad); err == nil {
			t.Errorf("books %v accepted", books)
		}
	}
}

func TestApply_perNotebookChangesMergeIntoTheModeFileAndLeaveTheGlobalMode(t *testing.T) {
	id := strings.Repeat("cd", 16)
	dir := t.TempDir()
	_ = WriteMode(dir, Mode{Books: map[string]string{bkC: ModeLocal}})
	_ = WritePending(dir, Pending{Location: loc, StoreID: id, Choice: ChoiceMigrate, Books: map[string]string{bkA: ModeExternal, bkB: ModeExternal}})
	if ok, err := Apply(dir, func(string) error { return nil }); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	m, _, _ := ReadMode(dir)
	if m.Mode != "" || m.Books[bkA] != ModeExternal || m.Books[bkB] != ModeExternal || m.Books[bkC] != ModeLocal {
		t.Fatalf("%+v", m)
	}
	if m.CleanupOffer == nil {
		t.Fatal("a notebook moved to the store must offer the local cleanup")
	}
	// a second run, back to local for one of them; a repeated Apply converges
	_ = WritePending(dir, Pending{Location: loc, StoreID: id, Choice: ChoiceToLocal, Books: map[string]string{bkA: ModeLocal}})
	for range 2 {
		if _, err := Apply(dir, func(string) error { return nil }); err != nil {
			t.Fatal(err)
		}
		_ = WritePending(dir, Pending{Location: loc, StoreID: id, Choice: ChoiceToLocal, Books: map[string]string{bkA: ModeLocal}})
	}
	m, _, _ = ReadMode(dir)
	if m.Books[bkA] != ModeLocal || m.Books[bkB] != ModeExternal || m.CleanupOffer == nil {
		t.Fatalf("%+v", m)
	}
}

func TestApply_theOfferEndsWhenNoNotebookLivesInTheStoreAnymore(t *testing.T) {
	id := strings.Repeat("cd", 16)
	dir := t.TempDir()
	_ = WriteMode(dir, Mode{Books: map[string]string{bkA: ModeExternal}, CleanupOffer: &CleanupOffer{At: time.Now()}})
	_ = WritePending(dir, Pending{Location: loc, StoreID: id, Choice: ChoiceToLocal, Books: map[string]string{bkA: ModeLocal}})
	if _, err := Apply(dir, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := ReadMode(dir); m.CleanupOffer != nil {
		t.Fatalf("offer kept: %+v", m)
	}
}
