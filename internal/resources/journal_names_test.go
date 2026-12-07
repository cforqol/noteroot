package resources

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

type rot13Names struct{ fail bool }

func (r rot13Names) SealName(n string) (string, error) {
	if r.fail {
		return "", errors.New("locked")
	}
	return "sealed:" + strings.ToUpper(n), nil
}

func (rot13Names) OpenName(s string) string { return strings.ToLower(strings.TrimPrefix(s, "sealed:")) }

func namesJournal(t *testing.T) (*Journal, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE upload_journal (
		id TEXT PRIMARY KEY, filename TEXT NOT NULL, size INTEGER NOT NULL, mime TEXT NOT NULL,
		sha TEXT, state TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	return NewJournal(db), db
}

// #212: an encrypted notebook's upload names reach the database sealed and
// come back readable through Get and List.
func TestJournalStoresSealedFileNames(t *testing.T) {
	j, db := namesJournal(t)
	j = j.WithNames(rot13Names{})
	id, err := j.Begin("salary.pdf", 1, "application/pdf")
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRow(`SELECT filename FROM upload_journal WHERE id = ?`, id).Scan(&raw); err != nil || strings.Contains(raw, "salary") {
		t.Fatalf("stored filename = %q (%v)", raw, err)
	}
	e, err := j.Get(id)
	if err != nil || e.Filename != "salary.pdf" {
		t.Fatalf("Get = %+v %v", e, err)
	}
	list, err := j.List("", 10)
	if err != nil || len(list) != 1 || list[0].Filename != "salary.pdf" {
		t.Fatalf("List = %+v %v", list, err)
	}
}

func TestJournalBeginFailsWhenNamesCannotBeSealed(t *testing.T) {
	j, db := namesJournal(t)
	j = j.WithNames(rot13Names{fail: true})
	if _, err := j.Begin("salary.pdf", 1, "text/plain"); err == nil {
		t.Fatal("Begin stored a name it could not seal")
	}
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM upload_journal`).Scan(&n)
	if n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

func TestJournalWithoutNamesIsUnchanged(t *testing.T) {
	j, db := namesJournal(t)
	id, _ := j.Begin("plain.txt", 1, "text/plain")
	var raw string
	_ = db.QueryRow(`SELECT filename FROM upload_journal WHERE id = ?`, id).Scan(&raw)
	if raw != "plain.txt" {
		t.Fatalf("stored = %q", raw)
	}
}
