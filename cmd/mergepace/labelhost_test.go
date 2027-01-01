package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/label"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web"
)

type fakeLabeler struct {
	err    error
	issue  int
	label_ string
}

func (f *fakeLabeler) AddIssueLabel(_ context.Context, owner, name string, number int, l string) error {
	if owner != "acme" || name != "app" {
		return errors.New("wrong repository")
	}
	f.issue, f.label_ = number, l
	return f.err
}

// A refused label write (403, 404) is label.ErrNoAccess, so the launcher
// is marked broken; any other failure stays an ordinary error.
func TestLabelHostAddLabel(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err      error
		noAccess bool
		fails    bool
	}{
		"added":         {},
		"no permission": {err: &github.Error{Status: http.StatusForbidden}, noAccess: true, fails: true},
		"not found":     {err: &github.Error{Status: http.StatusNotFound}, noAccess: true, fails: true},
		"server error":  {err: &github.Error{Status: http.StatusBadGateway}, fails: true},
	} {
		f := &fakeLabeler{err: c.err}
		err := labelHost{gh: f}.AddLabel(context.Background(), "acme/app", 7, "my-agent")
		if (err != nil) != c.fails || errors.Is(err, label.ErrNoAccess) != c.noAccess {
			t.Errorf("%s: got %v", name, err)
		}
		if f.issue != 7 || f.label_ != "my-agent" {
			t.Errorf("%s: labelled %d with %q", name, f.issue, f.label_)
		}
	}
}

// Only label launchers' labels are counted as taken, with each one's own
// label. They are kept for labelsKeep, so the settings reads in between
// don't read the store; while the store can't be read, the labels last
// read stay.
func TestLauncherLabels(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	var reads int
	var fail error
	read := func(_ context.Context, repo string) ([]launcher.Launcher, error) {
		reads++
		if fail != nil {
			return nil, fail
		}
		return []launcher.Launcher{
			{Kind: "webhook", URL: "https://hooks.example.com/start"},
			{Kind: launcher.KindIssueLabel, URL: "my-agent"},
			{Kind: launcher.KindIssueLabel, URL: "other", Paused: true},
			{Kind: launcher.KindIssueLabel, URL: "Jules"}, // closed: nobody works on its issues
		}, nil
	}
	labels := launcherLabels(read, func() time.Time { return now }, nil)
	if got := labels("acme/app"); !reflect.DeepEqual(got, []string{"my-agent", "other"}) {
		t.Fatalf("labels = %v", got)
	}
	now = now.Add(labelsKeep - time.Second)
	if got := labels("Acme/App"); len(got) != 2 || reads != 1 {
		t.Fatalf("within %s: %v after %d reads", labelsKeep, got, reads)
	}
	now = now.Add(time.Second)
	fail = errors.New("database down")
	if got := labels("acme/app"); len(got) != 2 || reads != 2 {
		t.Fatalf("store down: %v after %d reads, want the last labels", got, reads)
	}
	if got := labels("acme/other"); len(got) != 0 {
		t.Fatalf("never read: %v", got)
	}
	if got := launcherLabels(nil, time.Now, nil)("acme/app"); got != nil {
		t.Fatalf("no store: %v", got)
	}
}

// The GitHub App's installation tells whether a launcher may be added: a
// read error can't tell, and without the App the first start tells.
func TestLabelHostCanLabel(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		can     func(context.Context, string) (bool, error)
		want    bool
		wantErr bool
	}{
		"no app":  {nil, true, false},
		"allowed": {func(context.Context, string) (bool, error) { return true, nil }, true, false},
		"refused": {func(context.Context, string) (bool, error) { return false, nil }, false, false},
		"unread":  {func(context.Context, string) (bool, error) { return false, errors.New("x") }, false, true},
	} {
		got, err := labelHost{canLabel: c.can}.CanLabel(context.Background(), "acme/app")
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if appCanLabel(nil) != nil {
		t.Fatal("without the App there is no check")
	}
}

// labelledHost is the fake code host for the label launcher: the sample
// repositories, and the labels added (each POST to an issue's labels).
type labelledHost struct {
	sample *githubtest.Sample
	added  chan string // "<issue path> <body>" for each label added
}

func (h *labelledHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels") {
		b, _ := io.ReadAll(r.Body)
		h.added <- r.URL.Path + " " + string(b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `[]`)
		return
	}
	switch r.URL.Path {
	case "/repos/acme/app/collaborators/alex/permission":
		// The task label was added by someone with write access.
		io.WriteString(w, `{"permission":"write","user":{"login":"alex","id":3}}`)
		return
	case "/repos/acme/app/issues/1":
		// Read again before it is handed out: it still carries the label.
		io.WriteString(w, `{"number":1,"title":"Task 1","state":"open","labels":[{"name":"agent-ready"}]}`)
		return
	}
	h.sample.ServeHTTP(w, r)
}

// From adding the launcher to a labelled issue (#1014): the add API takes
// issue_label with its label and no secret, its first start claims the
// task next_task would hand out under the label's name and adds the label
// on the fake code host, and from then on the router counts the label as
// taken. Without Issues: write the add says what to turn on, and nothing
// is claimed.
func TestLabelLauncherEndToEnd(t *testing.T) {
	t.Parallel()
	// One fixed date for the fake code host, the router and the lease checks.
	clock := &fakeClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	host := &labelledHost{sample: &githubtest.Sample{Repos: []string{"acme/app"}, Tasks: 1, Now: clock.Now}, added: make(chan string, 4)}
	ts := githubtest.NewServer(t, host)
	gh := &github.Client{BaseURL: ts.URL, HTTP: githubtest.HTTP(ts), Log: slog.New(slog.DiscardHandler)}
	add := func(t *testing.T, can bool) (*lease.Store, *web.Server, int, string) {
		app, _, log := dispatchApp(t, true)
		app.APIToken = "test-key"
		leases, _ := lease.Open("")
		app.Router = &route.Router{Src: gh, Leases: leases, Config: config.Default(), Now: clock.Now}
		db := &fakeDispatchDB{}
		app.Launch.Store = db
		app.Router.LauncherLabels = launcherLabels(storeLaunchers(app), clock.Now, log)
		kinds := new(launcher.Registry)
		kinds.Register(&label.Kind{Host: labelHost{router: app.Router, gh: gh, leases: leases,
			canLabel: func(context.Context, string) (bool, error) { return can, nil }}})
		app.Launch.Kinds = kinds
		newDispatcher(app, db, log)
		srv := httptest.NewServer(app.Handler())
		t.Cleanup(srv.Close)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/launchers", strings.NewReader(`{"repo":"acme/app","kind":"issue_label","url":"my-agent"}`))
		req.Header.Set("Authorization", "Bearer test-key")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return leases, app, resp.StatusCode, string(b)
	}

	leases, app, code, body := add(t, true)
	if code != http.StatusCreated || strings.Contains(body, "secret_shown_once") {
		t.Fatalf("add: %d %s", code, body)
	}
	select {
	case got := <-host.added:
		if got != `/repos/acme/app/issues/1/labels {"labels":["my-agent"]}` {
			t.Fatalf("labelled %s", got)
		}
	case <-time.After(time.Minute): // a safety net, far longer than the test needs
		t.Fatal("no label was added")
	}
	held := leases.Active("acme/app", clock.Now())
	if len(held) != 1 || held[0].Agent != "my-agent" || held[0].Task != "#1" {
		t.Fatalf("claims %+v, want #1 for my-agent", held)
	}
	// Within labelsKeep of the add, the labels read before it may stay.
	clock.Advance(labelsKeep)
	if got := app.Router.LauncherLabels("acme/app"); !reflect.DeepEqual(got, []string{"my-agent"}) {
		t.Fatalf("taken labels %v", got)
	}

	leases, _, code, body = add(t, false)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Issues: write") {
		t.Fatalf("without Issues: write: %d %s", code, body)
	}
	if held := leases.Active("acme/app", clock.Now()); len(held) != 0 {
		t.Fatalf("claims %+v without Issues: write", held)
	}
}

// The kind is registered, and it needs no URL or secret.
func TestLabelKindRegistered(t *testing.T) {
	t.Parallel()
	k, ok := launcher.KindFor(launcher.KindIssueLabel)
	if !ok || k.PastedSecret() {
		t.Fatalf("issue_label registered = %v", ok)
	}
	if _, ok := k.(launcher.LabelKind); !ok {
		t.Fatal("issue_label isn't a LabelKind")
	}
}
