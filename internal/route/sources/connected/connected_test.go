package connected_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/connected"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// tracker is a made-up tracker whose reads a test decides.
type tracker struct {
	tasks   func(context.Context) ([]route.Task, error)
	done    []string
	clients map[*integration.Client]bool
	guards  []*integration.Guard
}

func (t *tracker) Name() string         { return "tracker" }
func (t *tracker) Owns(ref string) bool { return strings.HasPrefix(ref, "T-") }
func (t *tracker) Tasks(ctx context.Context, _ string) ([]route.Task, error) {
	t.guards = append(t.guards, integration.GuardOf(ctx))
	return t.tasks(ctx)
}
func (t *tracker) Done(_ context.Context, _, ref string) error {
	t.done = append(t.done, ref)
	return nil
}

func (t *tracker) RefState(_ context.Context, _, ref string) (string, error) {
	if ref == "T-9" {
		return "", route.ErrRefNotHere
	}
	return "closed", nil
}

func (t *tracker) kind() sources.Source {
	return sources.Source{
		Spec: integration.Spec{Name: "tracker", Title: "Tracker", Area: integration.AreaTaskSource, Docs: "docs/tasks.md",
			Secrets: []integration.SecretSpec{{Key: "key", Label: "Key"}}},
		Ref: taskhelp.MustPattern(`T-[0-9]+`), Examples: []string{"T-1"},
		New: func(_, secrets map[string]string, c *integration.Client) (route.TaskSource, error) {
			if secrets["key"] == "" {
				return nil, errors.New("paste a key")
			}
			t.clients[c] = true
			return t, nil
		},
	}
}

func site(t *testing.T, tr *tracker, conns map[string]connected.Opened) (*connected.Set, route.TaskSource, *bytes.Buffer) {
	t.Helper()
	tr.clients = map[*integration.Client]bool{}
	logs := &bytes.Buffer{}
	set := connected.New([]sources.Source{tr.kind()}, func(_ context.Context, repo, name string) (connected.Opened, bool, error) {
		c, ok := conns[repo]
		return c, ok && name == "tracker", nil
	}, slog.New(slog.NewTextHandler(logs, nil)), time.Now)
	return set, set.TaskSources()[0], logs
}

func opened(version string) connected.Opened {
	return connected.Opened{Connection: integration.Connection{Secrets: map[string]string{"key": "k-secret"}}, Version: version, Guard: &integration.Guard{Name: version}}
}

func some(refs ...string) func(context.Context) ([]route.Task, error) {
	return func(context.Context) ([]route.Task, error) {
		var out []route.Task
		for _, r := range refs {
			out = append(out, route.Task{Ref: r})
		}
		return out, nil
	}
}

func TestOnlyConnectedRepositoriesAreRead(t *testing.T) {
	t.Parallel()
	tr := &tracker{tasks: some("T-1", "T-2")}
	set, src, _ := site(t, tr, map[string]connected.Opened{"acme/app": opened("1")})
	ctx := context.Background()
	if tasks, err := src.Tasks(ctx, "acme/other"); err != nil || len(tasks) != 0 || len(tr.guards) != 0 {
		t.Fatalf("not connected: %v %v, %d reads", tasks, err, len(tr.guards))
	}
	if _, ok := set.StateOf("acme/other", "tracker"); ok {
		t.Error("a state for a repository that isn't connected")
	}
	tasks, err := src.Tasks(ctx, "acme/app")
	if err != nil || len(tasks) != 2 {
		t.Fatalf("connected: %v %v", tasks, err)
	}
	if len(tr.guards) != 1 || tr.guards[0] == nil || tr.guards[0].Name != "1" {
		t.Error("the call wasn't made under the connection's guard")
	}
	if st, ok := set.StateOf("ACME/app", "tracker"); !ok || st.Tasks != 2 || st.Problem != "" {
		t.Errorf("state %+v %v", st, ok)
	}
	if err := src.Done(ctx, "acme/other", "T-1"); err != nil || len(tr.done) != 0 {
		t.Errorf("Done for a repository that isn't connected: %v %v", err, tr.done)
	}
	if err := src.Done(ctx, "acme/app", "T-1"); err != nil || len(tr.done) != 1 {
		t.Errorf("Done: %v %v", err, tr.done)
	}
}

// Two connections never share a client (it remembers rate limits per host),
// and one that changed starts afresh.
func TestEachConnectionHasItsClient(t *testing.T) {
	t.Parallel()
	tr := &tracker{tasks: some()}
	conns := map[string]connected.Opened{"acme/app": opened("1"), "beta/app": opened("2")}
	_, src, _ := site(t, tr, conns)
	read := func(repo string) {
		if _, err := src.Tasks(context.Background(), repo); err != nil {
			t.Fatal(err)
		}
	}
	read("acme/app")
	read("acme/app")
	read("beta/app")
	if len(tr.clients) != 2 {
		t.Fatalf("%d clients for two connections", len(tr.clients))
	}
	conns["acme/app"] = opened("1b")
	read("acme/app")
	if len(tr.clients) != 3 {
		t.Fatal("a changed connection kept its old client")
	}
}

// A tracker that never answers is given up on, said in plain words with
// when it started, and logged once.
func TestTrackerThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var answers atomic.Bool
		tr := &tracker{tasks: func(ctx context.Context) ([]route.Task, error) {
			if answers.Load() {
				return nil, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		set, src, logs := site(t, tr, map[string]connected.Opened{"acme/app": opened("1")})
		started := time.Now()
		for range 3 {
			if _, err := src.Tasks(context.Background(), "acme/app"); err == nil {
				t.Fatal("no error")
			}
		}
		st, _ := set.StateOf("acme/app", "tracker")
		if st.Problem != "Tracker didn't answer in time." || !st.Since.Before(st.At) || !st.Since.After(started) {
			t.Fatalf("state %+v", st)
		}
		if n := strings.Count(logs.String(), "can't be read"); n != 1 {
			t.Errorf("logged %d times, want once:\n%s", n, logs)
		}
		answers.Store(true)
		if _, err := src.Tasks(context.Background(), "acme/app"); err != nil {
			t.Fatal(err)
		}
		if st, _ := set.StateOf("acme/app", "tracker"); st.Problem != "" || !strings.Contains(logs.String(), "can be read again") {
			t.Errorf("after it answered: %+v\n%s", st, logs)
		}
		if strings.Contains(logs.String(), "k-secret") {
			t.Error("the key is in the log")
		}
		// A caller that gives up says nothing of the tracker.
		answers.Store(false)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _ = src.Tasks(ctx, "acme/app")
		if st, _ := set.StateOf("acme/app", "tracker"); st.Problem != "" {
			t.Errorf("a caller's own end counted against the tracker: %+v", st)
		}
	})
}

func TestConnectable(t *testing.T) {
	t.Parallel()
	tr := &tracker{clients: map[*integration.Client]bool{}}
	c := connected.Connectable(tr.kind())
	conn := integration.Connection{Secrets: map[string]string{"key": "k"}}
	for _, x := range []struct {
		refs []string
		want string
	}{
		{nil, "Tracker answered. It has no open tasks with that label yet."},
		{[]string{"T-1"}, "Read 1 open task from Tracker."},
		{[]string{"T-1", "T-2"}, "Read 2 open tasks from Tracker."},
	} {
		tr.tasks = some(x.refs...)
		if got, err := c.Test(context.Background(), conn); err != nil || got != x.want {
			t.Errorf("%q %v, want %q", got, err, x.want)
		}
	}
	if _, err := c.Test(context.Background(), integration.Connection{}); err == nil || err.Error() != "paste a key" {
		t.Errorf("no key: %v", err)
	}
	// The sources with nothing to give aren't connected to.
	var r sources.Registry
	r.Register(tr.kind())
	r.Register(sources.Builtin())
	if k := connected.Kinds(&r); len(k) != 1 || k[0].Name() != "tracker" {
		t.Errorf("kinds %v", k)
	}
}

// A task waits for one of a connected tracker through the repository's own
// connection; a repository that isn't connected, and a ref the connection
// doesn't hold, are not this source's, so the next source of that form is asked.
func TestRefStateAsksTheRepositorysConnection(t *testing.T) {
	t.Parallel()
	tr := &tracker{tasks: some()}
	_, src, _ := site(t, tr, map[string]connected.Opened{"acme/app": opened("1")})
	rs := src.(route.RefStater)
	ctx := context.Background()
	if st, err := rs.RefState(ctx, "acme/app", "T-1"); err != nil || st != "closed" {
		t.Errorf("connected: %q %v, want closed", st, err)
	}
	if _, err := rs.RefState(ctx, "acme/other", "T-1"); !errors.Is(err, route.ErrRefNotHere) {
		t.Errorf("not connected: %v, want ErrRefNotHere", err)
	}
	if _, err := rs.RefState(ctx, "acme/app", "T-9"); !errors.Is(err, route.ErrRefNotHere) {
		t.Errorf("another project's ref: %v, want ErrRefNotHere", err)
	}
}

// #963: asking whether a repository is connected opens no secret; reading
// its tasks opens them, for that call only.
func TestConnectedOpensNoSecret(t *testing.T) {
	t.Parallel()
	var unsealed atomic.Int32
	c := connected.Opened{Version: "1", Guard: &integration.Guard{Name: "1"},
		Unseal: func(context.Context) (map[string]string, error) {
			unsealed.Add(1)
			return map[string]string{"key": "k-secret"}, nil
		}}
	_, src, _ := site(t, &tracker{tasks: some("T-1")}, map[string]connected.Opened{"acme/app": c})
	cs := src.(route.ConnectedSource)
	ctx := context.Background()
	for _, repo := range []string{"acme/app", "acme/other"} {
		if _, err := cs.Connected(ctx, repo); err != nil {
			t.Fatal(err)
		}
	}
	if ok, _ := cs.Connected(ctx, "acme/app"); !ok || unsealed.Load() != 0 {
		t.Fatalf("connected %v, secrets opened %d times", ok, unsealed.Load())
	}
	if tasks, err := src.Tasks(ctx, "acme/app"); err != nil || len(tasks) != 1 || unsealed.Load() != 1 {
		t.Fatalf("tasks %v %v, secrets opened %d times", tasks, err, unsealed.Load())
	}
}

// placed is a tracker whose key may not see the place it is set to.
type placed struct {
	*tracker
	err error
}

func (p placed) Place(context.Context) (string, error) { return "Website (WEB)", p.err }

// What a try found is said with the place and the label, and a place the key
// can't see is a problem, not an empty tracker: before saving, and at every
// read after it.
func TestPlaceIsLookedUp(t *testing.T) {
	t.Parallel()
	tr := &tracker{clients: map[*integration.Client]bool{}, tasks: some()}
	p := &placed{tracker: tr}
	kind := tr.kind()
	kind.Spec.Options = []integration.Option{{Key: "label", Label: "Tag", Default: "agent-ready"}}
	kind.Label = "label"
	kind.New = func(_, _ map[string]string, _ *integration.Client) (route.TaskSource, error) { return p, nil }
	c := connected.Connectable(kind)
	for want, refs := range map[string][]string{
		"No open task in Website (WEB) has the tag agent-ready. Add the tag to one in Tracker and it shows here within a minute.": nil,
		"1 open task in Website (WEB) has the tag agent-ready.":                                                                   {"T-1"},
		"2 open tasks in Website (WEB) have the tag agent-ready.":                                                                 {"T-1", "T-2"},
	} {
		tr.tasks = some(refs...)
		if got, err := c.Test(context.Background(), integration.Connection{}); err != nil || got != want {
			t.Errorf("%q %v, want %q", got, err, want)
		}
	}
	tr.tasks = some()
	set := connected.New([]sources.Source{kind}, func(context.Context, string, string) (connected.Opened, bool, error) {
		return opened("1"), true, nil
	}, slog.New(slog.DiscardHandler), time.Now)
	src := set.TaskSources()[0].(*connected.Source)
	read := func(problem string) {
		t.Helper()
		_, err := src.Tasks(context.Background(), "acme/app")
		if st, ok := src.State("acme/app"); !ok || st.Problem != problem || (err != nil) != (problem != "") {
			t.Errorf("%+v %v, want %q", st, err, problem)
		}
	}
	read("")
	p.err = errors.New("this key can't see it")
	read("this key can't see it")
	if _, err := c.Try(context.Background(), integration.Connection{}); err == nil {
		t.Error("a place the key can't see can be saved")
	}
	// What was just tried and saved is said at once, and kept until the next read.
	src.Seen("acme/app", 3)
	if st, ok := src.State("acme/app"); !ok || st.Problem != "" || st.Tasks != 3 {
		t.Errorf("after a save: %+v", st)
	}
}
