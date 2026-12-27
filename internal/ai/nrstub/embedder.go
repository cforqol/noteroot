package nrstub

import (
	"encoding/json"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Embedder is a stub of an OpenAI-compatible /v1/embeddings endpoint that
// answers bag-of-words vectors, so a test binary can index without a model.
type Embedder struct{ srv *httptest.Server }

// NewEmbedder starts the stub.
func NewEmbedder(t testing.TB) *Embedder {
	t.Helper()
	e := &Embedder{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Input []string `json:"input"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		data := make([]item, len(in.Input))
		for i, v := range BagOfWords(in.Input, 32) {
			data[i] = item{Index: i, Embedding: v}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)
	return e
}

// URL is the endpoint to put in the sidecar config.
func (e *Embedder) URL() string { return e.srv.URL }

// BagOfWords is the stub's embedding: hashed word counts in dim dimensions plus
// a small constant so no vector is zero. Tests that need the same numbers
// without HTTP call it directly.
func BagOfWords(texts []string, dim int) [][]float32 {
	out := make([][]float32, len(texts))
	for i, s := range texts {
		v := make([]float32, dim)
		v[0] = 0.01
		for _, wd := range strings.Fields(strings.ToLower(s)) {
			h := fnv.New32a()
			_, _ = h.Write([]byte(wd))
			v[h.Sum32()%uint32(dim)]++
		}
		out[i] = v
	}
	return out
}
