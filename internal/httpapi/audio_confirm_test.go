package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/resources"
)

// fakes for the confirm fail-safe (#94 SEC-1.1): every dependency can be
// made to fail, and every destructive call is recorded.
type confirmFakeStore struct {
	data    []byte
	getErr  error
	deleted []string
}

func (f *confirmFakeStore) Get(string) (io.ReadCloser, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return io.NopCloser(strings.NewReader(string(f.data))), nil
}

func (f *confirmFakeStore) Delete(sha string) error {
	f.deleted = append(f.deleted, sha)
	return nil
}

type confirmFakeJournal struct {
	entry    resources.JournalEntry
	getErr   error
	owned    map[string]string
	ownedErr error
	aborted  []string
}

func (f *confirmFakeJournal) Get(string) (resources.JournalEntry, error) { return f.entry, f.getErr }
func (f *confirmFakeJournal) MIMEBySHA(...string) (map[string]string, error) {
	return f.owned, f.ownedErr
}
func (f *confirmFakeJournal) Abort(id string) error {
	f.aborted = append(f.aborted, id)
	return nil
}

const confirmSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

var (
	confirmWebm = []byte{0x1A, 0x45, 0xDF, 0xA3, 0x01, 0x02, 0x03, 0x04}
	confirmBad  = []byte("this is plain text, not audio at all")
)

func vet(t *testing.T, st *confirmFakeStore, j *confirmFakeJournal) (int, error) {
	t.Helper()
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	return srv.vetConfirmedAudio(context.Background(), "work", st, j, "e1", confirmSHA)
}

func audioEntry() resources.JournalEntry {
	return resources.JournalEntry{ID: "e1", MIME: "audio/webm"}
}

func TestConfirmAudio_goodBytesPass(t *testing.T) {
	st := &confirmFakeStore{data: confirmWebm}
	j := &confirmFakeJournal{entry: audioEntry()}
	if code, err := vet(t, st, j); err != nil || code != 0 {
		t.Fatalf("got %d, %v", code, err)
	}
	if len(st.deleted) != 0 || len(j.aborted) != 0 {
		t.Fatalf("good audio touched store: %v %v", st.deleted, j.aborted)
	}
}

func TestConfirmAudio_nonAudioSkipsRead(t *testing.T) {
	st := &confirmFakeStore{getErr: errors.New("must not be read")}
	j := &confirmFakeJournal{entry: resources.JournalEntry{ID: "e1", MIME: "image/png"}}
	if code, err := vet(t, st, j); err != nil || code != 0 {
		t.Fatalf("got %d, %v", code, err)
	}
}

func TestConfirmAudio_mismatchDeletesUncommittedObjectAndAborts(t *testing.T) {
	st := &confirmFakeStore{data: confirmBad}
	j := &confirmFakeJournal{entry: audioEntry(), owned: map[string]string{}}
	code, err := vet(t, st, j)
	if err == nil || code != http.StatusUnsupportedMediaType {
		t.Fatalf("got %d, %v; want 415", code, err)
	}
	if len(st.deleted) != 1 || len(j.aborted) != 1 {
		t.Fatalf("deleted=%v aborted=%v", st.deleted, j.aborted)
	}
}

func TestConfirmAudio_mismatchKeepsCommittedObject(t *testing.T) {
	st := &confirmFakeStore{data: confirmBad}
	j := &confirmFakeJournal{entry: audioEntry(), owned: map[string]string{confirmSHA: "image/png"}}
	code, _ := vet(t, st, j)
	if code != http.StatusUnsupportedMediaType || len(st.deleted) != 0 || len(j.aborted) != 1 {
		t.Fatalf("code=%d deleted=%v aborted=%v", code, st.deleted, j.aborted)
	}
}

// SEC-1.1: when ownership cannot be established the blob must stay.
func TestConfirmAudio_ownershipLookupErrorNeverDeletes(t *testing.T) {
	st := &confirmFakeStore{data: confirmBad}
	j := &confirmFakeJournal{entry: audioEntry(), ownedErr: errors.New("db locked")}
	code, _ := vet(t, st, j)
	if code != http.StatusUnsupportedMediaType {
		t.Fatalf("code=%d", code)
	}
	if len(st.deleted) != 0 {
		t.Fatalf("blob deleted although ownership unknown: %v", st.deleted)
	}
	if len(j.aborted) != 1 {
		t.Fatalf("entry not aborted: %v", j.aborted)
	}
}

func TestConfirmAudio_storeReadErrorIs5xxAndDeletesNothing(t *testing.T) {
	st := &confirmFakeStore{getErr: errors.New("s3 timeout")}
	j := &confirmFakeJournal{entry: audioEntry(), owned: map[string]string{}}
	code, err := vet(t, st, j)
	if err == nil || code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, %v; want 503", code, err)
	}
	if len(st.deleted) != 0 || len(j.aborted) != 0 {
		t.Fatalf("read failure destroyed state: %v %v", st.deleted, j.aborted)
	}
}

func TestConfirmAudio_journalGetErrorIs5xxAndCommitsNothing(t *testing.T) {
	st := &confirmFakeStore{data: confirmWebm}
	j := &confirmFakeJournal{getErr: errors.New("journal get: db locked")}
	code, err := vet(t, st, j)
	if err == nil || code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, %v; want 503", code, err)
	}
	if len(st.deleted) != 0 || len(j.aborted) != 0 {
		t.Fatalf("destroyed state: %v %v", st.deleted, j.aborted)
	}
}

func TestConfirmAudio_missingEntryFallsThroughToCommit(t *testing.T) {
	st := &confirmFakeStore{data: confirmWebm}
	j := &confirmFakeJournal{getErr: resources.ErrEntryNotFound}
	if code, err := vet(t, st, j); err != nil || code != 0 {
		t.Fatalf("got %d, %v", code, err)
	}
}
