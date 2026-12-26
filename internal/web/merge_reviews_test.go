package web

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
)

func TestMergeRulesReviewerCount(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	v := rulesForm(url.Values{"name": {"Sensitive"}, "touches": {"auth/**"}, "then": {"reviewer_agent"}, "reviewers": {"2"}, "people": {"1"}})
	v.Set("default_then", "reviewer_agent")
	v.Set("default_reviewers", "3")
	v.Set("action", "save")
	if resp, body := sendMergeConfirmed(t, c, srv.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d %s", resp.StatusCode, body)
	}
	st, _ := app.Settings.Get("acme/app")
	if st.Merge == nil || st.Merge.Rules[0].Then != (mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}) ||
		st.Merge.Default != (mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 3}) {
		t.Fatalf("saved: %+v", st.Merge)
	}
	// What's on now shows the saved numbers.
	code, body := get(t, c, srv.URL+"/r/acme/app/rules")
	if code != http.StatusOK || !strings.Contains(body, "2 reviewer agents") {
		t.Fatalf("page: %d\n%s", code, body)
	}
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != false || !strings.Contains(out["why"].(string), "3 reviewer agents approve (0 so far)") {
		t.Fatalf("can merge: %v", out)
	}

	// 1 is stored as the plain "Reviewer agent approves", so a preset stays itself.
	// low_risk by name: Default() is only_docs since #137, whose reviewer
	// agent is "Everything else", not line 5.
	pre, _ := mergerule.Preset("low_risk")
	v = url.Values{"n": {fmtInt(len(pre.Rules))}, "preset": {"low_risk"}, "default_then": {"people"}, "default_people": {"1"}, "action": {"save"}}
	for i, r := range pre.Rules {
		n := "r" + fmtInt(i+1) + "_"
		v.Set(n+"name", r.Name)
		v.Set(n+"touches", strings.Join(r.When.Touches, " "))
		v.Set(n+"only", strings.Join(r.When.OnlyIn, " "))
		if r.When.MaxLines > 0 {
			v.Set(n+"lines", fmtInt(r.When.MaxLines))
		}
		if r.When.MaxFiles > 0 {
			v.Set(n+"files", fmtInt(r.When.MaxFiles))
		}
		v.Set(n+"ci", r.When.CI)
		v.Set(n+"alerts", r.When.Alerts)
		v.Set(n+"then", r.Then.Kind)
		v.Set(n+"people", fmtInt(max(r.Then.People, 1)))
		v.Set(n+"reviewers", "1")
	}
	if resp, body := sendMergeConfirmed(t, c, srv.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save preset: %d %s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Merge == nil || st.Merge.Preset != "low_risk" || st.Merge.Rules[4].Then.Reviewers != 0 {
		t.Fatalf("preset round trip: %+v", st.Merge)
	}

	// Out of range or not a number: explained, not saved.
	for _, n := range []string{"0", "6", "two"} {
		v := rulesForm(url.Values{"then": {"reviewer_agent"}, "reviewers": {n}})
		v.Set("action", "save")
		resp, body := sendMerge(t, c, srv.URL, v)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "reviewer agents") {
			t.Errorf("reviewers %q: %d", n, resp.StatusCode)
		}
		if strings.Contains(body, `value="-1"`) || strings.Contains(body, `value="0"`) {
			t.Errorf("reviewers %q: the page shows a number below 1", n)
		}
	}
}

func TestMergeReviewerHint(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	_, body := get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	want := "Reviewer agents can also approve through Mergepace (<code>approve_pr</code>, or <code>mergepace approve</code>): that counts when the reviewing agent session never claimed a task in this repository."
	if !strings.Contains(body, want) {
		t.Fatalf("hint missing the new wording:\n%s", body)
	}
	if strings.Contains(body, "never worked on the pull request&#39;s task") || strings.Contains(body, "never worked on the pull request's task") {
		t.Fatal("hint still has the old wording")
	}
}

// changesAsked looks people up newest review first, and stops once a
// verdict already found is at least as new as every review left.
func TestChangesAskedStopsLookingUp(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	asks := func(login string, after time.Duration) codehost.Review {
		var r codehost.Review
		r.Verdict, r.SHA, r.Login, r.At = codehost.RequestChanges, "abc123", login, at.Add(after)
		return r
	}
	latest := map[string]codehost.Review{"a": asks("a", 0), "b": asks("b", time.Hour), "c": asks("c", 30*time.Minute)}
	people := []string{"a", "b", "c"}
	var looked []string
	writer := func(login string) (bool, bool) { looked = append(looked, login); return true, true }
	var verdict codehost.Note
	verdict.Login, verdict.Body = "lead", "Review on abc123: Request changes"
	verdict.At, verdict.Unedited = at.Add(2*time.Hour), true

	none := func() ([]codehost.Note, bool) { return nil, true }
	ok, when, _ := changesAsked(nil, people, latest, nil, "abc123", nil, writer, none)
	if !ok || !when.Equal(at.Add(time.Hour)) || strings.Join(looked, ",") != "b" {
		t.Errorf("reviews only: %v at %v, looked up %v; want b's time, only b looked up", ok, when, looked)
	}

	looked = nil
	newest := func() ([]codehost.Note, bool) { return []codehost.Note{verdict}, true }
	ok, when, _ = changesAsked(nil, people, latest, nil, "abc123", nil, writer, newest)
	if !ok || !when.Equal(verdict.At) || strings.Join(looked, ",") != "lead" {
		t.Errorf("a newer verdict comment: %v at %v, looked up %v; want the comment's time, only lead looked up", ok, when, looked)
	}

	// A trusted account's review is newer than the comment: the comment
	// doesn't take its time.
	looked = nil
	trusted := asks("coderabbitai[bot]", 3*time.Hour)
	ok, when, _ = changesAsked([]codehost.Review{trusted}, people, latest, nil, "abc123", nil, writer, newest)
	if !ok || !when.Equal(trusted.At) || strings.Join(looked, ",") != "lead" {
		t.Errorf("a newer trusted review: %v at %v, looked up %v; want %v, only lead looked up", ok, when, looked, trusted.At)
	}
}

// A writer's "Request changes" comment stands until its own author approves
// (#37): a newer "Approve" by someone else, checked or not (the lookup cap),
// doesn't lift it, and approvals are never looked up. A request whose author
// can't be checked asks nothing (best-effort), but doesn't stop the others
// from being checked. A full comment list may be missing the newest, so it
// asks nothing.
func TestCommentAsksChangesPerPerson(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	comment := func(login, body string) codehost.Note {
		var c codehost.Note
		c.Login, c.Body, c.At, c.Unedited = login, body, at, true
		return c
	}
	known := func(login string) (bool, bool) {
		if login == "rev" {
			return true, true
		}
		return false, false // past the cap
	}
	var looked []string
	counted := func(login string) (bool, bool) { looked = append(looked, login); return known(login) }
	list := []codehost.Note{comment("rev", "Review on abc123: Request changes"), comment("lead", "Review on abc123: Approve")}
	if ok, when := commentAsksChanges(list, "abc123", counted); !ok || !when.Equal(at) {
		t.Error("someone else's newer Approve lifted a writer's Request changes")
	}
	if strings.Join(looked, ",") != "rev" {
		t.Errorf("looked up %v, want rev only (an approval is never looked up)", looked)
	}
	if ok, when := commentAsksChanges(list[:1], "abc123", known); !ok || !when.Equal(at) {
		t.Error("a checked writer's Request changes should ask")
	}
	if ok, _ := commentAsksChanges(append(list, comment("rev", "Review on abc123: Approve")), "abc123", known); ok {
		t.Error("rev's own later Approve should lift rev's request")
	}
	unchecked := []codehost.Note{comment("rev", "Review on abc123: Request changes"), comment("lead", "Review on abc123: Request changes")}
	if ok, _ := commentAsksChanges(unchecked, "abc123", known); !ok {
		t.Error("a newer request that can't be checked hid rev's request")
	}
	full := make([]codehost.Note, commentsMax)
	full[len(full)-1] = list[0]
	if ok, _ := commentAsksChanges(full, "abc123", known); ok {
		t.Error("a full comment list should ask nothing")
	}
}

// Names Unicode case folding calls equal count as one reviewer, as they
// did before start IDs were ignored.
func TestReviewerTallyFoldsCase(t *testing.T) {
	t.Parallel()

	var tl reviewerTally
	tl.addSession("rev/reviewer-σ")
	tl.addSession("rev/reviewer-ς")
	tl.addSession("rev/REVIEWER-Σ-s-1111")
	if tl.count() != 1 {
		t.Fatalf("one reviewer under folded names: %d %v", tl.count(), tl.list())
	}
}

// A renamed account's connector approvals are one reviewer, keyed by its
// account ID, and its GitHub approval under its current login joins them
// (#2024). Nothing counts more than when groups were keyed by login only.
func TestReviewerTallyRenamedAccount(t *testing.T) {
	t.Parallel()

	var tl reviewerTally
	tl.addAccountOf("new", 1) // its GitHub approval, by account 1, comes first in the decision
	tl.addApproval(approvals.Approval{Agent: "old/reviewer", MakerID: 1})
	if tl.count() != 1 || !tl.has("old") {
		t.Fatalf("new's GitHub approval and old/ of account 1: %d %v", tl.count(), tl.list())
	}
	tl.addApproval(approvals.Approval{Agent: "new/reviewer-2", MakerID: 1})
	if tl.count() != 1 || !tl.has("old") || !tl.has("NEW") {
		t.Fatalf("old/ and new/ of account 1 plus new's own approval: %d %v", tl.count(), tl.list())
	}
	want := "old/reviewer, new/reviewer-2 (through Mergepace)"
	if got := tl.list(); len(got) != 1 || got[0] != want {
		t.Fatalf("list: %v", got)
	}

	// Another account is another reviewer; a token its maker made counts
	// once more, in the maker's group, under either login.
	tl.addApproval(approvals.Approval{Agent: "other/r", MakerID: 2})
	tl.addApproval(approvals.Approval{Agent: "old/k", TokenNonce: "n1", MakerID: 1})
	if tl.count() != 3 {
		t.Fatalf("with another account and a token of account 1: %d %v", tl.count(), tl.list())
	}

	// A verdict by the renamed account (another login, account 1) is
	// already counted; another account's isn't.
	if !tl.hasOf("newest", 1) || tl.hasOf("newest", 9) {
		t.Fatal("has by account ID")
	}

	// Without the GitHub approval's account ID, its login group stays apart
	// until a session under that login joins it: never more.
	var noID reviewerTally
	noID.addAccount("new")
	noID.addApproval(approvals.Approval{Agent: "old/reviewer", MakerID: 1})
	if noID.count() != 2 {
		t.Fatalf("no ID on the GitHub approval: %d %v", noID.count(), noID.list())
	}
	noID.addApproval(approvals.Approval{Agent: "new/reviewer-2", MakerID: 1})
	if noID.count() != 1 {
		t.Fatalf("joined through new/: %d %v", noID.count(), noID.list())
	}

	// Without an account ID the login groups stay as they were: never more.
	var bare reviewerTally
	bare.addSession("old/reviewer")
	bare.addSession("new/reviewer-2")
	bare.addAccount("new")
	if bare.count() != 2 {
		t.Fatalf("no account IDs: %d %v", bare.count(), bare.list())
	}

	// Two accounts that used one login (renamed, then the login taken)
	// stay one reviewer, as when only logins were known.
	var taken reviewerTally
	taken.addApproval(approvals.Approval{Agent: "old/a", MakerID: 1})
	taken.addApproval(approvals.Approval{Agent: "old/b", MakerID: 3})
	taken.addAccount("old")
	if taken.count() != 1 {
		t.Fatalf("one login, two accounts: %d %v", taken.count(), taken.list())
	}
}

// A numeric login is another account than the account with that ID
// (#2101): login 12345's GitHub approval and account 12345's sessions,
// under another login, are two people.
func TestReviewerTallyNumericLogin(t *testing.T) {
	t.Parallel()

	var tl reviewerTally
	tl.addAccountOf("12345", 7)
	tl.addApproval(approvals.Approval{Agent: "bob/reviewer", MakerID: 12345})
	if tl.count() != 2 || !tl.has("12345") || !tl.has("bob") {
		t.Fatalf("login 12345 and account 12345 (bob): %d %v", tl.count(), tl.list())
	}
	// The same person under both still counts once.
	tl.addApproval(approvals.Approval{Agent: "12345/r", MakerID: 7})
	tl.addApproval(approvals.Approval{Agent: "bob/r2", MakerID: 12345})
	if tl.count() != 2 {
		t.Fatalf("each account again: %d %v", tl.count(), tl.list())
	}

	// A numeric login that is its own account's ID is one person.
	var same reviewerTally
	same.addAccountOf("12345", 12345)
	same.addApproval(approvals.Approval{Agent: "12345/r", MakerID: 12345})
	if same.count() != 1 {
		t.Fatalf("login 12345 of account 12345: %d %v", same.count(), same.list())
	}
}

// A token approval whose maker's account ID is known, sent with a name
// without "login/", joins that account's group (#2101): with the maker's
// own sessions it is one reviewer more, never one more than that.
func TestReviewerTallyTokenMakerIDOnly(t *testing.T) {
	t.Parallel()

	var tl reviewerTally
	tl.addApproval(approvals.Approval{Agent: "x", TokenNonce: "n1", MakerID: 5})
	if tl.count() != 1 {
		t.Fatalf("one token: %d %v", tl.count(), tl.list())
	}
	if got := tl.list(); len(got) != 1 || got[0] != "x (through a person's access key)" {
		t.Fatalf("list: %v", got)
	}
	// The maker's GitHub approval under their login, once account 5 is
	// known under it, is the same person: still 1.
	tl.addApproval(approvals.Approval{Agent: "y", TokenNonce: "n1", MakerID: 5})
	tl.addApproval(approvals.Approval{Agent: "lead/x", TokenNonce: "n1", MakerID: 5})
	tl.addAccount("lead")
	if tl.count() != 1 || !tl.has("lead") {
		t.Fatalf("token n1 of account 5 (lead) and lead's approval: %d %v", tl.count(), tl.list())
	}
	if got := tl.list(); len(got) != 1 || got[0] != "x, y (through an access key made by lead)" {
		t.Fatalf("list after the maker is known: %v", got)
	}
	// Another token of another account is another reviewer.
	tl.addApproval(approvals.Approval{Agent: "z", TokenNonce: "n2", MakerID: 6})
	if tl.count() != 2 {
		t.Fatalf("a token of account 6: %d %v", tl.count(), tl.list())
	}

	// A token counts once beside its maker's session, as a token with
	// "login/" in its name does: joining the group adds no reviewer.
	var mixed reviewerTally
	mixed.addApproval(approvals.Approval{Agent: "lead/r", MakerID: 5})
	mixed.addApproval(approvals.Approval{Agent: "k", TokenNonce: "n3", MakerID: 5})
	mixed.addAccount("lead")
	if mixed.count() != 2 {
		t.Fatalf("lead's session and token: %d %v", mixed.count(), mixed.list())
	}
	var own reviewerTally
	own.addAccount("lead")
	own.addApproval(approvals.Approval{Agent: "lead/r", MakerID: 5})
	own.addApproval(approvals.Approval{Agent: "k", TokenNonce: "n3", MakerID: 5})
	if own.count() != 2 {
		t.Fatalf("same, GitHub approval first: %d %v", own.count(), own.list())
	}
}

func TestNotePhaseRecordsChangesOnly(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	review := stats.PhaseResult{Phase: stats.PhaseReviewAgent, Line: 0, LineKind: stats.LineDefault}
	head1, head2 := "aaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbb"
	app.notePhase("acme/app", 42, head1, review)
	app.notePhase("Acme/App", 42, head1, review) // the same phase twice: once
	want := []string{"review_agent aaaaaaaaaaaa 0 default"}
	if got := phaseEvents(app); !reflect.DeepEqual(got, want) {
		t.Fatalf("same phase twice: %v, want %v", got, want)
	}
	app.notePhase("acme/app", 42, head2, review) // a new head, same phase
	want = append(want, "review_agent bbbbbbbbbbbb 0 default")
	risky := review
	risky.Line, risky.LineKind = 2, stats.LineRisky
	app.notePhase("acme/app", 42, head2, risky) // the deciding line changed
	want = append(want, "review_agent bbbbbbbbbbbb 2 risky")
	app.notePhase("acme/app", 42, head2, risky)
	if got := phaseEvents(app); !reflect.DeepEqual(got, want) {
		t.Fatalf("head and line changes: %v, want %v", got, want)
	}
	// A reopen forgets it: the same phase and head is recorded again.
	app.recordEvents("pull_request", "reopened", "acme/app", "main", &webhookPR{Number: 42}, nil, nil)
	app.notePhase("acme/app", 42, head2, risky)
	want = append(want, "review_agent bbbbbbbbbbbb 2 risky")
	if got := phaseEvents(app); !reflect.DeepEqual(got, want) {
		t.Fatalf("after a reopen: %v, want %v", got, want)
	}
	// pr_phase is for the stats: not among the newest events pages show.
	for _, e := range app.Events.Recent("acme/app", 100) {
		if e.Kind == events.PRPhase {
			t.Fatalf("pr_phase in Recent: %+v", e)
		}
	}
}

// A "Review on <head>: Request changes" line that counts for ChangesAsked
// is recorded as one review event, however many decisions read it; a new
// comment asking again is another.
func TestRequestChangesLineRecordedOnce(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	const asks = `{"body":"Review on abc123: Request changes\n\nfix it","user":{"login":"rev"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}`
	reviews := func() []events.Event {
		var out []events.Event
		list, _ := app.Events.Pending()
		for _, e := range list {
			if e.Kind == events.Review {
				out = append(out, e)
			}
		}
		return out
	}
	decide := func(comments string) {
		t.Helper()
		h.mu.Lock()
		h.comments = comments
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		app.forgetPR("acme/app", 42)
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if err != nil || !f.ChangesAsked {
			t.Fatalf("ChangesAsked %v, err %v", f.ChangesAsked, err)
		}
	}
	decide("[" + asks + "]")
	decide("[" + asks + "]")
	got := reviews()
	if len(got) != 1 {
		t.Fatalf("%d review events, want 1: %+v", len(got), got)
	}
	written := time.Date(2026, 11, 1, 11, 0, 0, 0, time.UTC)
	if e := got[0]; e.PR != 42 || e.Agent != "rev" || e.Detail != "changes_asked abc123" || !e.At.After(written) {
		t.Fatalf("review event: %+v (want it at the time it was recorded)", e)
	}
	// More than the kept events go by: still not recorded again.
	for i := 0; i < events.KeepPerRepo+10; i++ {
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIPassed, PR: 7})
	}
	decide("[" + asks + "]")
	if got := reviews(); len(got) != 1 {
		t.Fatalf("after %d other events: %d review events recorded, want 1", events.KeepPerRepo+10, len(got))
	}
	// A new comment, written after the first was recorded, asks again.
	now := time.Now().UTC().Add(time.Second).Format(time.RFC3339)
	again := strings.Replace(asks, "2026-11-01T11:00:00Z", now, 2)
	decide("[" + asks + "," + again + "]")
	if got := reviews(); len(got) != 2 {
		t.Fatalf("a second comment asking: %d review events, want 2: %+v", len(got), got)
	}
}

// Two reviewers asking for changes between two decisions are both recorded,
// the older one too, and once each.
func TestRequestChangesLinesFromTwoReviewersBothRecorded(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	const first = `{"body":"Review on abc123: Request changes","user":{"login":"rev"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}`
	const second = `{"body":"Review on abc123: Request changes","user":{"login":"lead"},"created_at":"2026-11-01T11:05:00Z","updated_at":"2026-11-01T11:05:00Z"}`
	for i := 0; i < 2; i++ {
		h.mu.Lock()
		h.comments = "[" + first + "," + second + "]"
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		app.forgetPR("acme/app", 42)
		if _, err := app.prFacts(context.Background(), "acme/app", 42); err != nil {
			t.Fatal(err)
		}
	}
	var who []string
	for _, e := range pendingOf(app) {
		if e.Kind == events.Review {
			who = append(who, e.Agent+"|"+e.Detail)
		}
	}
	if want := []string{"rev|changes_asked abc123", "lead|changes_asked abc123"}; !reflect.DeepEqual(who, want) {
		t.Fatalf("review events %v, want %v", who, want)
	}
}

// Two decisions at once record a "Request changes" comment once, and after a
// restart (the events restored, the keys gone) it isn't recorded again.
func TestRequestChangesLineOnceAtOnceAndAfterRestart(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	c := codehost.Note{Body: "Review on abc123: Request changes"}
	c.Login = "rev"
	c.At = time.Date(2026, 11, 1, 11, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			app.noteReviewComment("acme/app", 42, "abc123", c, verdictChangesAsked)
		}()
	}
	wg.Wait()
	saved, _ := app.Events.Pending()
	n := 0
	for _, e := range saved {
		if e.Kind == events.Review {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d review events from decisions at once, want 1", n)
	}
	app.Events = &events.Log{}
	app.Events.Restore(saved)
	app.noteReviewComment("acme/app", 42, "abc123", c, verdictChangesAsked)
	if kinds, _ := app.Events.Pending(); len(kinds) != 0 {
		t.Fatalf("recorded again after a restart: %+v", kinds)
	}
}

// Rules that don't pass Validate are refused before anything is compared:
// ChangesLines lists nothing for them, which must never read as "nothing
// gets looser" when a save checks under the lock.
func TestLooserChangesRefusesInvalid(t *testing.T) {
	t.Parallel()

	cur := mergerule.Default()
	bad := mergerule.Default()
	for len(bad.Rules) <= mergerule.MaxRules {
		bad.Rules = append(bad.Rules, bad.Rules[len(bad.Rules)-1])
	}
	bad.Default = mergerule.Outcome{Kind: mergerule.AgentMerges}
	if _, looser, err := looserChanges(cur, bad); err == nil || looser != nil {
		t.Fatalf("invalid rules: looser %q, err %v; want refused", looser, err)
	}
	ok := mergerule.Default()
	ok.Default = mergerule.Outcome{Kind: mergerule.AgentMerges}
	if _, looser, err := looserChanges(cur, ok); err != nil || len(looser) == 0 {
		t.Fatalf("agent merges everything else: looser %q, err %v; want a Looser: line", looser, err)
	}
}

// #1631: an approval counts only while the pull request merges into the
// branch it was given on. Approve, point the pull request at another
// branch with the same head: it no longer counts; back on its branch, it
// does again. An approval saved before bases were recorded counts only on
// the default branch, while the timeline shows no base change after it; a
// timeline that can't be read counts as changed.
func TestApprovalCountsOnlyOnItsBase(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	reviewers := func(step string, base, timeline string) []string {
		t.Helper()
		h.mu.Lock()
		h.base, h.timeline = base, timeline
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		app.forgetPR("acme/app", 42)
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return f.Reviewers
	}
	approvedAt := time.Now().Add(-time.Hour).UTC()
	app.Approvals.Add(approvals.Approval{Repo: "acme/app", PR: 42, SHA: "abc123", Agent: "rev/r1", At: approvedAt, Base: "release", MakerID: 7})
	if got := reviewers("on its base", "release", ""); len(got) != 1 {
		t.Fatalf("on its base: Reviewers = %v, want r1's approval", got)
	}
	if got := reviewers("base changed, same head", "main", ""); len(got) != 0 {
		t.Fatalf("base changed, same head: Reviewers = %v, want none", got)
	}
	if got := reviewers("back on its base", "release", "500"); len(got) != 1 {
		t.Fatalf("back on its base: Reviewers = %v, want r1's approval", got)
	}

	// An approval saved before bases were recorded.
	_, app, h = mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	h.baseRepo = `{"full_name":"acme/app","default_branch":"main"}`
	app.Approvals.Add(approvals.Approval{Repo: "acme/app", PR: 42, SHA: "abc123", Agent: "rev/old", At: approvedAt, MakerID: 7})
	before := approvedAt.Add(-time.Minute).Format(time.RFC3339)
	after := approvedAt.Add(time.Minute).Format(time.RFC3339)
	if got := reviewers("old, no base change", "main", `[{"event":"base_ref_changed","created_at":"`+before+`"}]`); len(got) != 1 {
		t.Fatalf("old approval, no base change since: Reviewers = %v, want it", got)
	}
	if got := reviewers("old, base changed after", "main", `[{"event":"base_ref_changed","created_at":"`+after+`"}]`); len(got) != 0 {
		t.Fatalf("old approval, base changed after it: Reviewers = %v, want none", got)
	}
	if got := reviewers("old, timeline fails", "main", "500"); len(got) != 0 {
		t.Fatalf("old approval, timeline can't be read: Reviewers = %v, want none", got)
	}
	if got := reviewers("old, not the default branch", "release", ""); len(got) != 0 {
		t.Fatalf("old approval, not on the default branch: Reviewers = %v, want none", got)
	}
}

// #1631: approving the same commit again after the base changed records
// the new base, so the approval counts again.
func TestApproveAgainOnNewBase(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	h.base = "release"
	ctx := connectorCtx("rev", 7)
	if _, err := app.approve(ctx, "acme/app", 42, "rev/r1", "abc123"); err != nil {
		t.Fatal(err)
	}
	if got := app.Approvals.For("acme/app", 42, "abc123"); len(got) != 1 || got[0].Base != "release" {
		t.Fatalf("recorded: %+v, want base release", got)
	}
	h.mu.Lock()
	h.base = "main"
	h.mu.Unlock()
	app.forgetPR("acme/app", 42)
	if f, err := app.prFacts(context.Background(), "acme/app", 42); err != nil || len(f.Reviewers) != 0 {
		t.Fatalf("after the base changed: %v (%v), want none", f.Reviewers, err)
	}
	if _, err := app.approve(ctx, "acme/app", 42, "rev/r1", "abc123"); err != nil {
		t.Fatal(err)
	}
	if got := app.Approvals.For("acme/app", 42, "abc123"); len(got) != 1 || got[0].Base != "main" {
		t.Fatalf("approved again: %+v, want one approval on main", got)
	}
	app.forgetPR("acme/app", 42)
	if f, err := app.prFacts(context.Background(), "acme/app", 42); err != nil || len(f.Reviewers) != 1 {
		t.Fatalf("approved again on the new base: %v (%v), want it", f.Reviewers, err)
	}
}

// #1631: a "Review on <SHA>: Approve" verdict counts only when the
// timeline shows no base change after it; a timeline that can't be read
// counts as changed.
func TestReviewVerdictEndsWhenBaseChanges(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	h.comments = `[{"body":"Review on abc123: Approve","user":{"login":"rev"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}]`
	cases := []struct {
		name, timeline string
		want           int
	}{
		{"no base change", "", 1},
		{"changed before the verdict", `[{"event":"base_ref_changed","created_at":"2026-11-01T10:00:00Z"}]`, 1},
		{"changed after the verdict", `[{"event":"base_ref_changed","created_at":"2026-11-01T12:00:00Z"}]`, 0},
		{"changed the same second", `[{"event":"base_ref_changed","created_at":"2026-11-01T11:00:00Z"}]`, 0},
		{"timeline can't be read", "500", 0},
	}
	for _, c := range cases {
		h.mu.Lock()
		h.timeline = c.timeline
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		app.forgetPR("acme/app", 42)
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(f.Reviewers) != c.want {
			t.Errorf("%s: Reviewers = %v, want %d", c.name, f.Reviewers, c.want)
		}
	}
}

// #1837: a GitHub approval of the head (a person's, or a trusted reviewer
// account's, a bot or not) counts only when the timeline shows no base
// change at or after it; a timeline that can't be read, or is too long
// (#2083), counts none.
func TestGitHubApprovalEndsWhenBaseChanges(t *testing.T) {
	t.Parallel()

	tooLong := "[" + strings.TrimSuffix(strings.Repeat(`{"event":"commented"},`, 100), ",") + "]"
	for _, a := range []struct {
		login   string
		trusted bool
	}{{"lead", false}, {"coderabbitai[bot]", true}, {"lead", true}} {
		_, app, h := mergeSite(t)
		if a.trusted {
			cfg := app.Settings.Base
			cfg.Merge.Reviewers = []string{a.login}
			app.Settings = &settings.Store{Base: cfg}
		}
		h.perm, h.comments = "write", `[]`
		h.reviews = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"` + a.login + `"},"submitted_at":"2026-11-01T11:00:00Z"}]`
		cases := []struct {
			name, timeline string
			want           int
		}{
			{"no base change", "", 1},
			{"changed before the approval", `[{"event":"base_ref_changed","created_at":"2026-11-01T10:00:00Z"}]`, 1},
			{"changed after the approval", `[{"event":"base_ref_changed","created_at":"2026-11-01T12:00:00Z"}]`, 0},
			{"changed the same second", `[{"event":"base_ref_changed","created_at":"2026-11-01T11:00:00Z"}]`, 0},
			{"timeline can't be read", "500", 0},
			{"timeline too long", tooLong, 0},
		}
		for _, c := range cases {
			h.mu.Lock()
			h.timeline = c.timeline
			h.mu.Unlock()
			app.forgetMerge("acme/app")
			app.forgetPR("acme/app", 42)
			f, err := app.prFacts(context.Background(), "acme/app", 42)
			if err != nil {
				t.Fatalf("%s (trusted %v), %s: %v", a.login, a.trusted, c.name, err)
			}
			if len(f.Reviewers) != c.want {
				t.Errorf("%s (trusted %v), %s: Reviewers = %v, want %d", a.login, a.trusted, c.name, f.Reviewers, c.want)
			}
		}
	}
}

// #2083: the timeline read for one decision is reused by the next on the
// same head and base branch, a "yes" or a dropped decision included, but
// not for another base branch nor once it is as old as a kept decision.
func TestBaseChangesKeptPerPR(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	var mu sync.Mutex
	now := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	later := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	h.perm, h.comments = "write", `[]`
	h.reviews = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"lead"},"submitted_at":"2026-11-01T11:00:00Z"}]`
	reads := func(step string, want int) {
		t.Helper()
		if _, err := app.decideMerge(context.Background(), "acme/app", 42); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.timelineReads != want {
			t.Errorf("%s: timeline read %d times, want %d", step, h.timelineReads, want)
		}
	}
	reads("first", 1)
	later(10 * time.Second)
	reads("again (a yes isn't kept)", 1)
	app.forgetPR("acme/app", 42)
	reads("after the decision was dropped", 1)
	h.mu.Lock()
	h.base = "release"
	h.mu.Unlock()
	app.forgetPR("acme/app", 42)
	reads("another base branch", 2)
	later(mergeCacheFor)
	app.forgetPR("acme/app", 42)
	reads("as old as a kept decision", 3)

	// The base went release → main between two decisions (no decision
	// saw it back on main until now): same head and base branch as a
	// kept read, but a newer updated_at, so the timeline is read again
	// and the approval, given before the changes, doesn't count (#2083).
	h.mu.Lock()
	h.base = "main"
	h.mu.Unlock()
	later(10 * time.Second)
	app.forgetPR("acme/app", 42)
	reads("back on main, kept", 4)
	later(10 * time.Second)
	app.forgetPR("acme/app", 42)
	reads("back on main, reused", 4)
	h.mu.Lock()
	h.prUpdated = "2026-11-15T09:01:15Z"
	h.timeline = `[{"event":"base_ref_changed","created_at":"2026-11-15T09:01:00Z"},{"event":"base_ref_changed","created_at":"2026-11-15T09:01:10Z"}]`
	h.mu.Unlock()
	app.forgetPR("acme/app", 42)
	later(time.Second)
	a, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatalf("newer updated_at: %v", err)
	}
	h.mu.Lock()
	if h.timelineReads != 5 {
		t.Errorf("newer updated_at: timeline read %d times, want 5", h.timelineReads)
	}
	h.mu.Unlock()
	if a.Allowed {
		t.Errorf("newer updated_at: allowed, want not (the base changed after the approval): %+v", a.Decision)
	}

	// Without updated_at a kept read is never reused (fail closed).
	_, app, h = mergeSite(t)
	app.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	h.perm, h.comments, h.prUpdated = "write", `[]`, "none"
	h.reviews = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"lead"},"submitted_at":"2026-11-01T11:00:00Z"}]`
	reads("no updated_at", 1)
	later(10 * time.Second)
	app.forgetPR("acme/app", 42)
	reads("no updated_at, again", 2)
}

// asksChanges reads "Review on <head>: Request changes" and the same line
// with one word before "review" (#2703), with hasLine's rules.
func TestAsksChanges(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		body string
		want bool
	}{
		{"Review on abc123: Request changes", true},
		{"**Second review on abc123: Request changes**\n\n1. fix it", true},
		{"Third review on abc123: Request changes", true},
		{"2nd Review on abc123: Request changes", true},
		{"`Second review on abc123: Request changes`", true},
		{"Second review on abc123: Approve", false},
		{"Review on abc123: Approve", false},
		{"A second review on abc123: Request changes", false},
		{"Second-pass review on abc123: Request changes", false},
		{" review on abc123: Request changes", false},
		{"review on abc123: Request changes", false},
		{"Second review on abc1234: Request changes", false},
		{"Second review on abc123: Request changes please", false},
		{"See: Second review on abc123: Request changes", false},
		{"```\nSecond review on abc123: Request changes\n```", false},
		{"<!--\nSecond review on abc123: Request changes\n-->", false},
	} {
		if got := asksChanges(c.body, "abc123", false); got != c.want {
			t.Errorf("%q: %v, want %v", c.body, got, c.want)
		}
		// Edited: only the exact line.
		exact := hasLine(c.body, "Review on abc123: Request changes")
		if got := asksChanges(c.body, "abc123", true); got != exact {
			t.Errorf("%q, edited: %v, want %v", c.body, got, exact)
		}
	}
}

// #37: while changes are asked, the hold names who asked and what lifts it,
// so nothing waits without a next step: from the merge decision's reading,
// or from the dispatcher's (its request's ReviewID). A request nobody could
// check (unchecked) names nobody, with the words it always had.
func TestChangesHeldNamesWhoAsked(t *testing.T) {
	t.Parallel()

	why, fix := changesAskedWords("abc123", "rev")
	if why != "rev asked for changes on abc123: the builder pushes a fix first." ||
		fix != `A new commit that fixes what was asked, or "Review on abc123: Approve" from rev.` {
		t.Errorf("named: %q, %q", why, fix)
	}
	if why, fix = changesAskedWords("abc123", ""); why != "Changes were asked on abc123: the builder pushes a fix first." ||
		fix != "A new commit that fixes what was asked." {
		t.Errorf("nobody known: %q, %q", why, fix)
	}

	ans := mergeAnswer{Repo: "acme/app", PR: 1, Head: "h1", changesAsked: true, changesAskedBy: "lead"}
	seen := reviewSeen{head: "h1", change: &dispatch.ChangeRequest{PR: 1, ReviewID: reviewID("rev", dispatchNow), Writer: true}}
	if by := changesHeldBy(ans, true, seen, true); by != "lead" {
		t.Errorf("the merge decision's reading: by %q, want lead", by)
	}
	if by := changesHeldBy(ans, false, seen, true); by != "rev" {
		t.Errorf("the dispatcher's reading: by %q, want rev", by)
	}
	seen.unchecked = true
	if by := changesHeldBy(ans, false, seen, true); by != "" {
		t.Errorf("an unchecked request: by %q, want nobody", by)
	}
	if by := changesHeldBy(ans, false, reviewSeen{}, false); by != "" {
		t.Errorf("no reading: by %q, want nobody", by)
	}
}
