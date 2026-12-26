package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// silentStarts is a LauncherStore with one start to check (silentEndStore),
// saving a silent end once as store.DB does.
type silentStarts struct {
	LauncherStore
	mu    sync.Mutex
	start launcher.Start
	saved int
	words string
}

func (f *silentStarts) Start(_ context.Context, repo, id string) (launcher.Start, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.EqualFold(repo, f.start.Repo) || id != f.start.ID {
		return launcher.Start{}, false, nil
	}
	return f.start, true, nil
}

func (f *silentStarts) NoteStartSilentEnd(_ context.Context, _, _ string, at time.Time, words string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.start.SilentEnd.IsZero() {
		return false, nil
	}
	f.start.SilentEnd, f.start.LastWords = at, words
	f.saved++
	f.words = words
	return true, nil
}

// silentHost is the pull request the check reads (#9, open, head c2 made
// at headAt), its comments and reviews, and the comments posted on it.
// fail makes every read fail.
type silentHost struct {
	changeHost
	mu       sync.Mutex
	headAt   time.Time
	comments []codehost.Note
	reviews  []codehost.Review
	posted   []string
	fail     bool
}

func (h *silentHost) GetPull(_ context.Context, owner, name string, n int) (github.PullDetail, error) {
	var p github.PullDetail
	if h.fail || !strings.EqualFold(owner+"/"+name, "acme/app") || n != 9 {
		return p, errors.New("can't read")
	}
	p.State, p.Head.SHA = "open", "c2"
	return p, nil
}

func (h *silentHost) CommitTime(_ context.Context, _, _, sha string) (time.Time, error) {
	if sha != "c2" {
		return time.Time{}, errors.New("unknown commit")
	}
	return h.headAt, nil
}

func (h *silentHost) ChangeNotes(context.Context, string, string, int) ([]codehost.Note, error) {
	return h.comments, nil
}

func (h *silentHost) ChangeReviews(context.Context, string, string, int) ([]codehost.Review, error) {
	return h.reviews, nil
}

func (h *silentHost) CommentIssue(_ context.Context, _, _ string, n int, body string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n != 9 {
		return errors.New("wrong pull request")
	}
	h.posted = append(h.posted, body)
	return nil
}

func (h *silentHost) bodies() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.posted...)
}

// #6617: a builder fixing a review that got its claim and ended with no
// push and no comment gets one Mergepace comment with its last words, as
// quoted data with secrets hidden, and the dispatcher is asked to run; a
// builder that pushed, commented or was reviewed after its start, a start
// of another kind or without a claim, and a pull request that can't be
// read change nothing (fail closed).
func TestNoteSilentEnd(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	builder := launcher.Start{ID: "s-00aa", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "changes", PR: 9, Task: "#3", At: at, ClaimGranted: true}
	const words = "Stopped: @octo the test needs a database ```rm``` token: mpt_abcdefgh12345678"
	type result struct {
		saved  int
		posted []string
		kicks  int
	}
	optIn := true
	run := func(st launcher.Start, host *silentHost) result {
		t.Helper()
		store := &silentStarts{start: st}
		var kicks int
		var mu sync.Mutex
		s := &Server{Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return at.Add(time.Hour) }}
		s.Launch.Store = store
		s.Launch.KickIfLaunchers = func(string) { mu.Lock(); kicks++; mu.Unlock() }
		s.ChangeHost = host
		s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) {
			cfg := config.Default()
			cfg.Handoff.OpenPullRequest = optIn
			return cfg, nil
		}}
		s.noteSilentEnd(context.Background(), "Acme/App", "s-00aa", words)
		s.noteSilentEnd(context.Background(), "acme/app", "s-00aa", "again") // once per start
		s.Launch.kicks.Wait()
		mu.Lock()
		defer mu.Unlock()
		return result{store.saved, host.bodies(), kicks}
	}

	got := run(builder, &silentHost{headAt: at.Add(-time.Hour),
		comments: []codehost.Note{{At: at.Add(-time.Minute)}}, reviews: []codehost.Review{{At: at.Add(-time.Minute)}}})
	if got.saved != 1 || len(got.posted) != 1 || got.kicks != 1 {
		t.Fatalf("silent end: saved %d, posted %q, kicks %d: want one each", got.saved, got.posted, got.kicks)
	}
	body := got.posted[0]
	for _, want := range []string{"**An agent stopped without fixing this.** The agent's last words:\n\n````text\n", "token: [hidden]", "Mergepace starts a stronger agent"} {
		if !strings.Contains(body, want) {
			t.Errorf("comment %q: want %q", body, want)
		}
	}
	if strings.Contains(body, "mpt_") {
		t.Errorf("comment %q shows the key", body)
	}
	if i := strings.Index(body, "@octo"); i < strings.Index(body, "````text") || i > strings.LastIndex(body, "````") {
		t.Errorf("comment %q: the words must sit inside the code block", body)
	}

	// Without the opt-in (handoff.open_pull_request), nothing is posted on
	// the user's repository: the silent end is still saved and the
	// dispatcher still runs (AGENTS.md, "Read-only by default").
	optIn = false
	if got := run(builder, &silentHost{headAt: at.Add(-time.Hour)}); got.saved != 1 || len(got.posted) != 0 || got.kicks != 1 {
		t.Fatalf("without the opt-in: saved %d, posted %q, kicks %d: want saved and kicked, nothing posted", got.saved, got.posted, got.kicks)
	}
	optIn = true

	ci := builder
	ci.Rule = "ci_failing"
	if got := run(ci, &silentHost{headAt: at.Add(-time.Hour)}); got.saved != 1 || len(got.posted) != 1 || strings.Contains(got.posted[0], "strong tier") {
		t.Fatalf("CI fixer: %+v: want one comment that promises no strong builder", got)
	}

	merge := builder
	merge.Rule = "merge"
	noClaim := builder
	noClaim.ClaimGranted = false
	for name, tc := range map[string]struct {
		st   launcher.Start
		host *silentHost
	}{
		"pushed after its start":    {builder, &silentHost{headAt: at.Add(time.Minute)}},
		"commented after its start": {builder, &silentHost{headAt: at.Add(-time.Hour), comments: []codehost.Note{{At: at.Add(time.Minute)}}}},
		"reviewed after its start":  {builder, &silentHost{headAt: at.Add(-time.Hour), reviews: []codehost.Review{{At: at.Add(time.Minute)}}}},
		"pull request unreadable":   {builder, &silentHost{fail: true}},
		"another kind of start":     {merge, &silentHost{headAt: at.Add(-time.Hour)}},
		"no claim granted":          {noClaim, &silentHost{headAt: at.Add(-time.Hour)}},
	} {
		if got := run(tc.st, tc.host); got.saved != 0 || len(got.posted) != 0 || got.kicks != 0 {
			t.Errorf("%s: %+v: want nothing saved or posted", name, got)
		}
	}
}

// #6617: the worker's end of a builder start carries its last words, and
// /api/v1/work/end checks the end before giving the key's claims back; an
// end without check_silent checks nothing.
func TestWorkEndChecksSilentEnd(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	tokens, err := agenttoken.NewSigner(testKey)
	if err != nil {
		t.Fatal(err)
	}
	_, worker, err := tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "octo", 5, now)
	if err != nil {
		t.Fatal(err)
	}
	end := func(body func(key string) string) *silentHost {
		t.Helper()
		key, _, err := tokens.MakeStart(worker, "acme/app", "s-00aa", now)
		if err != nil {
			t.Fatal(err)
		}
		host := &silentHost{headAt: now.Add(-2 * time.Hour)}
		s := &Server{Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }, Tokens: tokens, Issued: &agenttoken.Registry{}}
		s.Launch.Store = &silentStarts{start: launcher.Start{ID: "s-00aa", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "changes", PR: 9, At: now.Add(-time.Hour), ClaimGranted: true}}
		s.ChangeHost = host
		s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) {
			cfg := config.Default()
			cfg.Handoff.OpenPullRequest = true // posting is opt-in
			return cfg, nil
		}}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/work/end", strings.NewReader(body(key)))
		r = r.WithContext(context.WithValue(r.Context(), keyClaimsKey{}, worker))
		w := httptest.NewRecorder()
		s.apiWorkEnd(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("work/end: %d %s", w.Code, w.Body)
		}
		return host
	}
	host := end(func(key string) string {
		return `{"token":"` + key + `","check_silent":true,"last_words":"I couldn't run the tests."}`
	})
	if got := host.bodies(); len(got) != 1 || !strings.Contains(got[0], "I couldn't run the tests.") {
		t.Fatalf("posted %q: want the builder's last words once", got)
	}
	if got := end(func(key string) string { return `{"token":"` + key + `"}` }).bodies(); len(got) != 0 {
		t.Fatalf("posted %q for an end that asked no check", got)
	}
}

// TestSilentEndCommentSaysWhatComesNext: the comment on a silent end says
// what Mergepace does next in each case: a strong builder after a light
// one, and after a strong one either another strong builder or a hold for a
// person (that depends on the count, so the comment names both).
func TestSilentEndCommentSaysWhatComesNext(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		review, strong bool
		want, not      string
	}{
		{"review, light builder", true, false, "Mergepace starts a stronger agent.", "another strong agent"},
		{"review, strong builder", true, true, "Mergepace starts another strong agent. If two stop this way", "starts a stronger agent"},
		{"CI fixer", false, false, "", "strong"},
	} {
		body := silentEndComment("I couldn't run the tests.", tc.review, tc.strong)
		if tc.want != "" && !strings.Contains(body, tc.want) {
			t.Errorf("%s: comment %q: want %q", tc.name, body, tc.want)
		}
		if strings.Contains(body, tc.not) {
			t.Errorf("%s: comment %q: must not say %q", tc.name, body, tc.not)
		}
	}
}

// skillsInPlaceApp is a server with two builder starts on acme/app
// (s-00000000e1 for no task, s-00000000e2 for #6) and one skill in force,
// reference 40 pinned at p1, saving receipts in refs.
func skillsInPlaceApp(t *testing.T) (*httptest.Server, *Server, *refsDB, *keptVersions) {
	t.Helper()
	site, app, db, _ := startInfoApp(t)
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000e1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", At: time.Now().Add(-time.Minute), Result: launcher.ResultPending},
		launcher.Start{ID: "s-00000000e2", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", Task: "#6", At: time.Now().Add(-time.Minute), Result: launcher.ResultPending})
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = []agentrules.Reference{skillBuild}
	}); err != nil {
		t.Fatal(err)
	}
	refs := &refsDB{repo: []store.StoredReference{
		{ID: 40, Level: store.RefLevelRepository, Repo: "acme/app", Org: "acme", Reference: skillBuild,
			Pinned: agentrules.Pinned{Pin: "p1", PinnedText: skillText("debugging"), State: agentrules.StatePinned}},
	}}
	kept := newKeptVersions()
	app.Launch.Store = mustReadDB{skillStartsDB{db, refs}, kept}
	app.keepRepoFacts("acme/app", true, 7)
	return site, app, refs, kept
}

// A worker's end reports the skills it put in place; each counts as
// received, for its own start only, and only at the version the start's
// task keeps (else the pin now). Anything else saves nothing (fails closed).
func TestSkillsInPlaceCountAsReceived(t *testing.T) {
	t.Parallel()
	_, app, refs, kept := skillsInPlaceApp(t)
	ctx := connectorCtx("octo", 1)
	inPlace := func(ctx context.Context, repo, start string, sk []inPlaceSkill) {
		noteSkillsInPlace(ctx, app.Launch.Store, func(ctx context.Context, repo string) ([]servedRef, error) { return app.servedRefs(ctx, repo, false) }, app.Log, app.Now(), repo, start, sk)
	}

	inPlace(ctx, "acme/app", "s-00000000e1", []inPlaceSkill{
		{ID: 40, Version: "p1"},  // saved
		{ID: 40, Version: "old"}, // not the version served
		{ID: 99, Version: "p1"},  // no such skill
	})
	inPlace(ctx, "acme/app", "s-00000000ff", []inPlaceSkill{{ID: 40, Version: "p1"}}) // unknown start
	if got := refs.receiptsOf(40); len(got) != 1 || got[0] != "start:s-00000000e1@p1" {
		t.Fatalf("receipts %v: want only the first start's own, at the served version", got)
	}
	if refs.receipts[0].How != store.ReadInPlace {
		t.Fatalf("saved as %q, want in place", refs.receipts[0].How)
	}

	// A task that keeps an older version counts that one, not the pin now.
	if _, err := kept.KeepReferenceVersions(ctx, "acme/app", mustReadUsedBy("#6"), []store.VersionUse{{ReferenceID: 40, Version: "old", Text: "x"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	inPlace(ctx, "acme/app", "s-00000000e2", []inPlaceSkill{{ID: 40, Version: "p1"}})
	if got := refs.receiptsOf(40); len(got) != 1 {
		t.Fatalf("receipts %v: the pin now isn't the version the task keeps", got)
	}
	inPlace(ctx, "acme/app", "s-00000000e2", []inPlaceSkill{{ID: 40, Version: "old"}})
	// The start was made for #6: it counts for #6 too, which #6's pull
	// request's merge check reads (mustReadLines).
	if got := refs.receiptsOf(40); len(got) != 3 || got[1] != "start:s-00000000e2@old" || got[2] != "task:#6@old" {
		t.Fatalf("receipts %v: want the kept version saved, for the start and its task", got)
	}
}

// #1365: a worker reports the skills it put in place before its agent
// starts, with that start's own key, so the receipt is saved while the
// run goes on (can_merge reads receipts). The same checks hold as at the
// end; a worker key, a malformed report and an ended start's key save
// nothing; the end's report of the same skill keeps the same receipt.
func TestWorkSkillsReportedAtStart(t *testing.T) {
	t.Parallel()
	site, app, refs, _ := skillsInPlaceApp(t)
	if app.Tokens == nil {
		app.Tokens, _ = agenttoken.NewSigner(testKey)
	}
	worker, wc, err := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "octo", 1, app.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(wc, app.Now())
	start, sc, err := app.Tokens.MakeStart(wc, "acme/app", "s-00000000e1", app.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(sc, app.Now())

	report := `{"skills_in_place":[{"id":40,"version":"p1"},{"id":40,"version":"old"},{"id":99,"version":"p1"}]}`
	if code, out := post(t, site.URL+"/api/v1/work/skills", start, report); code != http.StatusOK || out["status"] != "noted" {
		t.Fatalf("report at start: %d %v", code, out)
	}
	if got := refs.receiptsOf(40); len(got) != 1 || got[0] != "start:s-00000000e1@p1" {
		t.Fatalf("receipts while the run goes on %v: want the start's own, at the served version", got)
	}
	if refs.receipts[0].How != store.ReadInPlace {
		t.Fatalf("saved as %q, want in place", refs.receipts[0].How)
	}
	for name, tc := range map[string]struct{ key, body string }{
		"worker key":  {worker, report},
		"no skills":   {start, `{"skills_in_place":[]}`},
		"not JSON":    {start, `skills`},
		"no such key": {"nope", report},
	} {
		if code, _ := post(t, site.URL+"/api/v1/work/skills", tc.key, tc.body); code == http.StatusOK {
			t.Errorf("%s: answered 200", name)
		}
	}
	if got := refs.receiptsOf(40); len(got) != 1 {
		t.Fatalf("receipts %v: a refused report saved one", got)
	}

	// The end reports the same skill again, with the worker key: the same
	// receipt (one row in the store, whose key is repository, run,
	// reference and version; this fake keeps both writes).
	end := `{"token":"` + start + `","skills_in_place":[{"id":40,"version":"p1"}]}`
	if code, out := post(t, site.URL+"/api/v1/work/end", worker, end); code != http.StatusOK {
		t.Fatalf("end: %d %v", code, out)
	}
	keys := map[string]bool{}
	for _, r := range refs.receipts {
		keys[r.Repo+"|"+r.Run+"|"+r.Version+"|"+strconv.FormatInt(r.ReferenceID, 10)] = true
	}
	if len(keys) != 1 || len(refs.receipts) != 2 {
		t.Fatalf("receipts %v: want the end's report (sent with the worker key) saved, as the same receipt as the start's", refs.receipts)
	}

	// The start ended: its key reports nothing more.
	n := len(refs.receipts)
	if code, _ := post(t, site.URL+"/api/v1/work/skills", start, report); code == http.StatusOK || len(refs.receipts) != n {
		t.Fatalf("an ended start's key: %d, receipts %v", code, refs.receipts)
	}

	// An older worker reports only at the end, which counts as before.
	old, oc, err := app.Tokens.MakeStart(wc, "acme/app", "s-00000000e2", app.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(oc, app.Now())
	if code, out := post(t, site.URL+"/api/v1/work/end", worker, `{"token":"`+old+`","skills_in_place":[{"id":40,"version":"p1"}]}`); code != http.StatusOK {
		t.Fatalf("older worker's end: %d %v", code, out)
	}
	if got := refs.receiptsOf(40); !slices.Contains(got, "start:s-00000000e2@p1") {
		t.Fatalf("receipts %v: the end alone counts", got)
	}
}
