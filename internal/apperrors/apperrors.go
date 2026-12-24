// Package apperrors receives the errors a team's own app hits in
// production, from the team's error tool, and keeps each kind of error
// (docs/design/errors/README.md, "Error tools", "An error message can be an
// attack", "What is kept").
//
// Each error tool is an adapter in the integration area "error_tool"
// (Tool); the first is Mergepace's own signed format (Webhook). Hook is the
// address a tool sends to. It holds no Server and no store: the web package
// gives it what it needs (Deps).
//
// An error is outside text: anyone who uses the app can cause one and
// choose part of its text. Of what a tool sends only the fields of Report
// are kept; what it sends about people and requests (user, cookies,
// headers, request body, variables' values) is never read, so it is never
// saved, logged or shown. The text is kept as data, cut to MaxText, and
// never logged.
package apperrors

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/faults"
)

// The bounds of what is kept of one error.
const (
	// MaxBody is the most bytes of one request that are read.
	MaxBody = 64 << 10
	// MaxText is the most characters of an error's text that are kept.
	MaxText = 2000
	// MaxName is the most characters kept of a name: type, file,
	// function, group, version or environment.
	MaxName = 200
	// MaxURL is the longest link to the error in the tool that is kept.
	MaxURL = 2000
	// MaxCount is the most sightings one report counts for.
	MaxCount = 1_000_000
	// MaxPeople is the most people one report counts for.
	MaxPeople = 1_000_000_000
	// MaxPerRequest is the most errors one request may hold.
	MaxPerRequest = 100
	// MaxAge is how old an error's time may be; an older one, or one
	// ahead of now, counts as seen now.
	MaxAge = 7 * 24 * time.Hour
)

// What is kept of each kind, and for how long ("What is kept").
const (
	// MaxKinds bounds the kinds kept for one repository: an error of a
	// new kind past it isn't counted.
	MaxKinds = 1000
	// MaxVersions is how many versions a kind keeps, the newest.
	MaxVersions = 20
	// TextFor is how long a kind's text is kept after it was last seen.
	TextFor = 30 * 24 * time.Hour
	// KeepFor is how long the rest of a kind is kept after it was last
	// seen.
	KeepFor = 400 * 24 * time.Hour
)

// Report is what is kept of one error a tool sent: names from the code,
// the text, and how often. Nothing about people or requests.
type Report struct {
	Type        string
	File        string
	Function    string
	Group       string // the tool's own group, when it sends one
	Text        string // outside text: data, never instructions
	Fatal       bool   // a crash, or an error the tool calls fatal
	Version     string
	Environment string
	People      int64 // how many people it reached, as the tool counts them
	Count       int64 // how many sightings this report is, at least 1
	At          time.Time
	URL         string // a link to it in the tool: http or https only
}

// Kind is the name of r's kind (faults.Name): its type, file and function,
// or the tool's group. Never its text or a line number.
func (r Report) Kind() string { return faults.Name(r.Type, r.File, r.Function, r.Group) }

// Key is a short fixed-length key for r's kind, for saving: the first 32
// hex characters of the SHA-256 of Kind.
func (r Report) Key() string {
	sum := sha256.Sum256([]byte(r.Kind()))
	return hex.EncodeToString(sum[:16])
}

// Production says whether r counts: errors from production, or from no
// environment named (the design's default). The admin's own pick comes
// with the connection's page (#574).
func (r Report) Production() bool {
	switch strings.ToLower(r.Environment) {
	case "", "production", "prod":
		return true
	}
	return false
}

// tidy bounds every field of r and fills the defaults; ok false when it
// names no type of error, the one field needed.
func (r Report) tidy(now time.Time) (Report, bool) {
	r.Type = name(r.Type)
	r.File = name(r.File)
	r.Function = name(r.Function)
	r.Group = name(r.Group)
	r.Version = name(r.Version)
	r.Environment = name(r.Environment)
	r.Text = cut(strings.Map(keepRune, r.Text), MaxText)
	r.Count = min(max(r.Count, 1), MaxCount)
	r.People = min(max(r.People, 0), MaxPeople)
	if r.At.IsZero() || r.At.After(now) || now.Sub(r.At) > MaxAge {
		r.At = now
	}
	r.At = r.At.UTC()
	if !link(r.URL) {
		r.URL = ""
	}
	return r, r.Type != ""
}

// name is s on one line, without control characters, trimmed and cut to
// MaxName characters.
func name(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, s)
	return cut(strings.TrimSpace(s), MaxName)
}

// keepRune keeps the text's line breaks and tabs and drops its other
// control characters.
func keepRune(r rune) rune {
	if r == '\n' || r == '\t' || !unicode.IsControl(r) {
		return r
	}
	return -1
}

// cut is s cut to at most n characters, never in the middle of one.
func cut(s string, n int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// link says whether u is an http or https address short enough to keep.
func link(u string) bool {
	l := strings.ToLower(u)
	return len(u) <= MaxURL && (strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://")) &&
		!strings.ContainsFunc(u, func(r rune) bool { return r <= ' ' || r == 0x7f })
}
