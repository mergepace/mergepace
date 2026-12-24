package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// pullSource is a route.Source that only lists open pull requests.
type pullSource struct {
	mu    sync.Mutex
	pulls []github.PullRequest
	err   error
}

// openPull is an open pull request listed with head sha, opened n minutes
// after a fixed time (so a higher n is newer).
func openPull(number int, sha string, n int) github.PullRequest {
	var p github.PullRequest
	p.Number, p.Title, p.State = number, "Change "+strconv.Itoa(number), "open"
	p.CreatedAt = time.Date(2026, 11, 1, 0, n, 0, 0, time.UTC)
	p.Head.SHA = sha
	return p
}

// rulesSite is mergeSite with the open pull requests listed by src and a
// clock the test moves; reads counts reads of pull request 42 itself.
func rulesSite(t *testing.T, src *pullSource) (*Server, *prHost, *testClock, *int, func(path string) string, func(v url.Values) string) {
	t.Helper()
	srv, app, h := mergeSite(t)
	now := &testClock{at: time.Now()}
	app.Now = now.Now
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: src, Leases: store, Config: app.Config, ConfigFor: byName(app.Settings), Now: time.Now}
	reads := 0
	h.onRead = func() { reads++ }
	c := noFollow()
	// Its own connections: another test's httptest server closing
	// http.DefaultTransport's idle ones never cuts a read here.
	c.Transport = srv.Client().Transport
	page := func(path string) string {
		t.Helper()
		code, body := get(t, c, srv.URL+path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d", path, code)
		}
		return section(t, body, "open-prs")
	}
	send := func(v url.Values) string {
		t.Helper()
		resp, body := sendMergeConfirmed(t, c, srv.URL, v)
		if resp.StatusCode != http.StatusOK && (v.Get("action") != "save" || resp.StatusCode != http.StatusSeeOther) {
			t.Fatalf("post: %d %s", resp.StatusCode, body)
		}
		return body
	}
	return app, h, now, &reads, page, send
}

// section is the page's <section id="id">.
func section(t *testing.T, body, id string) string {
	t.Helper()
	i := strings.Index(body, `<section class="card" id="`+id+`"`)
	if i < 0 {
		t.Fatalf("no %s section:\n%s", id, body)
	}
	j := strings.Index(body[i:], "</section>")
	return body[i : i+j]
}

// prRow is the list's line for pull request n.
func prRow(t *testing.T, list string, n int) string {
	t.Helper()
	i := strings.Index(list, ">#"+strconv.Itoa(n)+"</a>")
	if i < 0 {
		t.Fatalf("no row for #%d:\n%s", n, list)
	}
	j := strings.Index(list[i:], "</li>")
	return list[i : i+j]
}

func TestRulesPageOpenPullRequests(t *testing.T) {
	t.Parallel()

	src := &pullSource{}
	// #42 is the newest; 24 more, older; #42's facts come from the git host.
	src.pulls = append(src.pulls, openPull(42, "abc123", 100))
	for i := 1; i <= 24; i++ {
		src.pulls = append(src.pulls, openPull(i, "h"+strconv.Itoa(i), i))
	}
	app, _, now, reads, page, send := rulesSite(t, src)
	small := mergerule.Facts{Files: []string{"web/a.ts"}, Lines: 10, CI: mergerule.Passing}
	failing := small
	failing.CI = mergerule.NotPassing
	keepFacts(app, 24, "h24", small, now.Now())
	keepFacts(app, 23, "h23", failing, now.Now())
	keepFacts(app, 22, "old", small, now.Now()) // facts for an earlier head: not used
	keepFacts(app, 21, "h21", mergerule.Facts{Files: []string{"db/migrations/1.sql"}, Lines: 3, CI: mergerule.Passing}, now.Now())

	list := page("/r/acme/app/rules")
	// Newest first, 20 shown, then "Show all".
	if i, j := strings.Index(list, ">#42<"), strings.Index(list, ">#24<"); i < 0 || j < i {
		t.Errorf("not newest first:\n%s", list)
	}
	if n := strings.Count(list, "<li>"); n != rulesPRsShown {
		t.Errorf("%d rows, want %d", n, rulesPRsShown)
	}
	if !strings.Contains(list, `href="/r/acme/app/rules?all=1#open-prs">Show all 25</a>`) || strings.Contains(list, ">#4<") {
		t.Errorf("no Show all, or more than 20 shown:\n%s", list)
	}
	// Each row's states, under the server's rules (only_docs since #137:
	// risky files wait for 1 person, where low_risk asked for 2).
	for n, want := range map[int]string{42: "Merges after a reviewer agent approves", 24: "Merges after a reviewer agent approves",
		23: "Waits for tests to pass", 21: "Risky files: waits for you", 22: "Can't check right now", 20: "Can't check right now"} {
		if r := prRow(t, list, n); !strings.Contains(r, want) {
			t.Errorf("#%d: want %q in %s", n, want, r)
		}
	}
	// "Everything else" decides #42 under only_docs (low_risk's "Small change" did).
	if r := prRow(t, list, 42); !strings.Contains(r, `class="good"`) || !strings.Contains(r, "Everything else") {
		t.Errorf("#42 doesn't say what decided it, or isn't fine: %s", r)
	}
	if r := prRow(t, list, 22); strings.Contains(r, `class="good"`) {
		t.Errorf("an unread pull request counts as fine: %s", r)
	}
	if *reads != 1 {
		t.Fatalf("#42 read %d times, want 1", *reads)
	}

	// Again within the period: nothing is read again, failed reads included.
	page("/r/acme/app/rules")
	if *reads != 1 {
		t.Errorf("read again within the period: %d", *reads)
	}

	// Rules changed on the page, not saved: decided again, nothing read.
	v := url.Values{"action": {"preset:people_only"}, "n": {"0"}, "default_then": {mergerule.ReviewerAgent}}
	list = section(t, send(v), "open-prs")
	if r := prRow(t, list, 42); !strings.Contains(r, "Waits for you to approve") || !strings.Contains(list, "not saved yet") {
		t.Errorf("unsaved rules not used: %s", list)
	}
	if *reads != 1 {
		t.Errorf("changing the rules read the git host: %d", *reads)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Merge != nil {
		t.Errorf("the preview saved the rules: %+v", st.Merge)
	}
	// With unsaved changes, "Show all" is a button of the rules form, so it
	// keeps them; the whole list then stays through the next preview.
	if !strings.Contains(list, `<button type="submit" form="rules-form" name="all" value="1" class="link" formnovalidate>Show all 25</button>`) || strings.Contains(list, "?all=1") {
		t.Errorf("no Show all button with unsaved changes:\n%s", list)
	}
	v.Del("action") // the button sends no action: a preview
	v.Set("all", "1")
	body := send(v)
	list = section(t, body, "open-prs")
	if n := strings.Count(list, "<li>"); n != 25 || !strings.Contains(list, "not saved yet") {
		t.Errorf("show all with unsaved changes: %d rows\n%s", n, list)
	}
	if !strings.Contains(body, `<input type="hidden" name="all" value="1">`) {
		t.Error("the rules form doesn't keep the whole list for the next preview")
	}
	v.Del("all")
	if body := send(v); strings.Count(section(t, body, "open-prs"), "<li>") != rulesPRsShown || strings.Contains(body, `name="all" value="1">`) {
		t.Error("a preview without all shows the whole list")
	}

	// Older than the period: read once more.
	now.Add(rulesFactsFresh + time.Minute)
	page("/r/acme/app/rules")
	// The snapshot (rulessnap.go) is stale too and reads behind the page:
	// when its read of #42 starts first, the page uses what it holds
	// without waiting, so wait for that read before counting.
	app.WaitRulesReads()
	if *reads != 2 {
		t.Errorf("stale facts not read again: %d reads", *reads)
	}

	// Links go to the code host's web address, not github.com.
	web := onEnterprise(t, app)
	list = page("/r/acme/app/rules")
	if web == "https://github.com" || !strings.Contains(list, `href="`+web+`/acme/app/pull/42"`) || strings.Contains(list, "https://github.com/acme/app/pull/") {
		t.Errorf("pull request links aren't the code host's (%s):\n%s", web, list)
	}

	// Show all: every one, no link.
	list = page("/r/acme/app/rules?all=1")
	if n := strings.Count(list, "<li>"); n != 25 || strings.Contains(list, "Show all") {
		t.Errorf("show all: %d rows\n%s", n, list)
	}
}

func TestRulesPageFailedReadNeverFine(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, h, now, _, page, _ := rulesSite(t, src)
	// Older facts are held, but the read now fails: can't check, not fine.
	keepFacts(app, 42, "abc123", mergerule.Facts{Files: []string{"docs/a.md"}, Lines: 1, CI: mergerule.Passing}, now.Now().Add(-time.Hour))
	h.mu.Lock()
	h.fail = 100
	h.mu.Unlock()
	list := page("/r/acme/app/rules")
	if r := prRow(t, list, 42); !strings.Contains(r, "Can't check right now") || !strings.Contains(list, "never count as fine") {
		t.Errorf("failed read: %s", list)
	}
	// A decision kept after the failed read (the merge check) is used.
	keepFacts(app, 42, "abc123", mergerule.Facts{Files: []string{"docs/a.md"}, Lines: 1, CI: mergerule.Passing}, now.Now().Add(time.Second))
	if r := prRow(t, page("/r/acme/app/rules"), 42); !strings.Contains(strings.ToLower(r), "merges now") {
		t.Errorf("newer kept facts not used: %s", r)
	}
}

// Facts read while other accounts were trusted as reviewer agents than the
// rules shown never count as fine: an approval may count differently now.
func TestRulesPageTrustedReviewersChanged(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1), openPull(7, "h7", 0)}}
	app, _, now, _, page, send := rulesSite(t, src)
	saved := policyOf(t, app, "acme/app")
	saved.Reviewers = []string{"Review-Bot"}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &saved }); err != nil {
		t.Fatal(err)
	}
	f := mergerule.Facts{Number: 42, Head: "abc123", Files: []string{"docs/a.md"}, Lines: 1, CI: mergerule.Passing, Reviewers: []string{"review-bot"}}
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", Checked: now.Now(), facts: f, hasFacts: true, sortedBy: approvalsKey(saved)})
	// #7 has no approvals: who is trusted doesn't change it.
	keepFacts(app, 7, "h7", mergerule.Facts{Files: []string{"docs/b.md"}, Lines: 1, CI: mergerule.Passing}, now.Now())
	if r := prRow(t, page("/r/acme/app/rules"), 42); !strings.Contains(strings.ToLower(r), "merges now") {
		t.Fatalf("under the saved rules: %s", r)
	}

	// The trusted account removed on the page, not saved.
	v := url.Values{"action": {"preview"}, "n": {"0"}, "default_then": {mergerule.ReviewerAgent}, "reviewers": {""}}
	list := section(t, send(v), "open-prs")
	if r := prRow(t, list, 42); strings.Contains(strings.ToLower(r), "merges now") || strings.Contains(r, `class="good"`) || !strings.Contains(r, "Can't check right now") {
		t.Errorf("an approval counted under trusted accounts the page doesn't show: %s", r)
	}
	if !strings.Contains(list, "Approvals count under the saved reviewer settings until you save") {
		t.Errorf("no hint on why approvals aren't counted: %s", list)
	}
	if r := prRow(t, list, 7); strings.Contains(r, "Can't check right now") {
		t.Errorf("a pull request without approvals not decided: %s", r)
	}
	// The same accounts, typed in another case: decided as before.
	v.Set("reviewers", "review-bot")
	if r := prRow(t, section(t, send(v), "open-prs"), 42); !strings.Contains(strings.ToLower(r), "merges now") {
		t.Errorf("same trusted accounts: %s", r)
	}

	// "Count only another person's approval" ticked on the page, not
	// saved: an approval counted with it off may not count now.
	v.Set("review_other_person", "1")
	if r := prRow(t, section(t, send(v), "open-prs"), 42); strings.Contains(strings.ToLower(r), "merges now") || !strings.Contains(r, "Can't check right now") {
		t.Errorf("an approval counted with review.other_person off: %s", r)
	}
	v.Del("review_other_person")

	// Facts read under the old accounts, kept after a save, never count.
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", Checked: now.Now(), facts: f, hasFacts: true, sortedBy: "someone-else"})
	if r := prRow(t, page("/r/acme/app/rules"), 42); strings.Contains(strings.ToLower(r), "merges now") {
		t.Errorf("facts read under other trusted accounts count: %s", r)
	}
}

// Saving the rules drops the page's own reads of the repository.
func TestRulesSaveDropsPageReads(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, _, _, reads, page, send := rulesSite(t, src)
	page("/r/acme/app/rules")
	if *reads != 1 {
		t.Fatalf("%d reads", *reads)
	}
	app.mu.Lock()
	app.rulesFacts.put("other/repo", 1, &rulesFactsEntry{done: make(chan struct{})})
	app.mu.Unlock()
	// The snapshot (rulessnap.go) reads the list again after the save's
	// event: drop it, so this test sees only what the save drops.
	app.rulesSnapFacts.Mu.Lock()
	app.rulesSnapFacts.M = nil
	app.rulesSnapFacts.Mu.Unlock()
	send(url.Values{"action": {"save"}, "n": {"0"}, "default_then": {mergerule.ReviewerAgent}})
	if st, _ := app.Settings.Get("acme/app"); st.Merge == nil {
		t.Fatal("not saved")
	}
	app.mu.Lock()
	ours := app.rulesFacts.get("acme/app", 42) != nil
	other := app.rulesFacts.get("other/repo", 1) != nil
	app.mu.Unlock()
	if ours || !other {
		t.Errorf("after a save: this repository's read kept %v, another's kept %v", ours, other)
	}
}

func TestRulesPageUnlistedPullRequests(t *testing.T) {
	t.Parallel()

	src := &pullSource{err: errors.New("down")}
	_, _, _, _, page, _ := rulesSite(t, src)
	if list := page("/r/acme/app/rules"); !strings.Contains(list, "Can't list your open pull requests right now") {
		t.Errorf("unlisted: %s", list)
	}
}

func TestRulesPageNoOpenPullRequests(t *testing.T) {
	t.Parallel()

	_, _, _, _, page, _ := rulesSite(t, &pullSource{})
	if list := page("/r/acme/app/rules"); !strings.Contains(list, "No open pull requests right now") {
		t.Errorf("none open: %s", list)
	}
}

// The rules form saves each change (htmx posts it with action=save on
// change and swaps in the page's body, #5510). A preview (action=preview,
// as Show all with unsaved changes posts it) still redraws the list: a
// changed "Everything else → Then" shows in the rows, and unsaved rules
// with a problem decide nothing.
func TestRulesPageRedrawsOnChange(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	srv, app, _ := mergeSite(t)
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: src, Leases: store, Config: app.Config, ConfigFor: byName(app.Settings), Now: time.Now}
	c := noFollow()

	// The form saves on every change and swaps in the page's body.
	_, body := get(t, c, srv.URL+"/r/acme/app/rules")
	// novalidate: htmx checks a form before posting it and quietly stops
	// while any box is out of range, which would leave the list stale.
	at := strings.Index(body, `id="rules-form"`)
	if at < 0 {
		t.Fatalf("no rules form:\n%s", body)
	}
	form := body[strings.LastIndex(body[:at], "<form") : at+strings.Index(body[at:], ">")]
	for _, want := range []string{` novalidate hx-post=`, `hx-post="/r/acme/app/settings/merge"`, `hx-trigger="change"`, `hx-target="#rules-body"`, `hx-swap="outerHTML"`, `hx-sync="this:drop"`, `hx-vals='{"action":"save"}'`} {
		if !strings.Contains(form, want) {
			t.Errorf("rules form: no %s in %s", want, form)
		}
	}
	if !strings.Contains(body, `id="merge-problem"`) {
		t.Error(`no id="merge-problem"`)
	}
	if r := prRow(t, section(t, body, "open-prs"), 42); !strings.Contains(r, `class="good"`) {
		t.Fatalf("#42 not fine under the server's rules: %s", r)
	}

	htmx := func(v url.Values) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/settings/merge", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("HX-Request", "true")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// "Everything else → Nobody merges it", not saved: the row says so.
	code, body := htmx(url.Values{"action": {"preview"}, "n": {"0"}, "default_then": {mergerule.Never}})
	list := section(t, body, "open-prs")
	if r := prRow(t, list, 42); code != http.StatusOK || !strings.Contains(r, "Nobody merges it") || strings.Contains(r, `class="good"`) || !strings.Contains(list, "not saved yet") {
		t.Errorf("redraw after a change: %d\n%s", code, list)
	}

	// A problem in the unsaved rules: still swapped in (200 for htmx), the
	// problem shown above, and no row decided.
	code, body = htmx(url.Values{"action": {"preview"}, "n": {"0"}, "default_then": {mergerule.ReviewerAgent}, "default_reviewers": {"two"}})
	list = section(t, body, "open-prs")
	if r := prRow(t, list, 42); code != http.StatusOK || !strings.Contains(r, "Can't check right now") || strings.Contains(r, `class="good"`) || !strings.Contains(list, "have a problem") {
		t.Errorf("redraw with a problem: %d\n%s", code, list)
	}
	if !strings.Contains(body, `<div id="merge-problem"><p class="error card error-card" role="alert">Type whole numbers`) {
		t.Errorf("problem not shown above the list:\n%s", body)
	}
	// Rules that parse but Save would refuse (People 0, a rule's People
	// out of range) decide no row either.
	for name, v := range map[string]url.Values{
		"everything else, 0 people": {"action": {"preview"}, "n": {"0"}, "default_then": {mergerule.People}, "default_people": {"0"}},
		"rule, 11 people":           {"action": {"preview"}, "n": {"1"}, "r1_then": {mergerule.People}, "r1_people": {"11"}, "default_then": {mergerule.People}, "default_people": {"0"}},
		"rule, -1 lines":            {"action": {"preview"}, "n": {"1"}, "r1_lines": {"-1"}, "r1_then": {mergerule.AgentMerges}, "default_then": {mergerule.AgentMerges}},
	} {
		code, body = htmx(v)
		list = section(t, body, "open-prs")
		if r := prRow(t, list, 42); code != http.StatusOK || !strings.Contains(r, "Can't check right now") || strings.Contains(r, `class="good"`) || !strings.Contains(list, "have a problem") {
			t.Errorf("%s: %d\n%s", name, code, list)
		}
	}
	// Without htmx (no script) a problem is still refused with 422, and
	// rows are still not decided.
	resp, body := sendMerge(t, c, srv.URL, url.Values{"action": {"preview"}, "n": {"0"}, "default_then": {mergerule.ReviewerAgent}, "default_reviewers": {"two"}})
	if r := prRow(t, section(t, body, "open-prs"), 42); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(r, "Can't check right now") {
		t.Errorf("plain post with a problem: %d %s", resp.StatusCode, r)
	}
}

// An event that drops the merge check's kept decisions (the pull request
// changed, its CI or reviews changed, the rules or alerts changed) drops
// the page's own reads too, so the page never shows its older read.
func TestRulesPageEventsDropPageReads(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, _, _, reads, page, _ := rulesSite(t, src)
	page("/r/acme/app/rules")
	if *reads != 1 {
		t.Fatalf("%d reads", *reads)
	}
	for i, drop := range []func(){
		func() { app.dropAnswer("acme/app", 42) },
		func() { app.dropHeadAnswers("acme/app", "abc123") },
		func() { app.dropAnswers("acme/app") },
	} {
		drop()
		page("/r/acme/app/rules")
		if *reads != i+2 {
			t.Errorf("drop %d: %d reads, want %d", i, *reads, i+2)
		}
	}
	// Another head's change, or another repository's, leaves the read.
	app.dropHeadAnswers("acme/app", "other")
	app.dropAnswer("other/repo", 42)
	app.dropAnswers("other/repo")
	page("/r/acme/app/rules")
	if *reads != 4 {
		t.Errorf("an unrelated drop read again: %d reads", *reads)
	}
}

// A listing that still shows an older head than the page read doesn't make
// every view read the pull request again; its newer facts are used.
func TestRulesPageListingLags(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "older", 1)}}
	app, _, now, reads, page, _ := rulesSite(t, src)
	for range 3 {
		if r := prRow(t, page("/r/acme/app/rules"), 42); strings.Contains(r, "Can't check right now") {
			t.Errorf("facts of the newer head not used: %s", r)
		}
	}
	if *reads != 1 {
		t.Errorf("read %d times while the listing lags, want 1", *reads)
	}
	// After the period it is read again.
	now.Add(rulesFactsFresh + time.Minute)
	page("/r/acme/app/rules")
	// The snapshot (rulessnap.go) is stale too and reads behind the page:
	// when its read of #42 starts first, the page uses what it holds
	// without waiting, so wait for that read before counting.
	app.WaitRulesReads()
	if *reads != 2 {
		t.Errorf("not read again after the period: %d", *reads)
	}
	// The listing shows another head: read at once.
	src.mu.Lock()
	src.pulls = []github.PullRequest{openPull(42, "newest", 1)}
	src.mu.Unlock()
	app.Router.Invalidate("acme/app")
	// The snapshot (rulessnap.go) answers from its saved list after the
	// event: drop it, so this test sees only the page's own read.
	app.WaitRulesReads()
	app.rulesSnapFacts.Mu.Lock()
	app.rulesSnapFacts.M = nil
	app.rulesSnapFacts.Mu.Unlock()
	page("/r/acme/app/rules")
	if *reads != 3 {
		t.Errorf("a new listed head not read: %d", *reads)
	}
}

// A failed read stops another only while the listing shows the same head.
func TestRulesPageFailedReadNewHead(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, h, _, reads, page, _ := rulesSite(t, src)
	h.mu.Lock()
	h.fail = 100
	h.mu.Unlock()
	page("/r/acme/app/rules")
	// One failed read: GitHub's client may try it more than once itself.
	failed := *reads
	if failed == 0 {
		t.Fatal("the pull request wasn't read")
	}
	page("/r/acme/app/rules")
	if *reads != failed {
		t.Fatalf("failed read retried within the period: %d reads, want %d", *reads, failed)
	}
	h.mu.Lock()
	h.fail = 0
	h.mu.Unlock()
	src.mu.Lock()
	src.pulls = []github.PullRequest{openPull(42, "def456", 1)}
	src.mu.Unlock()
	app.Router.Invalidate("acme/app")
	if r := prRow(t, page("/r/acme/app/rules"), 42); *reads != failed+1 || strings.Contains(r, "Can't check right now") {
		t.Errorf("a new head after a failed read: %d reads, %s", *reads, r)
	}
}

// "Show all" shows at most rulesPRsAll rows, and says so.
func TestRulesPageShowAllCap(t *testing.T) {
	t.Parallel()

	src := &pullSource{}
	for i := 1; i <= rulesPRsAll+5; i++ {
		src.pulls = append(src.pulls, openPull(100+i, "h"+strconv.Itoa(i), i))
	}
	_, _, _, _, page, _ := rulesSite(t, src)
	if list := page("/r/acme/app/rules"); !strings.Contains(list, "Show all 205</a>") {
		t.Errorf("no Show all 205:\n%s", list)
	}
	list := page("/r/acme/app/rules?all=1")
	if n := strings.Count(list, "<li>"); n != rulesPRsAll || !strings.Contains(list, "Showing the newest 200 of 205.") || strings.Contains(list, "Show all") {
		t.Errorf("show all above the cap: %d rows\n%s", n, list[max(0, len(list)-400):])
	}
}

// Several views reading one pull request at once wait on one read, and
// all get its answer.
func TestRulesPageViewersShareRead(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, h, _, reads, _, _ := rulesSite(t, src)
	gate := make(chan struct{})
	h.mu.Lock()
	h.gate = gate
	h.mu.Unlock()
	var wg sync.WaitGroup
	got := make([]bool, 5)
	ctx := context.Background()
	// The first view starts the read, which the gate holds.
	e, mine := app.startRulesFacts(ctx, "acme/app", 42, "abc123")
	if !mine {
		t.Fatal("the first view didn't start the read")
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		f, ok := app.finishRulesFacts(ctx, "acme/app", 42, e)
		got[0] = ok && f.facts.Head == "abc123"
	}()
	// The others join it before the gate opens, in order, so none can start
	// after the read ends and read again.
	for i := 1; i < len(got); i++ {
		e2, mine := app.startRulesFacts(ctx, "acme/app", 42, "abc123")
		if mine || e2 != e {
			t.Fatalf("view %d didn't join the read under way", i)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, ok := waitRulesFacts(ctx, e2)
			got[i] = ok && f.facts.Head == "abc123"
		}()
	}
	close(gate)
	wg.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	if *reads != 1 {
		t.Errorf("%d reads for 5 views, want 1", *reads)
	}
	for i, ok := range got {
		if !ok {
			t.Errorf("view %d got no facts", i)
		}
	}
}

// A view waits for reads at most rulesPageWait, then shows what is held;
// the reads finish in the background and the next view uses them.
func TestRulesPageReadsInBackground(t *testing.T) {
	shortRulesWait(t, 50*time.Millisecond)
	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, h, _, _, page, _ := rulesSite(t, src)
	gate := make(chan struct{})
	h.mu.Lock()
	h.gate = gate
	h.mu.Unlock()
	list := page("/r/acme/app/rules") // returns while the read is held
	if r := prRow(t, list, 42); !strings.Contains(r, "Can't check right now") || !strings.Contains(list, "Still reading some pull requests") {
		t.Errorf("while reading: %s", list)
	}
	e, busy := underWay(app, 42)
	if !busy {
		t.Fatal("no read under way")
	}
	close(gate)
	select {
	case <-e.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the read didn't finish in the background")
	}
	if list := page("/r/acme/app/rules"); strings.Contains(prRow(t, list, 42), "Can't check right now") || strings.Contains(list, "Still reading") {
		t.Errorf("the background read not used: %s", list)
	}
}

// A view that stops waiting leaves every read it started under way, also
// those still waiting for a read slot, so the next view waits on them
// instead of reading the same pull requests again (#1086).
func TestRulesPageReadsWaitingForASlot(t *testing.T) {
	shortRulesWait(t, 50*time.Millisecond)
	was := rulesReadsAtOnce
	rulesReadsAtOnce = 1
	t.Cleanup(func() { rulesReadsAtOnce = was })
	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 2), openPull(41, "h41", 1)}}
	app, h, _, _, page, _ := rulesSite(t, src)
	gate := make(chan struct{})
	h.mu.Lock()
	h.gate = gate
	h.mu.Unlock()
	if list := page("/r/acme/app/rules"); !strings.Contains(list, "Still reading some pull requests") {
		t.Errorf("while reading: %s", list)
	}
	// One read holds the only slot; the other waits for it, with its entry.
	e42, busy42 := underWay(app, 42)
	e41, busy41 := underWay(app, 41)
	if !busy42 || !busy41 {
		t.Fatalf("reads under way: #42 %v, #41 %v", busy42, busy41)
	}
	// The next view starts no read of its own: it waits on the same ones.
	page("/r/acme/app/rules")
	if e, _ := underWay(app, 42); e != e42 {
		t.Error("#42 read again")
	}
	if e, _ := underWay(app, 41); e != e41 {
		t.Error("#41 read again")
	}
	close(gate)
	for _, e := range []*rulesFactsEntry{e42, e41} {
		select {
		case <-e.done:
		case <-time.After(5 * time.Second):
			t.Fatal("a read didn't finish")
		}
	}
}

// A read that gets no slot within its deadline is dropped unread (#1099):
// the view waiting on it shows "Can't check right now" (never fine), and
// the next view reads it again rather than taking it as failed.
func TestRulesPageReadWithoutSlot(t *testing.T) {
	shortRulesWait(t, 3*time.Second)
	wasAtOnce, wasWait := rulesReadsAtOnce, rulesReadWaitShort
	rulesReadsAtOnce, rulesReadWaitShort = 1, 100*time.Millisecond
	t.Cleanup(func() { rulesReadsAtOnce, rulesReadWaitShort = wasAtOnce, wasWait })
	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 2), openPull(41, "h41", 1)}}
	app, h, _, _, page, _ := rulesSite(t, src)
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	h.mu.Lock()
	h.gate = gate // the read holding the slot never answers in time
	h.mu.Unlock()
	list := page("/r/acme/app/rules")
	for _, pr := range []int{42, 41} {
		if r := prRow(t, list, pr); !strings.Contains(r, "Can't check right now") || strings.Contains(r, `class="good"`) {
			t.Errorf("#%d: %s", pr, r)
		}
	}
	// One read had the slot and failed (kept, so it isn't read again at
	// once); the other never began and is gone.
	e42, busy42 := underWay(app, 42)
	e41, busy41 := underWay(app, 41)
	if busy42 || busy41 || (e42 == nil) == (e41 == nil) {
		t.Fatalf("entries: #42 %v (busy %v), #41 %v (busy %v)", e42 != nil, busy42, e41 != nil, busy41)
	}
	for _, e := range []*rulesFactsEntry{e42, e41} {
		if e != nil && e.ok {
			t.Error("the read that timed out counts as read")
		}
	}
}

// With a problem in the rules shown, the list says only that, not why
// approvals aren't counted (#1099): saving wouldn't show those rows.
func TestRulesPageProblemHidesApprovalsHint(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	for _, problem := range []bool{false, true} {
		l := &rulesPRList{Rows: []rulesPR{{Number: 42, Title: "x", Unknown: true}}, Total: 1, Unread: 1, Resorted: true}
		if problem {
			l.uncheck()
		}
		var b strings.Builder
		if err := app.pageTemplates("rules").ExecuteTemplate(&b, "merge-form", pageData{Merge: &mergeForm{Repo: "acme/app", PRs: l}}); err != nil {
			t.Fatal(err)
		}
		hint := strings.Contains(b.String(), "Approvals count under the saved reviewer settings")
		if hint == problem || strings.Contains(b.String(), "have a problem") != problem {
			t.Errorf("problem %v: approvals hint shown %v\n%s", problem, hint, b.String())
		}
	}
}

// Another view's read that never ends shows "Still reading" after the
// page's wait (#1099).
func TestRulesPageOtherViewReading(t *testing.T) {
	shortRulesWait(t, 50*time.Millisecond)
	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, _, now, _, page, _ := rulesSite(t, src)
	e := &rulesFactsEntry{done: make(chan struct{}), at: now.Now(), listed: "abc123"}
	t.Cleanup(func() { close(e.done) })
	app.mu.Lock()
	app.rulesFacts = rulesFactsIndex{}
	app.rulesFacts.put("acme/app", 42, e)
	app.mu.Unlock()
	list := page("/r/acme/app/rules")
	if !strings.Contains(list, "Still reading some pull requests") {
		t.Errorf("another view's read not said: %s", list)
	}
	if r := prRow(t, list, 42); strings.Contains(r, `class="good"`) {
		t.Errorf("an unread pull request counts as fine: %s", r)
	}
}

// A read of another view under way, with nothing held, is waited for and
// ends while the page waits: the view gets the facts, not "reading", and no
// second read is made (it fails without the wait: openFacts returned at once).
func TestRulesPageWaitsForOtherViewsRead(t *testing.T) {
	t.Parallel()

	p := openPull(42, "abc123", 1)
	src := &pullSource{pulls: []github.PullRequest{p}}
	app, _, _, reads, _, _ := rulesSite(t, src)
	key := openedByKey + approvalsKey(policyOf(t, app, "acme/app"))
	synctest.Test(t, func(t *testing.T) {
		// Made inside the bubble, so the wait is on its fake clock.
		e := &rulesFactsEntry{done: make(chan struct{}), at: app.Now(), listed: "abc123"}
		app.mu.Lock()
		app.rulesFacts = rulesFactsIndex{}
		app.rulesFacts.put("acme/app", 42, e)
		app.mu.Unlock()
		go func() {
			time.Sleep(time.Second) // the other view's read ends after the page began waiting
			e.facts = mergerule.Facts{Number: 42, Head: "abc123", Files: []string{"a.go"}, Lines: 1, CI: mergerule.Passing}
			e.sortedBy, e.ok = key, true
			close(e.done)
		}()
		out, reading := app.openFacts(t.Context(), "acme/app", neutral([]github.PullRequest{p}), true)
		if reading {
			t.Error("still reading after the other view's read ended")
		}
		if f, ok := out[0]; !ok || f.facts.Head != "abc123" {
			t.Errorf("the other view's facts weren't used: %+v", out)
		}
		synctest.Wait()
	})
	if *reads != 0 {
		t.Errorf("%d reads made, want none beside the other view's", *reads)
	}
}

// One view starts at most rulesRefreshes reads, however many open pull
// requests are stale.
func TestOpenFactsCapsReadsPerView(t *testing.T) {
	t.Parallel()

	var pulls []github.PullRequest
	for i := 0; i < rulesRefreshes+10; i++ {
		pulls = append(pulls, openPull(100+i, "h"+strconv.Itoa(i), i))
	}
	src := &pullSource{pulls: pulls}
	app, _, _, _, _, _ := rulesSite(t, src)
	app.openFacts(t.Context(), "acme/app", neutral(pulls), false)
	if n := app.rulesFacts.n.Load(); n > rulesRefreshes {
		t.Errorf("%d reads started in one view, want at most %d", n, rulesRefreshes)
	}
	settleBackground(t, app)
}

// Facts with a cut-short file list (Partial) never match "only touches".
func TestRulesPagePartialFacts(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(7, "h7", 1)}}
	app, _, now, _, page, _ := rulesSite(t, src)
	policy := oneRule("Docs", mergerule.Cond{OnlyIn: []string{"docs/**"}}, mergerule.AgentMerges, mergerule.Outcome{Kind: mergerule.People, People: 1})
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &policy }); err != nil {
		t.Fatal(err)
	}
	keepFacts(app, 7, "h7", mergerule.Facts{Files: []string{"docs/a.md"}, Partial: true, Lines: 1, CI: mergerule.Passing}, now.Now())
	if r := prRow(t, page("/r/acme/app/rules"), 7); !strings.Contains(r, "Waits for you to approve") {
		t.Errorf("partial facts matched only-touches: %s", r)
	}
}

// A rule without a tests line that allows a pull request whose tests fail
// says it merges once they pass, not now.
func TestRulesPageMergesOnceTestsPass(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(7, "h7", 1)}}
	app, _, now, _, page, _ := rulesSite(t, src)
	policy := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &policy }); err != nil {
		t.Fatal(err)
	}
	keepFacts(app, 7, "h7", mergerule.Facts{Files: []string{"a.go"}, Lines: 1, CI: mergerule.NotPassing}, now.Now())
	if r := prRow(t, page("/r/acme/app/rules"), 7); !strings.Contains(r, "Merges once tests pass") || strings.Contains(r, `class="good"`) {
		t.Errorf("failing tests: %s", r)
	}
}

// #2341: a draft that adds an opened_by line previews a claimed task's
// pull request as the agent's, though the merge check read its facts
// under saved rules that don't ask (without claims); the merge check's
// own facts stay as they were.
func TestRulesPagePreviewReadsClaimsForOpenedBy(t *testing.T) {
	t.Parallel()

	src := &pullSource{pulls: []github.PullRequest{openPull(42, "abc123", 1)}}
	app, h, now, reads, page, send := rulesSite(t, src)
	h.mu.Lock()
	h.ref, h.body = "fix-login", "Closes #7" // not an agent's branch: only the claim says so
	h.mu.Unlock()
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder-1", Task: "#7"})
	saved := policyOf(t, app, "acme/app")
	if asksOpenedBy(saved) {
		t.Fatal("the saved rules already ask opened_by")
	}
	f := mergerule.Facts{Number: 42, Head: "abc123", Files: []string{"web/a.ts"}, Lines: 10, CI: mergerule.Passing}
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", Checked: now.Now(), facts: f, hasFacts: true, sortedBy: approvalsKey(saved)})
	if r := prRow(t, page("/r/acme/app/rules"), 42); !strings.Contains(r, "Everything else") || *reads != 0 {
		t.Fatalf("under the saved rules (%d reads): %s", *reads, r)
	}

	v := url.Values{"action": {"preview"}, "n": {"1"}, "default_then": {mergerule.ReviewerAgent},
		"r1_name": {"Agents"}, "r1_by": {mergerule.ByAgent}, "r1_then": {mergerule.Never}, "r1_people": {"1"}, "r1_reviewers": {"1"}}
	if r := prRow(t, section(t, send(v), "open-prs"), 42); !strings.Contains(r, "Agents") || strings.Contains(r, "Everything else") {
		t.Errorf("the draft's opened_by line didn't decide a claimed task's pull request: %s", r)
	}
	if *reads != 1 {
		t.Errorf("read %d times for the draft, want 1", *reads)
	}
	// Read once, with claims: the same draft again reads nothing.
	send(v)
	if *reads != 1 {
		t.Errorf("read again: %d", *reads)
	}
	// The merge check's facts are its own: not taken as the agent's.
	if ans, _, ok := app.keptDecision("acme/app", 42); !ok || ans.facts.ByAgent || ans.sortedBy != approvalsKey(saved) {
		t.Errorf("the merge check's facts changed: %+v", ans)
	}
}

// On the server's built-in rules with nothing saved, the list decides a
// risky pull request as its merge decision does: a reviewer agent where
// nobody besides its opener can approve, 1 person once someone can.
// Rules changed on the page (not saved yet) would be saved, and saved
// rules are never changed: they show 1 person (#3405).
func TestRulesPageRiskyWhereNobodyElseCanApprove(t *testing.T) {
	t.Parallel()

	src := &pullSource{}
	p := openPull(21, "h21", 1)
	p.User.Login = "octo"
	src.pulls = append(src.pulls, p)
	app, _, now, _, page, send := rulesSite(t, src)
	var (
		mu   sync.Mutex
		list = []string{"octo"}
	)
	app.approversFn = func(context.Context, string, string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(list), nil
	}
	keepFacts(app, 21, "h21", mergerule.Facts{Files: []string{"internal/auth/login.go"}, Lines: 3, CI: mergerule.Passing}, now.Now())

	if r := prRow(t, page("/r/acme/app/rules"), 21); !strings.Contains(r, "Merges after a reviewer agent approves") || !strings.Contains(r, "Risky files") {
		t.Errorf("nobody else can approve: %s", r)
	}
	// Changed on the page, the same answers: saving them would save the
	// rules, so risky files need 1 person.
	v := url.Values{"action": {"preset:only_docs"}, "n": {"0"}, "default_then": {mergerule.ReviewerAgent}}
	if r := prRow(t, section(t, send(v), "open-prs"), 21); !strings.Contains(r, "Risky files: waits for you") {
		t.Errorf("rules changed on the page: %s", r)
	}
	// Someone else can approve, once the kept count is old: 1 person.
	mu.Lock()
	list = []string{"octo", "alice"}
	mu.Unlock()
	now.Add(approversTTL)
	keepFacts(app, 21, "h21", mergerule.Facts{Files: []string{"internal/auth/login.go"}, Lines: 3, CI: mergerule.Passing}, now.Now())
	if r := prRow(t, page("/r/acme/app/rules"), 21); !strings.Contains(r, "Risky files: waits for you") {
		t.Errorf("someone else can approve: %s", r)
	}
}

// #4243: the Rules page's reads of the open pull requests' facts are made
// with the signed-in person's own token; with no sign-in they stay the
// installation's, and a person whose own limit is used up still gets the
// list, from the installation.
func TestRulesPRsReadWithPersonToken(t *testing.T) {
	t.Parallel()
	const facts = "/repos/acme/app/pulls/42/files"
	t.Run("signed in", func(t *testing.T) {
		t.Parallel()
		site, app, browser, ts, _ := personSite(t)
		app.rulesWait = time.Minute // the page is the whole build, its reads done
		if code, page := get(t, browser, site.URL+"/r/acme/app/rules"); code != http.StatusOK {
			t.Fatalf("rules: %d %s", code, page)
		}
		app.waitBackground()
		if p, _ := ts.whoRead(facts); !p {
			t.Fatalf("the facts weren't read with the person's token: %v", ts.seen())
		}
	})
	t.Run("person's limit used up", func(t *testing.T) {
		t.Parallel()
		site, app, browser, ts, _ := personSite(t)
		app.rulesWait = time.Minute
		ts.reset(true)
		if code, page := get(t, browser, site.URL+"/r/acme/app/rules"); code != http.StatusOK {
			t.Fatalf("rules with the person's limit used up: %d %s", code, page)
		}
		app.waitBackground()
		if _, i := ts.whoRead(facts); !i {
			t.Fatalf("the installation didn't read for the person: %v", ts.seen())
		}
	})
	t.Run("not signed in", func(t *testing.T) {
		t.Parallel()
		site, app, _ := mergeSite(t)
		app.rulesWait = time.Minute
		ts := seeTokens(t, app)
		if code, page := get(t, http.DefaultClient, site.URL+"/r/acme/app/rules"); code != http.StatusOK {
			t.Fatalf("rules: %d %s", code, page)
		}
		app.waitBackground()
		if _, i := ts.whoRead(facts); !i {
			t.Fatalf("the facts weren't read: %v", ts.seen())
		}
		if p, _ := readBy(ts); p != 0 {
			t.Fatalf("%d reads with a person's token with nobody signed in: %v", p, ts.seen())
		}
	})
}
