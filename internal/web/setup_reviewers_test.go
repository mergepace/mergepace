package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// When two reviewer runs in a row got no approval key, Setup says that
// instead of "make a reviewer key" (#2453).
func TestSetupReviewersNoKey(t *testing.T) {
	t.Parallel()
	site, app := connectorApp(t, "admin")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{"l-aa01": {ID: "l-aa01", Repo: "acme/app", Role: launcher.RoleReviewer}}}
	app.Launch.Store = db
	keepHold(app, "acme/app", map[string]dispatch.CantApprove{"l-aa01": dispatch.CantApproveNoKey})
	browser, _ := signIn(t, site, "good")
	_, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup")
	if !strings.Contains(body, `id="setup-`+keyReviewerNoKey+`"`) || !strings.Contains(body, "last two runs got no approval key") || strings.Contains(body, "Make a reviewer key") || !strings.Contains(body, "use a second reviewer account") {
		t.Fatalf("want the no-key card only\n%s", body)
	}
	if strings.Count(body, `href="/r/acme/app/agents?open=keys"`) != 1 || !strings.Contains(body, ">2 left<") {
		t.Fatalf("want one link to Team and one problem counted\n%s", body)
	}
}

// Setup says, once and with one link to Team, when a launcher's
// reviewer runs sign in as the builders' account, so their approvals are
// refused (#1901), and counts it in the tab's badge. Nothing shows while
// they approve with a reviewer key.
func TestSetupReviewersOnBuildersAccount(t *testing.T) {
	t.Parallel()
	const msg = "Reviewers run as octo, the same account as builders, so pull requests that need 2 reviewer agents never get them. Pick another account for Reviewer · strong."
	const note = "Sign in there with the other GitHub account and save the reviewer routine: it runs as whoever saves it."
	for _, refused := range []bool{true, false} {
		site, app := connectorApp(t, "admin")
		app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
		now := time.Now()
		db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
		for _, id := range []string{"aa01", "aa02"} { // two launchers: one card
			db.saved["l-"+id] = launcher.Launcher{ID: "l-" + id, Repo: "acme/app", Role: launcher.RoleReviewer, RunsAs: "octo", Tier: "strong"}
			db.starts = append(db.starts, launcher.Start{ID: "s-" + id, Repo: "acme/app", LauncherID: "l-" + id, Role: launcher.RoleReviewer,
				At: now.Add(-time.Hour), CalledIn: now.Add(-time.Hour), MCPID: 42})
			kind := events.Approved // with a reviewer key, though it called in through the connector
			if refused {
				kind = events.ApproveRefused
			}
			app.Events.Add(events.Event{At: now.Add(-time.Minute), Repo: "acme/app", Kind: kind, PR: 7, Agent: "octo/reviewer-s-" + id, MakerID: 42})
		}
		app.Launch.Store = db
		browser, _ := signIn(t, site, "good")
		_, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup")
		if !refused {
			if strings.Contains(body, "setup-"+keyReviewerAccount) {
				t.Fatalf("the card shows while the reviewers approve with a key\n%s", body)
			}
			continue
		}
		if strings.Count(body, msg) != 1 || strings.Count(body, note) != 1 || strings.Count(body, `href="/r/acme/app/agents?open=addagent"`)+strings.Count(body, `href="/r/acme/app/agents?open=addagent&amp;from=start"`) != 2 /* the card and step 5; step 2 asks a question first */ {
			t.Fatalf("want the message and the note once with one link to Add an agent\n%s", body)
		}
		for _, old := range []string{"Make a reviewer key", "Use my account for the reviewer connections", "Open Agents"} {
			if strings.Contains(body, old) {
				t.Fatalf("the card still says %q\n%s", old, body)
			}
		}
		inOrder(t, body, "Waiting for you", `id="setup-`+keyReviewerAccount+`"`, "Make reviewer approvals count", msg, "Pick an account")
		if !strings.Contains(body, ">2 left<") {
			t.Fatalf("the badge doesn't count it\n%s", body)
		}
	}
}

// #1778: while a merge rule needs 2 or more reviewer agents and no reviewer
// other than Mergepace's own starts can approve, Setup shows a step to fix,
// with links to Team and the Rules page. A reviewer key (not a
// builder's, not a reviewer worker key, whose runs are Mergepace's starts,
// listing the repository first or second, not another repository's) or a
// trusted reviewer account makes it done.
// Rules needing 1 show nothing.
func TestSetupReviewersStartsCountAsOne(t *testing.T) {
	t.Parallel()
	const title = "A merge rule needs 2 reviewer agents, but Mergepace&#39;s own starts count as one"
	const done = "Your merge rules can get their reviewer agents"
	for _, c := range []struct {
		name    string
		most    int
		key     string // "", "reviewer", "builder", "worker", "worker2" (listing it second), "other" (another repository's)
		trusted bool
		want    string // "problem", "done" or "none"
	}{
		{"one reviewer agent", 1, "", false, "none"},
		{"two, no other reviewer", 2, "", false, "problem"},
		{"two, a builder's key", 2, "builder", false, "problem"},
		{"two, a reviewer worker key", 2, "worker", false, "problem"},
		{"two, a reviewer worker key listing it second", 2, "worker2", false, "problem"},
		{"two, a reviewer key", 2, "reviewer", false, "done"},
		{"two, another repository's reviewer key", 2, "other", false, "problem"},
		{"two, a trusted reviewer account", 2, "", true, "done"},
	} {
		site, app := connectorApp(t, "admin")
		app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
		app.Settings.Base.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: c.most}}
		if c.trusted {
			app.Settings.Base.Merge.Reviewers = []string{"review-bot[bot]"}
		}
		now := time.Now()
		app.Tokens, _ = agenttoken.NewSigner(testKey)
		switch c.key {
		case "reviewer", "builder":
			_, k, _ := app.Tokens.Make("acme/app", "octo", now)
			if c.key == "builder" {
				k.Role = agenttoken.RoleBuilder
			}
			app.Issued.Add(k, now)
		case "worker":
			_, k, _ := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleReviewer, "octo", 1, now)
			app.Issued.Add(k, now)
		case "worker2":
			// Found through Registry.LiveFor's listed keys, not byRepo.
			_, k, _ := app.Tokens.MakeWorker([]string{"acme/web", "acme/app"}, agenttoken.RoleReviewer, "octo", 1, now)
			app.Issued.Add(k, now)
			if !slices.ContainsFunc(app.Issued.LiveFor("acme/app", now), func(i agenttoken.Issued) bool { return i.Nonce == k.Nonce }) {
				t.Fatalf("%s: LiveFor doesn't list the key", c.name)
			}
		case "other":
			_, k, _ := app.Tokens.Make("acme/web", "octo", now)
			app.Issued.Add(k, now)
		}
		browser, _ := signIn(t, site, "good")
		_, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup")
		switch c.want {
		case "none":
			if strings.Contains(body, `id="setup-`+setupcheck.KeyReviewers+`"`) {
				t.Errorf("%s: the row shows\n%s", c.name, body)
			}
		case "problem":
			inOrder(t, body, `id="setup-`+setupcheck.KeyReviewers+`"`, title,
				`href="/r/acme/app/agents?open=addagent"`, `href="/r/acme/app/merging?open=level"`)
		case "done":
			// The done row names what counted (#2122).
			counted := "a second reviewer account"
			if c.trusted {
				counted = "a trusted reviewer account"
			}
			if strings.Contains(body, title) || !strings.Contains(body, done) ||
				!strings.Contains(body, "Mergepace&#39;s own starts count as one, and "+counted+" can approve here.") {
				t.Errorf("%s: want the done row naming %q\n%s", c.name, counted, body)
			}
		}
	}
}

// #2122: the reviewers row reads the merge rules as the merge decision
// does, not only the saved settings: a replaced repository's own saved
// rules aren't used, the server's are, and when those need 2 reviewer
// agents the row shows. While the repository's ID can't be read the rules
// can't be read either, and the row stays unknown.
func TestSetupReviewersReadsRulesInForce(t *testing.T) {
	t.Parallel()
	const title = "A merge rule needs 2 reviewer agents, but Mergepace&#39;s own starts count as one"
	site, app := connectorApp(t, "admin")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	app.Settings.Base.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}}
	h := &repoIDHost{}
	withRepoIDs(app, h)
	one := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 1}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.Host, st.RepoID = &one, app.GitHub.Host(), "42"
	saveWithID(t, app, h, st)
	browser, _ := signIn(t, site, "good")

	h.set("acme/app", "42")
	if _, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup"); strings.Contains(body, `id="setup-`+setupcheck.KeyReviewers+`"`) {
		t.Errorf("own rules need 1: the row shows\n%s", body)
	}
	h.set("acme/app", "43")
	if _, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup"); !strings.Contains(body, title) {
		t.Errorf("replaced, the server's rules need 2: no row\n%s", body)
	}
	if r := app.setupReviewers(context.Background(), "acme/app"); !r.Read || r.Most != 2 || r.Other || r.By != "" {
		t.Errorf("replaced: %+v", r)
	}
	h.set("acme/app", "")
	if r := app.setupReviewers(context.Background(), "acme/app"); r.Read {
		t.Errorf("ID unknown: %+v, want unknown", r)
	}
}

// #2367: one check asks For and then QuestionLabel; both labels come from
// one read of the repository's ID. QuestionLabel on its own reads it.
func TestSetupSettingsOneIDRead(t *testing.T) {
	t.Parallel()

	var reads atomic.Int32
	store := &settings.Store{Base: config.Default(), CurrentID: func(context.Context, string) (string, string) {
		reads.Add(1)
		return "github.com", "42"
	}}
	checker := SetupSettings{Store: store}
	if l, _ := checker.For("acme/app"); l != store.Base.Tasks.Label {
		t.Fatalf("label %q", l)
	}
	if q := checker.QuestionLabel("Acme/App"); q != store.Base.Tasks.QuestionLabel {
		t.Fatalf("question label %q", q)
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("%d reads of the ID for one check, want 1", n)
	}
	if q := checker.QuestionLabel("acme/app"); q != store.Base.Tasks.QuestionLabel || reads.Load() != 2 {
		t.Fatalf("on its own: question label %q, %d reads; want a read of its own", q, reads.Load())
	}
}

// For's read serves only the QuestionLabel right after it: never once it
// is older than setupReadKeep, nor for another store or repository.
func TestSetupReadMemo(t *testing.T) {
	t.Parallel()

	m := &setupReadMemo{}
	a, b := &settings.Store{}, &settings.Store{}
	now := time.Now()
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "asks"
	m.keep(a, "acme/app", cfg, true, now)
	if _, _, had := m.take(b, "acme/app", now); had {
		t.Fatal("another store's read")
	}
	if _, _, had := m.take(a, "acme/other", now); had {
		t.Fatal("another repository's read")
	}
	if got, ok, had := m.take(a, "ACME/app", now); !had || !ok || got.Tasks.QuestionLabel != "asks" {
		t.Fatalf("read %v %v %q", had, ok, got.Tasks.QuestionLabel)
	}
	if _, _, had := m.take(a, "acme/app", now); had {
		t.Fatal("a read used twice")
	}
	m.keep(a, "acme/app", cfg, true, now)
	if _, _, had := m.take(a, "acme/app", now.Add(setupReadKeep)); had {
		t.Fatal("a read too old")
	}
	for i := range setupReadMax + 5 {
		m.keep(a, fmt.Sprintf("acme/r%d", i), cfg, true, now)
	}
	if n := m.m.Len(); n > setupReadMax {
		t.Fatalf("%d reads held, over %d", n, setupReadMax)
	}
}

// #2383: the Setup row about reviewers on the builders' account shows only
// while a launcher is still held. A routine whose refused reviewer run took
// its start through start_info before it gave approval keys isn't (its next
// run gets one); a webhook whose run never asked start_info still is.
func TestSetupReviewersOnBuildersAccountOnlyHeld(t *testing.T) {
	t.Parallel()
	const msg = "Reviewers run as octo, the same account as builders"
	for _, withWebhook := range []bool{false, true} {
		site, app := connectorApp(t, "admin")
		app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
		app.Tokens, _ = agenttoken.NewSigner(testKey)
		app.CILogins = &fakeCIStore{used: map[string]bool{}}
		now := time.Now()
		db := newStartsDB()
		ks := withKeyStates(db)
		add := func(id, kind string, bind bool) {
			db.saved["l-"+id] = launcher.Launcher{ID: "l-" + id, Repo: "acme/app", Host: "github.com", RepoID: "4242", Kind: kind,
				Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer},
				RunsAs: "octo", RunsAsID: 42, CreatedBy: "octo", CreatedByID: 42}
			ks.addStart(launcher.Start{ID: "s-" + id, Repo: "acme/app", LauncherID: "l-" + id, Role: launcher.RoleReviewer,
				At: now.Add(-time.Hour), CalledIn: now.Add(-time.Hour), MCPID: 42})
			if bind {
				if ok, err := db.BindStart(context.Background(), "acme/app", "s-"+id, "account:42", ""); !ok || err != nil {
					t.Fatalf("bind: %v %v", ok, err)
				}
			}
			app.Events.Add(events.Event{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.ApproveRefused, PR: 7, Agent: "octo/reviewer-s-" + id, MakerID: 42})
		}
		add("aa01", "claude_code_task", true)
		if withWebhook {
			add("aa02", "webhook", false)
			// A launcher whose reviewer starts can get approval keys is
			// held only by two refused runs in a row (#3202).
			ks.addStart(launcher.Start{ID: "s-aa03", Repo: "acme/app", LauncherID: "l-aa02", Role: launcher.RoleReviewer,
				At: now.Add(-30 * time.Minute), CalledIn: now.Add(-30 * time.Minute), MCPID: 42})
			app.Events.Add(events.Event{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.ApproveRefused, PR: 8, Agent: "octo/reviewer-s-aa03", MakerID: 42})
		}
		app.Launch.Store = ks
		browser, _ := signIn(t, site, "good")
		_, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup")
		if got := strings.Contains(body, msg); got != withWebhook {
			t.Fatalf("with a held webhook %v: row shown %v\n%s", withWebhook, got, body)
		}
	}
}

// #2908: a reviewer routine that runs as no one gets no approval key, so
// Setup shows it with "Use my account for the reviewer connections". An
// admin's press gives it their login, account ID and makes them its
// maker; its next reviewer start's run gets a key from start_info, and
// the card goes at once. A launcher that runs as another login, and one
// that starts no reviewers, are left as they are.
func TestSetupUseMyAccountForReviewers(t *testing.T) {
	t.Parallel()
	site, app, db, browser, _ := runsAsSite(t)
	var kicked []string
	app.Launch.Kick = func(repo string) { kicked = append(kicked, repo) }
	const action = `action="/r/acme/app/setup/reviewers-run-as-me"`

	_, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup")
	inOrder(t, body, "Waiting for you", `id="setup-`+keyReviewerNoKey+`"`, "doesn&#39;t say which GitHub account its runs sign in as",
		action, "Use my account for the reviewer connections", "Open Agents")
	// Its handler answers a whole page, so the button stays a plain post
	// (no hx-post, #2981): the form in front of it has none.
	_, form, _ := strings.Cut(body, `id="setup-`+keyReviewerNoKey+`"`)
	form, _, _ = strings.Cut(form, "Use my account for the reviewer connections")
	if i := strings.LastIndex(form, "<form"); i < 0 || strings.Contains(form[i:], "hx-post") {
		t.Fatalf("the button's form posts with script:\n%s", form)
	}
	if l := db.saved["l-1"]; app.givesApprovalKey(l) {
		t.Fatal("l-1 gives approval keys before the press")
	}

	code, body := postPage(t, browser, site.URL, "/r/acme/app/setup/reviewers-run-as-me", nil)
	const done = "Done: Reviewer connection · standard now runs as octo. Their next reviews count. Not changed: Reviewer connection · strong runs as mallory; ask them, or remove the connection and add it again."
	if code != http.StatusOK || !strings.Contains(html.UnescapeString(body), done) {
		t.Fatalf("press: %d, want the answer %q\n%s", code, done, body)
	}
	if strings.Contains(body, `id="setup-`+keyReviewerNoKey+`"`) {
		t.Fatalf("the card is still there after the press\n%s", body)
	}
	if l := db.saved["l-1"]; l.RunsAs != "octo" || l.RunsAsID != 1 || l.CreatedBy != "octo" || l.CreatedByID != 1 || !app.givesApprovalKey(l) {
		t.Fatalf("l-1 after the press: %+v", l)
	}
	if l := db.saved["l-2"]; l.RunsAs != "mallory" || l.RunsAsID != 9 || l.CreatedBy != "mallory" || l.CreatedByID != 9 {
		t.Fatalf("another login's launcher changed: %+v", l)
	}
	if l := db.saved["l-3"]; l.RunsAs != "" || l.CreatedBy != "" {
		t.Fatalf("a builder launcher changed: %+v", l)
	}
	if len(kicked) != 1 || kicked[0] != "acme/app" {
		t.Fatalf("dispatcher kicked %v, want acme/app once", kicked)
	}
	if ans := startInfoAs(t, app, "s-00000000a1"); ans.ApprovalKey == "" {
		t.Fatal("the reviewer start got no approval key after the press")
	}
	// #2956: one Activity event for the launcher changed, with the admin as
	// who; none for the launchers left alone.
	runsAsEvents := func() []events.Event {
		var out []events.Event
		for _, e := range app.Events.Recent("acme/app", 100) {
			if e.Kind == events.LauncherRunsAsChanged {
				out = append(out, e)
			}
		}
		return out
	}
	if got := runsAsEvents(); len(got) != 1 || got[0].Launcher != "l-1" || got[0].Agent != "octo" ||
		got[0].Detail != describe(db.saved["l-1"])+": now runs as octo (was no one)" {
		t.Fatalf("runs-as events after the press: %+v, want one for l-1 by octo", got)
	}
	if got, want := eventText(runsAsEvents()[0]), "octo set a reviewer launcher to run as octo (was no one)"; got != want {
		t.Fatalf("Activity: %q, want %q", got, want)
	}

	// Pressed again: nothing changes, and it says so.
	code, body = postPage(t, browser, site.URL, "/r/acme/app/setup/reviewers-run-as-me", nil)
	if code != http.StatusOK || !strings.Contains(html.UnescapeString(body), "Not changed: Reviewer connection · strong runs as mallory") || strings.Contains(body, "Done:") {
		t.Fatalf("second press: %d\n%s", code, body)
	}
	if l := db.saved["l-1"]; l.RunsAs != "octo" || len(kicked) != 1 {
		t.Fatalf("second press changed something: %+v, kicked %v", l, kicked)
	}
	if got := runsAsEvents(); len(got) != 1 {
		t.Fatalf("second press recorded runs-as events: %+v", got)
	}
}

// #2908: someone who isn't an admin, or a press while GitHub can't say
// who is, changes nothing; nor does a call with an access key.
func TestSetupUseMyAccountRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		perm, want string
		code       int
	}{
		{"write", "Only the repository&#39;s admins can do this.", http.StatusForbidden},
		{"outage", "Couldn&#39;t check your access. Nothing changed. Try again in 1 minute.", http.StatusServiceUnavailable},
	} {
		site, app, db, browser, set := runsAsSite(t)
		app.Launch.Kick = func(string) { t.Errorf("%s: dispatcher kicked", tc.perm) }
		set(tc.perm)
		code, body := postPage(t, browser, site.URL, "/r/acme/app/setup/reviewers-run-as-me", nil)
		if code != tc.code || !strings.Contains(body, tc.want) {
			t.Fatalf("%s: %d, want %d with %q\n%s", tc.perm, code, tc.code, tc.want, body)
		}
		if l := db.saved["l-1"]; l.RunsAs != "" || l.RunsAsID != 0 || l.CreatedBy != "" || l.CreatedByID != 0 {
			t.Fatalf("%s: l-1 changed: %+v", tc.perm, l)
		}
		for _, e := range app.Events.Recent("acme/app", 100) {
			if e.Kind == events.LauncherRunsAsChanged {
				t.Fatalf("%s: a refused press recorded %+v", tc.perm, e)
			}
		}
	}

	site, _, db, _, _ := runsAsSite(t)
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/r/acme/app/setup/reviewers-run-as-me", nil)
	req.Header.Set("Authorization", "Bearer mpt_x")
	req.Header.Set("Origin", site.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 || db.saved["l-1"].RunsAs != "" {
		t.Fatalf("with an access key: %d, l-1 %+v", resp.StatusCode, db.saved["l-1"])
	}
}

// #2908: the card shows only while the launcher's newest reviewer run
// heard about had its approval refused: once one of its runs' approvals
// counted, or with a reviewer key whose approvals count, it goes. It never
// holds the launcher's starts.
func TestSetupReviewersWithoutRunsAs(t *testing.T) {
	t.Parallel()
	site, app, db, browser, _ := runsAsSite(t)
	if held := app.ReviewersCantApprove(context.Background(), "acme/app", []launcher.Launcher{db.saved["l-1"]}, db.starts); len(held) != 0 {
		t.Fatalf("a launcher without runs_as is held: %v", held)
	}
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.Approved, PR: 42, Agent: "octo/reviewer-s-00000000a1"})
	app.forgetSameAccount("acme/app")
	_, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup")
	if strings.Contains(body, `id="setup-`+keyReviewerNoKey+`"`) || strings.Contains(body, "reviewers-run-as-me") {
		t.Fatalf("the card shows after an approval counted\n%s", body)
	}
}

// #2948: a reviewer launcher without runs_as whose runs took their start
// through start_info as the builders' account, and were refused for it, is
// held after two such runs in a row, and Setup shows the card that fixes
// it ("Use my account for the reviewer connections"). A refusal of another
// account under a run's public name records nothing. Pressing the button
// gives the launcher runs_as, which lifts the hold.
func TestSetupHoldsReviewersWithoutRunsAs(t *testing.T) {
	t.Parallel()
	site, app, db, browser, _ := runsAsSite(t)
	l1 := func() []launcher.Launcher { return []launcher.Launcher{db.saved["l-1"]} }
	refusals := func() int {
		n := 0
		for _, e := range app.Events.KeptLonger("acme/app") {
			if e.Kind == events.ApproveRefused {
				n++
			}
		}
		return n
	}
	db.mu.Lock()
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000a2", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer,
		Rule: "review", PR: 43, Head: "def456", At: time.Now().Add(-30 * time.Second), Result: launcher.ResultSent})
	db.mu.Unlock()
	starts := func() []launcher.Start {
		st, _ := db.RecentStarts(context.Background(), "acme/app", time.Time{})
		return st
	}

	// The first run takes its start and is refused: one run isn't enough.
	startInfoAs(t, app, "s-00000000a1")
	app.approveRefusedByRun(connectorCtx("octo", 1), "acme/app", 42, "octo/reviewer-s-00000000a1", 1)
	if held := app.ReviewersCantApprove(context.Background(), "acme/app", l1(), starts()); len(held) != 0 {
		t.Fatalf("held after one refused run: %v", held)
	}
	// Another account refused under the second run's name, before and
	// after the run takes its start: nothing is recorded.
	before := refusals()
	app.approveRefusedByRun(connectorCtx("mallory", 9), "acme/app", 43, "mallory/reviewer-s-00000000a2", 9)
	startInfoAs(t, app, "s-00000000a2")
	app.approveRefusedByRun(connectorCtx("mallory", 9), "acme/app", 44, "mallory/reviewer-s-00000000a2", 9)
	if n := refusals(); n != before {
		t.Fatalf("another account's refusals were recorded: %d, want %d", n, before)
	}
	if held := app.ReviewersCantApprove(context.Background(), "acme/app", l1(), starts()); len(held) != 0 {
		t.Fatalf("held by another account's refusals: %v", held)
	}
	// The second run, as the account that took its start: held.
	app.approveRefusedByRun(connectorCtx("octo", 1), "acme/app", 43, "octo/reviewer-s-00000000a2", 1)
	if n := refusals(); n != before+1 {
		t.Fatalf("%d refusals, want %d", n, before+1)
	}
	if held := app.ReviewersCantApprove(context.Background(), "acme/app", l1(), starts()); held["l-1"] != dispatch.CantApproveSameAccount {
		t.Fatalf("after two refused runs: %v, want l-1 held", held)
	}
	app.forgetSameAccount("acme/app")
	_, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup")
	inOrder(t, body, `id="setup-`+keyReviewerNoKey+`"`, "doesn&#39;t say which GitHub account its runs sign in as",
		`action="/r/acme/app/setup/reviewers-run-as-me"`, "Use my account for the reviewer connections")
	if strings.Contains(body, `id="setup-`+keyReviewerAccount+`"`) {
		t.Fatalf("the reviewer-key card shows for a launcher that runs as no one\n%s", body)
	}

	// #3812: with the merge rule also asking for 2 reviewer agents, it is
	// still one card with one fix, not this one and "A merge rule needs 2".
	settleBackground(t, app)
	app.Settings.Base.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}}
	_, both := get(t, browser, site.URL+"/r/acme/app/setup?open=setup")
	if strings.Count(both, `id="setup-`+keyReviewerNoKey+`"`) != 1 || strings.Contains(both, `id="setup-`+setupcheck.KeyReviewers+`"`) {
		t.Fatalf("want the one runs-as card, not two\n%s", both)
	}
	settleBackground(t, app)
	app.Settings.Base.Merge = mergerule.Policy{}

	if code, body := postPage(t, browser, site.URL, "/r/acme/app/setup/reviewers-run-as-me", nil); code != http.StatusOK {
		t.Fatalf("press: %d\n%s", code, body)
	}
	if held := app.ReviewersCantApprove(context.Background(), "acme/app", l1(), starts()); len(held) != 0 {
		t.Fatalf("still held once the launcher runs as octo: %v", held)
	}
}

// For's read serves QuestionLabel only while it is younger than
// setupReadKeep on the server's clock (#5484): a fake clock moves it.
func TestSetupSettingsUsesServerClock(t *testing.T) {
	t.Parallel()

	var reads atomic.Int32
	store := &settings.Store{Base: config.Default(), CurrentID: func(context.Context, string) (string, string) {
		reads.Add(1)
		return "github.com", "42"
	}}
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	checker := SetupSettings{Store: store, Now: func() time.Time { return now }}
	checker.For("acme/app")
	now = now.Add(setupReadKeep + time.Second)
	checker.QuestionLabel("acme/app")
	if n := reads.Load(); n != 2 {
		t.Fatalf("%d reads, want 2: For's read is older than setupReadKeep on the fake clock", n)
	}
}
