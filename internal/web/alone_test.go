package web

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Alerts Mergepace can't read hold a change as an open one does, and only when
// nothing else holds it does the check say so (T1-22): they never count as safe.
func TestAlertsOffIsTheReason(t *testing.T) {
	t.Parallel()
	const list = `[{"number":1,"state":"open","security_advisory":{"severity":"high"}}]`
	for name, tc := range map[string]struct {
		alerts, file        string
		allowed, alertsHold bool
	}{
		"read, none open":        {file: "web/a.go", allowed: true},
		"off":                    {alerts: "403", file: "web/a.go", alertsHold: true},
		"off, and a risky file":  {alerts: "403", file: "Makefile"},
		"one is open":            {alerts: list, file: "web/a.go"},
		"read, and a risky file": {file: "Makefile"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h := checkSite(t, "", "")
			h.mu.Lock()
			h.alerts, h.files = tc.alerts, `[{"filename":"`+tc.file+`"}]`
			h.mu.Unlock()
			fast, _ := mergerule.Preset("tests_pass")
			if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &fast }); err != nil {
				t.Fatal(err)
			}
			app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }
			ans, err := app.decideMerge(context.Background(), "acme/app", 42)
			if err != nil {
				t.Fatal(err)
			}
			if ans.Allowed != tc.allowed || ans.alertsHold != tc.alertsHold {
				t.Errorf("allowed %v, held by alerts %v; want %v, %v (%s: %s)", ans.Allowed, ans.alertsHold, tc.allowed, tc.alertsHold, ans.Name, ans.Why)
			}
			if title := app.checkRun(ans).Output.Title; strings.Contains(title, "turn on security alerts") != tc.alertsHold {
				t.Errorf("the check says %q", title)
			}
		})
	}
}

// aloneServer is overviewServer where people can approve, and no reviewer
// agent is connected while #1 to #3, opened by ann, wait for one.
func aloneServer(t *testing.T, people ...string) *Server {
	t.Helper()
	s := overviewServer(t)
	s.approversFn = func(context.Context, string, string) ([]string, error) { return people, nil }
	s.approversBesides(t.Context(), overviewRepo, "ann", nil) // pages read it from the cache
	s.plans.Note(overviewRepo, agentplan.Make(agentplan.Facts{RulesAskReviewer: true, Waiting: []agentplan.Review{{Reviewers: 1}}}), overviewNow)
	return s
}

// seedHeld is a saved decision for #n that asks for kind, held by alerts that
// can't be read or not.
func seedHeld(s *Server, n int, kind string, alerts bool) {
	f := mergerule.Facts{CI: mergerule.Passing, CIState: "passing"}
	if alerts {
		f.Alerts = -1
	}
	seedDecision(s, n, f, mergerule.Decision{Outcome: mergerule.Outcome{Kind: kind}}, nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.merges[strings.ToLower(overviewRepo)+"#"+ovNum(n)].ans.alertsHold = alerts
}

func annsPulls(ns ...int) (out []github.PullRequest) {
	for _, n := range ns {
		p := pull(n, "Change "+ovNum(n))
		p.User.Login = "ann"
		out = append(out, p)
	}
	return out
}

// needTitles are the rows of Needs you with their buttons' links.
func needTitles(d liveData) (out []string) {
	for _, r := range d.NeedRows() {
		out = append(out, r.Title)
	}
	return out
}

// What a person alone can't approve asks for the one thing that frees it, once
// for every change it holds, and never for an approval they can't give.
func TestNeedsYouNamesTheCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	noReviewer := stuckLine{Item: stuck.Item{Kind: stuck.Kinds[0], Ref: "PR #1", Refs: []string{"PR #1", "PR #2"}, Fix: stuck.NoReviewerFix}}

	t.Run("alerts are off", func(t *testing.T) {
		t.Parallel()
		s := aloneServer(t, "ann", "bob")
		for n := 1; n <= 4; n++ {
			seedHeld(s, n, mergerule.People, true)
		}
		seedHeld(s, 5, mergerule.People, false)
		o := s.overviewOf(ctx, overviewRepo, neutral(annsPulls(1, 2, 3, 4, 5)), false, nil)
		if len(o.ForYou) != 1 || o.ForYou[0].Number != 5 {
			t.Errorf("asks to approve %+v, want #5 alone", o.ForYou)
		}
		n := o.SetupNeed
		if n == nil || n.Action != "Turn on security alerts" || n.Text != "#1, #2, #3 and 1 more wait, because they are off on GitHub" ||
			n.Href != "https://github.com/"+overviewRepo+"/settings/security_analysis" || o.SetupReq == 0 || o.SetupTodo == 0 {
			t.Fatalf("need %+v, %d required", n, o.SetupReq)
		}
		p := o.Pulls[0]
		if p.Next != alertsOffText || p.Needs != "waits until security alerts are on" || workPullNote(p, false) != p.Needs {
			t.Errorf("#1: next %q, needs %q", p.Next, p.Needs)
		}
		a := p.causeAction(overviewRepo)
		if len(a.Buttons) != 1 || a.Buttons[0].Label != "Turn them on in GitHub" || a.Buttons[0].Href != n.Href || !strings.Contains(a.Line, "Turn them on there") {
			t.Errorf("its page's card: %+v", a)
		}
		if got := needTitles(liveData{Repo: overviewRepo, Over: o}); len(got) != 2 {
			t.Errorf("Needs you: %q, want the alerts and #5", got)
		}
	})

	t.Run("no reviewer, and nobody else", func(t *testing.T) {
		t.Parallel()
		s := aloneServer(t, "ann")
		for n := 1; n <= 2; n++ {
			seedHeld(s, n, mergerule.ReviewerAgent, false)
		}
		o := s.overviewOf(ctx, overviewRepo, neutral(annsPulls(1, 2)), false, nil)
		n := o.SetupNeed
		if n == nil || n.Action != "Connect a reviewer" || n.Text != "#1 and #2 wait for one, and nobody else here can approve them" || n.Href != "/r/"+overviewRepo+"/agents?open=addagent&role=reviewer" {
			t.Fatalf("need %+v", n)
		}
		if a := o.Pulls[0].causeAction(overviewRepo); len(a.Buttons) != 2 || a.Buttons[1].Href != mergingAt(overviewRepo, "level") {
			t.Errorf("its page's card: %+v", a)
		}
		// The same said twice, minutes later, is said once.
		if got := o.withoutCauses([]stuckLine{noReviewer, {Item: stuck.Item{Ref: "PR #1"}}}); len(got) != 1 || got[0].Fix != "" {
			t.Errorf("lines %+v", got)
		}
	})

	t.Run("no reviewer, and bob can approve", func(t *testing.T) {
		t.Parallel()
		s := aloneServer(t, "ann", "bob")
		seedHeld(s, 1, mergerule.ReviewerAgent, false)
		o := s.overviewOf(ctx, overviewRepo, neutral(annsPulls(1)), false, nil)
		if o.Pulls[0].Cause != "" || o.needOfCause() != nil || len(o.withoutCauses([]stuckLine{noReviewer})) != 1 {
			t.Errorf("cause %q, want none", o.Pulls[0].Cause)
		}
	})
}

// Setup's Security alerts card has the button that turns them on.
func TestSetupAlertsButton(t *testing.T) {
	t.Parallel()
	got := cardActions("https://github.com", "acme/app", "", setupcheck.Row{Key: setupcheck.KeyAlerts, State: setupcheck.Problem}, setupCan{})
	if len(got) != 1 || got[0].Href != "https://github.com/acme/app/settings/security_analysis" {
		t.Errorf("actions %+v", got)
	}
}

// The reviewer's Add an agent names only ways whose review counts, and a first
// run with no reviewer says who reads a change until there is one.
func TestConnectAReviewerAlone(t *testing.T) {
	t.Parallel()
	_, _, app := doneApp(t, "admin", requiredDone(), true, true)
	d := &pageData{Repo: "acme/app", TokensOn: true, ConnectorURL: "https://mp.example/mcp"}
	ways := func(role string) (out []string) {
		for _, n := range app.allNamedAgents(d, &addAgentsData{For: role, Routine: &routineForm{}}) {
			for _, w := range n.Ways {
				out = append(out, w.Value)
			}
		}
		return out
	}
	all, reviews := strings.Join(ways(""), " "), strings.Join(ways("reviewer"), " ")
	for _, w := range []string{howSignIn, howConnector, howAssign} {
		if !strings.Contains(all, w) || strings.Contains(reviews, w) {
			t.Errorf("way %q: a builder's %q, a reviewer's %q", w, all, reviews)
		}
	}
	if !strings.Contains(reviews, howComputer) || !strings.Contains(reviews, howCI) {
		t.Errorf("a reviewer's ways: %q", reviews)
	}

	site, _, h, _, _ := firstApp(t)
	h.installed.Store(true)
	browser, _ := signIn(t, site, "good")
	if body := pageOK(t, browser, site.URL+"/start?repo=acme/app&step=careful"); !strings.Contains(body, "No reviewer agent is connected, so a person approves") {
		t.Errorf("the careful step doesn't say who reads a change\n%s", body)
	}
}

var pickedRe = regexp.MustCompile(`<input type="(?:radio|checkbox)"[^>]* checked`)

// While the settings can't be read, a panel shows no choice as picked and no
// row names one (T1-09): the default would read as somebody's own pick.
func TestPanelUnreadPicksNothing(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	for _, id := range []string{"who", "level", "z_land"} {
		if !pickedRe.MatchString(p.open(id)) {
			t.Errorf("%s, read: nothing is picked", id)
		}
	}
	p.app.SettingsReady = func() bool { return false }
	for _, id := range []string{"who", "level", "z_land"} {
		body := p.open(id)
		if pickedRe.MatchString(body) || !strings.Contains(body, "Saved settings are still loading.") {
			t.Errorf("%s, not read:\n%s", id, body)
		}
	}
	_, _, page := p.hx(http.MethodGet, "/r/acme/app/merging", nil)
	if n := strings.Count(page, "Can't be read just now"); n < 3 {
		t.Errorf("Merging says %d times that a row can't be read\n%s", n, page)
	}
	p.app.SettingsReady = nil
	if code, _, _ := p.hx(http.MethodGet, "/r/acme/app/panel/who", nil); code != http.StatusOK || !pickedRe.MatchString(p.open("who")) {
		t.Errorf("read again: %d", code)
	}
}

// The list failing says nothing about a task's files.
func TestNamesNoFilesUnread(t *testing.T) {
	t.Parallel()
	app, h := checkSite(t, "", "")
	h.mu.Lock()
	h.tasks = "error"
	h.mu.Unlock()
	if _, err := app.Router.NoPathsKnown(t.Context(), "acme/app", "#12"); err == nil || errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	if namesNoFiles(t.Context(), app, "acme/app", "#12") {
		t.Error("a list that can't be read names no files")
	}
}
