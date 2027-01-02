// Package reqid gives each request an ID that its log lines carry. The ID is
// the trace ID of a valid `traceparent` header, else a new random one. It
// names no hosting service and pulls in no tracing library.
package reqid

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
)

// Header is the answer header that shows a request's ID.
const Header = "X-Request-Id"

type ctxKey struct{}

// Valid says whether s is exactly a trace ID: 32 lowercase hex digits, not
// all zero.
func Valid(s string) bool {
	if len(s) != 32 || strings.Trim(s, "0") == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// FromTraceparent returns the trace ID of a W3C `traceparent` value
// (version-traceid-parentid-flags), or "" when it isn't well formed. Nothing
// else from the value is kept.
func FromTraceparent(v string) string {
	p := strings.Split(strings.TrimSpace(v), "-")
	if len(p) < 4 || len(p[0]) != 2 || p[0] == "ff" || len(p[2]) != 16 || len(p[3]) != 2 {
		return ""
	}
	if !Valid(p[1]) {
		return ""
	}
	return p[1]
}

// New makes a random trace ID.
func New() string {
	var b [16]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			panic("reqid: no randomness: " + err.Error())
		}
		if id := hex.EncodeToString(b[:]); Valid(id) {
			return id
		}
	}
}

// ForRequest is the ID for r: its traceparent's trace ID when valid, else a
// new one.
func ForRequest(r *http.Request) string {
	if id := FromTraceparent(r.Header.Get("traceparent")); id != "" {
		return id
	}
	return New()
}

// With returns ctx carrying id. An id that isn't a valid trace ID is dropped.
func With(ctx context.Context, id string) context.Context {
	if !Valid(id) {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, id)
}

// From returns ctx's ID, or "" (work from a timer has none).
func From(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

// Keep returns a context for work a request starts in the background: it
// keeps the request's ID but not its cancellation.
func Keep(ctx context.Context) context.Context {
	return context.WithoutCancel(ctx)
}
