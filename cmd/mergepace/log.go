package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/mergepace/mergepace/internal/reqid"
)

// logEnv names the setting that picks the log's format.
const logEnv = "MERGEPACE_LOG"

// severityKey and messageKey are the names log services expect.
const (
	severityKey = "severity"
	messageKey  = "message"
)

// newLogger reads MERGEPACE_LOG (v) and returns the server's logger. Unset or
// "text" is plain text; "json" is one JSON object per line that log services
// can filter and alert on. Anything else is an error that says what to write.
func newLogger(w io.Writer, v, version string) (*slog.Logger, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "text":
		return slog.New(slog.NewTextHandler(w, nil)), nil
	case "json":
		h := slog.NewJSONHandler(w, &slog.HandlerOptions{ReplaceAttr: jsonLogKeys})
		return slog.New(stackTraceHandler{h}).With("version", version), nil
	}
	return nil, fmt.Errorf("%s=%q isn't a log format: write json for one JSON line per message, or remove it for plain text", logEnv, v)
}

// jsonLogKeys renames the top-level keys to the names log services expect:
// severity (DEBUG, INFO, WARNING, ERROR) and message.
func jsonLogKeys(groups []string, a slog.Attr) slog.Attr {
	if len(groups) > 0 {
		return a
	}
	switch a.Key {
	case slog.LevelKey:
		if lv, ok := a.Value.Any().(slog.Level); ok {
			s := lv.String()
			if lv >= slog.LevelWarn && lv < slog.LevelError {
				s = "WARNING"
			}
			if i := strings.IndexAny(s, "+-"); i > 0 { // WARN+2 and the like
				s = s[:i]
			}
			if s == "WARN" {
				s = "WARNING"
			}
			return slog.Attr{Key: severityKey, Value: slog.StringValue(s)}
		}
	case slog.MessageKey:
		return slog.Attr{Key: messageKey, Value: a.Value}
	}
	return a
}

// requestIDKey is the field that ties a line to the request it came from.
const requestIDKey = "request_id"

// stackTraceHandler copies a line's "stack" attribute to "stack_trace", the
// name many log services group crashes by. The "stack" attribute stays. It
// also adds request_id to a line logged with a request's context.
type stackTraceHandler struct{ slog.Handler }

func (h stackTraceHandler) Handle(ctx context.Context, r slog.Record) error {
	var trace string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "stack" {
			trace = a.Value.String()
			return false
		}
		return true
	})
	id := reqid.From(ctx)
	if trace != "" || id != "" {
		r = r.Clone()
	}
	if trace != "" {
		r.AddAttrs(slog.String("stack_trace", trace))
	}
	if id != "" {
		r.AddAttrs(slog.String(requestIDKey, id))
	}
	return h.Handler.Handle(ctx, r)
}

func (h stackTraceHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return stackTraceHandler{h.Handler.WithAttrs(as)}
}

func (h stackTraceHandler) WithGroup(name string) slog.Handler {
	return stackTraceHandler{h.Handler.WithGroup(name)}
}
