package httpapi

import (
	"archive/tar"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"syscall"

	rlog "noteroot/internal/log"
	"noteroot/internal/resources"
)

// publicCause names the few failure causes a client can act on. Anything
// else stays out of a response: an arbitrary error's text carries
// filesystem paths and upstream URLs.
func publicCause(err error) string {
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return "no space left on device"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	return ""
}

// withCause appends err's public cause, when it has one, to msg.
func withCause(msg string, err error) string {
	if cause := publicCause(err); cause != "" {
		return msg + ": " + cause
	}
	return msg
}

// serverError answers a server-side failure with msg (plus a public
// cause) and logs err in full under the same msg. The detail belongs in
// the log, not in a response body; the X-Request-Id header ties the two
// together. attrs are extra key/value pairs for the log line.
func (s *Server) serverError(w http.ResponseWriter, r *http.Request, status int, msg string, err error, attrs ...any) {
	args := append([]any{
		"err", rlog.RedactURLs(err),
		"method", r.Method,
		"path", r.URL.Path,
		"request_id", requestIDFrom(r.Context()),
	}, attrs...)
	s.log.Error(msg, args...)
	writeJSON(w, status, map[string]string{"error": withCause(msg, err)})
}

// importVaultFailure returns the per-entry message for a vault read or
// write (op) that failed while importing path. A sentinel is the
// archive's own doing and is named; anything else is the server's, so
// it is logged in full and reported without its detail.
func (s *Server) importVaultFailure(r *http.Request, slug, op, path string, err error) string {
	if isSentinel(err) {
		return op + " failed: " + publicError(err)
	}
	s.log.Error("import: note failed", "op", op, "notebook", slug, "path", s.logPathSlug(slug, path),
		"err", err, "request_id", requestIDFrom(r.Context()))
	return withCause(op+" failed", err)
}

// undo reports a best-effort cleanup step (aborting a journal entry,
// deleting a just-written blob) that failed. The request's answer is
// already decided, so the failure is only logged — but it must be: an
// entry left pending holds quota and a blob left behind is an orphan,
// both until GC. An abort that finds the entry already settled is not a
// failure. attrs are extra key/value pairs for the log line.
func (s *Server) undo(ctx context.Context, slug, step string, err error, attrs ...any) {
	if err == nil || errors.Is(err, resources.ErrBadState) || errors.Is(err, resources.ErrEntryNotFound) {
		return
	}
	args := append([]any{"step", step, "notebook", slug, "err", rlog.RedactURLs(err)}, attrs...)
	if id := requestIDFrom(ctx); id != "" {
		args = append(args, "request_id", id)
	}
	s.log.Warn("resource cleanup failed", args...)
}

// archiveFormatError reports whether err says the uploaded bytes are not
// a well-formed archive. Those messages are fixed strings of the gzip,
// flate and tar packages and describe the client's upload, so they are
// safe to return and useful to the client.
func archiveFormatError(err error) bool {
	var corrupt flate.CorruptInputError
	var tooBig *http.MaxBytesError
	return errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) ||
		errors.Is(err, tar.ErrHeader) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &corrupt) || errors.As(err, &tooBig)
}

// archiveFault is the client-facing text for a failed read of an
// uploaded archive. A malformed archive is described as prefix plus the
// library's own message. Anything else is an I/O error whose text can
// carry a server path (an import job's archive is read back from disk),
// so the response says only prefix, plus a public cause, and the detail
// goes to the log under the request id.
func (s *Server) archiveFault(r *http.Request, prefix string, err error) string {
	if archiveFormatError(err) {
		return prefix + ": " + err.Error()
	}
	s.log.Warn("import: archive read failed", "what", prefix, "notebook", r.PathValue("slug"),
		"err", rlog.RedactURLs(err), "request_id", requestIDFrom(r.Context()))
	if cause := publicCause(err); cause != "" {
		return "read failed: " + cause
	}
	return "read failed"
}
