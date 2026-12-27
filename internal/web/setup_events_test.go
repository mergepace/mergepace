package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// eventSetup is a Setup source that records what asks it to check again.
type eventSetup struct {
	fakeSetup
	mu      sync.Mutex
	changed []string
	opened  []string
}

func (e *eventSetup) Changed(repo string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.changed = append(e.changed, repo)
}

func (e *eventSetup) Opened(repo string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.opened = append(e.opened, repo)
}

func (e *eventSetup) got() (changed, opened []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.changed), slices.Clone(e.opened)
}

// Opening the Setup page tells the Setup source, which checks again only
// when its rows are old (the Runner's own rule).
func TestSetupPageOpenTellsTheSetupSource(t *testing.T) {
	t.Parallel()

	browser, site, app := doneApp(t, "admin", requiredDone(), true, true)
	es := &eventSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: requiredDone()}}
	app.Setup = es
	if code, body := get(t, browser, site+"/settings?repo=acme/app&open=setup"); code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	if _, opened := es.got(); !slices.Contains(opened, "acme/app") {
		t.Errorf("opening Setup told the source %v, want acme/app", opened)
	}
}

// Saving a repository's settings asks for its Setup rows to be checked
// again.
func TestSettingsSavedChecksSetupAgain(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	es := &eventSetup{}
	app.Setup = es
	app.afterSettings("acme/app")
	if changed, _ := es.got(); !slices.Equal(changed, []string{"acme/app"}) {
		t.Errorf("changed %v, want [acme/app]", changed)
	}
}

// The Setup checker's pull request and conflict rows come from the
// Router's open pull requests and the merge checks' answers while those
// are fresh, and from nothing when either is missing or old.
func TestKnownPullsNeedsFreshAnswers(t *testing.T) {
	t.Parallel()

	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case p == "/repos/acme/app":
			io.WriteString(w, `{"default_branch":"main"}`)
		case p == "/repos/acme/app/pulls":
			io.WriteString(w, `[{"number":2,"user":{"login":"bot"},"head":{"ref":"claude/x","sha":"abc","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}]`)
		case strings.HasSuffix(p, "/files"):
			io.WriteString(w, `[{"filename":"a.go"}]`)
		default:
			io.WriteString(w, `[]`)
		}
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	now := time.Now()
	app.Now = func() time.Time { return now }
	if _, ok := app.KnownPulls("acme/app"); ok {
		t.Fatal("known with no open pull requests read")
	}
	if _, err := app.Router.OpenPulls(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if _, ok := app.KnownPulls("acme/app"); ok {
		t.Fatal("known with no merge-check answer for pull request 2")
	}
	q := app.queue()
	q.mu.Lock()
	q.answers.put("acme/app", 2, keptAnswer{ans: mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc", Checked: now, CI: "passing", conflict: true}, at: now})
	q.mu.Unlock()
	got, ok := app.KnownPulls("Acme/App")
	want := []github.KnownPull{{Number: 2, Head: "abc", Conflict: true, Tests: true}}
	if !ok || !slices.Equal(got, want) {
		t.Fatalf("known %+v %v, want %+v", got, ok, want)
	}
	now = now.Add(setupKnownFresh + time.Second)
	if _, ok := app.KnownPulls("acme/app"); ok {
		t.Error("an old merge-check answer was used")
	}
}

var _ SetupEvents = (*eventSetup)(nil)
