package log

import (
	"io"
	"log/slog"
	"os"
)

func New(level string) *slog.Logger { return newWithWriter(level, os.Stdout) }

func newWithWriter(level string, w io.Writer) *slog.Logger {
	var l slog.Level
	bad := l.UnmarshalText([]byte(level)) != nil
	if bad {
		l = slog.LevelInfo
	}
	logger := slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: l}))
	if bad {
		// An unparseable NOTEROOT_LOG_LEVEL used to fall back silently, so
		// "why is debug not showing" had no lead at all.
		logger.Warn("invalid log level, falling back to info", "value", level)
	}
	return logger
}
