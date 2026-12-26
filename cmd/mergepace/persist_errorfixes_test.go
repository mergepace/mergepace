package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/faults"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// errorLab is a server wired as main wires it, with tasks from errors on
// for acme and a clock of its own.
type errorLab struct {
	t     *testing.T
	hooks errorTasksDB
	app   *web.Server
	db    *store.DB
	cfg   config.Config // the settings in force
	now   time.Time
}

func newErrorLab(t *testing.T) *errorLab {
	t.Helper()
	p, leases, app := newPersister(t, freshDB(t))
	cfg := config.Default()
	cfg.Recovery.Helper = string(recovery.HelperHosted)
	cfg.AppErrors = config.AppErrors{Act: config.AppErrorsFix, Orgs: []string{"acme"}}
	l := &errorLab{t: t, app: app, db: p.db, cfg: cfg, now: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)}
	app.Now = func() time.Time { return l.now }
	app.Config = cfg
	app.Router = &route.Router{Src: &github.Client{}, Leases: leases, Config: cfg, Now: app.Now}
	app.Router.Effective = func(string, config.Config) (config.Config, error) { return l.cfg, nil }
	useDatabase(app, p)
	p.conn.Store(p.db)
	makeTasksFromErrors(app, p.conn.Load, cfg, slog.New(slog.DiscardHandler))
	hooks, ok := app.TaskHooks.(errorTasksDB)
	if !ok {
		t.Fatalf("the hooks are %T", app.TaskHooks)
	}
	l.hooks = hooks
	return l
}

// hostedModel is the server's own model, answering with answer.
type hostedModel struct {
	answer string
	asked  []string
}

func (m *hostedModel) Ask(_ context.Context, _, _, _, user string) (string, error) {
	m.asked = append(m.asked, user)
	return m.answer, nil
}
func (m *hostedModel) Name(string) string { return "the test model" }
func (m *hostedModel) ChecksAMonth() int  { return 10 }

// saw is the error tool telling about one crash in version.
func (l *errorLab) saw(version string) {
	l.t.Helper()
	r := apperrors.Report{Type: "NilPointer", File: "pay.go", Function: "Charge", Version: version, Fatal: true, Count: 1, At: l.now}
	if kept, _, err := l.hooks.SaveErrors(context.Background(), "acme/app", []apperrors.Report{r}, l.now); err != nil || kept != 1 {
		l.t.Fatalf("save: %d, %v", kept, err)
	}
}

// merged is a pull request that fixes ref merging as commit, deployed ten
// minutes later.
func (l *errorLab) merged(ref, commit string) {
	l.t.Helper()
	ctx := context.Background()
	if err := l.hooks.ErrorFixMerged(ctx, "acme/app", []string{"#7", ref}, commit, l.now); err != nil {
		l.t.Fatal(err)
	}
	if err := l.hooks.own.Done(ctx, "acme/app", ref); err != nil {
		l.t.Fatal(err)
	}
	at := l.now.Add(10 * time.Minute)
	if err := l.db.SaveDeployFact(ctx, deploy.Fact{Repo: "acme/app", Branch: "main", Commit: commit, First: l.now, Deployed: true, DeployedAt: at, LastDeploy: at, Checked: at}); err != nil {
		l.t.Fatal(err)
	}
}

// open are the refs of the open tasks.
func (l *errorLab) open() []string {
	l.t.Helper()
	tasks, err := l.hooks.own.Tasks(context.Background(), "acme/app")
	if err != nil {
		l.t.Fatal(err)
	}
	var refs []string
	for _, t := range tasks {
		refs = append(refs, t.Ref)
	}
	return refs
}

func (l *errorLab) task(ref string) store.OwnTask {
	l.t.Helper()
	t, ok, err := l.hooks.own.Task(context.Background(), "acme/app", ref)
	if err != nil || !ok {
		l.t.Fatalf("task %s: %v %v", ref, ok, err)
	}
	return t
}

// openAgain checks that ref alone is open, for by, and says why.
func (l *errorLab) openAgain(ref, by, says string) {
	l.t.Helper()
	if got := l.task(ref); len(l.open()) != 1 || got.By != by || !strings.Contains(got.DoneWhen, says) {
		l.t.Fatalf("open %v, by %q, says %q; want it open for %q, saying %q", l.open(), got.By, got.DoneWhen, by, says)
	}
}

// An error's whole life on a server as it runs: a crash makes a task, its
// fix merges and is deployed, the crash comes back in the new version and
// the task opens again for an agent; back once more, it waits for a person.
func TestErrorComesBackAfterItsFix(t *testing.T) {
	l := newErrorLab(t)
	l.saw("v1")
	refs := l.open()
	if len(refs) != 1 || !strings.HasPrefix(refs[0], apperrors.RefPrefix) {
		t.Fatalf("tasks after the crash: %v", refs)
	}
	ref := refs[0]
	l.merged(ref, "c1")
	if refs := l.open(); len(refs) != 0 {
		t.Fatalf("open after the merge: %v", refs)
	}
	l.now = l.now.Add(time.Hour)
	l.saw("v1") // an older version still running changes nothing
	if refs := l.open(); len(refs) != 0 {
		t.Fatalf("an old version opened it: %v", refs)
	}
	l.now = l.now.Add(time.Hour)
	l.saw("v2")
	l.openAgain(ref, apperrors.FixBy, "seen again in version")
	l.now = l.now.Add(time.Hour)
	l.merged(ref, "c2")
	l.now = l.now.Add(time.Hour)
	l.saw("v3")
	l.openAgain(ref, route.ErrorAgainBy, "after a second fix")
	l.forPersonOnly(ref)
}

// forPersonOnly checks that ref, open again after its second fix, stays a
// person's to start whoever edits it, and that a person's Start hands it
// out.
func (l *errorLab) forPersonOnly(ref string) {
	l.t.Helper()
	ctx := context.Background()
	if err := l.hooks.own.Edit(ctx, "acme/app", "api", ref, route.TaskPatch{Priority: new(2)}); err != nil {
		l.t.Fatal(err)
	}
	if got := l.task(ref); got.By != route.ErrorAgainBy || got.Priority != 2 {
		l.t.Fatalf("after an edit: by %q, priority %d; want it still a person's", got.By, got.Priority)
	}
	if ok, err := l.hooks.own.Start(ctx, "acme/app", ref, "octo"); err != nil || !ok {
		l.t.Fatalf("start: %v %v", ok, err)
	}
	if got := l.task(ref); got.By != apperrors.FixBy {
		l.t.Fatalf("after start: by %q", got.By)
	}
}

// Quiet for two days after the deploy, the task says the fix worked: the
// job on the server's own clock tells it, once.
func TestErrorFixWorked(t *testing.T) {
	l := newErrorLab(t)
	l.saw("v1")
	ref := l.open()[0]
	l.merged(ref, "c1")
	for range 2 {
		l.now = l.now.Add(apperrors.QuietFor + time.Hour)
		if next, err := l.hooks.lookAtErrorFixes(context.Background(), l.now); err != nil || !next.After(l.now) {
			t.Fatalf("look: next %v, %v", next, err)
		}
	}
	if got := l.task(ref); len(l.open()) != 0 || strings.Count(got.DoneWhen, apperrors.FixedNote) != 1 {
		t.Fatalf("open %v, says %q", l.open(), got.DoneWhen)
	}
}

// A merge that ends no error task watches nothing, and one whose commit
// isn't known can't be told from an older one.
func TestOnlyErrorFixesAreWatched(t *testing.T) {
	l := newErrorLab(t)
	l.saw("v1")
	ref := l.open()[0]
	ctx := context.Background()
	for _, c := range []struct {
		refs   []string
		commit string
	}{{[]string{"#3", "ABC-1", apperrors.RefPrefix + "many-20261224", apperrors.RefPrefix + "notours"}, "c1"}, {[]string{ref}, ""}} {
		if err := l.hooks.ErrorFixMerged(ctx, "acme/app", c.refs, c.commit, l.now); err != nil {
			t.Fatal(err)
		}
	}
	if repos, err := l.db.ErrorWatchRepos(ctx); err != nil || len(repos) != 0 {
		t.Fatalf("watched: %v %v", repos, err)
	}
}

// An issue made from an error is known by its number, so the merge rules
// can ask for an approval (apperrors.FixesError).
func TestErrorIssueIsKnown(t *testing.T) {
	l := newErrorLab(t)
	ctx := context.Background()
	if err := l.hooks.saveErrorIssue(func() time.Time { return l.now })(ctx, "acme/app", 12); err != nil {
		t.Fatal(err)
	}
	for n, want := range map[int]bool{12: true, 13: false} {
		if got, err := l.hooks.AnyErrorIssue(ctx, "acme/app", []int{n}); err != nil || got != want {
			t.Errorf("#%d: %v %v, want %v", n, got, err, want)
		}
	}
}

// The helper is asked about a new error by its names, its notes go on the
// task, and a task it thinks has the same cause waits for the other's fix.
func TestHelperNotesOnAnErrorTask(t *testing.T) {
	l := newErrorLab(t)
	l.saw("v1")
	first := l.open()[0]
	m := &hostedModel{answer: `{"title":"Charging fails twice","cause":"The card is nil.","files":["pay.go"],"how_bad":"some","same_as":"` + first + `"}`}
	l.app.Recovery = web.Recovery{Store: l.db, Hosted: m}
	r := apperrors.Report{Type: "TypeError", File: "cart.go", Function: "Total", Text: "card 4242", Version: "v1", Count: 1, At: l.now}
	for range faults.Often { // no crash: a task once it is seen often
		if _, _, err := l.hooks.SaveErrors(context.Background(), "acme/app", []apperrors.Report{r}, l.now); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.asked) != 1 || !strings.Contains(m.asked[0], first) || !strings.Contains(m.asked[0], "TypeError") || strings.Contains(m.asked[0], "4242") {
		t.Fatalf("asked %q, want one question with the names, the open task and no text", m.asked)
	}
	waits, err := l.db.ErrorWaits(context.Background(), "acme/app")
	if err != nil || len(waits) != 1 || waits[0].For != first {
		t.Fatalf("waits %+v, %v", waits, err)
	}
	if got := l.task(waits[0].Ref); got.By != apperrors.AskBy || !strings.Contains(got.DoneWhen, "The card is nil.") {
		t.Fatalf("the waiting task: by %q, says %q", got.By, got.DoneWhen)
	}
	// The other task's fix never came: a week later it is handed out.
	if _, err := l.hooks.lookAtErrorFixes(context.Background(), l.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := l.task(waits[0].Ref); got.By != apperrors.AskBy {
		t.Fatalf("handed out at once: by %q", got.By)
	}
	l.now = l.now.Add(apperrors.WaitFor + time.Hour)
	if _, err := l.hooks.lookAtErrorFixes(context.Background(), l.now); err != nil {
		t.Fatal(err)
	}
	if got := l.task(waits[0].Ref); got.By != apperrors.FixBy {
		t.Fatalf("a week later: by %q, want it handed out", got.By)
	}
}

// Once agents may no longer fix errors by themselves, a task made before
// that opens again, or ends its wait, for a person to start.
func TestReopenedForWhatIsInForceNow(t *testing.T) {
	for _, act := range []string{config.AppErrorsAsk, config.AppErrorsOff} {
		l := newErrorLab(t)
		ctx := context.Background()
		l.saw("v1")
		ref := l.open()[0]
		l.merged(ref, "c1")
		const waiting = apperrors.RefPrefix + "aaaaaaaaaaaa"
		if err := l.db.SaveErrorWait(ctx, "acme/app", apperrors.Wait{Ref: waiting, For: ref, Since: l.now, Task: apperrors.Task{Ref: waiting, Title: "Waits", DoneWhen: "x", By: apperrors.FixBy}}); err != nil {
			t.Fatal(err)
		}
		l.cfg.AppErrors.Act = act
		l.now = l.now.Add(2 * time.Hour)
		l.saw("v2")
		if got := l.task(ref); got.State != store.OwnTaskOpen || got.By != apperrors.AskBy || !strings.Contains(got.DoneWhen, "Start it when you're ready") {
			t.Errorf("%s: opened again %v by %q, says %q", act, got.State, got.By, got.DoneWhen)
		}
		if _, err := l.hooks.lookAtErrorFixes(ctx, l.now.Add(apperrors.WaitFor)); err != nil {
			t.Fatal(err)
		}
		l.now = l.now.Add(apperrors.WaitFor)
		if _, err := l.hooks.lookAtErrorFixes(ctx, l.now); err != nil {
			t.Fatal(err)
		}
		if got := l.task(waiting); got.By != apperrors.AskBy {
			t.Errorf("%s: the wait ended by %q", act, got.By)
		}
	}
}
