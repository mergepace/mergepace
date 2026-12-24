package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/settings"
)

// A pull request that can't be decided until something on it changes
// (past 1,000 reviews) gets a failing check saying why (fail closed), in
// place of the earlier green one; it isn't tried again nor
// logged as a warning, and nothing merges (#2009).
func TestMergeCheckNotDecided(t *testing.T) {
	t.Parallel()

	app, h := checkSite(t, "completed", "success") // an earlier green check
	var logs lockedBuffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	h.mu.Lock()
	h.perm, h.revPages = "write", fullReviewPages(10)
	h.mu.Unlock()
	for i := range 2 {
		if wait := app.runCheck(context.Background(), "acme/app", 42, i); wait != 0 {
			t.Fatalf("try %d: tried again in %v", i+1, wait)
		}
	}
	h.mu.Lock()
	posted := append([]string(nil), h.posted...)
	h.mu.Unlock()
	if want := "PATCH completed failure Can't tell: too many reviews to read"; len(posted) != 1 || posted[0] != want {
		t.Fatalf("posted %q, want once %q", posted, want)
	}
	if got := checkEvents(app); len(got) != 1 || got[0] != "failure" {
		t.Fatalf("events %v, want one failure", got)
	}
	if l := logs.String(); strings.Contains(l, "level=WARN") {
		t.Fatalf("logged a warning: %s", l)
	}
	h.mu.Lock()
	merges := h.merges
	h.mu.Unlock()
	if len(merges) != 0 {
		t.Fatalf("merged %v", merges)
	}
}

// The not-decided check says the same words as can_merge, for each cause.
func TestUndecidedRunSaysWhy(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	for _, c := range []struct {
		err   error
		title string
	}{
		{github.ErrTooManyReviews, "Can't tell: too many reviews to read"},
		{errTooManyClaims, "Can't tell: who built it"},
		{errNoDatabase, "Can't tell: Mergepace's database is down"},
	} {
		u := &undecidedError{head: "abc123", err: c.err}
		run := app.renderCheck(undecidedDraft(u), "acme/app", 42)
		if run.HeadSHA != "abc123" || run.Status != "completed" || run.Conclusion != "failure" || run.Output.Title != c.title {
			t.Errorf("%v: %+v", c.err, run)
		}
		// Why and Next first; the full reason goes in the fold.
		if !strings.Contains(run.Output.Summary, "\n\n**Next:** ") || !strings.Contains(run.Output.Summary, "Decided: "+mergeFail(c.err)) ||
			strings.Index(run.Output.Summary, "<details>") > strings.Index(run.Output.Summary, "Decided: ") {
			t.Errorf("%v: summary %q", c.err, run.Output.Summary)
		}
	}
}

// Watch only holds nothing, so a pull request that can't be decided gets
// the neutral "would hold" check there, never a failing one.
func TestMergeCheckNotDecidedWatchOnly(t *testing.T) {
	t.Parallel()

	app, h := checkSite(t, "completed", "success")
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	h.mu.Lock()
	h.perm, h.revPages = "write", fullReviewPages(10)
	h.mu.Unlock()
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("tried again in %v", wait)
	}
	if p := posted(h); len(p) != 1 || p[0] != "PATCH completed neutral Watching only: it would wait" {
		t.Fatalf("posted %q", p)
	}
}

// fullReviews makes acme/app#42 undecidable on h: past 1,000 reviews.
func fullReviews(h *prHost) {
	h.mu.Lock()
	h.perm, h.revPages = "write", fullReviewPages(10)
	h.mu.Unlock()
}

// A pull request that can't be decided until something on it changes is
// no failure to warn about, where can_merge or the dispatcher asks
// (#2029): can_merge still says why.
func TestUndecidedNotWarned(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	fullReviews(h)
	var logs lockedBuffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))

	app.perms = permsFrom(map[string]permEntry{permKey("octo", 1, "acme/app", false): {perm: "write", at: app.Now()}})
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	var tool mcp.Tool
	for _, tl := range app.mcpTools(httptest.NewRequest(http.MethodPost, "/mcp", nil)) {
		if tl.Name == "can_merge" {
			tool = tl
		}
	}
	_, err := tool.Call(octo, json.RawMessage(`{"repo":"acme/app","pr":42}`))
	if err == nil || err.Error() != mergeFail(github.ErrTooManyReviews) {
		t.Fatalf("can_merge: %v", err)
	}
	if l := logs.String(); strings.Contains(l, "level=WARN") {
		t.Fatalf("can_merge logged a warning: %s", l)
	}

	app.forgetPR("acme/app", 42)
	decides := 0
	p := github.PullRequest{Number: 42}
	p.Head.SHA = "abc123"
	if _, ok := app.prDecision(context.Background(), "acme/app", p.Neutral(), &decides); ok || decides != 1 {
		t.Fatalf("dispatch: decided %v after %d tries", ok, decides)
	}
	if l := logs.String(); strings.Contains(l, "level=WARN") {
		t.Fatalf("dispatch logged a warning: %s", l)
	}
}

// The overview says why a pull request isn't decided, in the check's
// words, not only that it couldn't be checked (#2029).
func TestOverviewSaysWhyNotDecided(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	fullReviews(h)
	p := github.PullRequest{Number: 42, Title: "x"}
	p.Head.SHA = "abc123"
	o := app.overviewOf(context.Background(), "acme/app", neutral([]github.PullRequest{p}), false, nil)
	if len(o.Pulls) != 1 || o.Pulls[0].Phase != stateUnknown || o.Pulls[0].Next != mergeFail(github.ErrTooManyReviews) {
		t.Fatalf("pulls %+v", o.Pulls)
	}
}

// Watch only: a pull request that can't be decided is in the Report's
// "What Mergepace would have done" as held, saying why (#2029).
func TestNotDecidedWatchOnlyWouldHold(t *testing.T) {
	t.Parallel()

	app, h := checkSite(t, "completed", "success")
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	fullReviews(h)
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("tried again in %v", wait)
	}
	evs := kindEvents(app, events.WouldHave)
	if len(evs) != 1 || evs[0].PR != 42 || !strings.HasPrefix(evs[0].Detail, "held #42: not decided: this pull request has more than 1,000 reviews") {
		t.Fatalf("would have: %+v", evs)
	}
	// Checked again on the same head (a re-run): recorded once (#2100).
	app.forgetPosted("acme/app", 42)
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("again: tried again in %v", wait)
	}
	if evs := kindEvents(app, events.WouldHave); len(evs) != 1 {
		t.Fatalf("would have, after checking again: %+v, want it once", evs)
	}
}

// An undecidable draft in Watch only isn't recorded as "Would have held",
// as a decided draft isn't (#2100), with no read of the pull request
// beyond the decision's own (#2115): its draft flag comes with the head.
func TestNotDecidedDraftWatchOnlyNotRecorded(t *testing.T) {
	t.Parallel()

	app, h := checkSite(t, "completed", "success")
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	fullReviews(h)
	// The pull request reads as a draft.
	host, hc := app.GitHub.BaseURL, app.GitHub.HTTP // hc trusts the fake's certificate
	var pullReads atomic.Int64
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/pulls/42" {
			pullReads.Add(1)
			resp, err := hc.Get(host + r.URL.RequestURI())
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			var pr map[string]any
			if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			pr["draft"] = true
			json.NewEncoder(w).Encode(pr)
			return
		}
		req, _ := http.NewRequest(r.Method, host+r.URL.RequestURI(), r.Body)
		req.Header = r.Header.Clone()
		resp, err := hc.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(gh.Close)
	app.GitHub.BaseURL = gh.URL
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("tried again in %v", wait)
	}
	if got := posted(h); len(got) != 1 || !strings.Contains(got[0], "neutral") {
		t.Fatalf("posted %q, want the neutral Watch only check", got)
	}
	if evs := kindEvents(app, events.WouldHave); len(evs) != 0 {
		t.Fatalf("would have, for a draft: %+v, want none", evs)
	}
	if n := pullReads.Load(); n != 1 {
		t.Fatalf("%d reads of the pull request, want 1 (the decision's own)", n)
	}
}

// Too many claims to tell who built it (review.other_person on): the
// check fails saying why, isn't tried again or posted again while
// unchanged, and is posted again when someone asks to re-run it (#2029).
func TestMergeCheckNotDecidedTooManyClaims(t *testing.T) {
	t.Parallel()

	app, h := checkSite(t, "completed", "success")
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) { return nil, nil }
	at := time.Now().Add(-time.Minute)
	list := make([]events.Event, events.MaxClaimsRead+1)
	for i := range list {
		list[i] = events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "lead/b" + fmtInt(i), Task: "#" + fmtInt(1000+i), MakerID: 9, Maker: "lead", At: at, Paths: events.PathList("web/")}
	}
	app.Events.UseClaims(savedClaims{list: list})
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Review: mergerule.Review{OtherPerson: true}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()

	const want = "PATCH completed failure Can't tell: who built it"
	for i := range 2 {
		if wait := app.runCheck(context.Background(), "acme/app", 42, i); wait != 0 {
			t.Fatalf("try %d: tried again in %v", i+1, wait)
		}
	}
	if got := posted(h); len(got) != 1 || got[0] != want {
		t.Fatalf("posted %q, want once %q", got, want)
	}
	app.forgetPosted("acme/app", 42) // someone asked to re-run it
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("re-run: tried again in %v", wait)
	}
	if got := posted(h); len(got) != 2 || got[1] != want {
		t.Fatalf("re-run: posted %q, want it again", got)
	}
	h.mu.Lock()
	merges := h.merges
	h.mu.Unlock()
	if len(merges) != 0 {
		t.Fatalf("merged %v", merges)
	}
}

// Only another person on a server without a database (#2124): the check
// fails saying so, and isn't tried again or posted again while unchanged:
// waiting can't help until the server gets one.
func TestMergeCheckNotDecidedNoDatabase(t *testing.T) {
	t.Parallel()

	app, h := checkSite(t, "completed", "success")
	app.AgentClaimed, app.KeyClaimed, app.TaskClaims = nil, nil, nil
	app.Events.UseClaims(nil)
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Review: mergerule.Review{OtherPerson: true}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}

	const want = "PATCH completed failure Can't tell: Mergepace's database is down"
	for i := range 2 {
		if wait := app.runCheck(context.Background(), "acme/app", 42, i); wait != 0 {
			t.Fatalf("try %d: tried again in %v", i+1, wait)
		}
	}
	if got := posted(h); len(got) != 1 || got[0] != want {
		t.Fatalf("posted %q, want once %q", got, want)
	}
}
