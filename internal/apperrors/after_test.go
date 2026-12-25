package apperrors

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/deploy"
)

// fakeWatches keeps watches as the store does: a new fix replaces a
// finished watch and counts, the same fix changes nothing, and a move
// happens only from the state it names.
type fakeWatches struct {
	mu       sync.Mutex
	w        map[string]Watch
	versions map[string][]string // by kind ref
}

func (f *fakeWatches) StartErrorWatch(_ context.Context, _ string, w Watch) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.w == nil {
		f.w = map[string]Watch{}
	}
	old, ok := f.w[w.Ref]
	if ok && strings.EqualFold(old.Commit, w.Commit) {
		return old.Fixes, nil
	}
	w.Fixes = old.Fixes
	if w.WaitsFor == "" {
		w.Fixes++
	}
	w.Old = slices.Clone(w.Old)
	f.w[w.Ref] = w
	return w.Fixes, nil
}

func (f *fakeWatches) ErrorWatches(context.Context, string) ([]Watch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Watch
	for _, w := range f.w {
		if w.State == Watching {
			w.Old = slices.Clone(w.Old)
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b Watch) int { return strings.Compare(a.Ref, b.Ref) })
	return out, nil
}

func (f *fakeWatches) MoveErrorWatch(_ context.Context, _ string, w Watch, from string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	old, ok := f.w[w.Ref]
	if !ok || old.State != from || !strings.EqualFold(old.Commit, w.Commit) {
		return false, nil
	}
	old.Old, old.DeployedAt, old.State, old.Since, old.Version = slices.Clone(w.Old), w.DeployedAt, w.State, w.Since, w.Version
	f.w[w.Ref] = old
	return true, nil
}

func (f *fakeWatches) ErrorVersions(_ context.Context, _ string, kinds []string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, k := range kinds {
		out = append(out, f.versions[k]...)
	}
	return out, nil
}

func (f *fakeWatches) get(ref string) Watch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.w[ref]
}

// fakeAfterTasks records what the watches told the task list.
type fakeAfterTasks struct {
	mu   sync.Mutex
	said []string // "reopen ref by needsYou: note", "note ref: note", "close ref: note"
}

func (f *fakeAfterTasks) ReopenErrorTask(_ context.Context, _, ref, by, note string, needsYou bool) error {
	nu := ""
	if needsYou {
		nu = " needs-you"
	}
	return f.say("reopen " + ref + " " + by + nu + ": " + note)
}

func (f *fakeAfterTasks) NoteErrorTask(_ context.Context, _, ref, note string) error {
	return f.say("note " + ref + ": " + note)
}

func (f *fakeAfterTasks) CloseErrorTask(_ context.Context, _, ref, note string) error {
	return f.say("close " + ref + ": " + note)
}

// say records one line of what the task list was told.
func (f *fakeAfterTasks) say(line string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.said = append(f.said, line)
	return nil
}

func (f *fakeAfterTasks) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.said)
}

// fakeDeploys is one repository's saved deploy fact.
type fakeDeploys struct {
	mu    sync.Mutex
	f     deploy.Fact
	found bool
}

func (d *fakeDeploys) DeployFact(context.Context, string) (deploy.Fact, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.f, d.found, nil
}

func (d *fakeDeploys) SaveDeployFact(_ context.Context, f deploy.Fact) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.f, d.found = f, true
	return nil
}

var (
	afterT0  = time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	afterErr = Report{Type: "TypeError", File: "app/cart.js", Function: "total", Count: 1}
)

type afterTest struct {
	a       *After
	watches *fakeWatches
	tasks   *fakeAfterTasks
	deploys *fakeDeploys
	waits   *fakeWaits
	clock   *clock
}

// newAfter is an After whose repository last deployed an hour before
// afterT0, with afterErr seen in v1 before the fix.
func newAfter() *afterTest {
	t := &afterTest{
		watches: &fakeWatches{versions: map[string][]string{kindRef(afterErr): {"v1"}}},
		tasks:   &fakeAfterTasks{},
		deploys: &fakeDeploys{f: deploy.Fact{Repo: "acme/app", Commit: "old", First: afterT0.Add(-2 * time.Hour), LastDeploy: afterT0.Add(-time.Hour)}, found: true},
		waits:   &fakeWaits{},
		clock:   &clock{now: afterT0},
	}
	t.a = t.restart()
	return t
}

// restart is a new After on the same saved state, as after a restart or
// on another server copy.
func (t *afterTest) restart() *After {
	return &After{Watches: t.watches, Tasks: t.tasks, Deploys: t.deploys, Waits: t.waits, Now: t.clock.Now}
}

// deployAt saves that commit became the newest at first and was deployed
// at at.
func (t *afterTest) deployAt(commit string, first, at time.Time) {
	_ = t.deploys.SaveDeployFact(context.Background(), deploy.Fact{Repo: "acme/app", Commit: commit, First: first,
		Deployed: true, DeployedAt: at, LastDeploy: at})
}

func (t *afterTest) merge(tb testing.TB, commit string) {
	tb.Helper()
	if err := t.a.Merged(context.Background(), "Acme/App", kindRef(afterErr), FixBy, commit, nil, t.clock.Now()); err != nil {
		tb.Fatal(err)
	}
}

func (t *afterTest) tick(tb testing.TB, a *After) {
	tb.Helper()
	if err := a.Tick(context.Background(), "acme/app"); err != nil {
		tb.Fatal(err)
	}
}

func (t *afterTest) saw(tb testing.TB, version string, at time.Time) {
	tb.Helper()
	r := afterErr
	r.Version, r.At = version, at
	if err := t.a.Saw(context.Background(), "acme/app", []Report{r}); err != nil {
		tb.Fatal(err)
	}
}

// #573: quiet for 48 hours after the deploy that has the fix says fixed;
// a second before says nothing. Told twice, or by a restarted server, it
// says so once.
func TestAfterQuietFor48HoursIsFixed(t *testing.T) {
	t.Parallel()
	at := newAfter()
	at.merge(t, "fix1")
	deployed := afterT0.Add(20 * time.Minute)
	at.deployAt("fix1", afterT0, deployed)
	at.clock.now = deployed.Add(QuietFor - time.Second)
	at.tick(t, at.a)
	if got := at.tasks.all(); len(got) != 0 || at.watches.get(kindRef(afterErr)).State != Watching {
		t.Fatalf("a second before 48 hours: %q, %+v", got, at.watches.get(kindRef(afterErr)))
	}
	if w := at.watches.get(kindRef(afterErr)); !w.DeployedAt.Equal(deployed) {
		t.Fatalf("the deploy's time wasn't saved: %+v", w)
	}
	at.clock.now = deployed.Add(QuietFor)
	at.tick(t, at.a)
	at.tick(t, at.restart())
	want := []string{"note " + kindRef(afterErr) + ": " + FixedNote}
	if got := at.tasks.all(); !slices.Equal(got, want) {
		t.Fatalf("at 48 hours: %q, want %q", got, want)
	}
	if w := at.watches.get(kindRef(afterErr)); w.State != Fixed {
		t.Fatalf("state: %+v", w)
	}
}

// #573: a commit that became the newest after the fix merged holds the
// fix, so its deploy counts; one that was the newest before doesn't.
func TestAfterLaterCommitCounts(t *testing.T) {
	t.Parallel()
	at := newAfter()
	at.merge(t, "fix1")
	at.deployAt("before", afterT0.Add(-time.Minute), afterT0.Add(time.Minute))
	at.clock.now = afterT0.Add(QuietFor + time.Hour)
	at.tick(t, at.a)
	if got := at.tasks.all(); len(got) != 0 {
		t.Fatalf("a deploy without the fix counted: %q", got)
	}
	at.deployAt("later", afterT0.Add(time.Hour), afterT0.Add(2*time.Hour))
	at.clock.now = afterT0.Add(2*time.Hour + QuietFor)
	at.tick(t, at.a)
	if got := at.tasks.all(); len(got) != 1 || !strings.HasPrefix(got[0], "note ") || !strings.HasSuffix(got[0], FixedNote) {
		t.Fatalf("a later commit's deploy: %q", got)
	}
}

// A commit read a few seconds after the merge (by a clock that may differ a
// little) may have been the newest before it: its deploy doesn't count.
func TestAfterCommitReadJustAfterMergeDoesNotCount(t *testing.T) {
	t.Parallel()
	at := newAfter()
	at.merge(t, "fix1")
	at.deployAt("near", afterT0.Add(ClockSkew-time.Second), afterT0.Add(time.Hour))
	at.clock.now = afterT0.Add(time.Hour + QuietFor + time.Hour)
	at.tick(t, at.a)
	if got := at.tasks.all(); len(got) != 0 {
		t.Fatalf("a commit read within the clock skew of the merge counted: %q", got)
	}
}

// #573: seen again in a version with the fix, the first time, the task
// opens again for an agent. In an older version, or before the deploy,
// nothing changes. Seen again later, nothing more happens.
func TestAfterSeenAgainInFixedVersion(t *testing.T) {
	t.Parallel()
	at := newAfter()
	at.merge(t, "fix1")
	at.saw(t, "v1.5", afterT0.Add(5*time.Minute)) // before the deploy: an old version
	deployed := afterT0.Add(time.Hour)
	at.deployAt("fix1", afterT0, deployed)
	at.saw(t, "v1", deployed.Add(time.Hour))
	at.saw(t, "v1.5", deployed.Add(2*time.Hour))
	if got := at.tasks.all(); len(got) != 0 {
		t.Fatalf("an older version changed something: %q", got)
	}
	if w := at.watches.get(kindRef(afterErr)); !slices.Equal(w.Old, []string{"v1", "v1.5"}) {
		t.Fatalf("old versions: %q", w.Old)
	}
	at.saw(t, "v2", deployed.Add(3*time.Hour))
	at.saw(t, "v2", deployed.Add(4*time.Hour))
	got := at.tasks.all()
	if len(got) != 1 || !strings.HasPrefix(got[0], "reopen "+kindRef(afterErr)+" "+FixBy+": ") ||
		!strings.Contains(got[0], "`v2`") || !strings.Contains(got[0], "An agent picks it up next") {
		t.Fatalf("seen again in v2: %q", got)
	}
	at.clock.now = deployed.Add(QuietFor * 2)
	at.tick(t, at.a)
	if len(at.tasks.all()) != 1 {
		t.Fatalf("a reopened task was said fixed: %q", at.tasks.all())
	}
}

// #573: without a version, a sighting counts only more than 30 minutes
// after the deploy finished.
func TestAfterSeenAgainWithoutVersion(t *testing.T) {
	t.Parallel()
	at := newAfter()
	at.merge(t, "fix1")
	deployed := afterT0.Add(time.Hour)
	at.deployAt("fix1", afterT0, deployed)
	at.saw(t, "", deployed.Add(NoVersionAfter))
	if got := at.tasks.all(); len(got) != 0 {
		t.Fatalf("30 minutes after the deploy: %q", got)
	}
	at.saw(t, "", deployed.Add(NoVersionAfter+time.Second))
	if got := at.tasks.all(); len(got) != 1 || !strings.HasPrefix(got[0], "reopen ") || !strings.Contains(got[0], "after the fix was deployed") {
		t.Fatalf("31 minutes after the deploy: %q", got)
	}
}

// #573: seen again after the second fix, the task opens again with no
// agent (AskBy) and as a Needs-you item.
func TestAfterSeenAgainAfterSecondFix(t *testing.T) {
	t.Parallel()
	at := newAfter()
	at.merge(t, "fix1")
	at.merge(t, "fix1") // told twice: one fix
	at.deployAt("fix1", afterT0, afterT0.Add(time.Hour))
	at.saw(t, "v2", afterT0.Add(2*time.Hour))
	at.clock.now = afterT0.Add(3 * time.Hour)
	at.merge(t, "fix2")
	if w := at.watches.get(kindRef(afterErr)); w.Fixes != 2 || w.State != Watching {
		t.Fatalf("second fix: %+v", w)
	}
	at.deployAt("fix2", at.clock.now, afterT0.Add(4*time.Hour))
	at.saw(t, "v3", afterT0.Add(5*time.Hour))
	got := at.tasks.all()
	if len(got) != 2 || !strings.HasPrefix(got[1], "reopen "+kindRef(afterErr)+" "+AskBy+" needs-you: ") ||
		!strings.Contains(got[1], "No agent starts on it") {
		t.Fatalf("after the second fix: %q", got)
	}
}

// #573: a deploy Mergepace can't see: after 7 days the task says so, and a
// deploy seen later never makes it say fixed. A repository with no deploy
// ever seen says so at once.
func TestAfterDeployNotSeen(t *testing.T) {
	t.Parallel()
	at := newAfter()
	at.merge(t, "fix1")
	at.clock.now = afterT0.Add(DeployWithin - time.Second)
	at.tick(t, at.a)
	if got := at.tasks.all(); len(got) != 0 {
		t.Fatalf("before 7 days: %q", got)
	}
	at.clock.now = afterT0.Add(DeployWithin)
	at.tick(t, at.a)
	want := []string{"note " + kindRef(afterErr) + ": " + UnseenNote}
	if got := at.tasks.all(); !slices.Equal(got, want) {
		t.Fatalf("at 7 days: %q, want %q", got, want)
	}
	at.deployAt("fix1", afterT0, at.clock.now)
	at.clock.now = at.clock.now.Add(QuietFor * 2)
	at.tick(t, at.a)
	at.saw(t, "v9", at.clock.now)
	if got := at.tasks.all(); !slices.Equal(got, want) {
		t.Fatalf("after it said so: %q", got)
	}

	never := newAfter()
	never.deploys.f.LastDeploy = time.Time{}
	never.merge(t, "fix1")
	never.tick(t, never.a)
	if got := never.tasks.all(); !slices.Equal(got, want) {
		t.Fatalf("no deploy ever seen: %q", got)
	}
	none := newAfter()
	none.deploys.found = false
	none.merge(t, "fix1")
	none.tick(t, none.a)
	if got := none.tasks.all(); !slices.Equal(got, want) {
		t.Fatalf("no deploy fact: %q", got)
	}
}

// #573: a task that waited for the same cause closes only once the fix is
// deployed and its own error was quiet for 48 hours; seen at all, it is
// left to Release and never closed.
func TestAfterWaitingTaskClosesWhenQuiet(t *testing.T) {
	t.Parallel()
	other := Report{Type: "RangeError", File: "app/list.js", Function: "page", Count: 1}
	for _, seen := range []bool{false, true} {
		at := newAfter()
		ctx := context.Background()
		_ = at.waits.SaveErrorWait(ctx, "acme/app", Wait{Ref: kindRef(other), For: kindRef(afterErr), Since: afterT0, Task: Task{Ref: kindRef(other), By: FixBy}})
		_ = at.waits.SaveErrorWait(ctx, "acme/app", Wait{Ref: "err-elsewhere", For: "err-another", Since: afterT0})
		at.merge(t, "fix1")
		if w := at.watches.get("err-elsewhere"); w.Ref != "" {
			t.Fatalf("a task waiting for another was watched: %+v", w)
		}
		deployed := afterT0.Add(time.Hour)
		at.deployAt("fix1", afterT0, deployed)
		if seen {
			r := other
			r.At = afterT0.Add(30 * time.Minute) // before the deploy
			if err := at.a.Saw(ctx, "acme/app", []Report{r}); err != nil {
				t.Fatal(err)
			}
		}
		at.clock.now = deployed.Add(QuietFor)
		at.tick(t, at.a)
		got := at.tasks.all()
		if seen {
			if slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "close ") }) ||
				at.watches.get(kindRef(other)).State != Released || at.waits.count() != 2 {
				t.Fatalf("seen, it was closed: %q %+v", got, at.watches.get(kindRef(other)))
			}
			continue
		}
		if !slices.Contains(got, "close "+kindRef(other)+": Closed: `"+kindRef(afterErr)+"` was fixed, and this error wasn't seen in the 48 hours after that fix was deployed.") ||
			at.waits.count() != 1 {
			t.Fatalf("quiet: %q, %d waits", got, at.waits.count())
		}
	}
}

// #573: a task that waited for another's fix counts that fix as none of
// its own: seen again after its own first fix, it opens again for an
// agent, not for a person.
func TestAfterWaitingTaskOwnFixIsFirst(t *testing.T) {
	t.Parallel()
	other := Report{Type: "RangeError", File: "app/list.js", Function: "page", Count: 1}
	at := newAfter()
	ctx := context.Background()
	_ = at.waits.SaveErrorWait(ctx, "acme/app", Wait{Ref: kindRef(other), For: kindRef(afterErr), Since: afterT0, Task: Task{Ref: kindRef(other), By: FixBy}})
	at.merge(t, "fix1")
	at.merge(t, "fix1b") // a second fix of the same cause while it still waits
	if w := at.watches.get(kindRef(other)); w.WaitsFor != kindRef(afterErr) || w.Fixes != 0 {
		t.Fatalf("waiting watch: %+v", w)
	}
	r := other
	r.At = afterT0.Add(30 * time.Minute)
	if err := at.a.Saw(ctx, "acme/app", []Report{r}); err != nil { // its wait ends: Release hands it out
		t.Fatal(err)
	}
	if _, err := at.waits.EndErrorWait(ctx, "acme/app", kindRef(other)); err != nil {
		t.Fatal(err)
	}
	at.clock.now = afterT0.Add(time.Hour)
	if err := at.a.Merged(ctx, "acme/app", kindRef(other), FixBy, "own", nil, at.clock.now); err != nil {
		t.Fatal(err)
	}
	if w := at.watches.get(kindRef(other)); w.Fixes != 1 || w.WaitsFor != "" || w.State != Watching {
		t.Fatalf("its own fix: %+v", w)
	}
	deployed := afterT0.Add(2 * time.Hour)
	at.deployAt("own", at.clock.now, deployed)
	r.Version, r.At = "v9", deployed.Add(time.Hour)
	if err := at.a.Saw(ctx, "acme/app", []Report{r}); err != nil {
		t.Fatal(err)
	}
	got := at.tasks.all()
	if len(got) != 1 || !strings.HasPrefix(got[0], "reopen "+kindRef(other)+" "+FixBy+": ") {
		t.Fatalf("seen again after its own first fix: %q", got)
	}
	if w := at.watches.get(kindRef(other)); w.State != Reopened {
		t.Fatalf("state: %+v", w)
	}
}

// #573: the store finds a kind by its task's ref with KindRefLen.
func TestAfterKindRefLen(t *testing.T) {
	t.Parallel()
	if got := kindRef(afterErr); got != RefPrefix+afterErr.Key()[:KindRefLen] {
		t.Fatalf("kindRef %q doesn't hold KindRefLen characters of the key", got)
	}
}

// #573: a merge needs its commit and an error task's ref; a task for many
// kinds needs its kinds.
func TestAfterMergedNeedsFacts(t *testing.T) {
	t.Parallel()
	at := newAfter()
	ctx := context.Background()
	for _, c := range []struct{ ref, commit string }{{kindRef(afterErr), ""}, {"mp-123456", "fix"}, {RefPrefix + "many-abc", "fix"}} {
		if err := at.a.Merged(ctx, "acme/app", c.ref, FixBy, c.commit, nil, afterT0); err == nil {
			t.Fatalf("%+v was watched", c)
		}
	}
	if err := at.a.Merged(ctx, "acme/app", RefPrefix+"many-abc", FixBy, "fix", []string{kindRef(afterErr), kindRef(afterErr)}, afterT0); err != nil {
		t.Fatal(err)
	}
	if w := at.watches.get(RefPrefix + "many-abc"); !slices.Equal(w.Kinds, []string{kindRef(afterErr)}) || !slices.Equal(w.Old, []string{"v1"}) {
		t.Fatalf("many: %+v", w)
	}
}

// #1198: a waiting task that stands for many errors is watched by each of
// them: one seen again ends the wait, though no error has the task's ref.
func TestAfterWaitingManyTaskWatchedByEveryKind(t *testing.T) {
	t.Parallel()
	a := Report{Type: "RangeError", File: "app/list.js", Function: "page", Count: 1}
	b := Report{Type: "TypeError", File: "app/view.js", Function: "show", Count: 1}
	many := togetherTask([]Report{a, b}, FixBy)
	at := newAfter()
	ctx := context.Background()
	_ = at.waits.SaveErrorWait(ctx, "acme/app", Wait{Ref: many.Ref, For: kindRef(afterErr), Since: afterT0, Task: many})
	at.merge(t, "fix1")
	w := at.watches.get(many.Ref)
	if !slices.Equal(w.Kinds, []string{kindRef(a), kindRef(b)}) {
		t.Fatalf("watched kinds: %+v", w)
	}
	r := b
	r.At = afterT0.Add(30 * time.Minute)
	if err := at.a.Saw(ctx, "acme/app", []Report{r}); err != nil {
		t.Fatal(err)
	}
	if got := at.watches.get(many.Ref).State; got != Released {
		t.Fatalf("state after one kind was seen: %q", got)
	}
}
