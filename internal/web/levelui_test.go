package web

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/levels"
)

// The level pages and the usage card are built from the shared pieces
// (#4194): none of them keeps a banner, radio list, Saved or Looser line,
// empty state, rows list or table of its own.
func TestLevelAndUsageTemplatesUseSharedPieces(t *testing.T) {
	t.Parallel()
	own := []string{`error-card`, `saved-line`, `type="radio"`, `class="ok"`, `class="rows"`, `<table`,
		`class="usage-row"`, `class="answer`, `class="error"`, `>Undo<`, `class="level-marker"`}
	for _, f := range []string{"levels.html", "usage.html"} {
		b, err := os.ReadFile("templates/" + f)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range own {
			if n := strings.Count(string(b), p); n > 0 {
				t.Errorf("%s has %d of %q: use the shared piece (layout.html, components.go)", f, n, p)
			}
		}
	}
}

func TestLevelResultSharedPieces(t *testing.T) {
	t.Parallel()
	saved := &levelResult{Saved: "Saved: Merges an hour: 30 → 10", Post: "/w/acme/rules", Target: "#rules",
		Undo: []levelField{{"setting", "merge"}, {"act", "restore"}}}
	if s := saved.SavedUI(); s == nil || s.What != "Merges an hour: 30 → 10" || s.Undo == nil || s.Undo.Post != "/w/acme/rules" || len(s.Undo.Fields) != 2 {
		t.Errorf("saved: %+v", s)
	}
	if saved.NoticeUI() != nil || saved.LooserUI() != nil {
		t.Errorf("a save is only the saved line")
	}
	same := &levelResult{Saved: levelUnchanged}
	if n := same.NoticeUI(); n == nil || n.Tone != "" || same.SavedUI() != nil {
		t.Errorf("unchanged: %+v", n)
	}
	restored := &levelResult{Saved: "Restored: Merges an hour: 10 → 30"}
	if n := restored.NoticeUI(); n == nil || n.Tone != toneOK {
		t.Errorf("restored: %+v", n)
	}
	bad := &levelResult{Problem: "Nothing was saved: x"}
	if n := bad.NoticeUI(); n == nil || n.Tone != toneBad {
		t.Errorf("problem: %+v", n)
	}
	ask := &levelResult{Post: "/w/acme/rules", Page: "/w/acme/rules", Target: "#rules",
		Ask: &levelAsk{Lines: []string{"a"}, Looser: true, Button: "Use it", Keep: "Keep it", Fields: []levelField{{"confirm", "k"}}}}
	if l := ask.LooserUI(); l == nil || l.Title != "" || l.Use.Fields[0].Value != "k" || l.Keep.Href != "/w/acme/rules" {
		t.Errorf("ask: %+v", l)
	}
	ask.Ask.Looser = false
	if l := ask.LooserUI(); l.Title == "" {
		t.Errorf("a lock's confirmation isn't headed Looser")
	}
	var none *levelResult
	if none.SavedUI() != nil || none.NoticeUI() != nil || none.LooserUI() != nil {
		t.Errorf("no result says nothing")
	}
}

func TestBudgetChoicesFollowTheBudget(t *testing.T) {
	t.Parallel()
	each, reached := budgetChoices(true, false)
	if each.Items[0].On || !each.Items[1].On || !reached.Items[0].On || reached.Items[1].On {
		t.Errorf("week, hold: %+v %+v", each, reached)
	}
	_, reached = budgetChoices(false, true)
	if reached.Items[0].On || !reached.Items[1].On {
		t.Errorf("notify: %+v", reached)
	}
}

// #225, #234: one function makes the marker every row of a repository's Rules
// and Team draws. It speaks only where it matters: the repository changed the
// value, or something above holds it (with who can change it).
func TestRepoMarker(t *testing.T) {
	t.Parallel()
	org := levels.Ref{Kind: levels.Org, ID: "github.com:5", Name: "acme"}
	proj := levels.Ref{Kind: levels.Group, ID: "p1", Name: "Mobile app"}
	server, repo := levels.Ref{Kind: levels.Server}, levels.Ref{Kind: levels.Repo}
	for _, c := range []struct {
		name            string
		from            levels.Ref
		lock            *levels.Ref
		text, url, note string
	}{
		{"changed here", repo, nil, "Changed here", "", ""},
		{"server", levels.Ref{}, nil, "", "", ""},
		{"server by name", server, nil, "", "", ""},
		{"workspace", org, nil, "", "", ""},
		{"locked by the workspace", org, &org, "Set by the workspace", "/w/acme/defaults", "Only workspace admins can change this."},
		{"a lock copied from a project", proj, &proj, "Set by the workspace", "/w/acme/defaults", "Only workspace admins can change this."},
		{"locked by the server", server, &server, "Fixed on this server", "", "Whoever runs Mergepace can change it."},
		{"a lock of a kind Mergepace doesn't know", org, &levels.Ref{Kind: "later"}, "Fixed on this server", "", "Whoever runs Mergepace can change it."},
		{"a lock at the repository's own level is no lock", repo, &repo, "Changed here", "", ""},
	} {
		m := repoMarker("acme/app", c.from, c.lock)
		if m.From != c.text || m.Link != c.url || m.Note != c.note || m.Locked != (c.note != "") {
			t.Errorf("%s: %+v, want %q %q %q", c.name, m, c.text, c.url, c.note)
		}
		if p := m.UIPill(); (p == nil) != (c.text == "") || p != nil && (p.Href != c.url || p.Text != c.text) {
			t.Errorf("%s: pill %+v", c.name, p)
		}
	}
	// #5087: on Rules, the same marker links to the workspace's Defaults.
	if m := repoMarkerOn("acme/app", orgTabRules, org, &org); m.Link != "/w/acme/defaults" || !m.Locked {
		t.Errorf("the workspace's lock on Rules: %+v", m)
	}
}

// Every setting of the workspace's Rules and Team leads to its control on a
// repository, so "Changed in 1 repository" never leads nowhere.
func TestControlLink(t *testing.T) {
	t.Parallel()
	for _, set := range rulesSettings() {
		if l := controlLink("acme/app", set); !strings.HasPrefix(l, "/r/acme/app/agents?open=") && (!strings.HasPrefix(l, "/r/acme/app/rules") || !strings.ContainsAny(l, "#?")) {
			t.Errorf("%s: %q", set, l)
		}
	}
	for _, set := range teamSettings() {
		if l := controlLink("acme/app", set); !strings.HasPrefix(l, "/r/acme/app/agents?open=") && l != "/r/acme/app/rules?open=speed" {
			t.Errorf("%s: %q", set, l)
		}
	}
	if l := controlLink("acme/app", levels.Merge); l != "/r/acme/app/rules?open=answers#answers" {
		t.Error(l)
	}
	if l := controlLink("acme/app", levels.ReviewRounds); l != "/r/acme/app/agents?open=limits" {
		t.Error(l)
	}
}

// The top of a repository's Rules and Team says how many workspace defaults
// it changes, each a link to its control, and nothing when it changes none
// or the workspace holds the value (#234).
func TestRepoDiffers(t *testing.T) {
	t.Parallel()
	line := func(page, id string) string {
		_, rest, _ := strings.Cut(page, `<p id="`+id+`">`)
		line, _, _ := strings.Cut(rest, "</p>")
		return line
	}
	agentsPage := func(u usageSite) string { _, b := get(t, u.c, u.srv.URL+"/r/acme/app/agents"); return b }
	u, fl := limitsLevelsSite(t)
	if _, err := u.app.SeenAgents.Store.NoteAgent(t.Context(), "acme/app", agents.Agent{Name: "octo/builder", Via: agents.ViaKey, FirstSeen: time.Now(), LastSeen: time.Now()}); err != nil {
		t.Fatal(err)
	}
	fl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 60})
	if got := line(agentsPage(u), "team-differs"); got != "" {
		t.Errorf("Team with nothing changed: %q", got)
	}
	fl.put(apiRepo, levels.ReviewRounds, levels.Entry{Value: 2})
	fl.put(apiRepo, levels.ClaimMinutes, levels.Entry{Value: 60})
	u.app.LevelsChanged()
	if got := line(agentsPage(u), "team-differs"); got != `This repository changes 2 workspace defaults: <a href="/r/acme/app/agents?open=limits">How long a task is held</a> · <a href="/r/acme/app/agents?open=limits">Review rounds</a>` {
		t.Errorf("Team: %q", got)
	}
	// Held by the workspace: its own value doesn't apply, so it changes nothing.
	fl.put(apiOrg, levels.ReviewRounds, levels.Entry{Value: 3, Lock: levels.Locked})
	u.app.LevelsChanged()
	if got := line(agentsPage(u), "team-differs"); got != `This repository changes 1 workspace default: <a href="/r/acme/app/agents?open=limits">How long a task is held</a>` {
		t.Errorf("Team, one held: %q", got)
	}

	srv, app, _, rl, _ := levelsSite(t)
	rl.set(&rl.repo, levelsRepo, levels.StopAfterBreak, levels.Entry{Value: "until_person"})
	app.LevelsChanged()
	if got := line(getPage(t, srv.URL), "rules-differs"); got != `This repository changes 1 workspace default: <a href="/r/acme/app/rules?open=approvers#row-merge-brake">When a merge breaks main</a>` {
		t.Errorf("Rules: %q", got)
	}
}
