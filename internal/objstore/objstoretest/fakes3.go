package objstoretest

import (
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FakeS3 is a minimal path-style S3 server: PUT, GET, HEAD, DELETE and
// ListObjectsV2 with continuation tokens. It does not verify signatures but
// rejects requests that carry none (403), so a client that forgets to sign
// is caught. Inject, when set, may return a non-zero status to fail a
// request before it is handled (failure injection for mid-operation
// errors); it may also sleep to simulate a timeout.
type FakeS3 struct {
	*httptest.Server
	Bucket string

	mu     sync.Mutex
	objs   map[string]fakeObj
	Inject func(r *http.Request) int
	// IfNoneMatch is how a PUT carrying "If-None-Match: *" is treated:
	// "" ignores the header (older S3 and some clones: the object is
	// overwritten), "honor" answers 412 when the key exists, "501" answers
	// 501 Not Implemented.
	IfNoneMatch string
}

type fakeObj struct {
	data []byte
	mod  time.Time
}

// NewFakeS3 starts the server; the caller closes it.
func NewFakeS3(bucket string) *FakeS3 {
	f := &FakeS3{Bucket: bucket, objs: map[string]fakeObj{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// Keys returns the stored keys, sorted.
func (f *FakeS3) Keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.objs))
	for k := range f.objs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Object returns a copy of the stored bytes of key.
func (f *FakeS3) Object(key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.objs[key]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), o.data...), true
}

type listResult struct {
	XMLName               xml.Name   `xml:"ListBucketResult"`
	IsTruncated           bool       `xml:"IsTruncated"`
	NextContinuationToken string     `xml:"NextContinuationToken,omitempty"`
	Contents              []listItem `xml:"Contents"`
}

type listItem struct {
	Key          string `xml:"Key"`
	Size         int64  `xml:"Size"`
	LastModified string `xml:"LastModified"`
}

func (f *FakeS3) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" && r.URL.Query().Get("X-Amz-Signature") == "" {
		http.Error(w, "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden)
		return
	}
	if f.Inject != nil {
		if st := f.Inject(r); st != 0 {
			http.Error(w, "<Error><Code>Injected</Code></Error>", st)
			return
		}
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/"+f.Bucket)
	if !ok {
		http.NotFound(w, r)
		return
	}
	key := strings.TrimPrefix(rest, "/")
	if key == "" {
		f.list(w, r)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		if r.Header.Get("If-None-Match") == "*" {
			if f.IfNoneMatch == "501" {
				http.Error(w, "<Error><Code>NotImplemented</Code></Error>", http.StatusNotImplemented)
				return
			}
			if _, exists := f.objs[key]; exists && f.IfNoneMatch == "honor" {
				http.Error(w, "<Error><Code>PreconditionFailed</Code></Error>", http.StatusPreconditionFailed)
				return
			}
		}
		b, err := io.ReadAll(r.Body)
		if err != nil || (r.ContentLength >= 0 && int64(len(b)) != r.ContentLength) {
			http.Error(w, "short body", http.StatusBadRequest)
			return
		}
		f.objs[key] = fakeObj{data: b, mod: time.Now().UTC()}
		w.WriteHeader(http.StatusOK)
	case http.MethodGet, http.MethodHead:
		o, ok := f.objs[key]
		if !ok {
			http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(o.data)))
		w.Header().Set("Last-Modified", o.mod.Format(http.TimeFormat))
		if r.Method == http.MethodGet {
			_, _ = w.Write(o.data)
		}
	case http.MethodDelete:
		delete(f.objs, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *FakeS3) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("list-type") != "2" {
		http.Error(w, "only list-type=2", http.StatusBadRequest)
		return
	}
	prefix, after := q.Get("prefix"), q.Get("continuation-token")
	max, _ := strconv.Atoi(q.Get("max-keys"))
	if max <= 0 {
		max = 1000
	}
	f.mu.Lock()
	var keys []string
	for k := range f.objs {
		if strings.HasPrefix(k, prefix) && k > after {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	res := listResult{}
	if len(keys) > max {
		keys = keys[:max]
		res.IsTruncated = true
		res.NextContinuationToken = keys[len(keys)-1]
	}
	for _, k := range keys {
		o := f.objs[k]
		res.Contents = append(res.Contents, listItem{Key: k, Size: int64(len(o.data)), LastModified: o.mod.Format(time.RFC3339)})
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(res)
}

// NewGarbageListServer answers every request with 200 and a body that is
// not a ListBucketResult, to test decode failures.
func NewGarbageListServer(bucket string) *FakeS3 {
	f := &FakeS3{Bucket: bucket, objs: map[string]fakeObj{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<not-closed"))
	}))
	return f
}
