package integration

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

// The scope check (docs/design/access, "Connections": "Inside the scope
// only"): every call made for a connection goes through Client with the
// connection's Guard in its context (WithGuard), and Client checks it
// before anything is sent. A call the integration's Spec can't place
// (Spec.Reaches says it doesn't know it), one that reaches an entry
// outside the connection's scope, or one made for a repository the
// connection may not serve, is refused, and nothing is sent. Every call
// checked, refused or sent, goes to the Guard's Log (the read and write
// log).

// Reach is what one request reaches in a service, for the scope check.
type Reach struct {
	// Key is the scope option it falls under (a Spec.Scope key, such as
	// "projects"); "" when the request reaches nothing a scope names (who
	// am I, the service's own settings).
	Key string
	// Entry is the entry under Key it reaches, such as "FIN". Compared
	// exactly with the scope's entries.
	Entry string
}

// Use is one call checked by a Guard, for the read and write log. It
// holds no address path or query, header, body or secret.
type Use struct {
	At time.Time
	// Caller is who made the call (WithCaller).
	Caller string
	// Method is the HTTP method; Write is whether it changes something
	// (anything but GET and HEAD).
	Method string
	Write  bool
	// Target is the address's host and port (Target).
	Target string
	// Reach is what the call reaches, as Spec.Reaches placed it (zero
	// when it couldn't).
	Reach Reach
	// For is the repository the call was made for ("" for a test).
	For string
	// Level is where the call was read for when it names no repository
	// (Guard.Level, e.g. LevelWorkspace); "" otherwise.
	Level string
	// Outcome is "refused" (not sent: outside the scope), "failed" (no
	// usable answer, or a 4xx or 5xx) or "ok".
	Outcome string
	// Status is the answer's HTTP status; 0 when none came.
	Status int
}

// LevelWorkspace is Guard.Level of a read made for a workspace's own
// Rules, which goes to no repository yet.
const LevelWorkspace = "workspace"

// The outcomes of a Use.
const (
	UseRefused = "refused"
	UseFailed  = "failed"
	UseOK      = "ok"
)

// Guard is one connection's limits, set on the context of the calls made
// for it (WithGuard). Build a new one per call or per run; it isn't
// changed by the calls.
type Guard struct {
	// Spec is the integration's: Spec.Reaches places each call and
	// Spec.Scope says which options are lists.
	Spec Spec
	// Scope is the connection's saved scope (CheckScope's answer).
	Scope map[string]string
	// Name is what a refusal calls the connection, e.g. "Tracker for
	// acme/app".
	Name string
	// Widen is the sentence a refusal ends with: who can widen it, e.g.
	// "An admin of acme/app can widen it."
	Widen string
	// MayServe are the repositories (owner/name) that may receive what the
	// connection reads.
	MayServe []string
	// For is the repository the call is made for: it must be in MayServe.
	// "" is refused unless Test is set.
	For string
	// Test marks a test of the connection by a person: nothing it reads
	// goes to a repository, so it needs no For.
	Test bool
	// Level says where a call with no For is read for (LevelWorkspace), so
	// the log says so and doesn't read like a test.
	Level string
	// Log, when set, gets every call checked, refused ones included. It
	// must not block for long: it runs on the call's path.
	Log func(ctx context.Context, u Use)
	// Now is the clock for Use.At; time.Now when nil.
	Now func() time.Time
}

type guardKey struct{}

// WithGuard sets g on ctx: calls Client makes with ctx are checked
// against it. A nil g leaves ctx as it is.
func WithGuard(ctx context.Context, g *Guard) context.Context {
	if g == nil {
		return ctx
	}
	return context.WithValue(ctx, guardKey{}, g)
}

// GuardOf is the Guard WithGuard set on ctx; nil when none.
func GuardOf(ctx context.Context) *Guard {
	g, _ := ctx.Value(guardKey{}).(*Guard)
	return g
}

// ErrOutOfScope is what a refused call's *Error unwraps to.
var ErrOutOfScope = errors.New("integration: outside the connection's scope")

func (g *Guard) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *Guard) name() string {
	if g.Name != "" {
		return g.Name
	}
	if g.Spec.Title != "" {
		return g.Spec.Title
	}
	return "This connection"
}

func (g *Guard) refuse(msg string) *Error {
	if g.Widen != "" {
		msg += " " + g.Widen
	}
	return &Error{msg: msg, err: ErrOutOfScope}
}

// check places r and says whether g allows it; the error says why not, in
// plain words, never with the address.
func (g *Guard) check(method string, r Request) (Reach, error) {
	if g.For == "" && !g.Test {
		return Reach{}, g.refuse(g.name() + " can't make a call for no repository: Mergepace refuses it.")
	}
	if g.For != "" && !containsFold(g.MayServe, g.For) {
		return Reach{}, g.refuse(g.name() + " may not serve " + g.For + ".")
	}
	if g.Spec.Reaches == nil {
		if len(g.Spec.Scope) > 0 {
			// Spec.Check refuses this; fail closed all the same.
			return Reach{}, g.refuse(g.name() + " can't make this call: Mergepace can't tell what it reaches.")
		}
		return Reach{}, nil
	}
	rr := r
	rr.Method = method
	reach, ok := g.Spec.Reaches(rr)
	if !ok {
		return Reach{}, g.refuse(g.name() + " can't make this call: Mergepace can't tell what it reaches.")
	}
	if reach.Key == "" {
		return reach, nil
	}
	label := reach.Key
	known := false
	list := false
	for _, o := range g.Spec.Scope {
		if o.Key == reach.Key {
			known, list = true, o.Kind == OptionList
			label = strings.ToLower(o.Label)
			break
		}
	}
	if !known {
		return reach, g.refuse(g.name() + " can't make this call: Mergepace can't tell what it reaches.")
	}
	if inScope(g.Scope[reach.Key], list, reach.Entry) {
		return reach, nil
	}
	entry := reach.Entry
	if entry == "" || len(entry) > 100 || strings.ContainsFunc(entry, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return reach, g.refuse(g.name() + " can't reach that in its " + label + ".")
	}
	return reach, g.refuse(g.name() + " can't reach " + entry + ": it isn't in its " + label + ".")
}

// inScope is whether entry is one of the saved value's entries: the value
// itself, or for a list one of its lines (blank ones ignored). An empty
// entry is never in scope.
func inScope(saved string, list bool, entry string) bool {
	if entry == "" {
		return false
	}
	if !list {
		return strings.TrimSpace(saved) == entry
	}
	for _, line := range strings.Split(saved, "\n") {
		if strings.TrimSpace(line) == entry {
			return true
		}
	}
	return false
}

func containsFold(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

// log sends one Use to g.Log.
func (g *Guard) log(ctx context.Context, method, target string, reach Reach, outcome string, status int) {
	if g.Log == nil {
		return
	}
	g.Log(ctx, Use{At: g.now(), Caller: CallerOf(ctx), Method: method, Write: method != http.MethodGet && method != http.MethodHead,
		Target: target, Reach: reach, For: g.For, Level: g.Level, Outcome: outcome, Status: status})
}
