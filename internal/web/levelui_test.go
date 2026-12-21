package web

import (
	"os"
	"strings"
	"testing"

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

func TestLevelRowIsOneSharedRow(t *testing.T) {
	t.Parallel()
	r := levelRow{ID: "row-mode", Title: "Mode", Hint: "How far agents go", Value: "Watch only", Change: "?change=mode", Lines: []string{"<b>x</b>"},
		Marker: levelMarker{From: "Locked by organization acme", Locked: true, Link: "/w/acme/rules", Below: "Locked", BelowNote: "by organization acme"}}
	u := r.UI()
	if u.Value != "Watch only" || u.Pill == nil || u.Pill.Href != "/w/acme/rules" || !strings.HasPrefix(u.Pill.Text, "🔒") ||
		u.Line != "How far agents go · Below this level: Locked (by organization acme)" || u.Action == nil || u.Action.Href != "?change=mode" {
		t.Errorf("row: %+v", u)
	}
	if strings.Contains(string(u.Extra), "<b>") {
		t.Errorf("a line is text, not markup: %s", u.Extra)
	}
	r.Open = true
	if r.UI().Action != nil {
		t.Errorf("an open row has no Change")
	}
	r.Elsewhere = true
	if r.UI().Pill != nil {
		t.Errorf("a row set elsewhere has no marker")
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

// #225: one function makes the marker every How much row draws: its words,
// its link to the level's How much tab, and who can unlock a lock.
func TestRepoMarker(t *testing.T) {
	t.Parallel()
	org := levels.Ref{Kind: levels.Org, ID: "github.com:5", Name: "acme"}
	proj := levels.Ref{Kind: levels.Project, ID: "p1", Name: "Mobile app"}
	server := levels.Ref{Kind: levels.Server}
	for _, c := range []struct {
		name      string
		from      levels.Ref
		lock      *levels.Ref
		text, url string
		note      string
		locked    bool
	}{
		{"set here", levels.Ref{Kind: levels.Repo}, nil, "Set here", "", "", false},
		{"server", levels.Ref{}, nil, "From server", "", "", false},
		{"server by name", server, nil, "From server", "", "", false},
		{"project", proj, nil, "From project Mobile app", "/w/acme/p/p1/team", "", false},
		{"organization", org, nil, "From organization acme", "/w/acme/team", "", false},
		{"locked by organization", org, &org, "Locked by organization acme", "/w/acme/team", "An admin of acme can unlock it.", true},
		{"locked by project", proj, &proj, "Locked by project Mobile app", "/w/acme/p/p1/team", "", true},
		{"locked by server", server, &server, "Locked by this server's settings", "", "Whoever runs the server can change it.", true},
		{"a lock at the repository's own level is no lock", levels.Ref{Kind: levels.Repo}, &levels.Ref{Kind: levels.Repo}, "Set here", "", "", false},
	} {
		m := repoMarker("acme/app", c.from, c.lock)
		if m.From != c.text || m.Link != c.url || m.Locked != c.locked || (c.note != "" && m.Note != c.note) {
			t.Errorf("%s: %+v, want %q %q locked=%v", c.name, m, c.text, c.url, c.locked)
		}
		if p := m.UIPill(); p == nil || p.Href != c.url || strings.Contains(p.Text, c.text) == false || strings.HasPrefix(p.Text, "🔒") != c.locked {
			t.Errorf("%s: pill %+v", c.name, p)
		}
	}
	// #5087: on Rules, the same marker links to the level's Rules tab.
	if m := repoMarkerOn("acme/app", orgTabRules, proj, nil); m.Link != "/w/acme/p/p1/rules" {
		t.Errorf("project on Rules links to %q", m.Link)
	}
	if m := repoMarkerOn("acme/app", orgTabRules, org, &org); m.Link != "/w/acme/rules" || !m.Locked {
		t.Errorf("organization's lock on Rules: %+v", m)
	}
}
