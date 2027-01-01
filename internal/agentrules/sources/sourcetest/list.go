package sourcetest

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

// ListSetup is a source that lists pages (sources.Lister), pointed at the
// fake.
type ListSetup struct {
	Source sources.Lister
	// Conn is the connection it lists for: its options, scope and the
	// fake's secret.
	Conn integration.Connection
	// Serve answers each call by its path: it lists the pages in Inside,
	// and Outside too, a page outside Conn's scope that the service says
	// is there all the same.
	Serve http.HandlerFunc
	// Inside are the titles of the pages Conn may read.
	Inside []string
	// Outside is the title of the page outside Conn's scope.
	Outside string
}

// ListFixture describes the Lister under test.
type ListFixture struct {
	New func(t *testing.T, f *integrationtest.Fake) ListSetup
}

// List checks a Lister: it lists the pages its connection may read and
// never one outside the connection's scope, whatever the service says;
// every address it gives is one the source reads and Within allows; it
// keeps to most; and (through integrationtest.Run) its calls keep to the
// scope, refuse private addresses, give up in time and never show the
// secret or the service's answer.
func List(t *testing.T, fx ListFixture) {
	t.Helper()
	ctx := context.Background()
	setup := func(t *testing.T, f *integrationtest.Fake) ListSetup {
		t.Helper()
		s := fx.New(t, f)
		f.Answer = s.Serve
		f.Serve(s.Serve)
		return s
	}
	t.Run("lists inside the scope only", func(t *testing.T) {
		f := integrationtest.Start(t, fx.New(t, &integrationtest.Fake{Client: &integration.Client{}}).Source.Spec())
		s := setup(t, f)
		if len(s.Inside) == 0 || s.Outside == "" {
			t.Fatal("ListSetup needs pages inside the scope and one outside it")
		}
		got, err := sources.ListWithin(ctx, s.Source, s.Conn, "", sources.MaxListed)
		if err != nil {
			t.Fatal(err)
		}
		titles := map[string]bool{}
		for _, p := range got {
			titles[p.Title] = true
			if err := s.Source.Check(p.Address); err != nil {
				t.Errorf("%q is listed with an address the source can't read: %v", p.Title, err)
			}
			if err := s.Source.Within(s.Conn, p.Address); err != nil {
				t.Errorf("%q is listed outside the connection: %v", p.Title, err)
			}
			if strings.ContainsAny(p.Title, "\n\r") {
				t.Errorf("a title on more than one line: %q", p.Title)
			}
		}
		for _, want := range s.Inside {
			if !titles[want] {
				t.Errorf("%q, a page the connection may read, isn't listed (got %v)", want, got)
			}
		}
		if titles[s.Outside] {
			t.Errorf("%q, outside the connection's scope, is listed", s.Outside)
		}
		if one, err := sources.ListWithin(ctx, s.Source, s.Conn, "", 1); err != nil || len(one) > 1 {
			t.Errorf("at most 1: %d listed, err %v", len(one), err)
		}
	})
	integrationtest.Run(t, fx.New(t, &integrationtest.Fake{Client: &integration.Client{}}).Source.Spec(), func(t *testing.T, f *integrationtest.Fake) integrationtest.Call {
		s := fx.New(t, f)
		f.Answer = s.Serve
		return func(ctx context.Context) (string, error) {
			got, err := sources.ListWithin(ctx, s.Source, s.Conn, "", sources.MaxListed)
			var b strings.Builder
			for _, p := range got {
				b.WriteString(p.Title + " " + p.Address + "\n")
			}
			return b.String(), err
		}
	})
}
