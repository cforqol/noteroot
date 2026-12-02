package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/notebooks"
	"noteroot/internal/resources"
	"noteroot/internal/state"
)

func beginUploadReq(t *testing.T, srv *Server, slug, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/n/"+slug+"/uploads", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func appendUploadReq(t *testing.T, srv *Server, slug, id, offset string, chunk []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, "/n/"+slug+"/uploads/"+id, bytes.NewReader(chunk))
	req.Header.Set("Content-Type", "application/octet-stream")
	if offset != "" {
		req.Header.Set("X-Noteroot-Offset", offset)
	}
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func uploadStatusReq(t *testing.T, srv *Server, slug, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/n/"+slug+"/uploads/"+id, nil)
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func completeUploadReq(t *testing.T, srv *Server, slug, id, sha string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/n/"+slug+"/uploads/"+id+"/complete", nil)
	req.Header.Set("Content-Type", "application/json")
	if sha != "" {
		req.Header.Set("X-Content-SHA256", sha)
	}
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func deleteUploadReq(t *testing.T, srv *Server, slug, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/n/"+slug+"/uploads/"+id, nil)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

// mustBeginUpload opens an upload of size bytes and returns its id.
func mustBeginUpload(t *testing.T, srv *Server, filename string, size int) string {
	t.Helper()
	rec := beginUploadReq(t, srv, "work", fmt.Sprintf(`{"filename":%q,"size":%d,"mime":"application/octet-stream"}`, filename, size))
	if rec.Code != http.StatusCreated {
		t.Fatalf("begin status = %d: %s", rec.Code, rec.Body)
	}
	var resp map[string]any
	decodeJSON(t, rec, &resp)
	id, _ := resp["id"].(string)
	if !validTransferID(id) {
		t.Fatalf("begin returned id %q", id)
	}
	return id
}

// mustAppend sends one chunk at offset and returns the new offset.
func mustAppend(t *testing.T, srv *Server, id string, offset int, chunk []byte) int {
	t.Helper()
	rec := appendUploadReq(t, srv, "work", id, strconv.Itoa(offset), chunk)
	if rec.Code != http.StatusOK {
		t.Fatalf("append at %d: status = %d: %s", offset, rec.Code, rec.Body)
	}
	var resp map[string]any
	decodeJSON(t, rec, &resp)
	return int(resp["offset"].(float64))
}

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// uploadJournalEntry reads the upload's journal entry straight from the
// notebook's state DB.
func uploadJournalEntry(t *testing.T, srv *Server, id string) (resources.JournalEntry, error) {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	_, journal, cleanup, err := srv.openResources(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	return journal.Get(id)
}

func uploadStore(t *testing.T, srv *Server) resources.Store {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	store, _, cleanup, err := srv.openResources(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	return store
}

func workNotebook(t *testing.T, srv *Server) *notebooks.Notebook {
	t.Helper()
	nb, ok := srv.reg.Get("work")
	if !ok {
		t.Fatal("no work notebook")
	}
	return nb
}

// ageUploadEntry moves the entry's updated_at into the past, as an
// upload that sat idle for that long would have it.
func ageUploadEntry(t *testing.T, srv *Server, id string, age time.Duration) {
	t.Helper()
	ageUploadEntryIn(t, srv, "work", id, age)
}

func ageUploadEntryIn(t *testing.T, srv *Server, slug, id string, age time.Duration) {
	t.Helper()
	nb, _ := srv.reg.Get(slug)
	db, _, err := state.Open(context.Background(), nb.Layout.StateDB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE upload_journal SET updated_at = ? WHERE id = ?`,
		time.Now().Add(-age).UnixMilli(), id); err != nil {
		t.Fatal(err)
	}
}

func TestChunkedUpload_roundTrip(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	content := []byte("0123456789abcdefghij-tail")

	rec := beginUploadReq(t, srv, "work", fmt.Sprintf(`{"filename":"clip.mp4","size":%d,"mime":""}`, len(content)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("begin status = %d: %s", rec.Code, rec.Body)
	}
	var begun map[string]any
	decodeJSON(t, rec, &begun)
	id, _ := begun["id"].(string)
	if !validTransferID(id) {
		t.Fatalf("id = %q", id)
	}
	if begun["offset"].(float64) != 0 || begun["size"].(float64) != float64(len(content)) {
		t.Errorf("begin = %v", begun)
	}
	if begun["maxChunkSize"].(float64) != float64(maxUploadChunkSize) {
		t.Errorf("maxChunkSize = %v, want %d", begun["maxChunkSize"], maxUploadChunkSize)
	}

	// The upload is a pending journal entry from the first request on.
	entry, err := uploadJournalEntry(t, srv, id)
	if err != nil || entry.State != resources.StatePending || entry.Size != int64(len(content)) {
		t.Fatalf("journal entry after begin = %+v, %v", entry, err)
	}

	offset := mustAppend(t, srv, id, 0, content[:10])
	if offset != 10 {
		t.Fatalf("offset after chunk 1 = %d", offset)
	}

	rec = uploadStatusReq(t, srv, "work", id)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var status map[string]any
	decodeJSON(t, rec, &status)
	if status["id"] != id || status["offset"].(float64) != 10 || status["size"].(float64) != float64(len(content)) {
		t.Errorf("status = %v", status)
	}

	offset = mustAppend(t, srv, id, offset, content[10:20])
	offset = mustAppend(t, srv, id, offset, content[20:])
	if offset != len(content) {
		t.Fatalf("final offset = %d, want %d", offset, len(content))
	}

	want := shaHex(content)
	rec = completeUploadReq(t, srv, "work", id, strings.ToUpper(want))
	if rec.Code != http.StatusCreated {
		t.Fatalf("complete status = %d: %s", rec.Code, rec.Body)
	}
	var done map[string]any
	decodeJSON(t, rec, &done)
	if done["sha"] != want || done["id"] != id || done["filename"] != "clip.mp4" ||
		done["size"].(float64) != float64(len(content)) || done["created"] != true {
		t.Errorf("complete = %v", done)
	}
	// An empty MIME is sniffed from the extension, as the one-request
	// upload does.
	if done["mime"] != "video/mp4" {
		t.Errorf("mime = %v, want video/mp4", done["mime"])
	}

	// The blob is served, the entry is committed, the staging is gone.
	get := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/n/work/resources/"+want, nil))
	if get.Code != http.StatusOK || !bytes.Equal(get.Body.Bytes(), content) {
		t.Errorf("GET blob = %d, %q", get.Code, get.Body.String())
	}
	entry, err = uploadJournalEntry(t, srv, id)
	if err != nil || entry.State != resources.StateCommitted || entry.SHA != want {
		t.Errorf("journal entry after complete = %+v, %v", entry, err)
	}
	if _, err := os.Stat(uploadJobDir(workNotebook(t, srv), id)); !os.IsNotExist(err) {
		t.Errorf("staging dir should be removed after complete (stat err = %v)", err)
	}
}

func TestChunkedUpload_beginRejectsBadRequests(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	cases := []struct {
		name, slug, body string
		want             int
	}{
		{"unknown notebook", "nope", `{"filename":"a.bin","size":10}`, http.StatusNotFound},
		{"bad JSON", "work", `{"filename":`, http.StatusBadRequest},
		{"missing filename", "work", `{"size":10}`, http.StatusBadRequest},
		{"missing size", "work", `{"filename":"a.bin"}`, http.StatusBadRequest},
		{"negative size", "work", `{"filename":"a.bin","size":-1}`, http.StatusBadRequest},
		{"over the size limit", "work", fmt.Sprintf(`{"filename":"a.bin","size":%d}`, resources.DefaultMaxSize+1), http.StatusRequestEntityTooLarge},
		{"unusable filename", "work", `{"filename":"...","size":10}`, http.StatusUnsupportedMediaType},
		{"refused type", "work", `{"filename":"evil.svg","size":10,"mime":"image/svg+xml"}`, http.StatusUnsupportedMediaType},
	}
	for _, c := range cases {
		rec := beginUploadReq(t, srv, c.slug, c.body)
		if rec.Code != c.want {
			t.Errorf("%s: status = %d, want %d (%s)", c.name, rec.Code, c.want, rec.Body)
		}
	}
	// Nothing was reserved or staged by any of them.
	entries, _ := os.ReadDir(filepath.Join(workNotebook(t, srv).Layout.Transfers(), "upload"))
	if len(entries) != 0 {
		t.Errorf("rejected begins left %d staging dirs", len(entries))
	}
}

func TestChunkedUpload_beginReservesQuotaUntilCancelled(t *testing.T) {
	srv := newQuotaServer(t, 10)

	// More than the whole quota: refused before a byte is sent.
	rec := beginUploadReq(t, srv, "work", `{"filename":"big.bin","size":11}`)
	if rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("over-quota begin = %d, want 507: %s", rec.Code, rec.Body)
	}

	// 8 of 10 bytes reserved by an upload in progress: 5 more do not fit.
	id := mustBeginUpload(t, srv, "most.bin", 8)
	if rec := postResource(t, srv, "work", "five.txt", "text/plain", []byte("12345")); rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("upload beside a reservation = %d, want 507", rec.Code)
	}

	// Cancelling gives the bytes back.
	if rec := deleteUploadReq(t, srv, "work", id); rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d: %s", rec.Code, rec.Body)
	}
	if rec := postResource(t, srv, "work", "five.txt", "text/plain", []byte("12345")); rec.Code != http.StatusCreated {
		t.Errorf("upload after cancel = %d, want 201: %s", rec.Code, rec.Body)
	}
}

func TestChunkedUpload_staleOffsetGets409WithTrueOffset(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	id := mustBeginUpload(t, srv, "a.bin", 12)
	mustAppend(t, srv, id, 0, []byte("abcdef"))

	for _, stale := range []string{"0", "3", "9"} {
		rec := appendUploadReq(t, srv, "work", id, stale, []byte("ghijkl"))
		if rec.Code != http.StatusConflict {
			t.Fatalf("offset %s: status = %d, want 409: %s", stale, rec.Code, rec.Body)
		}
		var resp map[string]any
		decodeJSON(t, rec, &resp)
		if resp["offset"].(float64) != 6 {
			t.Errorf("offset %s: reported offset = %v, want 6", stale, resp["offset"])
		}
	}
	for _, bad := range []string{"", "-1", "six"} {
		if rec := appendUploadReq(t, srv, "work", id, bad, []byte("ghijkl")); rec.Code != http.StatusBadRequest {
			t.Errorf("offset %q: status = %d, want 400", bad, rec.Code)
		}
	}

	// None of the refused chunks landed.
	rec := uploadStatusReq(t, srv, "work", id)
	var status map[string]any
	decodeJSON(t, rec, &status)
	if status["offset"].(float64) != 6 {
		t.Errorf("offset after refused chunks = %v, want 6", status["offset"])
	}
}

func TestChunkedUpload_chunkLimits(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))

	// Past the size declared at begin.
	id := mustBeginUpload(t, srv, "a.bin", 8)
	mustAppend(t, srv, id, 0, []byte("12345"))
	rec := appendUploadReq(t, srv, "work", id, "5", []byte("6789"))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("chunk past the declared size = %d, want 413: %s", rec.Code, rec.Body)
	}

	// One chunk larger than the server takes in one request.
	big := mustBeginUpload(t, srv, "big.bin", int(maxUploadChunkSize)+2)
	rec = appendUploadReq(t, srv, "work", big, "0", make([]byte, maxUploadChunkSize+1))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized chunk = %d, want 413", rec.Code)
	}
	var status map[string]any
	decodeJSON(t, uploadStatusReq(t, srv, "work", big), &status)
	if status["offset"].(float64) != 0 {
		t.Errorf("oversized chunk left %v bytes staged", status["offset"])
	}
}

func TestChunkedUpload_unknownUpload404(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	known := mustBeginUpload(t, srv, "a.bin", 4)
	for _, id := range []string{newTransferID(), "not-an-id", strings.Repeat("A", 32)} {
		checks := map[string]*httptest.ResponseRecorder{
			"append":   appendUploadReq(t, srv, "work", id, "0", []byte("x")),
			"status":   uploadStatusReq(t, srv, "work", id),
			"complete": completeUploadReq(t, srv, "work", id, ""),
			"delete":   deleteUploadReq(t, srv, "work", id),
		}
		for name, rec := range checks {
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %q: status = %d, want 404", name, id, rec.Code)
			}
		}
	}
	checks := map[string]*httptest.ResponseRecorder{
		"append":   appendUploadReq(t, srv, "nope", known, "0", []byte("x")),
		"status":   uploadStatusReq(t, srv, "nope", known),
		"complete": completeUploadReq(t, srv, "nope", known, ""),
		"delete":   deleteUploadReq(t, srv, "nope", known),
	}
	for name, rec := range checks {
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s in an unknown notebook: status = %d, want 404", name, rec.Code)
		}
	}
}

func TestChunkedUpload_completeBeforeAllBytes409(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	id := mustBeginUpload(t, srv, "a.bin", 10)

	// Nothing staged yet.
	rec := completeUploadReq(t, srv, "work", id, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("complete with no data = %d, want 409: %s", rec.Code, rec.Body)
	}
	mustAppend(t, srv, id, 0, []byte("12345"))
	rec = completeUploadReq(t, srv, "work", id, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("early complete = %d, want 409: %s", rec.Code, rec.Body)
	}
	var resp map[string]any
	decodeJSON(t, rec, &resp)
	if resp["offset"].(float64) != 5 {
		t.Errorf("reported offset = %v, want 5", resp["offset"])
	}
	// Still resumable afterwards.
	mustAppend(t, srv, id, 5, []byte("67890"))
	if rec := completeUploadReq(t, srv, "work", id, ""); rec.Code != http.StatusCreated {
		t.Errorf("complete = %d: %s", rec.Code, rec.Body)
	}
}

func TestChunkedUpload_checksumMismatchStoresNothing(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	content := []byte("these bytes arrived")
	id := mustBeginUpload(t, srv, "a.bin", len(content))
	mustAppend(t, srv, id, 0, content)

	// Not a checksum at all: refused, upload left alone.
	if rec := completeUploadReq(t, srv, "work", id, "abc123"); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed checksum = %d, want 400: %s", rec.Code, rec.Body)
	}

	rec := completeUploadReq(t, srv, "work", id, shaHex([]byte("these bytes were sent")))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("mismatch = %d, want 422: %s", rec.Code, rec.Body)
	}
	if uploadStore(t, srv).Has(shaHex(content)) {
		t.Error("corrupted upload reached the store")
	}
	entry, err := uploadJournalEntry(t, srv, id)
	if err != nil || entry.State != resources.StateAborted {
		t.Errorf("journal entry = %+v, %v; want aborted", entry, err)
	}
	if _, err := os.Stat(uploadJobDir(workNotebook(t, srv), id)); !os.IsNotExist(err) {
		t.Error("staged bytes of a corrupted upload should be discarded")
	}
	// The bad bytes cannot be resumed.
	if rec := uploadStatusReq(t, srv, "work", id); rec.Code != http.StatusNotFound {
		t.Errorf("status after mismatch = %d, want 404", rec.Code)
	}
}

func TestChunkedUpload_completeIsRetrySafe(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	content := []byte("reply lost on the way back")
	id := mustBeginUpload(t, srv, "notes.txt", len(content))
	mustAppend(t, srv, id, 0, content)

	first := completeUploadReq(t, srv, "work", id, "")
	if first.Code != http.StatusCreated {
		t.Fatalf("complete = %d: %s", first.Code, first.Body)
	}
	var a map[string]any
	decodeJSON(t, first, &a)

	// The same request again, as a client that never saw the reply
	// would send it.
	again := completeUploadReq(t, srv, "work", id, shaHex(content))
	if again.Code != http.StatusOK {
		t.Fatalf("repeated complete = %d, want 200: %s", again.Code, again.Body)
	}
	var b map[string]any
	decodeJSON(t, again, &b)
	if b["sha"] != a["sha"] || b["filename"] != a["filename"] || b["size"] != a["size"] || b["mime"] != a["mime"] || b["id"] != id {
		t.Errorf("repeated complete = %v, first = %v", b, a)
	}
	if b["created"] != false {
		t.Errorf("repeated complete created = %v, want false", b["created"])
	}
	// But not with a checksum for different bytes.
	if rec := completeUploadReq(t, srv, "work", id, shaHex([]byte("other"))); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("repeated complete with a wrong checksum = %d, want 422", rec.Code)
	}
}

func TestChunkedUpload_dedupHitIsNotCreated(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	content := []byte("already here")
	if rec := postResource(t, srv, "work", "first.txt", "text/plain", content); rec.Code != http.StatusCreated {
		t.Fatalf("seed upload = %d", rec.Code)
	}
	id := mustBeginUpload(t, srv, "second.txt", len(content))
	mustAppend(t, srv, id, 0, content)
	rec := completeUploadReq(t, srv, "work", id, shaHex(content))
	if rec.Code != http.StatusCreated {
		t.Fatalf("complete = %d: %s", rec.Code, rec.Body)
	}
	var resp map[string]any
	decodeJSON(t, rec, &resp)
	if resp["created"] != false || resp["sha"] != shaHex(content) {
		t.Errorf("complete = %v, want a dedup hit", resp)
	}
}

func TestChunkedUpload_cancelDiscardsStagedBytes(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	id := mustBeginUpload(t, srv, "a.bin", 10)
	mustAppend(t, srv, id, 0, []byte("12345"))

	rec := deleteUploadReq(t, srv, "work", id)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d: %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(uploadJobDir(workNotebook(t, srv), id)); !os.IsNotExist(err) {
		t.Error("staging dir should be removed")
	}
	entry, err := uploadJournalEntry(t, srv, id)
	if err != nil || entry.State != resources.StateAborted {
		t.Errorf("journal entry = %+v, %v; want aborted", entry, err)
	}
	if rec := appendUploadReq(t, srv, "work", id, "5", []byte("67890")); rec.Code != http.StatusNotFound {
		t.Errorf("append after cancel = %d, want 404", rec.Code)
	}
	if rec := deleteUploadReq(t, srv, "work", id); rec.Code != http.StatusNotFound {
		t.Errorf("second cancel = %d, want 404", rec.Code)
	}
}

func TestChunkedUpload_chunkRenewsReservation(t *testing.T) {
	srv := newQuotaServer(t, 10)
	id := mustBeginUpload(t, srv, "most.bin", 8)

	// Idle past the reservation window, and still fits: the chunk is
	// taken and the reservation counts again.
	ageUploadEntry(t, srv, id, 2*resources.ReservationTTL)
	mustAppend(t, srv, id, 0, []byte("1234"))
	if rec := postResource(t, srv, "work", "five.txt", "text/plain", []byte("12345")); rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("upload beside a renewed reservation = %d, want 507", rec.Code)
	}

	// Idle again, and this time someone else took the space meanwhile.
	ageUploadEntry(t, srv, id, 2*resources.ReservationTTL)
	if rec := postResource(t, srv, "work", "five.txt", "text/plain", []byte("12345")); rec.Code != http.StatusCreated {
		t.Fatalf("upload after the reservation lapsed = %d, want 201: %s", rec.Code, rec.Body)
	}
	rec := appendUploadReq(t, srv, "work", id, "4", []byte("5678"))
	if rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("chunk on a lapsed reservation that no longer fits = %d, want 507: %s", rec.Code, rec.Body)
	}
	var status map[string]any
	decodeJSON(t, uploadStatusReq(t, srv, "work", id), &status)
	if status["offset"].(float64) != 4 {
		t.Errorf("refused chunk landed: offset = %v, want 4", status["offset"])
	}
}

func TestChunkedUpload_completeRechecksLapsedReservation(t *testing.T) {
	srv := newQuotaServer(t, 10)
	id := mustBeginUpload(t, srv, "most.bin", 8)
	mustAppend(t, srv, id, 0, []byte("12345678"))
	ageUploadEntry(t, srv, id, 2*resources.ReservationTTL)
	if rec := postResource(t, srv, "work", "five.txt", "text/plain", []byte("12345")); rec.Code != http.StatusCreated {
		t.Fatalf("upload after the reservation lapsed = %d, want 201", rec.Code)
	}
	if rec := completeUploadReq(t, srv, "work", id, ""); rec.Code != http.StatusInsufficientStorage {
		t.Errorf("complete past the quota = %d, want 507: %s", rec.Code, rec.Body)
	}
}

// Two requests carrying the same offset must not both land: that is
// what the offset is a fence against.
func TestChunkedUpload_racingChunksLandOnce(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	const n = 8
	chunk := bytes.Repeat([]byte("x"), 1024)
	id := mustBeginUpload(t, srv, "a.bin", n*len(chunk))

	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = appendUploadReq(t, srv, "work", id, "0", chunk).Code
		}(i)
	}
	wg.Wait()

	ok, conflict := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			conflict++
		}
	}
	if ok != 1 || conflict != n-1 {
		t.Errorf("racing chunks: %d accepted, %d refused (codes %v); want 1 and %d", ok, conflict, codes, n-1)
	}
	var status map[string]any
	decodeJSON(t, uploadStatusReq(t, srv, "work", id), &status)
	if status["offset"].(float64) != float64(len(chunk)) {
		t.Errorf("offset = %v, want %d", status["offset"], len(chunk))
	}
}

func TestChunkedUpload_crossOriginRefused(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	id := mustBeginUpload(t, srv, "a.bin", 4)
	req := httptest.NewRequest(http.MethodPatch, "/n/work/uploads/"+id, strings.NewReader("abcd"))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Noteroot-Offset", "0")
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-origin chunk = %d, want 403", rec.Code)
	}
}

// The sweep that clears abandoned import jobs also clears abandoned
// uploads, and gives their reservation back.
func TestSweepUploads_removesStaleUploadsAndAbortsThem(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	stale := mustBeginUpload(t, srv, "stale.bin", 10)
	fresh := mustBeginUpload(t, srv, "fresh.bin", 10)
	empty := mustBeginUpload(t, srv, "empty.bin", 10)
	mustAppend(t, srv, stale, 0, []byte("12345"))
	mustAppend(t, srv, fresh, 0, []byte("12345"))

	old := time.Now().Add(-transferTTL - time.Hour)
	if err := os.Chtimes(filepath.Join(uploadJobDir(nb, stale), uploadDataName), old, old); err != nil {
		t.Fatal(err)
	}

	srv.runGCSweep()

	if _, err := os.Stat(uploadJobDir(nb, stale)); !os.IsNotExist(err) {
		t.Error("stale upload should be removed")
	}
	if entry, err := uploadJournalEntry(t, srv, stale); err != nil || entry.State != resources.StateAborted {
		t.Errorf("stale upload's journal entry = %+v, %v; want aborted", entry, err)
	}
	for _, id := range []string{fresh, empty} {
		if _, err := os.Stat(uploadJobDir(nb, id)); err != nil {
			t.Errorf("upload %s should survive the sweep: %v", id, err)
		}
		if entry, err := uploadJournalEntry(t, srv, id); err != nil || entry.State != resources.StatePending {
			t.Errorf("upload %s journal entry = %+v, %v; want pending", id, entry, err)
		}
	}
}

// Over a real connection: a chunk whose request dies part-way leaves the
// upload exactly where it was, and the client picks up from the offset
// the server reports.
func TestChunkedUpload_resumesAfterDroppedConnection(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	ts := httptest.NewServer(srv.http.Handler)
	defer ts.Close()

	content := bytes.Repeat([]byte("0123456789abcdef"), 4096) // 64 KiB
	const chunkSize = 24 << 10

	do := func(method, path string, headers map[string]string, body io.Reader) (*http.Response, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		raw, _ := io.ReadAll(resp.Body)
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatalf("%s %s: bad JSON %q", method, path, raw)
			}
		}
		return resp, out
	}
	jsonHdr := map[string]string{"Content-Type": "application/json"}

	resp, begun := do(http.MethodPost, "/n/work/uploads", jsonHdr,
		strings.NewReader(fmt.Sprintf(`{"filename":"video.bin","size":%d}`, len(content))))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("begin = %d", resp.StatusCode)
	}
	id := begun["id"].(string)

	chunkHdr := func(offset int) map[string]string {
		return map[string]string{"Content-Type": "application/octet-stream", "X-Noteroot-Offset": strconv.Itoa(offset)}
	}
	resp, out := do(http.MethodPatch, "/n/work/uploads/"+id, chunkHdr(0), bytes.NewReader(content[:chunkSize]))
	if resp.StatusCode != http.StatusOK || int(out["offset"].(float64)) != chunkSize {
		t.Fatalf("chunk 1 = %d %v", resp.StatusCode, out)
	}

	// Chunk 2 promises a full chunk, sends half, and the line drops.
	u := strings.TrimPrefix(ts.URL, "http://")
	conn, err := net.Dial("tcp", u)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(conn, "PATCH /n/work/uploads/%s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/octet-stream\r\nX-Noteroot-Offset: %d\r\nContent-Length: %d\r\n\r\n",
		id, u, chunkSize, chunkSize)
	_, _ = conn.Write(content[chunkSize : chunkSize+chunkSize/2])
	_ = conn.Close()

	// The server reports where the upload really is; poll briefly, the
	// dropped request is still being torn down.
	offset := -1
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, out = do(http.MethodGet, "/n/work/uploads/"+id, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		offset = int(out["offset"].(float64))
		if offset == chunkSize {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if offset != chunkSize {
		t.Fatalf("offset after a dropped chunk = %d, want %d (half a chunk must not land)", offset, chunkSize)
	}

	for offset < len(content) {
		end := min(offset+chunkSize, len(content))
		resp, out = do(http.MethodPatch, "/n/work/uploads/"+id, chunkHdr(offset), bytes.NewReader(content[offset:end]))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("chunk at %d = %d %v", offset, resp.StatusCode, out)
		}
		offset = int(out["offset"].(float64))
	}

	want := shaHex(content)
	hdr := map[string]string{"Content-Type": "application/json", "X-Content-SHA256": want}
	resp, out = do(http.MethodPost, "/n/work/uploads/"+id+"/complete", hdr, nil)
	if resp.StatusCode != http.StatusCreated || out["sha"] != want {
		t.Fatalf("complete = %d %v", resp.StatusCode, out)
	}
	get, err := ts.Client().Get(ts.URL + "/n/work/resources/" + want)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = get.Body.Close() }()
	stored, _ := io.ReadAll(get.Body)
	if !bytes.Equal(stored, content) {
		t.Errorf("stored blob differs from the uploaded file (%d bytes vs %d)", len(stored), len(content))
	}
}

func TestKeyedMutex_releasesItsEntries(t *testing.T) {
	var k keyedMutex
	unlockA := k.lock("a")
	unlockB := k.lock("b")
	if len(k.m) != 2 {
		t.Fatalf("held keys = %d, want 2", len(k.m))
	}
	// A second locker of "a" waits for the first.
	got := make(chan struct{})
	go func() {
		unlock := k.lock("a")
		close(got)
		unlock()
	}()
	select {
	case <-got:
		t.Fatal("second locker got the key while it was held")
	case <-time.After(20 * time.Millisecond):
	}
	unlockA()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("second locker never got the key")
	}
	unlockB()
	deadline := time.Now().Add(2 * time.Second)
	for {
		k.mu.Lock()
		n := len(k.m)
		k.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("released keys still tracked: %d", n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestPolicyErrorStatus(t *testing.T) {
	cases := map[int]error{
		http.StatusRequestEntityTooLarge: fmt.Errorf("%w: 9 > 5", resources.ErrTooLarge),
		http.StatusUnsupportedMediaType:  fmt.Errorf("%w: x", resources.ErrBadMIME),
		http.StatusBadRequest:            errors.New("something else"),
	}
	for want, err := range cases {
		if got := policyErrorStatus(err); got != want {
			t.Errorf("policyErrorStatus(%v) = %d, want %d", err, got, want)
		}
	}
}

func TestUploadStoreStatus(t *testing.T) {
	if got := storeErrorStatus(errors.New("resources: write: disk full")); got != http.StatusBadGateway {
		t.Errorf("write error = %d, want 502", got)
	}
	if got := storeErrorStatus(errors.New("boom")); got != http.StatusInternalServerError {
		t.Errorf("other error = %d, want 500", got)
	}
}

// The global budget is re-checked too when a lapsed reservation is
// taken out again.
func TestChunkedUpload_lapsedReservationRechecksGlobalQuota(t *testing.T) {
	srv := newGlobalQuotaServer(t, 0, 10)
	rec := beginUploadReq(t, srv, "alpha", `{"filename":"most.bin","size":8}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("begin = %d: %s", rec.Code, rec.Body)
	}
	var begun map[string]any
	decodeJSON(t, rec, &begun)
	id := begun["id"].(string)

	ageUploadEntryIn(t, srv, "alpha", id, 2*resources.ReservationTTL)
	if rec := postResource(t, srv, "beta", "five.txt", "text/plain", []byte("12345")); rec.Code != http.StatusCreated {
		t.Fatalf("upload to the other notebook = %d, want 201: %s", rec.Code, rec.Body)
	}
	if rec := appendUploadReq(t, srv, "alpha", id, "0", []byte("1234")); rec.Code != http.StatusInsufficientStorage {
		t.Errorf("chunk past the global quota = %d, want 507: %s", rec.Code, rec.Body)
	}
}

// One-request and presigned uploads are pending journal entries as
// well; their ids are not chunked uploads.
func TestChunkedUpload_otherPendingEntriesAreNotUploads(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	_, journal, cleanup, err := srv.openResources(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	id, err := journal.Begin("presigned.bin", 4, "application/octet-stream")
	cleanup()
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string]*httptest.ResponseRecorder{
		"append":   appendUploadReq(t, srv, "work", id, "0", []byte("abcd")),
		"status":   uploadStatusReq(t, srv, "work", id),
		"complete": completeUploadReq(t, srv, "work", id, ""),
		"delete":   deleteUploadReq(t, srv, "work", id),
	}
	for name, rec := range checks {
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s on a non-chunked pending entry = %d, want 404", name, rec.Code)
		}
	}
	if entry, err := uploadJournalEntry(t, srv, id); err != nil || entry.State != resources.StatePending {
		t.Errorf("entry = %+v, %v; the other upload must be left alone", entry, err)
	}
}

// skipIfRoot skips tests that provoke I/O errors through file modes,
// which root ignores.
func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("file modes do not restrict root")
	}
}

func chmodFor(t *testing.T, path string, mode, restore os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, restore) })
}

func TestChunkedUpload_beginAbortsWhenStagingFails(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	// The staging area's parent is a file: no directory can be made.
	if err := os.MkdirAll(nb.Layout.Transfers(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nb.Layout.Transfers(), "upload"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := beginUploadReq(t, srv, "work", `{"filename":"a.bin","size":10}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("begin = %d, want 500: %s", rec.Code, rec.Body)
	}
	// The reservation it took is given back.
	_, journal, cleanup, err := srv.openResources(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	counts, err := journal.CountByState()
	if err != nil || counts[resources.StatePending] != 0 || counts[resources.StateAborted] != 1 {
		t.Errorf("journal = %v, %v; want one aborted entry and none pending", counts, err)
	}
	// And the sweep copes with a staging area it cannot list.
	if n := srv.sweepUploads(nb, journal); n != 0 {
		t.Errorf("sweep removed %d", n)
	}
}

func TestChunkedUpload_resourcesUnavailable(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	id := mustBeginUpload(t, srv, "a.bin", 4)
	// The blob store's root is a file: the store cannot be opened.
	if err := os.RemoveAll(nb.Layout.Resources()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nb.Layout.Resources(), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := beginUploadReq(t, srv, "work", `{"filename":"b.bin","size":4}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("begin = %d, want 500", rec.Code)
	}
	if rec := uploadStatusReq(t, srv, "work", id); rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
}

func TestChunkedUpload_stagingReadError(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	id := mustBeginUpload(t, srv, "a.bin", 4)
	// The staging directory turned into a file.
	dir := uploadJobDir(nb, id)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := appendUploadReq(t, srv, "work", id, "0", []byte("abcd")); rec.Code != http.StatusInternalServerError {
		t.Errorf("append = %d, want 500: %s", rec.Code, rec.Body)
	}
}

func TestChunkedUpload_writeErrorLeavesUploadResumable(t *testing.T) {
	skipIfRoot(t)
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	id := mustBeginUpload(t, srv, "a.bin", 4)
	dir := uploadJobDir(nb, id)

	chmodFor(t, dir, 0o555, 0o755)
	if rec := appendUploadReq(t, srv, "work", id, "0", []byte("abcd")); rec.Code != http.StatusInternalServerError {
		t.Fatalf("append into a read-only staging dir = %d, want 500: %s", rec.Code, rec.Body)
	}
	// The cancel cannot remove it either while its parent is read-only.
	chmodFor(t, filepath.Dir(dir), 0o555, 0o755)
	if rec := deleteUploadReq(t, srv, "work", id); rec.Code != http.StatusInternalServerError {
		t.Errorf("cancel that cannot remove the staging dir = %d, want 500: %s", rec.Code, rec.Body)
	}
	if err := os.Chmod(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := mustAppend(t, srv, id, 0, []byte("abcd")); got != 4 {
		t.Errorf("offset after the retry = %d, want 4", got)
	}
}

func TestChunkedUpload_completeSurvivesStoreFailure(t *testing.T) {
	skipIfRoot(t)
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	content := []byte("the backend is having a moment")
	id := mustBeginUpload(t, srv, "a.bin", len(content))
	mustAppend(t, srv, id, 0, content)
	part := filepath.Join(uploadJobDir(nb, id), uploadDataName)

	// Staged bytes unreadable.
	if err := os.Chmod(part, 0o000); err != nil {
		t.Fatal(err)
	}
	if rec := completeUploadReq(t, srv, "work", id, ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("complete with unreadable staged bytes = %d, want 500: %s", rec.Code, rec.Body)
	}
	if err := os.Chmod(part, 0o644); err != nil {
		t.Fatal(err)
	}

	// Store refuses the write.
	chmodFor(t, nb.Layout.Resources(), 0o555, 0o755)
	rec := completeUploadReq(t, srv, "work", id, shaHex(content))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("complete against a failing store = %d, want 500: %s", rec.Code, rec.Body)
	}
	// Nothing was lost: the upload is still there, whole, and the same
	// request succeeds once the store is back.
	var status map[string]any
	decodeJSON(t, uploadStatusReq(t, srv, "work", id), &status)
	if status["offset"].(float64) != float64(len(content)) {
		t.Fatalf("offset after a failed complete = %v, want %d", status["offset"], len(content))
	}
	if err := os.Chmod(nb.Layout.Resources(), 0o755); err != nil {
		t.Fatal(err)
	}
	rec = completeUploadReq(t, srv, "work", id, shaHex(content))
	if rec.Code != http.StatusCreated {
		t.Errorf("complete after the store came back = %d, want 201: %s", rec.Code, rec.Body)
	}
}

func TestSweepUploads_skipsWhatItCannotRemove(t *testing.T) {
	skipIfRoot(t)
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	id := mustBeginUpload(t, srv, "stale.bin", 10)
	mustAppend(t, srv, id, 0, []byte("12345"))
	base := filepath.Dir(uploadJobDir(nb, id))
	// A stray file beside the uploads is not an upload.
	if err := os.WriteFile(filepath.Join(base, "stray"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-transferTTL - time.Hour)
	if err := os.Chtimes(filepath.Join(uploadJobDir(nb, id), uploadDataName), old, old); err != nil {
		t.Fatal(err)
	}
	_, journal, cleanup, err := srv.openResources(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	chmodFor(t, uploadJobDir(nb, id), 0o555, 0o755)
	if n := srv.sweepUploads(nb, journal); n != 0 {
		t.Errorf("sweep counted %d uploads it could not remove", n)
	}
	// Its reservation is only released with the bytes.
	if entry, err := journal.Get(id); err != nil || entry.State != resources.StatePending {
		t.Errorf("entry = %+v, %v; want still pending", entry, err)
	}
	if err := os.Chmod(uploadJobDir(nb, id), 0o755); err != nil {
		t.Fatal(err)
	}
	if n := srv.sweepUploads(nb, journal); n != 1 {
		t.Errorf("sweep removed %d, want 1", n)
	}
}

func TestExtendUploadDeadline_disabledByZeroTimeout(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	srv.uploadTimeout = 0
	id := mustBeginUpload(t, srv, "a.bin", 4)
	if got := mustAppend(t, srv, id, 0, []byte("abcd")); got != 4 {
		t.Errorf("offset = %d, want 4", got)
	}
}

func TestWriteReservationError(t *testing.T) {
	rec := httptest.NewRecorder()
	writeReservationError(rec, fmt.Errorf("%w: full", ErrQuotaExceeded))
	if rec.Code != http.StatusInsufficientStorage {
		t.Errorf("quota error = %d, want 507", rec.Code)
	}
	rec = httptest.NewRecorder()
	writeReservationError(rec, errors.New("journal touch: database is closed"))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("storage error = %d, want 500", rec.Code)
	}
}

// The one-request upload shares its error mapping with the chunked
// path since #117; a store that refuses the write must still come back
// as a server error and leave no pending journal entry behind.
func TestUploadResource_storeFailureAbortsTheEntry(t *testing.T) {
	skipIfRoot(t)
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	// One upload first, so the store's directories exist to be locked.
	if rec := postResource(t, srv, "work", "first.txt", "text/plain", []byte("first")); rec.Code != http.StatusCreated {
		t.Fatalf("seed upload = %d: %s", rec.Code, rec.Body)
	}
	chmodFor(t, nb.Layout.Resources(), 0o555, 0o755)

	rec := postResource(t, srv, "work", "second.txt", "text/plain", []byte("second"))
	if rec.Code != http.StatusInternalServerError && rec.Code != http.StatusBadGateway {
		t.Fatalf("upload against a failing store = %d, want 500 or 502: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "store failed") {
		t.Errorf("body = %s, want a store failure", rec.Body)
	}
	if err := os.Chmod(nb.Layout.Resources(), 0o755); err != nil {
		t.Fatal(err)
	}
	_, journal, cleanup, err := srv.openResources(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	counts, err := journal.CountByState()
	if err != nil {
		t.Fatal(err)
	}
	if n := counts[resources.StatePending]; n != 0 {
		t.Errorf("pending entries after a failed store = %d, want 0", n)
	}
}

// With an S3 store the browser normally PUTs straight to the bucket,
// but the chunked routes are backend-agnostic: the server assembles the
// file locally and stores it remotely at complete.
func TestChunkedUpload_s3StoreReceivesTheAssembledBlob(t *testing.T) {
	f := newS3Fake(t)
	srv := newS3Server(t, resourceFixture(t), f, nil)
	content := []byte("assembled on the server, stored in the bucket")
	id := mustBeginUpload(t, srv, "remote.bin", len(content))
	offset := mustAppend(t, srv, id, 0, content[:20])
	mustAppend(t, srv, id, offset, content[20:])

	want := shaHex(content)
	if f.has(want) {
		t.Fatal("blob reached the bucket before complete")
	}
	rec := completeUploadReq(t, srv, "work", id, want)
	if rec.Code != http.StatusCreated {
		t.Fatalf("complete = %d: %s", rec.Code, rec.Body)
	}
	if !f.has(want) || !bytes.Equal(f.get(want), content) {
		t.Error("assembled blob missing from, or wrong in, the remote store")
	}
	if entry, err := uploadJournalEntry(t, srv, id); err != nil || entry.State != resources.StateCommitted || entry.SHA != want {
		t.Errorf("journal entry = %+v, %v; want committed", entry, err)
	}
}
