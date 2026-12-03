package log

import (
	"context"
	"log/slog"
)

type reqIDKey struct{}

// RequestIDAttr is the log attribute that ties a line to its request's
// X-Request-Id.
const RequestIDAttr = "request_id"

// WithRequestID returns ctx carrying the request's id. An empty id
// returns ctx unchanged.
func WithRequestID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, reqIDKey{}, id)
}

// RequestIDFrom returns the id WithRequestID stored on ctx ("" if none).
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(reqIDKey{}).(string)
	return id
}

// WithRequestIDs wraps h so a record logged with a context that carries
// a request id (the *Context logging methods) gains a request_id
// attribute, unless the call already names one. Work with no request
// behind it, such as GC, backups and startup, logs no request_id at all.
func WithRequestIDs(h slog.Handler) slog.Handler { return reqIDHandler{h} }

type reqIDHandler struct{ slog.Handler }

func (h reqIDHandler) Handle(ctx context.Context, r slog.Record) error {
	if id := RequestIDFrom(ctx); id != "" {
		explicit := false
		r.Attrs(func(a slog.Attr) bool {
			explicit = a.Key == RequestIDAttr
			return !explicit
		})
		if !explicit {
			r.AddAttrs(slog.String(RequestIDAttr, id))
		}
	}
	return h.Handler.Handle(ctx, r)
}

func (h reqIDHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return reqIDHandler{h.Handler.WithAttrs(attrs)}
}

func (h reqIDHandler) WithGroup(name string) slog.Handler {
	return reqIDHandler{h.Handler.WithGroup(name)}
}
