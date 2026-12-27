package web

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

func keepFacts(app *Server, pr int, head string, f mergerule.Facts, at time.Time) {
	f.Number, f.Head = pr, head
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: pr, Head: head, Checked: at, facts: f, hasFacts: true})
}

// A pull request with more changed files than are kept is never decided
// from a shorter list: rules on files would decide otherwise than the merge
// check.
func TestKeptFactsCapFiles(t *testing.T) {
	t.Parallel()

	files := make([]string, keptFactsFiles+500)
	for i := range files {
		files[i] = "src/f" + strconv.Itoa(i) + ".go"
	}
	full := mergerule.Facts{Number: 42, Head: "abc123", Files: files, Lines: 10, CI: mergerule.Passing}
	kept, cut := keptFacts(full)
	if !cut || kept.Files != nil {
		t.Errorf("kept %d files, cut %v", len(kept.Files), cut)
	}
	if _, cut := keptFacts(mergerule.Facts{Files: []string{"a"}}); cut {
		t.Error("a short list is cut")
	}

	for name, cond := range map[string]mergerule.Cond{
		"at most 600 files": {MaxFiles: 600},
		"touches docs":      {Touches: []string{"docs/**"}},
	} {
		t.Run(name, func(t *testing.T) {
			src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
			app, _, now, _, page, _ := rulesSite(t, src)
			policy := mergerule.Policy{Rules: []mergerule.Rule{{Name: "Wide", When: cond, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}}},
				Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}
			if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &policy }); err != nil {
				t.Fatal(err)
			}
			if d := policy.Decide(full); d.Allowed {
				t.Fatalf("the merge check allows it: %+v", d)
			}
			ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", Checked: now.Now(), hasFacts: true, sortedBy: approvalsKey(policy)}
			ans.facts, ans.cut = keptFacts(full)
			app.keepAnswer(ans)
			if r := prRow(t, page("/r/acme/app/rules"), 42); strings.Contains(strings.ToLower(r), "merges now") || !strings.Contains(r, "Can't check right now") {
				t.Errorf("decided from a cut file list: %s", r)
			}
		})
	}
}

// A full map of the page's reads drops the oldest finished ones only,
// successful ones first: reads under way (others wait on them), failed
// reads and newer reads are kept.
func TestEvictRulesFacts(t *testing.T) {
	t.Parallel()

	app := &Server{}
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	app.rulesFacts = rulesFactsIndex{}
	finished := func(at time.Time, ok bool) *rulesFactsEntry {
		e := &rulesFactsEntry{done: make(chan struct{}), at: at, ok: ok}
		close(e.done)
		return e
	}
	for i := range rulesFactsMax {
		var e *rulesFactsEntry
		switch {
		case i == 0: // the oldest, but under way
			e = &rulesFactsEntry{done: make(chan struct{}), at: now.Add(-time.Hour)}
		case i == 1: // too old to stop a read
			e = finished(now.Add(-rulesFactsFresh), true)
		default: // older the lower i; every third worked, the rest failed
			e = finished(now.Add(-time.Duration(rulesFactsMax-i)*time.Millisecond), i%3 == 0)
		}
		app.rulesFacts.put("acme/app", i, e)
	}
	app.evictRulesFacts(now)
	if n := app.rulesFacts.n.Load(); n != rulesFactsMax*9/10 {
		t.Errorf("%d kept, want %d", n, rulesFactsMax*9/10)
	}
	has := func(i int) bool { ok := app.rulesFacts.get("acme/app", i) != nil; return ok }
	if !has(0) {
		t.Error("a read under way was dropped")
	}
	if has(1) || has(3) {
		t.Error("an old read was kept")
	}
	// Successful reads go first: a failed read's marker keeps stopping
	// another read of that head.
	if !has(2) || !has(4) {
		t.Error("a failed read was dropped before successful ones")
	}
	for i := rulesFactsMax - 100; i < rulesFactsMax; i++ {
		if !has(i) {
			t.Fatalf("a newer read (%d) was dropped", i)
		}
	}
}

// Picking a preset keeps the accounts typed as trusted reviewer agents:
// they aren't part of a preset.
func TestPresetKeepsTrustedReviewers(t *testing.T) {
	t.Parallel()

	_, _, _, _, _, send := rulesSite(t, &pullSource{})
	body := send(url.Values{"action": {"preset:low_risk"}, "n": {"0"}, "default_then": {mergerule.People}, "default_people": {"1"}, "reviewers": {"coderabbitai[bot] review-bot"}})
	if !strings.Contains(body, `name="reviewer" value="coderabbitai[bot]" checked`) || !strings.Contains(body, `name="reviewer" value="review-bot" checked`) {
		i := strings.Index(body, `name="reviewers"`)
		t.Errorf("trusted reviewer accounts dropped by the preset: %s", body[i:min(len(body), i+120)])
	}
}

// shortRulesWait makes a view wait for reads at most d in this test.
func shortRulesWait(t *testing.T, d time.Duration) {
	t.Helper()
	was := rulesPageWait
	rulesPageWait = d
	t.Cleanup(func() { rulesPageWait = was })
}

// underWay is pull request pr's read entry, and whether it is under way.
func underWay(app *Server, pr int) (e *rulesFactsEntry, busy bool) {
	app.mu.Lock()
	e = app.rulesFacts.get("acme/app", pr)
	app.mu.Unlock()
	if e == nil {
		return nil, false
	}
	select {
	case <-e.done:
		return e, false
	default:
		return e, true
	}
}

// A head whose CI or reviews changed marks the reads under way that may be
// of it, not those of other pull requests when it is known as another's
// head (#1086).
func TestDropHeadRulesFactsKnownHead(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	now := time.Now()
	running := &rulesFactsEntry{done: make(chan struct{}), at: now, listed: "old"}
	read := &rulesFactsEntry{done: make(chan struct{}), at: now, listed: "h7", ok: true}
	read.facts.Head = "h7"
	close(read.done)
	app.mu.Lock()
	app.rulesFacts = rulesFactsIndex{}
	app.rulesFacts.put("acme/app", 42, running)
	app.rulesFacts.put("acme/app", 7, read)
	app.mu.Unlock()
	// h7 is #7's head: #7's read goes, #42's isn't marked.
	app.dropHeadRulesFacts("acme/app", "h7")
	app.mu.Lock()
	kept7 := app.rulesFacts.get("acme/app", 7) != nil
	marks := slices.Clone(running.changed)
	app.mu.Unlock()
	if kept7 || len(marks) != 0 {
		t.Fatalf("known head: #7 kept %v, #42 marked %v", kept7, marks)
	}
	// A head nobody knows may be #42's new one: marked.
	app.dropHeadRulesFacts("acme/app", "new")
	app.mu.Lock()
	marks = slices.Clone(running.changed)
	kept42 := app.rulesFacts.get("acme/app", 42) != nil
	app.mu.Unlock()
	if !kept42 || !slices.Equal(marks, []string{"new"}) {
		t.Fatalf("unknown head: #42 kept %v, marked %v", kept42, marks)
	}
}

// Two pull requests can share a head (#1099): a read under way is still
// marked for a head known as another pull request's when its own listed
// head isn't known, or the merge check last found it at that head too.
func TestDropHeadRulesFactsSharedHead(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	now := time.Now()
	read := &rulesFactsEntry{done: make(chan struct{}), at: now, listed: "h7", ok: true}
	read.facts.Head = "h7"
	close(read.done)
	unlisted := &rulesFactsEntry{done: make(chan struct{}), at: now}
	sameCommit := &rulesFactsEntry{done: make(chan struct{}), at: now, listed: "old"}
	other := &rulesFactsEntry{done: make(chan struct{}), at: now, listed: "old"}
	decided := &mergeEntry{at: now, ans: mergeAnswer{Head: "h7"}, done: make(chan struct{})}
	close(decided.done)
	app.mu.Lock()
	app.rulesFacts = rulesFactsIndex{}
	for pr, e := range map[int]*rulesFactsEntry{7: read, 8: unlisted, 9: sameCommit, 10: other} {
		app.rulesFacts.put("acme/app", pr, e)
	}
	app.merges = map[string]*mergeEntry{rulesFactsKey("acme/app", 9): decided}
	app.mu.Unlock()
	app.dropHeadRulesFacts("acme/app", "h7")
	app.mu.Lock()
	defer app.mu.Unlock()
	if ok := app.rulesFacts.get("acme/app", 7) != nil; ok {
		t.Error("#7's read of h7 kept")
	}
	if !slices.Contains(unlisted.changed, "h7") {
		t.Errorf("a read with no listed head not marked: %v", unlisted.changed)
	}
	if !slices.Contains(sameCommit.changed, "h7") {
		t.Errorf("a read the merge check found at h7 not marked: %v", sameCommit.changed)
	}
	if len(other.changed) != 0 {
		t.Errorf("another pull request's read marked: %v", other.changed)
	}
}

// A CI or review change on one head drops reads under way only when they
// were listed at it; others are dropped when they end, if they found it.
func TestDropHeadRulesFactsUnderWay(t *testing.T) {
	t.Parallel()

	app := &Server{}
	listed := &rulesFactsEntry{done: make(chan struct{}), listed: "new"}
	other := &rulesFactsEntry{done: make(chan struct{}), listed: "old"}
	app.rulesFacts.put("acme/app", 1, listed)
	app.rulesFacts.put("acme/app", 2, other)
	app.dropHeadRulesFacts("acme/app", "new")
	if ok := app.rulesFacts.get("acme/app", 1) != nil; ok {
		t.Error("a read under way of the changed head kept")
	}
	// "new" is #1's listed head, so #2's read isn't marked for it (#1086);
	// a head nobody knows marks it.
	if ok := app.rulesFacts.get("acme/app", 2) != nil; !ok || len(other.changed) != 0 {
		t.Errorf("a read under way of another pull request dropped, or marked for its head: %v", other.changed)
	}
	app.dropHeadRulesFacts("acme/app", "unknown")
	if ok := app.rulesFacts.get("acme/app", 2) != nil; !ok || !slices.Contains(other.changed, "unknown") {
		t.Errorf("a read under way of another head dropped, or not marked: %v", other.changed)
	}
	// Too many marks: dropped at once.
	for i := range maxChangedHeads {
		app.dropHeadRulesFacts("acme/app", "x"+strconv.Itoa(i))
	}
	if ok := app.rulesFacts.get("acme/app", 2) != nil; ok {
		t.Error("a read with too many marks kept")
	}
}

// Item 17 (#1075): a read under way that was marked (its CI or reviews
// changed at another head) is dropped when it ends only if it found a
// marked head, and never drops an entry that replaced it meanwhile.
func TestRulesFactsMarkedReadEnds(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		changed string // the head whose CI or reviews change during the read
		replace bool   // a newer entry takes the read's place meanwhile
		kept    bool   // the read's own entry stays once it ends
	}{
		{name: "found the marked head", changed: "abc123"},
		{name: "found a head nobody marked", changed: "def456", kept: true},
		{name: "replaced meanwhile", changed: "abc123", replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
			app, h, _, _, _, _ := rulesSite(t, src)
			started, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			h.mu.Lock()
			h.onRead = func() { // the fake GitHub reads pull request 42
				once.Do(func() { close(started); <-release })
			}
			h.mu.Unlock()
			done := make(chan heldFact)
			go func() {
				f, _ := app.readRulesFacts(context.Background(), "acme/app", 42, "old")
				done <- f
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("the read didn't start")
			}
			app.mu.Lock()
			e := app.rulesFacts.get("acme/app", 42)
			app.mu.Unlock()
			if e == nil {
				t.Fatal("no read under way")
			}
			app.dropHeadRulesFacts("acme/app", tc.changed)
			app.mu.Lock()
			if app.rulesFacts.get("acme/app", 42) != e || !slices.Contains(e.changed, tc.changed) {
				t.Errorf("the read under way wasn't kept and marked: %v", e.changed)
			}
			newer := &rulesFactsEntry{done: make(chan struct{}), listed: "abc123"}
			close(newer.done)
			if tc.replace {
				app.rulesFacts.put("acme/app", 42, newer)
			}
			app.mu.Unlock()
			close(release)
			var f heldFact
			select {
			case f = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the read didn't end")
			}
			if f.facts.Head != "abc123" {
				t.Fatalf("the read found %q, want abc123", f.facts.Head)
			}
			app.mu.Lock()
			defer app.mu.Unlock()
			got := app.rulesFacts.get("acme/app", 42)
			switch {
			case tc.replace && got != newer:
				t.Error("the newer entry was dropped or changed when the old read ended")
			case !tc.replace && tc.kept && got != e:
				t.Error("a read that found a head nobody marked was dropped")
			case !tc.replace && !tc.kept && got != nil:
				t.Error("a read that found the marked head was kept")
			}
		})
	}
}

// The Rules page's reads are kept by repository: a change in one looks
// only at that repository's reads, in any case, and the count across all
// of them (rulesFactsMax) stays right.
func TestRulesFactsByRepository(t *testing.T) {
	t.Parallel()

	app := &Server{}
	ours := &rulesFactsEntry{done: make(chan struct{}), listed: "abc"}
	close(ours.done)
	theirs := &rulesFactsEntry{done: make(chan struct{}), listed: "abc"}
	close(theirs.done)
	running := &rulesFactsEntry{done: make(chan struct{}), listed: "old"}
	app.rulesFacts.put("Acme/App", 1, ours)
	app.rulesFacts.put("acme/app", 2, running)
	app.rulesFacts.put("other/repo", 1, theirs)
	app.rulesFacts.put("other/repo", 1, theirs) // again: still one
	if app.rulesFacts.n.Load() != 3 || len(app.rulesFacts.byRepo) != 2 {
		t.Fatalf("%d reads in %d repositories, want 3 in 2", app.rulesFacts.n.Load(), len(app.rulesFacts.byRepo))
	}
	if app.rulesFacts.get("ACME/app", 1) != ours {
		t.Error("a read isn't found under another case of its repository")
	}

	app.dropHeadRulesFacts("acme/APP", "abc")
	if app.rulesFacts.get("acme/app", 1) != nil {
		t.Error("this repository's read at the changed head was kept")
	}
	if app.rulesFacts.get("other/repo", 1) != theirs {
		t.Error("another repository's read at the same head was dropped")
	}
	if app.rulesFacts.get("acme/app", 2) != running || len(running.changed) != 0 {
		t.Errorf("a read under way of another pull request whose own head is known: kept %v, marked %v",
			app.rulesFacts.get("acme/app", 2) == running, running.changed)
	}
	if app.rulesFacts.n.Load() != 2 {
		t.Errorf("%d reads counted, want 2", app.rulesFacts.n.Load())
	}

	app.dropRulesFacts("acme/app", 2)
	app.dropRulesFacts("acme/app", 2) // again: nothing to drop
	if app.rulesFacts.n.Load() != 1 || app.rulesFacts.byRepo["acme/app"] != nil {
		t.Errorf("after dropping its last read: %d counted, repository kept %v", app.rulesFacts.n.Load(), app.rulesFacts.byRepo["acme/app"] != nil)
	}
	app.forgetRulesFacts("Other/Repo")
	if app.rulesFacts.n.Load() != 0 || len(app.rulesFacts.byRepo) != 0 {
		t.Errorf("after a save: %d counted in %d repositories, want none", app.rulesFacts.n.Load(), len(app.rulesFacts.byRepo))
	}
}

// #1117: the Rules page's reads have a lock per repository, not the
// server's: a change in one repository neither waits for s.mu nor for
// another repository's reads.
func TestRulesFactsLockPerRepository(t *testing.T) {
	t.Parallel()

	app := &Server{}
	done := &rulesFactsEntry{done: make(chan struct{}), listed: "abc"}
	close(done.done)
	app.rulesFacts.put("acme/app", 1, done)
	app.rulesFacts.put("other/repo", 1, &rulesFactsEntry{done: make(chan struct{}), listed: "abc"})

	app.mu.Lock() // held elsewhere, e.g. by a merge decision
	other := app.rulesFacts.lock("other/repo", false)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		app.dropHeadRulesFacts("acme/app", "abc")
		app.dropRulesFacts("acme/app", 2)
		app.forgetRulesFacts("acme/app")
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("a change in acme/app waited for s.mu or for other/repo's lock")
	}
	other.unlock()
	app.mu.Unlock()
	if app.rulesFacts.get("acme/app", 1) != nil || app.rulesFacts.get("other/repo", 1) == nil {
		t.Fatal("the wrong reads were dropped")
	}
	if n := app.rulesFacts.n.Load(); n != 1 {
		t.Fatalf("%d reads counted, want 1", n)
	}
}

// The list decides as the merge decision does (#210): a stricter set above
// the rules shown decides when it holds what they allow, and says whose it
// is; when every set allows it, or tests have yet to pass and every set
// allows it once they do, the rules shown say it.
func TestExpectChainDecidesWithFloors(t *testing.T) {
	t.Parallel()

	merges := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	never := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.Never}}
	none := func(by []string) []string { return by }
	f := mergerule.Facts{CI: mergerule.Passing, Head: "abc"}

	if e, ok := expectChain(merges, f, nil); !ok || !e.Allowed {
		t.Fatalf("no floors: %+v %v", e, ok)
	}
	e, ok := expectChain(merges, f, []rulesFloor{{name: "group Mobile app", policy: never, trusted: none}})
	if !ok || e.Allowed || !strings.HasSuffix(e.Decided, ", from group Mobile app") {
		t.Fatalf("a floor that never merges: %+v %v", e, ok)
	}
	e, ok = expectChain(merges, f, []rulesFloor{{name: "group Mobile app", policy: merges, trusted: none}})
	if !ok || !e.Allowed || strings.Contains(e.Decided, "from") {
		t.Fatalf("a floor that allows it too: %+v %v", e, ok)
	}
	// Tests pending, a floor that holds only failing tests: the rules
	// shown say it merges once tests pass.
	tests := oneRule("Tests not passing", mergerule.Cond{CI: mergerule.NotPassing}, mergerule.Never, mergerule.Outcome{Kind: mergerule.AgentMerges})
	pending := f
	pending.CI = mergerule.NotPassing
	if e, ok := expectChain(merges, pending, []rulesFloor{{name: "this server's minimum", policy: tests, trusted: none}}); !ok || e.Text != merges.Expect(pending).Text {
		t.Fatalf("tests pending: %+v %v, want %q", e, ok, merges.Expect(pending).Text)
	}
}
