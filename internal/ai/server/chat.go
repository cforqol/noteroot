package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"noteroot/internal/ai/chat"
	"noteroot/internal/ai/nrclient"
)

func refuse(w http.ResponseWriter, err error) {
	status, code, msg := chat.Failure(err)
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "3600")
	}
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

// logID is the proxied request id when it is safe to log.
func logID(r *http.Request) string {
	if id := r.Header.Get("X-Request-Id"); len(id) <= 64 && deliveryRe.MatchString(id) {
		return id
	}
	return ""
}

func (s *Server) chatStart(w http.ResponseWriter, r *http.Request, slug string, nb Notebook) {
	if nb.Chat == nil {
		fail(w, http.StatusServiceUnavailable, "chat is not available for this notebook")
		return
	}
	var in struct {
		Question      string `json:"question"`
		AnchorPath    string `json:"anchor_path"`
		AnchorHeading string `json:"anchor_heading"`
	}
	if !decodeBody(w, r, &in, "question, anchor_path and anchor_heading") {
		return
	}
	id, err := nb.Chat.Start(chat.Input{Question: in.Question, AnchorPath: in.AnchorPath, AnchorHeading: in.AnchorHeading})
	if err != nil {
		s.log.Info("chat refused", "notebook", slug, "reason", err.Error(), "request_id", logID(r))
		refuse(w, err)
		return
	}
	s.log.Info("chat accepted", "notebook", slug, "run_id", id, "request_id", logID(r))
	writeJSON(w, http.StatusOK, map[string]string{"run_id": id})
}

// decodeBody reads one JSON object with known fields, at most maxChatBody
// bytes, and answers 400 or 413 itself when it cannot.
func decodeBody(w http.ResponseWriter, r *http.Request, into any, fields string) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxChatBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(into)
	if err == nil && dec.Decode(&struct{}{}) != io.EOF {
		err = errors.New("trailing data")
	}
	if err == nil {
		return true
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		fail(w, http.StatusRequestEntityTooLarge, "body too large")
	} else {
		fail(w, http.StatusBadRequest, "body must be one JSON object with "+fields)
	}
	return false
}

// chatSave saves the answer of a finished run as a note under ai/ (or, with
// preview, only renders it). The write is create-only and happens in the
// sidecar, with the sidecar's own token; the browser never holds one.
func (s *Server) chatSave(w http.ResponseWriter, r *http.Request, slug string, nb Notebook, runID string) {
	if nb.Chat == nil {
		fail(w, http.StatusServiceUnavailable, "chat is not available for this notebook")
		return
	}
	var in struct {
		Question string `json:"question"`
		Path     string `json:"path"`
		Preview  bool   `json:"preview"`
	}
	if !decodeBody(w, r, &in, "question, path and preview") {
		return
	}
	ctx := r.Context()
	if id := logID(r); id != "" {
		ctx = nrclient.WithRequestID(ctx, id)
	}
	res, err := nb.Chat.Save(ctx, chat.SaveInput{RunID: runID, Question: in.Question, Path: in.Path, Preview: in.Preview})
	if err != nil {
		s.log.Info("save refused", "notebook", slug, "run_id", runID, "reason", err.Error(), "request_id", logID(r))
		refuse(w, err)
		return
	}
	out := map[string]any{"path": res.Path, "created": res.Created, "confidence": res.Confidence}
	if in.Preview {
		out["content"] = res.Content
	}
	writeJSON(w, http.StatusOK, out)
}

// chatStream answers with server-sent events: retrieval, token, citation,
// usage, done, or one error. The server-wide write deadline is for ordinary
// routes; the stream gets its own, and the run itself is capped.
func (s *Server) chatStream(w http.ResponseWriter, r *http.Request, nb Notebook, runID string) {
	if nb.Chat == nil {
		fail(w, http.StatusServiceUnavailable, "chat is not available for this notebook")
		return
	}
	run, err := nb.Chat.Claim(runID)
	if err != nil {
		refuse(w, err)
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(streamTimeout))
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	send := func(e chat.Event) error {
		b, err := json.Marshal(e.Data)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Name, b); err != nil {
			return err
		}
		return rc.Flush()
	}
	_ = run.Stream(r.Context(), logID(r), send)
}

func (s *Server) runs(w http.ResponseWriter, r *http.Request, _ string, nb Notebook) {
	if nb.Chat == nil {
		fail(w, http.StatusServiceUnavailable, "chat is not available for this notebook")
		return
	}
	limit := defaultRuns
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	runs, err := nb.Chat.Runs(limit)
	if err != nil {
		s.log.Error("runs listing failed", "err", err)
		fail(w, http.StatusInternalServerError, "the assistant failed; see the sidecar log")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) usage(w http.ResponseWriter, _ *http.Request, _ string, nb Notebook) {
	if nb.Chat == nil {
		fail(w, http.StatusServiceUnavailable, "chat is not available for this notebook")
		return
	}
	u, err := nb.Chat.Usage()
	if err != nil {
		s.log.Error("usage read failed", "err", err)
		fail(w, http.StatusInternalServerError, "the assistant failed; see the sidecar log")
		return
	}
	writeJSON(w, http.StatusOK, u)
}
