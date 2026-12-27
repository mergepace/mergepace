// Package model is the area of integrations that answer a question in
// words: the language models recovery may ask to explain a stuck thing and
// pick one safe action (docs/design/recovery/README.md). Each adapter is a
// subpackage (openaicompat, anthropic) and registers in Registry; nothing
// outside an adapter names a service or a model.
//
// A model never decides anything here: recovery.Check reads its answer,
// and only a pair of action and target the case listed counts.
package model

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
)

// Config is one model connection: where to send the question, which model
// answers, and the key (a secret, opened only for the call).
type Config struct {
	// URL is the service's base address; "" uses the adapter's default
	// (an adapter with no default refuses an empty one).
	URL   string
	Model string
	Key   string
}

// Usage is what one answer used, as the service said; zero when it didn't.
type Usage struct {
	In, Out int
}

// Answer is a model's reply: its text, cut to MaxAnswerBytes, and usage.
type Answer struct {
	Text  string
	Usage Usage
}

// Model is one adapter.
type Model interface {
	Name() string
	Spec() integration.Spec
	// Ask sends one question (system instructions and the user's text)
	// and returns the reply. It gives up after Timeout. Errors are plain
	// words with neither the key nor the service's body in them.
	Ask(ctx context.Context, cfg Config, system, user string) (Answer, error)
	// Test makes one tiny call, to check a connection when it is saved.
	Test(ctx context.Context, cfg Config) error
}

// Registry holds the model adapters by name.
var Registry integration.Registry[Model]

// Limits shared by every adapter.
const (
	// Timeout is how long one question may take, retries included.
	Timeout = 60 * time.Second
	// MaxOutputTokens is the most a reply may be: a JSON object with a
	// two-sentence cause fits well within it.
	MaxOutputTokens = 400
	// ThinkingRoom is added to the limit an adapter sends: newer models
	// think before they answer, some can't be told not to, and thinking
	// counts toward the limit, so a limit sized for the answer alone can
	// end before any text. It is a ceiling, not a spend: only the tokens
	// used are billed.
	ThinkingRoom = 4000
	// MaxAnswerBytes is the most of a reply kept (recovery reads less).
	MaxAnswerBytes = 8000
	// TestQuestion is the question Test asks.
	TestQuestion = `Answer with {"ok": true} and nothing else.`
	// TestOutputTokens is the most Test's reply may be.
	TestOutputTokens = 20
)

// Errors an adapter returns besides the shared client's.
var (
	// ErrNoKey: the connection has no key.
	ErrNoKey = errors.New("this model connection has no key: paste the key from your provider's page and save it again")
	// ErrNoModel: the connection names no model.
	ErrNoModel = errors.New("this model connection names no model: give the model's name as your provider writes it and save it again")
	// ErrNoURL: the adapter has no default address and none was given.
	ErrNoURL = errors.New("this model connection has no address: give your provider's API address (https://…) and save it again")
)

// NewClient is the client an adapter calls its service with when it is
// given none. A model writes its whole answer before it sends any of it, so
// one attempt may take as long as the whole question (Timeout), not the
// shared client's shorter default; a caller's own deadline still applies.
func NewClient(name, title string) *integration.Client {
	return &integration.Client{Name: name, Title: title, Timeout: Timeout, HTTP: &safehttp.Client{Timeout: Timeout}}
}

// EmptyAnswer is the error for a reply with no text in it.
func EmptyAnswer(title string) error {
	return errors.New(title + " answered with no text. Check the model's name, or try again later.")
}

// Check says what is missing from cfg before a call: a key, a model, and
// an address when the adapter has no default.
func Check(cfg Config, defaultURL string) error {
	switch {
	case strings.TrimSpace(cfg.Key) == "":
		return ErrNoKey
	case strings.TrimSpace(cfg.Model) == "":
		return ErrNoModel
	case strings.TrimSpace(cfg.URL) == "" && defaultURL == "":
		return ErrNoURL
	}
	return nil
}

// Endpoint is cfg's base address (or def) with path added, with no double
// slash between them.
func Endpoint(cfg Config, def, path string) string {
	base := strings.TrimSpace(cfg.URL)
	if base == "" {
		base = def
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
}

// Cut keeps at most MaxAnswerBytes of a reply, on a whole character.
func Cut(s string) string {
	if len(s) <= MaxAnswerBytes {
		return s
	}
	s = s[:MaxAnswerBytes]
	for len(s) > 0 && !validEnd(s) {
		s = s[:len(s)-1]
	}
	return s
}

// validEnd reports whether s ends on a whole UTF-8 character.
func validEnd(s string) bool {
	return strings.ToValidUTF8(s[max(0, len(s)-4):], "\uFFFD") == s[max(0, len(s)-4):]
}

// HTTPSOnly checks a URL option: an https:// address, or empty for the
// default.
func HTTPSOnly(v string) error {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "https://") {
		return nil
	}
	return errors.New("give an address that starts with https://")
}

// Ranked is an optional interface: an adapter that wants a place in the
// provider list says it (lower first). One that doesn't is listed after
// every ranked one, by name, so a generic "other" adapter comes last.
type Ranked interface{ Rank() int }

// Listed is the registered adapters in the order a page lists them: ranked
// ones first, then the rest by name.
func Listed() []Model {
	var out []Model
	for _, name := range Registry.Names() {
		if m, ok := Registry.Lookup(name); ok {
			out = append(out, m)
		}
	}
	rank := func(m Model) int {
		if r, ok := m.(Ranked); ok {
			return r.Rank()
		}
		return 1 << 30
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	return out
}
