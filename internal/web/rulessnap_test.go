package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// savedRules saves facts for acme/app, read at at.
func saveRulesFacts(t *testing.T, st PageSnapStore, d rulesPageFacts, at time.Time) {
	t.Helper()
	data, err := encodeRulesFacts(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SavePageSnap(context.Background(), "acme/app", "rules", data, at); err != nil {
		t.Fatal(err)
	}
}

// rulesSnapSite is a signed-in site whose Rules facts are saved in st, with
// the person's access kept and the code host held from now on.
func rulesSnapSite(t *testing.T, st PageSnapStore, d func(policy mergerule.Policy) rulesPageFacts, age time.Duration) (string, *Server, *http.Client, *heldHost) {
	t.Helper()
	srv, app, _, c := signedInMergeSite(t)
	app.KeepPageSnaps(st)
	app.rulesWait = noWait
	inner := app.GitHub.HTTP.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	host := &heldHost{inner: inner, release: make(chan struct{}), armed: make(chan struct{})}
	t.Cleanup(func() {
		select {
		case <-host.release: // the test let the calls go
		default:
			close(host.release)
		}
		app.WaitRulesReads()
	})
	app.GitHub.HTTP.Transport = host
	// The person's access is kept from an earlier page.
	if code, _ := get(t, c, srv.URL+"/r/acme/app/agents"); code != http.StatusOK {
		t.Fatalf("warming: %d", code)
	}
	app.WaitTeamReads()
	app.WaitRulesReads()
	app.rulesSnapFacts.Mu.Lock()
	app.rulesSnapFacts.M = nil // only what is saved counts
	app.rulesSnapFacts.Mu.Unlock()
	policy := app.policyWithFound(context.Background(), "acme/app", policyOf(t, app, "acme/app"))
	saveRulesFacts(t, st, d(policy), time.Now().Add(-age))
	close(host.armed)
	return srv.URL, app, c, host
}

// With saved facts and a git host that doesn't answer, Rules shows the saved
// list with its age at once, and doesn't wait for the host.
func TestRulesShowsSavedPullRequestsWhileTheGitHostIsSlow(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	base, app, c, _ := rulesSnapSite(t, st, func(p mergerule.Policy) rulesPageFacts {
		return rulesPageFacts{Policy: p, PRs: rulesPRList{Total: 1, Rows: []rulesPR{{Number: 77, Title: "Saved change", Text: "Merges after CI passes"}}}}
	}, 15*time.Minute)
	code, b := get(t, c, base+"/r/acme/app/rules")
	if code != http.StatusOK {
		t.Fatalf("rules: %d\n%s", code, b)
	}
	for _, want := range []string{"Saved change", "Merges after CI passes", "Updated 15 minutes ago · updating", `hx-get="/r/acme/app/rules?refreshed=1"`} {
		if !strings.Contains(b, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(b, "Updating the rest from") || strings.Contains(b, "Reading your open pull requests") {
		t.Error("the page says it is still reading")
	}
	_ = app
}

// A copy with an empty memory answers from the database.
func TestRulesNewCopyAnswersFromTheDatabase(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	saveRulesFacts(t, st, rulesPageFacts{PRs: rulesPRList{Total: 1}}, time.Now().Add(-time.Hour))
	_, app, _, _ := signedInMergeSite(t)
	app.KeepPageSnaps(st)
	v := app.rulesSnapFor(nil, "acme/app")
	if !v.Has || v.PRs.Total != 1 || !strings.Contains(v.Updated, "Updated 1 hour ago") {
		t.Errorf("facts %+v", v)
	}
	app.WaitRulesReads()
}

// A list decided under other rules than the ones shown is never drawn: the
// page says it is reading them (nothing looser than what is saved).
func TestRulesSavedListNeedsTheSameRules(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	base, _, c, _ := rulesSnapSite(t, st, func(p mergerule.Policy) rulesPageFacts {
		p.Reviewers = append(p.Reviewers, "someone-else")
		return rulesPageFacts{Policy: p, PRs: rulesPRList{Total: 1, Rows: []rulesPR{{Number: 78, Title: "Old rules row", Text: "Merges now"}}}}
	}, 15*time.Minute)
	_, b := get(t, c, base+"/r/acme/app/rules")
	if strings.Contains(b, "Old rules row") || strings.Contains(b, "Merges now") {
		t.Errorf("a list decided under other rules is shown:\n%s", b)
	}
	if !strings.Contains(b, "Reading your open pull requests from") {
		t.Errorf("the page doesn't say it is reading them:\n%s", b)
	}
}

// Only a plain load is answered from the saved list: saves, "Show all" and
// a named part read fresh. A read that couldn't list the pull requests is
// not saved.
func TestRulesSavedListOnlyForPlainLoads(t *testing.T) {
	t.Parallel()

	for url, want := range map[string]bool{
		"/r/acme/app/rules":             true,
		"/r/acme/app/rules?refreshed=2": true,
		"/r/acme/app/rules?all=1":       false,
		"/r/acme/app/rules?saved=rules": false,
		"/r/acme/app/rules?open=more":   false,
	} {
		r := httptest.NewRequest(http.MethodGet, url, nil)
		if got := plainRulesLoad(r); got != want {
			t.Errorf("GET %s: %v, want %v", url, got, want)
		}
	}
	if plainRulesLoad(httptest.NewRequest(http.MethodPost, "/r/acme/app/rules", nil)) {
		t.Error("a save is answered from the saved list")
	}
	if rulesSnap.keep(rulesPageFacts{PRs: rulesPRList{Err: true}}) {
		t.Error("a failed list is kept")
	}
	// Without a visit's saved facts in the context (a save, Undo, a fresh
	// build) nothing is taken from them.
	_, app, _, _ := signedInMergeSite(t)
	if l, _ := app.rulesSavedPRs(context.Background(), "acme/app", mergerule.Policy{}); l != nil {
		t.Error("an action used the saved list")
	}
}

// #1028: after a pause this copy's own list is drawn at once too, with its
// age, instead of waiting for a build whose reads are due again.
func TestRulesOwnListAfterAPause(t *testing.T) {
	t.Parallel()

	_, app, _, _ := signedInMergeSite(t)
	own := func(age time.Duration) *rulesSnapView {
		app.WaitRulesReads()
		app.rulesSnapFacts.Mu.Lock()
		app.rulesSnapFacts.M = map[string]*snapSlot[rulesPageFacts]{"acme/app": {D: rulesPageFacts{PRs: rulesPRList{Total: 1}}, Has: true, At: time.Now().Add(-age)}}
		app.rulesSnapFacts.Mu.Unlock()
		return app.rulesSnapFor(nil, "acme/app")
	}
	if v := own(10 * time.Second); v.Has {
		t.Errorf("a list from moments ago isn't built again: %+v", v)
	}
	// Always with a refresh to come, also while the list still counts as
	// current (rulesFresh).
	for age, says := range map[time.Duration]string{90 * time.Second: "Updated 1 minute ago · updating", 5 * time.Minute: "Updated 5 minutes ago · updating"} {
		if v := own(age); !v.Has || !v.Updating || v.PRs.Total != 1 || v.Updated != says {
			t.Errorf("after %v: %+v", age, v)
		}
	}
	app.WaitRulesReads()
}

// #1028: with no role kept for the person (it is kept permTTL), Rules reads
// it and draws the saved list, rather than building the page.
func TestRulesSavedListWaitsForTheRole(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	srv, app, _, c := signedInMergeSite(t)
	app.KeepPageSnaps(st)
	app.rulesWait = noWait
	if code, _ := get(t, c, srv.URL+"/r/acme/app/agents"); code != http.StatusOK {
		t.Fatalf("warming: %d", code)
	}
	app.WaitTeamReads()
	app.WaitRulesReads()
	policy := app.policyWithFound(context.Background(), "acme/app", policyOf(t, app, "acme/app"))
	saveRulesFacts(t, st, rulesPageFacts{Policy: policy, PRs: rulesPRList{Total: 1, Rows: []rulesPR{{Number: 77, Title: "Saved change", Text: "Merges after CI passes"}}}}, time.Now().Add(-15*time.Minute))
	app.rulesSnapFacts.Mu.Lock()
	app.rulesSnapFacts.M = nil
	app.rulesSnapFacts.Mu.Unlock()
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules"); !strings.Contains(b, "Saved change") {
		t.Fatalf("not the saved list:\n%s", b)
	}
	app.WaitRulesReads()
}

// The page's own request for the rest is never answered with the kept list
// again: it would use up its tries before the new one is there.
func TestRulesRefreshIsNotTheSavedListAgain(t *testing.T) {
	t.Parallel()

	base, app, c, host := rulesSnapSite(t, &MemoryPageSnaps{}, func(p mergerule.Policy) rulesPageFacts {
		return rulesPageFacts{Policy: p, PRs: rulesPRList{Total: 1, Rows: []rulesPR{{Number: 77, Title: "Saved change", Text: "Merges after CI passes"}}}}
	}, 15*time.Minute)
	if _, b := get(t, c, base+"/r/acme/app/rules"); !strings.Contains(b, "Saved change") {
		t.Fatalf("the saved list isn't shown first:\n%s", b)
	}
	app.rulesWait = 0 // as long as the page waits
	close(host.release)
	if _, b := get(t, c, base+"/r/acme/app/rules?refreshed=1"); strings.Contains(b, "Saved change") {
		t.Fatalf("the refresh shows the saved list again:\n%s", b)
	}
}
