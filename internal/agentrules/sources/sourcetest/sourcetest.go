// Package sourcetest is the conformance suite every doc source passes. Run
// plays the service the source reads from and checks what every source
// shares: a bad address is refused in plain words, a long document is cut at
// the shared limit, the version changes when the text changes and not
// otherwise, and (through integrationtest.Run) private addresses are refused,
// secrets and answers never show in an error, and calls give up in time.
//
// A source's test calls it once:
//
//	sourcetest.Run(t, sourcetest.Fixture{
//		Bad: []string{"", "http://example.com/a", "not an address"},
//		New: func(t *testing.T, f *integrationtest.Fake) sourcetest.Setup {
//			src := &sources.Web{Client: f.Client}
//			return sourcetest.Setup{Source: src, Address: f.URL + "/page", Render: render}
//		},
//	})
package sourcetest

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

// Setup is a source pointed at the fake service.
type Setup struct {
	Source sources.DocSource
	// Address is the document's address on the fake.
	Address string
	// Render is the service's answer for a document with this text: its
	// content type and body (the text in the service's own format).
	Render func(text string) (contentType string, body []byte)
	// Serve is for a source that makes several calls to read one document
	// (a sign-in, then the item, then its content): it answers each by its
	// path. When set it is used instead of Render, which may then be nil.
	Serve func(text string) http.HandlerFunc
}

// Fixture describes the source under test.
type Fixture struct {
	// Bad are addresses the source's Check must refuse.
	Bad []string
	// New points the source at the fake.
	New func(t *testing.T, f *integrationtest.Fake) Setup
}

// text is the text the fake serves, which a check changes.
type text struct {
	mu sync.Mutex
	s  string
}

func (x *text) get() string  { x.mu.Lock(); defer x.mu.Unlock(); return x.s }
func (x *text) set(s string) { x.mu.Lock(); x.s = s; x.mu.Unlock() }

// Run checks the source.
func Run(t *testing.T, fx Fixture) {
	t.Helper()
	ctx := context.Background()
	// setup makes a source whose fake serves the text in cur.
	setup := func(t *testing.T, f *integrationtest.Fake, cur *text) Setup {
		t.Helper()
		s := fx.New(t, f)
		// Run starts its fake and then reads f.Answer; a running fake is
		// told with Serve.
		f.Answer = func(w http.ResponseWriter, r *http.Request) {
			if s.Serve != nil {
				s.Serve(cur.get())(w, r)
				return
			}
			ct, body := s.Render(cur.get())
			w.Header().Set("Content-Type", ct)
			w.Write(body)
		}
		f.Serve(f.Answer)
		return s
	}

	t.Run("spec", func(t *testing.T) {
		s := fx.New(t, &integrationtest.Fake{Client: &integration.Client{}})
		spec := s.Source.Spec()
		if spec.Area != integration.AreaDocSource {
			t.Errorf("area %q, want %q", spec.Area, integration.AreaDocSource)
		}
		if s.Source.Name() != spec.Name {
			t.Errorf("Name() %q isn't the Spec's name %q", s.Source.Name(), spec.Name)
		}
		if c := s.Source.Changes(); c != sources.ChangesEvent && c != sources.ChangesDaily {
			t.Errorf("Changes() %q, want %q or %q", c, sources.ChangesEvent, sources.ChangesDaily)
		}
	})

	t.Run("bad address refused in plain words", func(t *testing.T) {
		s := fx.New(t, &integrationtest.Fake{Client: &integration.Client{}})
		if len(fx.Bad) == 0 {
			t.Fatal("Fixture.Bad lists no bad address")
		}
		for _, a := range fx.Bad {
			err := s.Source.Check(a)
			if err == nil {
				t.Errorf("Check(%q) accepted a bad address", a)
				continue
			}
			if len(strings.Fields(err.Error())) < 4 {
				t.Errorf("Check(%q) = %q: say in plain words what a good address looks like", a, err)
			}
			if _, err := sources.Fetch(ctx, s.Source, a); err == nil {
				t.Errorf("Fetch(%q) read a bad address", a)
			}
		}
	})

	t.Run("a good address reads", func(t *testing.T) {
		var cur text
		cur.set("The handbook says hello.")
		integrationtest.Run(t, fx.spec(t), func(t *testing.T, f *integrationtest.Fake) integrationtest.Call {
			s := setup(t, f, &cur)
			return func(ctx context.Context) (string, error) {
				d, err := sources.Fetch(ctx, s.Source, s.Address)
				return d.Title + "\n" + d.Text, err
			}
		})
	})

	t.Run("size limit", func(t *testing.T) {
		var cur text
		cur.set(strings.Repeat("word ", 2*sources.MaxDocBytes/5)) // twice the limit
		f := fakeFor(t, fx)
		s := setup(t, f, &cur)
		d, err := sources.Fetch(ctx, s.Source, s.Address)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Text) > sources.MaxDocBytes+len(sources.CutNote)+8 {
			t.Errorf("a document of %d bytes came back with %d: the limit is %d", 2*sources.MaxDocBytes, len(d.Text), sources.MaxDocBytes)
		}
		if !strings.Contains(d.Text, sources.CutNote) {
			t.Errorf("a cut document has no %q note", sources.CutNote)
		}
	})

	t.Run("version", func(t *testing.T) {
		var cur text
		f := fakeFor(t, fx)
		s := setup(t, f, &cur)
		read := func(body string) sources.Doc {
			t.Helper()
			cur.set(body)
			d, err := sources.Fetch(ctx, s.Source, s.Address)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		a, b, c := read("The first words."), read("The first words."), read("The second words.")
		if a.Version == "" {
			t.Fatal("a document has no version")
		}
		if a.Version != b.Version {
			t.Errorf("the same text has two versions: %q and %q", a.Version, b.Version)
		}
		if a.Version == c.Version {
			t.Errorf("the text changed and the version stayed %q", a.Version)
		}
	})
}

// spec is the source's Spec, for the integration kit.
func (fx Fixture) spec(t *testing.T) integration.Spec {
	t.Helper()
	return fx.New(t, &integrationtest.Fake{Client: &integration.Client{}}).Source.Spec()
}

// fakeFor starts a plain fake for a check that needs no failures: the
// integration kit starts them for its own checks, so this one is the kit's
// Run with a single working call whose Fake it keeps.
func fakeFor(t *testing.T, fx Fixture) *integrationtest.Fake {
	t.Helper()
	return integrationtest.Start(t, fx.spec(t))
}

// Widening is one address a source reading through a connection must place
// for "Let it read this document": Conn can't read it, and the one entry
// its Entry gives lets it.
type Widening struct {
	Conn    integration.Connection
	Address string
	// Key and Entry are what Entry must give.
	Key, Entry string
}

// Widen checks src's Entry on each case: the address is outside Conn, the
// entry is the one wanted, its key is one of the Spec's scope options and
// the widened scope passes the Spec's checks, Conn then reads it, and
// adding the entry again changes nothing. Each address in Unplaced must be
// refused, in plain words.
func Widen(t *testing.T, src sources.Through, cases []Widening, unplaced []Widening) {
	t.Helper()
	spec := src.Spec()
	for _, c := range cases {
		if err := src.Within(c.Conn, c.Address); err == nil {
			t.Errorf("%s: Within already reads it: pick an address outside the connection", c.Address)
			continue
		}
		key, entry, err := src.Entry(c.Conn, c.Address)
		if err != nil {
			t.Errorf("Entry(%q): %v", c.Address, err)
			continue
		}
		if key != c.Key || entry != c.Entry {
			t.Errorf("Entry(%q) = %q, %q; want %q, %q", c.Address, key, entry, c.Key, c.Entry)
		}
		if !slicesHasKey(spec.Scope, key) {
			t.Errorf("Entry(%q) gave key %q, which isn't one of the Spec's scope options", c.Address, key)
		}
		scope := sources.AddEntry(c.Conn.Scope, key, entry)
		if _, err := spec.CheckScope(scope); err != nil {
			t.Errorf("the scope widened for %q fails the Spec's check: %v", c.Address, err)
		}
		wide := c.Conn
		wide.Scope = scope
		if err := src.Within(wide, c.Address); err != nil {
			t.Errorf("widened with %q, Within(%q) still refuses: %v", entry, c.Address, err)
		}
		if again := sources.AddEntry(scope, key, entry); again[key] != scope[key] {
			t.Errorf("adding %q twice changed the scope: %q, then %q", entry, scope[key], again[key])
		}
		back, removed := sources.RemoveEntry(scope, key, entry)
		if !removed || src.Within(integration.Connection{Options: c.Conn.Options, Scope: back}, c.Address) == nil {
			t.Errorf("removing %q again doesn't narrow the connection back", entry)
		}
	}
	for _, c := range unplaced {
		_, _, err := src.Entry(c.Conn, c.Address)
		if err == nil {
			t.Errorf("Entry(%q) placed an address it can't place", c.Address)
			continue
		}
		if len(strings.Fields(err.Error())) < 4 {
			t.Errorf("Entry(%q) = %q: say in plain words what to do", c.Address, err)
		}
	}
}

func slicesHasKey(opts []integration.Option, key string) bool {
	for _, o := range opts {
		if o.Key == key {
			return true
		}
	}
	return false
}
