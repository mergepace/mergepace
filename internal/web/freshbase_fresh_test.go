package web

import (
	"context"
	"errors"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// #3757: the rule itself, without a git host.
func TestFreshBase(t *testing.T) {
	t.Parallel()

	moved := func(files ...string) baseMoved {
		return baseMoved{read: true, ahead: 2, commits: []string{"c1", "c2"}, files: files, complete: true}
	}
	for name, c := range map[string]struct {
		base   string
		moved  baseMoved
		dirs   []string
		all    bool
		want   freshVerdict
		reason string
	}{
		"not moved": {base: "b", moved: baseMoved{read: true, complete: true}, dirs: []string{"internal/web"},
			want: freshVerdict{}},
		"moved elsewhere": {base: "b", moved: moved("internal/route/a.go", "docs/x.md"), dirs: []string{"internal/web"},
			want: freshVerdict{commits: []string{"c1", "c2"}, ahead: 2}},
		"moved in its folder": {base: "b", moved: moved("internal/web/a.go", "internal/route/b.go"), dirs: []string{"internal/route", "internal/web"},
			want: freshVerdict{wait: true, commits: []string{"c1", "c2"}, ahead: 2, dirs: []string{"internal/route", "internal/web"}}},
		"testdata is its package's": {base: "b", moved: moved("internal/web/testdata/golden.json"), dirs: []string{"internal/web"},
			want: freshVerdict{wait: true, commits: []string{"c1", "c2"}, ahead: 2, dirs: []string{"internal/web"}}},
		"top-level file counts for all": {base: "b", moved: moved("go.mod"), dirs: []string{"internal/web"},
			want: freshVerdict{wait: true, commits: []string{"c1", "c2"}, ahead: 2, all: true}},
		"its own top-level file": {base: "b", moved: moved("internal/web/a.go"), all: true,
			want: freshVerdict{wait: true, commits: []string{"c1", "c2"}, ahead: 2, all: true}},
		"docs only don't count": {base: "b", moved: moved("internal/web/README.md", "internal/web/shot.png"), dirs: []string{"internal/web"},
			want: freshVerdict{commits: []string{"c1", "c2"}, ahead: 2}},
		"list maybe cut short": {base: "b", moved: baseMoved{read: true, ahead: 400, commits: []string{"c1"}, files: []string{"x/a.go"}}, dirs: []string{"internal/web"},
			want: freshVerdict{wait: true, commits: []string{"c1"}, ahead: 400, all: true}},
		"rewritten branch": {base: "b", moved: baseMoved{read: true, ahead: 0}, dirs: []string{"internal/web"},
			want: freshVerdict{wait: true, ahead: 0, all: true}},
		"unread":     {base: "b", moved: baseMoved{}, dirs: []string{"internal/web"}, want: freshVerdict{wait: true, unknown: true}},
		"no base":    {base: "", moved: baseMoved{read: true, complete: true}, dirs: []string{"internal/web"}, want: freshVerdict{wait: true, unknown: true}},
		"no folders": {base: "b", moved: moved("internal/web/a.go"), want: freshVerdict{commits: []string{"c1", "c2"}, ahead: 2}},
	} {
		if got := freshBase(c.base, c.moved, c.dirs, c.all); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
}

func TestPRDirs(t *testing.T) {
	t.Parallel()

	dirs, all := prDirs([]string{"internal/web/b.go", "internal/web/a_test.go", "docs/merge-rules.md", "testdata/x", "cmd/m/main.go"}, false, nil, nil)
	if !slices.Equal(dirs, []string{"cmd/m", "internal/web"}) || !all {
		t.Fatalf("got %v %v: top-level testdata counts for every folder", dirs, all)
	}
	if _, all := prDirs([]string{"a/b.go"}, true, nil, nil); !all {
		t.Error("a list cut short must count for every folder")
	}
	if _, all := prDirs([]string{"a/b.go"}, false, []string{"vendor/lib"}, nil); !all {
		t.Error("a submodule pointer must count for every folder")
	}
	if dirs, all := prDirs([]string{"docs/a.md", "web/logo.PNG"}, false, nil, nil); len(dirs) != 0 || all {
		t.Errorf("docs only: got %v %v", dirs, all)
	}
}

// #3757: when main moved under an allowed pull request in its folder, the
// check and can_merge wait, name the commits and say to update the
// branch, and Mergepace doesn't merge it.
func TestFreshBaseHoldsMovedBase(t *testing.T) {
	t.Parallel()

	app, h := freshSite(t, "web/other.ts", "docs/notes.md") // #42 changes web/app.ts
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged on a stale base: %v", got)
	}
	if got := lastPosted(h); !strings.Contains(got, "in_progress  Waiting: tests must run with the latest main") {
		t.Fatalf("check: %q", got)
	}
	ans, held := canMergeNow(t, app)
	if ans.Allowed || ans.MergeWith != "" || !held ||
		!strings.HasPrefix(ans.Why, "Main moved since this pull request's tests ran: commits aaaaaaaaaaaa and bbbbbbbbbbbb change the same folder web, so its tests haven't run with them.") ||
		!strings.Contains(ans.Why, holdEndsOwn) || !strings.HasPrefix(ans.Needs, "Update this branch with main") {
		t.Fatalf("can_merge: %+v (held %v)", ans, held)
	}
	// Waiting for a push, not read again every minute.
	if q := app.queue(); func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		_, ok := q.brakeLocked().heldPRs("acme/app")[42]
		return ok
	}() {
		t.Error("a moved base was noted for a recheck: only a push changes it")
	}
}

// merge.fresh_base: false (#3764): held while it is on (the default); once
// the repository turns the wait off it merges on a moved base, and the hold
// saved before ends.
func TestFreshBaseTurnedOff(t *testing.T) {
	t.Parallel()

	app, h := freshSite(t, "web/other.ts")
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("on (the default): merged on a stale base: %v", got)
	}
	if _, held := app.freshHeldOf("acme/app", 42, "abc123"); !held {
		t.Fatal("on: not held")
	}
	p := mergerule.Default()
	p.FreshBase = mergerule.FreshBaseOff()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &p }); err != nil {
		t.Fatal(err)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("off: merges %v, want abc123 merged", got)
	}
	if _, held := app.freshHeldOf("acme/app", 42, "abc123"); held {
		t.Error("off: the hold saved before is still there")
	}
}

// Off, the dispatcher doesn't read the base branch for a head it has no
// answer for, nor count main as moved under it.
func TestFreshBaseOffDispatcherReadsNothing(t *testing.T) {
	t.Parallel()

	app, h := freshSite(t, "web/other.ts")
	p := mergerule.Default()
	p.FreshBase = mergerule.FreshBaseOff()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &p }); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.compare = "500" // a read would fail: off must not read
	h.mu.Unlock()
	if app.freshMovedAgain(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", Allowed: true, base: "main", dirs: []string{"web"}}) {
		t.Error("off: the dispatcher counts main as moved under it")
	}
	if !app.freshKnown("acme/app", 42, "abc123") {
		t.Error("off: no answer noted, so the dispatcher would ask again")
	}
}

// Settings that can't be read keep the wait on (fail closed), even when
// what was read says off; a settings row only replaced meanwhile doesn't.
func TestFreshBaseInForce(t *testing.T) {
	t.Parallel()
	off := mergerule.Default()
	off.FreshBase = mergerule.FreshBaseOff()
	for _, c := range []struct {
		name string
		p    mergerule.Policy
		err  error
		want bool
	}{
		{"unset", mergerule.Default(), nil, true},
		{"off", off, nil, false},
		{"unreadable", off, settings.ErrRepoIDUnknown, true},
		{"other error", off, errors.New("down"), true},
		{"replaced", off, settings.ErrReplaced, false},
	} {
		if got := freshBaseInForce(c.p, c.err); got != c.want {
			t.Errorf("%s: on %v, want %v", c.name, got, c.want)
		}
	}
}

// Turned on again by the repository over a server that turned it off: the
// repository's own value wins, and it waits.
func TestFreshBaseOnOverServerOff(t *testing.T) {
	t.Parallel()

	app, h := freshSite(t, "web/other.ts")
	app.Settings.Base.Merge.FreshBase = mergerule.FreshBaseOff()
	on := true
	p := mergerule.Default()
	p.FreshBase = &on
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &p }); err != nil {
		t.Fatal(err)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("on at the repository: merged on a stale base: %v", got)
	}
}

// Main moved, but not in its folders: it merges at once.
func TestFreshBaseMergesWithoutOverlap(t *testing.T) {
	t.Parallel()

	app, h := freshSite(t, "api/server.go", "docs/plain/a.md", "docs/notes.md")
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("merges %v, want abc123 merged", got)
	}
}

// What changed on main can't be read: nothing merges (fail closed), and
// it is looked at again soon.
func TestFreshBaseUnreadHolds(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	h.mu.Lock()
	h.compare = "500"
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged without knowing what changed on main: %v", got)
	}
	if got := lastPosted(h); !strings.Contains(got, "Can't tell: what changed on main") {
		t.Fatalf("check: %q", got)
	}
	ans, held := canMergeNow(t, app)
	if ans.Allowed || !held || !strings.HasPrefix(ans.Needs, "Nothing to do: Mergepace reads it again within a minute.") {
		t.Fatalf("can_merge: %+v (held %v)", ans, held)
	}
	q := app.queue()
	q.mu.Lock()
	_, noted := q.brakeLocked().heldPRs("acme/app")[42]
	q.mu.Unlock()
	if !noted {
		t.Error("not noted for a look again soon")
	}
	h.mu.Lock()
	h.compare = ""
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("readable again: merges %v", got)
	}
}

// The fix for main isn't held by the rule, as by the rest of the brake.
func TestFreshBaseLetsFixForMainThrough(t *testing.T) {
	t.Parallel()

	app, _ := freshSite(t, "web/other.ts")
	ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", base: "main", baseSHA: "base123", dirs: []string{"web"}, fixMain: true}
	ans.Allowed = true
	if app.freshHold(&ans, false) || !ans.Allowed {
		t.Fatalf("held the fix for main: %+v", ans)
	}
}

// #3757's "Done when": two green pull requests in one folder, both on a
// fresh base, never merge inside one CI cycle. The first is let through;
// the second waits while the first hasn't merged (fake clock), and once
// it has, main moved under the second, so it waits for CI on the merged
// result. One in another folder goes at once.
func TestFreshBaseOnePerFolderPerCICycle(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	var mu sync.Mutex
	now := time.Date(2026, 11, 22, 7, 4, 0, 0, time.UTC)
	app.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	answer := func(pr int, dirs ...string) *mergeAnswer {
		a := &mergeAnswer{Repo: "acme/app", PR: pr, Head: "abc123", base: "main", baseSHA: "base123", dirs: dirs}
		a.Allowed = true
		return a
	}

	if a := answer(41, "internal/web"); app.freshHold(a, false) || !a.Allowed {
		t.Fatalf("first: %+v", a)
	}
	b := answer(43, "internal/web", "docs")
	if !app.freshHold(b, false) || b.Allowed || b.brake != "Waiting: #41 merges first" ||
		!strings.HasPrefix(b.Why, "#41 changes the same folder internal/web and may merge now") ||
		!strings.HasPrefix(b.Needs, "Nothing to do yet: once #41 merges, update this branch with main") {
		t.Fatalf("second in the same folder: %+v", b)
	}
	if c := answer(44, "internal/route"); app.freshHold(c, false) {
		t.Fatalf("another folder waited: %+v", c)
	}
	if a := answer(41, "internal/web"); app.freshHold(a, false) {
		t.Fatalf("asked again, the first lost its place: %+v", a)
	}
	advance(freshPassFor - time.Second)
	if b := answer(43, "internal/web"); !app.freshHold(b, false) {
		t.Fatal("the second went inside the first's CI cycle")
	}
	// #41 merges: main moved under #43 in its folder.
	app.Events.Add(events.Event{At: app.Now(), Repo: "acme/app", Kind: events.PRMerged, PR: 41})
	h.mu.Lock()
	h.compare = `{"status":"ahead","ahead_by":1,"commits":[{"sha":"4141414141414141"}],"files":[{"filename":"internal/web/a.go"}]}`
	h.mu.Unlock()
	if b := answer(43, "internal/web"); !app.freshHold(b, false) || b.brake != "Waiting: main moved under this pull request" {
		t.Fatalf("after #41 merged: %+v", b)
	}
	// #43's branch updated with main: a fresh base, and #41 is merged.
	h.mu.Lock()
	h.compare = ""
	h.mu.Unlock()
	if b := answer(43, "internal/web"); app.freshHold(b, false) {
		t.Fatalf("on a fresh base: %+v", b)
	}

	// A pull request let through that never merges holds the others for
	// one CI cycle only.
	if d := answer(45, "internal/store"); app.freshHold(d, false) {
		t.Fatal("first in internal/store waited")
	}
	if e := answer(46, "internal/store"); !app.freshHold(e, false) {
		t.Fatal("second in internal/store went at once")
	}
	advance(freshPassFor)
	if e := answer(46, "internal/store"); app.freshHold(e, false) {
		t.Fatal("still held after a CI cycle by a pull request that didn't merge")
	}
}

func TestFreshWords(t *testing.T) {
	t.Parallel()

	if got := commitsText([]string{"a"}, 1); got != "commit a" {
		t.Errorf("one: %q", got)
	}
	if got := commitsText([]string{"a", "b", "c"}, 3); got != "commits a, b and c" {
		t.Errorf("three: %q", got)
	}
	if got := commitsText([]string{"1", "2", "3", "4", "5", "6"}, 120); got != "commits 1, 2, 3, 4, 5 and 115 more" {
		t.Errorf("many: %q", got)
	}
	if got := foldersText([]string{"a", "b"}, false); got != "folders a and b" {
		t.Errorf("folders: %q", got)
	}
	_, why, _ := freshWords(freshVerdict{wait: true, commits: []string{"c1"}, ahead: 1, all: true}, "main", nil)
	if !strings.Contains(why, "commit c1 may change any folder") {
		t.Errorf("all: %q", why)
	}
}

// #4055: a Markdown file next to code is a change to its folder (a package
// may embed it, as docs/guide does); in a folder with only docs it isn't.
func TestFreshBaseDocsNextToCode(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		file string
		hold bool
	}{
		"embedded doc":           {"docs/guide/x.md", true},
		"doc deeper than code":   {"docs/guide/deep/y.md", true},
		"doc beside the PR code": {"web/README.md", true},
		"plain docs folder":      {"docs/plain/a.md", false},
		"image in docs folder":   {"docs/plain/shot.png", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h := freshSite(t, c.file) // #42 changes web/app.ts
			// the pull request changes the folder that main's doc is in
			h.mu.Lock()
			h.files = `[{"filename":"` + path.Dir(c.file) + `/code.go"}]`
			h.mu.Unlock()
			app.runCheck(context.Background(), "acme/app", 42, 0)
			if got := len(merges(h)) == 0; got != c.hold {
				t.Fatalf("held %v, want %v (merges %v)", got, c.hold, merges(h))
			}
		})
	}
}

// The file list can't be read: every doc counts (fail closed).
func TestFreshBaseDocsUnreadableTreeHolds(t *testing.T) {
	t.Parallel()

	app, h := freshSite(t, "docs/plain/a.md")
	app.pickerHost = &pickerFake{fail: true}
	h.mu.Lock()
	h.files = `[{"filename":"docs/plain/b.go"}]`
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged without the file list: %v", got)
	}
}

func TestDocsFacts(t *testing.T) {
	t.Parallel()

	d := docsFactsOf([]string{"a/x.go", "a/b/y.md", "docs/z.md", "top.go"}, true)
	for file, want := range map[string]bool{"a/b/y.md": true, "a/q.png": true, "docs/z.md": false, "README.md": false} {
		if got := d.counts(file); got != want {
			t.Errorf("counts(%s) = %v, want %v", file, got, want)
		}
	}
	if !docsFactsOf(nil, false).counts("docs/z.md") {
		t.Error("a cut-short list must count every doc")
	}
}

// #3807: CI may have run on the branch alone (on push), so what changed on
// main is read from the head's merge base (compare head...main), never
// from the pull request's base commit, which such tests never saw. A head
// that lacks main's commits in its folders waits; one that has them all
// ("behind": main is in the branch) merges.
func TestFreshBaseFromHeadMergeBase(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	h.mu.Lock()
	h.compare = `{"status":"diverged","ahead_by":1,"commits":[{"sha":"cccccccccccccccc1"}],"files":[{"filename":"web/other.ts"}]}`
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	h.mu.Lock()
	path := h.comparePath
	h.mu.Unlock()
	if path != "/repos/acme/app/compare/abc123...main" {
		t.Fatalf("compare read %q, want from the head (abc123...main)", path)
	}
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged though the branch lacks main's commit in its folder: %v", got)
	}
	if got := lastPosted(h); !strings.Contains(got, "Waiting: tests must run with the latest main") {
		t.Fatalf("check: %q", got)
	}
	// The branch updated with main: main is in it.
	h.mu.Lock()
	h.compare = `{"status":"behind","ahead_by":0,"commits":[],"files":[]}`
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("merges %v, want abc123 merged", got)
	}
}

// A compare answer that can't be told apart counts as any folder changed
// (fail closed).
func TestFreshBaseUnknownStatusHolds(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	h.mu.Lock()
	h.compare = `{"status":"weird","ahead_by":0,"commits":[],"files":[]}`
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged on an answer it can't tell: %v", got)
	}
}

// #3807: the saved passes can't be read: nothing merges (fail closed), the
// answer says why, and it is looked at again soon.
func TestFreshPassUnreadHolds(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true) // main hasn't moved
	app.FreshPasses = failingFresh{}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged without reading the passes: %v", got)
	}
	if got := lastPosted(h); !strings.Contains(got, "Can't tell: which one merges first") {
		t.Fatalf("check: %q", got)
	}
	ans, held := canMergeNow(t, app)
	if ans.Allowed || !held || !strings.HasPrefix(ans.Why, "Mergepace couldn't read which pull requests changing the same folders it let through lately") ||
		!strings.HasPrefix(ans.Needs, "Nothing to do: Mergepace reads it again within a minute.") {
		t.Fatalf("can_merge: %+v (held %v)", ans, held)
	}
	q := app.queue()
	q.mu.Lock()
	_, noted := q.brakeLocked().heldPRs("acme/app")[42]
	q.mu.Unlock()
	if !noted {
		t.Error("not noted for a look again soon")
	}
	// A saved hold that can't be read isn't known: the dispatcher works it
	// out again.
	if app.freshKnown("acme/other", 1, "h1") {
		t.Error("known without a read")
	}
}

// #4511: a repository with too many passes to save one more: the pull
// request waits (fail closed) with words saying why, and is looked at
// again soon.
func TestFreshPassFullHolds(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true) // main hasn't moved
	app.FreshPasses = failingFresh{take: store.ErrFreshFull}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged without a saved pass: %v", got)
	}
	ans, held := canMergeNow(t, app)
	if ans.Allowed || !held || !strings.HasPrefix(ans.Why, "Mergepace let through 200 pull requests in this repository in the last 10 minutes and keeps track of no more") ||
		!strings.HasPrefix(ans.Needs, "Nothing to do: Mergepace looks again within a minute.") {
		t.Fatalf("can_merge: %+v (held %v)", ans, held)
	}
	q := app.queue()
	q.mu.Lock()
	_, noted := q.brakeLocked().heldPRs("acme/app")[42]
	q.mu.Unlock()
	if !noted {
		t.Error("not noted for a look again soon")
	}
}

// #3807's "Done when": two server copies on one database never both let
// through two pull requests in one folder within freshPassFor, and a copy
// started later (a restart) keeps the pass. A hold one copy made is known
// to the others, with its words and since, without reading main again.
func TestFreshPassesSharedAcrossCopies(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	clock := &testClock{at: time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)}
	copyOn := func() (*Server, *prHost) {
		app, h := approvedSite(t, true)
		app.Now = clock.Now
		app.FreshPasses = db
		return app, h
	}
	answer := func(pr int, dirs ...string) *mergeAnswer {
		a := &mergeAnswer{Repo: "acme/app", PR: pr, Head: "abc123", base: "main", baseSHA: "base123", dirs: dirs}
		a.Allowed = true
		return a
	}
	a, _ := copyOn()
	b, _ := copyOn()
	if x := answer(41, "internal/web"); a.freshHold(x, false) {
		t.Fatalf("first on copy a: %+v", x)
	}
	y := answer(43, "internal/web")
	if !b.freshHold(y, false) || y.brake != "Waiting: #41 merges first" {
		t.Fatalf("second on copy b went through: %+v", y)
	}
	if x := answer(44, "internal/route"); b.freshHold(x, false) {
		t.Fatalf("another folder waited: %+v", x)
	}

	clock.Add(time.Minute)
	c, hc := copyOn() // started later: a restart
	if y := answer(43, "internal/web"); !c.freshHold(y, false) || y.brake != "Waiting: #41 merges first" {
		t.Fatalf("after a restart: %+v", y)
	}
	// The hold copy b made is known to copy c, as saved: no read again.
	r, held := c.freshHeldOf("acme/app", 43, "abc123")
	if !held || r.title != "Waiting: #41 merges first" || !r.since.Equal(clock.Now().Add(-time.Minute)) {
		t.Fatalf("hold on copy c: %+v %v", r, held)
	}
	// It waits for #41, which no event may end: the dispatcher on copy c
	// looks at it again soon too, as copy b does; Stuck reading it doesn't
	// (#4511), and leaves it for the dispatcher to note.
	c2, _ := copyOn()
	notedOn := func(app *Server) bool {
		q := app.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		_, noted := q.brakeLocked().heldPRs("acme/app")[43]
		return noted
	}
	if r, held := c2.freshHeldSeen("acme/app", 43, "abc123"); !held || r.title != "Waiting: #41 merges first" {
		t.Fatalf("hold not read for Stuck on a new copy: %+v %v", r, held)
	}
	if notedOn(c2) {
		t.Error("a Stuck read noted a look again")
	}
	if _, held := c2.freshHeldOf("acme/app", 43, "abc123"); !held {
		t.Fatal("hold not read on a new copy")
	}
	if !notedOn(c2) {
		t.Error("a saved wait for another pull request isn't looked at again")
	}
	if !c.freshKnown("acme/app", 44, "abc123") {
		t.Error("a head copy b let through isn't known on copy c")
	}
	if _, held := c.freshHeldOf("acme/app", 44, "abc123"); held {
		t.Error("a head let through reads as held")
	}
	if c.freshKnown("acme/app", 44, "other") {
		t.Error("another head is known")
	}
	hc.mu.Lock()
	reads := hc.compareReads
	hc.mu.Unlock()
	if reads != 1 { // copy c's freshHold above, none for what it was told
		t.Fatalf("copy c read main %d times, want 1", reads)
	}

	// #41 merges, as copy b hears: #43 goes on there.
	b.Events.Add(events.Event{At: clock.Now(), Repo: "acme/app", Kind: events.PRMerged, PR: 41})
	if y := answer(43, "internal/web"); b.freshHold(y, false) {
		t.Fatalf("after #41 merged: %+v", y)
	}
	// After freshPassFor no pass holds another.
	clock.Add(freshPassFor)
	if x := answer(45, "internal/web"); a.freshHold(x, false) {
		t.Fatalf("held after freshPassFor: %+v", x)
	}
}
