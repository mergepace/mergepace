package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// #654: keys of one setup group count as one key for self-review. A
// reviewer key set up together with a builder key that claimed a task can't
// approve, under any name; an approval it made before stops counting once
// the builder key claims, and keeps its group after a restart (the key no
// longer held). A reviewer key from another approval (another machine)
// still counts, as before.
func TestSetupGroupKeysCantApproveEachOther(t *testing.T) {
	t.Parallel()

	srv, app, h, _ := signedInMergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	var asked []string
	app.KeyClaimed = func(_ context.Context, _, key string) (bool, error) {
		asked = append(asked, key)
		return false, nil
	}
	app.Router.Leases.OnEvent = app.ClaimEvent
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	now := time.Now()
	repos := []agenttoken.Repo{{Name: "acme/app"}}
	worker := func(role, group string) (string, agenttoken.Claims) {
		tok, c, err := app.Tokens.MakeWorkerInGroup(repos, role, "rev", 5, group, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := app.Issued.Add(c, now); err != nil {
			t.Fatal(err)
		}
		return tok, c
	}
	// startKey asks for a start of worker key w and returns its key and the
	// start ID the server made (it ignores one sent).
	startKey := func(w string) (string, string) {
		code, out := post(t, srv.URL+"/api/v1/work/start-key", w, `{"repo":"acme/app"}`)
		tok, _ := out["token"].(string)
		id, _ := out["start_id"].(string)
		if code != http.StatusOK || tok == "" || id == "" {
			t.Fatalf("start key: %d %v", code, out)
		}
		return tok, id
	}
	approve := func(key, agent string) (int, string) {
		code, out := post(t, srv.URL+"/api/v1/approve", key, `{"repo":"acme/app","pr":42,"agent":"`+agent+`","head":"abc123"}`)
		msg, _ := out["error"].(string)
		return code, msg
	}
	// approveStart approves as a new start of worker key w, named after the
	// start ID the server made unless name is given.
	approveStart := func(w, name string) (int, string) {
		key, id := startKey(w)
		if name == "" {
			name = "reviewer-" + id
		}
		return approve(key, name)
	}
	ask := func() map[string]any { app.forgetPR("acme/app", 42); _, out := canMerge(t, srv.URL, 42); return out }

	// One approval on one machine: a builder key and a reviewer key in one
	// setup group.
	const group = "grp-machine-1"
	bw, bc := worker(agenttoken.RoleBuilder, group)
	rw, rc := worker(agenttoken.RoleReviewer, group)
	if bc.SelfKey() != group || rc.SelfKey() != group {
		t.Fatalf("self keys: builder %q reviewer %q, want %q", bc.SelfKey(), rc.SelfKey(), group)
	}
	// Before the builder claims anything, the reviewer's approval counts.
	if code, msg := approveStart(rw, ""); code != http.StatusOK {
		t.Fatalf("reviewer before the builder claimed: %d %q", code, msg)
	}
	if got := app.Approvals.For("acme/app", 42, "abc123"); len(got) != 1 || got[0].Group != group || got[0].TokenNonce != rc.Nonce {
		t.Fatalf("stored approval: %+v, want token %s in group %s", got, rc.Nonce, group)
	}
	if out := ask(); out["allowed"] != true {
		t.Fatalf("after the reviewer approved: %v", out)
	}
	// The builder key's start claims a task: the claim is recorded under
	// the group, the reviewer's approval stops counting, and the reviewer
	// can't approve again, under any name.
	bkey, bid := startKey(bw)
	if code, out := post(t, srv.URL+"/api/v1/claim", bkey, `{"repo":"acme/app","agent":"builder-`+bid+`","task":"#9","paths":["x.go"]}`); code != http.StatusOK {
		t.Fatalf("claim: %d %v", code, out)
	}
	var held bool
	for _, e := range app.Events.Recent("acme/app", 10) {
		if e.Kind == events.ClaimGranted && e.Holder == group {
			held = true
		}
	}
	if !held {
		t.Fatalf("claim_granted not recorded under the setup group: %+v", app.Events.Recent("acme/app", 10))
	}
	if out := ask(); out["allowed"] != false {
		t.Fatalf("the reviewer's approval still counts after its group's builder claimed: %v", out)
	}
	for _, name := range []string{"", "someone-else"} {
		code, msg := approveStart(rw, name)
		if code != http.StatusConflict || !strings.Contains(msg, "one setup group") || !strings.Contains(msg, "Add the reviewer from another machine") {
			t.Fatalf("reviewer of the same group approving as %s: %d %q", name, code, msg)
		}
	}
	// After a restart only the saved log knows the claim (the keys are read
	// back from the database: an approval whose key can't be read doesn't
	// count, #1657): the stored approval still carries its group, which is
	// what the saved log is asked about.
	for _, l := range app.Router.Leases.Active("acme/app", time.Now()) {
		app.Router.Leases.Release(l.ID)
	}
	app.Events = &events.Log{}
	app.KeyClaimed = func(_ context.Context, _, key string) (bool, error) {
		asked = append(asked, key)
		return key == group, nil
	}
	asked = nil
	stored := app.Approvals.For("acme/app", 42, "abc123")
	var counted []string
	app.mergepaceApprovalsOn(context.Background(), "acme/app", 42, "abc123", nil, everyoneWrites, nil, func(a approvals.Approval) bool {
		counted = append(counted, a.Agent)
		return false
	})
	if len(counted) != 0 || len(stored) == 0 {
		t.Fatalf("after a restart, approvals of the group counted: %v (stored %+v)", counted, stored)
	}
	if len(asked) == 0 || asked[0] != group {
		t.Fatalf("saved log asked for %v, want the group %s", asked, group)
	}
	// A reviewer key from another approval (another machine) counts.
	app.KeyClaimed = func(_ context.Context, _, key string) (bool, error) { return key == group, nil }
	other, _ := worker(agenttoken.RoleReviewer, "")
	if code, msg := approveStart(other, "other-reviewer"); code != http.StatusOK {
		t.Fatalf("reviewer of another setup: %d %q", code, msg)
	}
	if out := ask(); out["allowed"] != true {
		t.Fatalf("after a reviewer of another setup approved: %v", out)
	}
}

// #654: a group's approvals count as one reviewer, however many keys of
// the group approve.
func TestSetupGroupCountsAsOneReviewer(t *testing.T) {
	t.Parallel()

	srv, app, h, _ := signedInMergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	now := time.Now()
	worker := func(group string) string {
		tok, c, err := app.Tokens.MakeWorkerInGroup([]agenttoken.Repo{{Name: "acme/app"}}, agenttoken.RoleReviewer, "rev", 5, group, now)
		if err != nil {
			t.Fatal(err)
		}
		app.Issued.Add(c, now)
		return tok
	}
	approve := func(w, agent string) {
		_, out := post(t, srv.URL+"/api/v1/work/start-key", w, `{"repo":"acme/app"}`)
		if code, out := post(t, srv.URL+"/api/v1/approve", out["token"].(string), `{"repo":"acme/app","pr":42,"agent":"`+agent+`","head":"abc123"}`); code != http.StatusOK {
			t.Fatalf("approve as %s: %d %v", agent, code, out)
		}
	}
	ask := func() map[string]any { app.forgetPR("acme/app", 42); _, out := canMerge(t, srv.URL, 42); return out }
	approve(worker("grp-one"), "reviewer-a")
	approve(worker("grp-one"), "reviewer-b")
	if out := ask(); out["allowed"] != false {
		t.Fatalf("two keys of one setup group counted as two reviewers: %v", out)
	}
	approve(worker(""), "reviewer-c")
	if out := ask(); out["allowed"] != true {
		t.Fatalf("a key of another setup didn't count: %v", out)
	}
}

// #654, without sign-in: a start key approves as its worker key (its
// SelfKey), as its claims are recorded. Several starts of one worker key
// count as one reviewer; once the log says the worker key claimed a task
// there, its starts can't approve and an earlier approval stops counting.
// Another worker key still counts.
func TestNoSignInStartKeysApproveAsTheirWorkerKey(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	claimed := ""
	var asked []string
	app.KeyClaimed = func(_ context.Context, _, key string) (bool, error) {
		asked = append(asked, key)
		return key == claimed, nil
	}
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	worker := func(role string) (string, agenttoken.Claims) {
		// No sign-in: nobody's login or account ID in the key.
		tok, c, err := app.Tokens.MakeWorkerInGroup([]agenttoken.Repo{{Name: "acme/app"}}, role, "", 0, "", now)
		if err != nil {
			t.Fatal(err)
		}
		if err := app.Issued.Add(c, now); err != nil {
			t.Fatal(err)
		}
		return tok, c
	}
	// startKey asks for a start of worker key w and returns its key and the
	// start ID the server made (it ignores one sent).
	startKey := func(w string) (string, string) {
		code, out := post(t, srv.URL+"/api/v1/work/start-key", w, `{"repo":"acme/app"}`)
		tok, _ := out["token"].(string)
		id, _ := out["start_id"].(string)
		if code != http.StatusOK || tok == "" || id == "" {
			t.Fatalf("start key: %d %v", code, out)
		}
		return tok, id
	}
	approve := func(key, agent string) (int, string) {
		code, out := post(t, srv.URL+"/api/v1/approve", key, `{"repo":"acme/app","pr":42,"agent":"`+agent+`","head":"abc123"}`)
		msg, _ := out["error"].(string)
		return code, msg
	}
	// approveStart approves as a new start of worker key w, named after the
	// start ID the server made unless name is given.
	approveStart := func(w, name string) (int, string) {
		key, id := startKey(w)
		if name == "" {
			name = "reviewer-" + id
		}
		return approve(key, name)
	}
	ask := func() map[string]any { app.forgetPR("acme/app", 42); _, out := canMerge(t, srv.URL, 42); return out }

	w1, c1 := worker(agenttoken.RoleReviewer)
	w2, _ := worker(agenttoken.RoleReviewer)
	// Two starts of one worker key: one reviewer (the second is told its
	// worker key already approved, under another name).
	if code, msg := approveStart(w1, ""); code != http.StatusOK {
		t.Fatalf("first start approving: %d %q", code, msg)
	}
	if got := app.Approvals.For("acme/app", 42, "abc123"); len(got) != 1 || got[0].Group != c1.Nonce {
		t.Fatalf("stored approval: %+v, want it under the access key %s", got, c1.Nonce)
	}
	if code, msg := approveStart(w1, ""); code != http.StatusConflict || !strings.Contains(msg, "already approved") {
		t.Fatalf("second start of the same access key approving: %d %q", code, msg)
	}
	if out := ask(); out["allowed"] != false {
		t.Fatalf("one access key counted as two reviewers: %v", out)
	}
	// A start of another worker key is the second reviewer.
	if code, msg := approveStart(w2, "other-reviewer"); code != http.StatusOK {
		t.Fatalf("another access key approving: %d %q", code, msg)
	}
	if out := ask(); out["allowed"] != true {
		t.Fatalf("after another access key approved: %v", out)
	}
	// The log says the first worker key claimed a task here: it is asked
	// about by the worker key (not a start's own key), its approval stops
	// counting, and its next start can't approve, under any name.
	claimed, asked = c1.Nonce, nil
	if out := ask(); out["allowed"] != false {
		t.Fatalf("the access key's approval still counts after it claimed: %v", out)
	}
	if !slices.Contains(asked, c1.Nonce) {
		t.Fatalf("the log was asked about %v, want the access key %s", asked, c1.Nonce)
	}
	for _, name := range []string{"", "someone-else"} {
		if code, msg := approveStart(w1, name); code != http.StatusConflict || !strings.Contains(msg, "under any name") {
			t.Fatalf("a start of the access key that claimed approving as %s: %d %q", name, code, msg)
		}
	}
}

// #654: a reviewer's peek (and start_info, through prTasks) says which
// tasks each waiting pull request closes, so a worker whose builder slot
// took one of them leaves the review to another worker.
func TestPeekSaysWhichTasksPullsClose(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	srv := serveApp(t, app)
	now := app.Now()
	tok, c, _ := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleReviewer, "", 0, now)
	app.Issued.Add(c, now)
	pull := strings.Replace(agentPull(1, "h1", -time.Hour), `"state":"open"`, `"state":"open","body":"Closes #9\nFixes mergepace:fix-main"`, 1)
	h.set(func() { h.pulls = []string{pull} })
	app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	code, out := post(t, srv.URL+"/api/v1/work/peek", tok, `{"repo":"acme/app","tier":"standard"}`)
	tasks, _ := out["pr_tasks"].(map[string]any)
	if code != http.StatusOK || out["work"] != true || fmt.Sprint(tasks["1"]) != "[#9 mergepace:fix-main]" {
		t.Fatalf("peek: %d %v", code, out)
	}
	if got := app.prTasks(context.Background(), "acme/app", []int{1, 2}); len(got) != 1 || !slices.Equal(got[1], []string{"#9", "mergepace:fix-main"}) {
		t.Fatalf("prTasks: %v", got)
	}
	if got := app.prTasks(context.Background(), "acme/app", []int{2}); len(got) != 0 {
		t.Fatalf("prTasks for a pull request that isn't open: %v", got)
	}
	// A pull request missing from the list is unknown, not "closes no task".
	if got := app.reviewTasks(context.Background(), launcher.Start{Repo: "acme/app", Role: launcher.RoleReviewer, PR: 2}); got != nil {
		t.Fatalf("reviewTasks for a pull request missing from the list: %v", *got)
	}
	if got := app.reviewTasks(context.Background(), launcher.Start{Repo: "acme/app", Role: launcher.RoleReviewer, PR: 1}); got == nil || len(*got) != 2 {
		t.Fatalf("reviewTasks for a listed pull request: %v", got)
	}
}
