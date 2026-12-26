package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

func TestHowItWorksShowsForNewAccountAndHidesAfterAgentMerge(t *testing.T) {
	t.Parallel()

	site, s, h, _, setup := firstApp(t)
	h.installed.Store(true)
	setup.set(labelThereRow)
	browser, _ := signIn(t, site, "good")
	for _, path := range []string{"/", "/r/acme/app/live", "/r/acme/app/agents"} {
		if body := pageOK(t, browser, site.URL+path); !strings.Contains(body, "How it works") {
			t.Fatalf("%s: no strip for a new account\n%s", path, body)
		}
	}
	// A person's merge doesn't count; an agent's does.
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 1, Detail: "person"})
	if body := pageOK(t, browser, site.URL+"/"); !strings.Contains(body, "How it works") {
		t.Fatal("strip hidden by a person's merge")
	}
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 2, Detail: "agent fix-2"})
	for _, path := range []string{"/", "/r/acme/app/live", "/r/acme/app/agents"} {
		if body := pageOK(t, browser, site.URL+path); strings.Contains(body, "How it works") {
			t.Fatalf("%s: strip still shown after an agent pull request merged", path)
		}
	}
}

func TestHowItWorksUsesTheRepositorysTaskLabel(t *testing.T) {
	t.Parallel()

	_, s, _, _, _ := firstApp(t)
	got := s.howStrip("acme/app")
	if got == nil || got.Label != "agent-ready" || !strings.Contains(got.Steps[0].Text, "agent-ready") {
		t.Fatalf("default label: %+v", got)
	}
	s.Settings.Base.Tasks.Label = "ready-for-bot"
	got = s.howStrip("acme/app")
	if got == nil || got.Label != "ready-for-bot" || !strings.Contains(got.Steps[0].Text, "ready-for-bot") {
		t.Fatalf("changed label: %+v", got)
	}
	if got.Steps[0].Href != "/settings?repo=acme/app&open=setup#setup-task_label" {
		t.Fatalf("step 1 link %q", got.Steps[0].Href)
	}
}

func TestSignInIsShortAndSetupSaysHowItWorks(t *testing.T) {
	t.Parallel()

	site, _, h, _, setup := firstApp(t)
	body := pageOK(t, site.Client(), site.URL+"/login")
	if !strings.Contains(body, "Sign in or sign up") || !strings.Contains(body, "Uses your GitHub account. Reads which repositories you can see; changes nothing.") {
		t.Fatalf("sign-in page lacks the short text\n%s", body)
	}
	if strings.Contains(body, "How it works") || strings.Contains(body, "agent-ready") {
		t.Fatalf("sign-in page still explains how it works\n%s", body)
	}
	h.installed.Store(true)
	setup.set(labelThereRow)
	browser, _ := signIn(t, site, "good")
	if body := pageOK(t, browser, site.URL+"/settings?repo=acme/app&open=setup"); !strings.Contains(body, "How it works") || !strings.Contains(body, "agent-ready") {
		t.Fatalf("Setup lacks How it works\n%s", body)
	}
}
