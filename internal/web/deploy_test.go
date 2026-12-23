package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// deployFacts keeps deploy facts in memory, counting saves.
type deployFacts struct {
	mu    sync.Mutex
	facts map[string]deploy.Fact
	saves int
}

func (m *deployFacts) DeployFact(_ context.Context, repo string) (deploy.Fact, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.facts[strings.ToLower(repo)]
	return f, ok, nil
}

func (m *deployFacts) SaveDeployFact(_ context.Context, f deploy.Fact) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.facts == nil {
		m.facts = map[string]deploy.Fact{}
	}
	m.facts[strings.ToLower(f.Repo)] = f
	m.saves++
	return nil
}

// deployFiles is the default branch's head and its .mergepace.yml.
type deployFiles struct {
	mu         sync.Mutex
	head, file string
	reads      int
}

func (f *deployFiles) DefaultHead(context.Context, string, string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return "main", f.head, nil
}

func (f *deployFiles) ReadFile(context.Context, string, string, string, string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return []byte(f.file), f.file != "", nil
}

// deployReads answers the deploy fact's reads from fields.
type deployReads struct {
	mu       sync.Mutex
	passed   time.Time
	seen     []deploy.Seen
	workflow string
}

func (d *deployReads) Deploys(_ context.Context, repo, branch, head, workflow string) ([]deploy.Seen, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.workflow = workflow
	return d.seen, nil
}

func (d *deployReads) CIPassed(context.Context, string, string, string) (time.Time, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.passed, nil
}

// #860: the deploy fact is saved for the newest commit; deploy_missing
// reaches the repository's writers an hour after its CI passed when it
// isn't deployed and deploys normally follow, once per commit; a deploy
// of the commit ends it, and deploy.workflow is read from the repository's
// own file when the commit changes.
func TestDeployFactAndMissing(t *testing.T) {
	t.Parallel()
	_, app, _, _ := signedInMergeSite(t)
	st := notify.NewMemory()
	app.Notify = st
	facts := &deployFacts{}
	files := &deployFiles{head: "aaa1111", file: "deploy:\n  workflow: deploy.yml\n"}
	host := &deployReads{}
	app.Deploys, app.RepoFiles, app.deployHost = facts, files, host
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	ctx := context.Background()
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now})
	alerts := func() []notify.Item {
		t.Helper()
		items, err := st.Items(ctx, 1, time.Time{}, 50)
		if err != nil {
			t.Fatal(err)
		}
		var out []notify.Item
		for _, it := range items {
			if it.Kind == notify.KindDeployMissing {
				out = append(out, it)
			}
		}
		return out
	}
	check := func() deploy.Fact {
		t.Helper()
		if err := app.checkDeploy(ctx, "acme/app"); err != nil {
			t.Fatal(err)
		}
		f, found, _ := facts.DeployFact(ctx, "acme/app")
		if !found {
			t.Fatal("no fact saved")
		}
		return f
	}

	// CI passed, an older deploy seen yesterday: not yet an hour.
	host.passed = now
	host.seen = []deploy.Seen{{Commit: "old", At: now.Add(-24 * time.Hour), Done: true, OK: true}}
	f := check()
	if f.Commit != "aaa1111" || f.Branch != "main" || f.Workflow != "deploy.yml" || host.workflow != "deploy.yml" || f.Deployed || !f.CIPassed.Equal(now) {
		t.Fatalf("first read: %+v", f)
	}
	if len(alerts()) != 0 {
		t.Fatal("alert before an hour")
	}
	// An hour later, still not deployed: one alert, saved as given.
	now = now.Add(deploy.MissingAfter)
	f = check()
	got := alerts()
	if len(got) != 1 || !f.Alerted || got[0].Link == "" || !strings.Contains(got[0].Text, "acme/app isn't deployed yet") {
		t.Fatalf("after an hour: %+v %+v", got, f)
	}
	// Later rounds don't repeat it; the file isn't read again for the same commit.
	reads := files.reads
	now = now.Add(10 * time.Minute)
	check()
	if len(alerts()) != 1 || files.reads != reads {
		t.Fatalf("repeated: %d alerts, %d file reads", len(alerts()), files.reads-reads)
	}
	// The commit is deployed: the fact says so, with the address.
	host.seen = append([]deploy.Seen{{Commit: "aaa1111", At: now, Done: true, OK: true, Environment: "production", URL: "https://app.example.com"}}, host.seen...)
	now = now.Add(10 * time.Minute)
	f = check()
	if !f.Deployed || f.URL != "https://app.example.com" || f.Environment != "production" {
		t.Fatalf("deployed: %+v", f)
	}
	// Nothing more to read or save for a deployed commit.
	saves := facts.saves
	now = now.Add(10 * time.Minute)
	check()
	if facts.saves != saves {
		t.Fatal("saved again with nothing new")
	}

	// A new commit, deploys don't normally follow (none in 7 days): no alert.
	files.mu.Lock()
	files.head = "bbb2222"
	files.mu.Unlock()
	host.seen = nil
	now = now.Add(8 * 24 * time.Hour)
	host.passed = now
	f = check()
	if f.Commit != "bbb2222" || f.Workflow != "deploy.yml" || f.Deployed || f.LastDeploy.IsZero() {
		t.Fatalf("new commit: %+v", f)
	}
	now = now.Add(2 * deploy.MissingAfter)
	check()
	if len(alerts()) != 1 {
		t.Fatalf("alert where no deploy follows: %+v", alerts())
	}
}

// Without saved facts (no database) nothing is read.
func TestDeployFactOff(t *testing.T) {
	t.Parallel()
	app := &Server{RepoFiles: &deployFiles{head: "aaa1111"}, deployHost: &deployReads{}}
	if err := app.checkDeploy(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	app.KeepDeployFacts(context.Background()) // returns at once: nothing to keep facts in
	if err := (&Server{}).checkDeploy(context.Background(), "../x"); err == nil {
		t.Fatal("a bad name was read")
	}
}

// #2895 review: the loop starts at a random point, waits a whole round
// after a failed list, and spreads the repositories over the round.
func TestKeepDeployFactsLoop(t *testing.T) {
	t.Parallel()
	facts := &deployFacts{}
	app := &Server{Deploys: facts, RepoFiles: &deployFiles{head: "aaa1111"}, deployHost: &deployReads{}, Now: time.Now, Log: slog.New(slog.DiscardHandler)}
	lists := 0
	list := func(context.Context) ([]string, error) {
		lists++
		if lists == 1 {
			return nil, errors.New("down")
		}
		return []string{"acme/app", "acme/web"}, nil
	}
	var waits []time.Duration
	wait := func(d time.Duration) bool {
		waits = append(waits, d)
		return len(waits) < 4
	}
	var startMax time.Duration
	start := func(d time.Duration) time.Duration { startMax = d; return 7 * time.Second }
	app.keepDeployFacts(context.Background(), list, wait, start)
	want := []time.Duration{7 * time.Second, deployEvery, deployEvery / 2, deployEvery / 2}
	if fmt.Sprint(waits) != fmt.Sprint(want) || startMax != deployEvery/4 || lists != 2 {
		t.Fatalf("waits %v (want %v), start below %v, %d lists", waits, want, startMax, lists)
	}
	for _, r := range []string{"acme/app", "acme/web"} {
		if _, found, _ := facts.DeployFact(context.Background(), r); !found {
			t.Errorf("%s not read", r)
		}
	}
}

// #4324: without a GitHub App the loop takes its list from the saved
// settings, so deploy facts are kept there too.
func TestKeepDeployFactsWithoutAppUsesSavedSettings(t *testing.T) {
	t.Parallel()
	app := &Server{Deploys: &deployFacts{}, RepoFiles: &deployFiles{head: "aaa1111"}, deployHost: &deployReads{}, Now: time.Now, Log: slog.New(slog.DiscardHandler)}
	app.Settings = &settings.Store{Base: config.Default()}
	for _, r := range []string{"acme/web", "acme/app"} {
		if _, _, err := app.Settings.Update(r, func(st *settings.Settings) { st.Mode = settings.ModeWatch }); err != nil {
			t.Fatal(err)
		}
	}
	got, err := app.savedDeployRepos(context.Background())
	if err != nil || fmt.Sprint(got) != "[acme/app acme/web]" {
		t.Fatalf("list %v, %v", got, err)
	}
	if app.deployList() == nil {
		t.Fatal("no list without an App")
	}
	if (&Server{}).deployList() != nil {
		t.Fatal("a list with no App and no settings")
	}
}

func TestWorkflowInTree(t *testing.T) {
	t.Parallel()
	whole := codehost.NewTree([]string{".github/workflows/deploy.yml", "README.md"}, true)
	cut := codehost.NewTree([]string{".github/workflows/deploy.yml", "README.md"}, false)
	for _, c := range []struct {
		name string
		tree *codehost.Tree
		file string
		want setupcheck.Check
	}{
		{"there", whole, "deploy.yml", setupcheck.Yes},
		{"missing", whole, "missing.yml", setupcheck.No},
		{"missing from a cut list is not known", cut, "missing.yml", setupcheck.NotRead},
		{"there in a cut list", cut, "deploy.yml", setupcheck.Yes},
	} {
		if got := workflowInTree(c.tree, c.file); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSetupDeployWorkflowReadsOnlyWhatIsKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	facts := &deployFacts{facts: map[string]deploy.Fact{"acme/app": {Repo: "acme/app", Workflow: "deploy.yml"}}}
	app := &Server{Deploys: facts, Now: time.Now}
	read := app.SetupDeployWorkflow()
	if file, has := read(ctx, "acme/none"); file != "" || has != setupcheck.NotRead {
		t.Errorf("no fact: %q %v", file, has)
	}
	// A fact that names a workflow but no file list kept: named, not known.
	if file, has := read(ctx, "acme/app"); file != "deploy.yml" || has != setupcheck.NotRead {
		t.Errorf("no file list: %q %v", file, has)
	}
	// No deploy facts at all: nothing named.
	if file, has := (&Server{}).SetupDeployWorkflow()(ctx, "acme/app"); file != "" || has != setupcheck.NotRead {
		t.Errorf("no store: %q %v", file, has)
	}
}
