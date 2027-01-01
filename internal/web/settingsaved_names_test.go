package web

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// alone are the settings whose panel's question can't stand alone in a list
// of changes ("Which label?"), so their name says more than the panel does.
var alone = []levels.Setting{levels.Label, levels.RerunFailedOnMain, levels.SuggestionsApply, levels.AgentRules}

// A setting has one name (levels.Def): its panel, the "Saved" line, the
// history and a workspace's page say the same, and no two settings share one.
func TestEverySettingHasOneName(t *testing.T) {
	t.Parallel()
	seen := map[string]levels.Setting{}
	for _, d := range levels.Defs() {
		if was, ok := seen[strings.ToLower(d.Name)]; ok || d.Name == "" {
			t.Errorf("%s and %s are both named %q", was, d.Setting, d.Name)
		}
		seen[strings.ToLower(d.Name)] = d.Setting
		if n := settingName(d); n != d.Name {
			t.Errorf("%s: the Saved line says %q, the list %q", d.Setting, n, d.Name)
		}
		if n, _ := orgRowTitle(d.Setting); n != d.Name {
			t.Errorf("%s: a workspace's page says %q, the list %q", d.Setting, n, d.Name)
		}
		if n := orgRowName(d.Setting); n != d.Name {
			t.Errorf("%s: a workspace's history says %q, the list %q", d.Setting, n, d.Name)
		}
		if slices.Contains(alone, d.Setting) {
			continue
		}
		// The panel says it in its title, or in the question that saves it.
		var says []string
		for _, f := range featurelist.All() {
			if !slices.Contains(f.Settings, d.Setting) {
				continue
			}
			says = append(says, f.Name)
			for _, a := range f.Asks {
				if a.Key == string(d.Setting) {
					says = append(says, strings.TrimSuffix(a.Text, "?"))
				}
			}
		}
		if !slices.ContainsFunc(says, func(s string) bool { return strings.HasPrefix(d.Name, s) || strings.HasPrefix(s, d.Name) }) {
			t.Errorf("%s is named %q, its panel says %q", d.Setting, d.Name, says)
		}
	}
	for _, l := range append(slices.Clone(limitDefs), quietDef) {
		if d, ok := levels.Lookup(l.Level); ok && l.Name != d.Name {
			t.Errorf("the limit %s says %q, the list %q", l.Key, l.Name, d.Name)
		}
	}
}

// What changed here also lists house rules and documents by name, and
// decisions, 5 at first and the rest under See more.
func TestChangesListRulesDocumentsAndDecisions(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	rule := func(title, text string) agentrules.Block { return agentrules.Block{Title: title, Text: text} }
	doc := func(title string) agentrules.Reference {
		return agentrules.Reference{Source: "web", Address: "https://example.com/" + title, Title: title}
	}
	by := store.Who{ID: "1", Login: "alice"}
	rl := &recentLevels{list: []store.RecentChange{
		{Setting: levels.AgentRules, By: by, At: at, Before: []agentrules.Block{rule("Old style", "a"), rule("Tests", "a")}, After: []agentrules.Block{rule("Tests", "b"), rule("No raw SQL", "b")}},
		{Setting: levels.References, By: by, At: at.Add(-time.Hour), Before: nil, After: []agentrules.Reference{doc("one"), doc("two"), doc("three"), doc("four")}},
		{Setting: levels.References, By: by, At: at.Add(-3 * time.Hour), Before: []agentrules.Reference{doc("zero")}, After: nil},
	}}
	for i := range 3 {
		rl.list = append(rl.list, store.RecentChange{Setting: levels.MaxPerHour, By: by, At: at.Add(-time.Duration(4+i) * time.Hour), Before: i, After: i + 1})
	}
	site, app := recentSite(t, func(fl *fakeLevels) LevelsStore { rl.fakeLevels = fl; return rl })
	app.Events.Add(events.Event{At: at.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.SettingChanged, Agent: "bob",
		Detail: events.SettingChangedDetail(false, decisionRecordedName+": Use UTC (answers #7)")})
	_, _, raw := panelHX(t, noFollow(), site, http.MethodGet, "/r/acme/app/panel/changes", nil)
	first, more, ok := strings.Cut(raw, "<summary>See more</summary>")
	if !ok || strings.Count(first, `class="ui-row"`) != recentChangesShown || strings.Count(more, `class="ui-row"`) != 7 {
		t.Fatalf("want %d changes and 7 more under See more (one line for each rule):\n%s", recentChangesShown, raw)
	}
	inOrder(t, panelText(raw),
		"House rules: changed “Tests” alice ·",
		"House rules: added “No raw SQL” alice ·",
		"House rules: removed “Old style” alice ·",
		"Documents and skills: added “one” alice ·",
		"Documents and skills: added “four” alice ·",
		"Decision recorded: Use UTC (answers #7) bob ·",
		"Documents and skills: removed “zero” alice ·")
}

// So are the changes only the row keeps, from the save itself, and each pause;
// hours show the old and the new ones.
func TestChangesListRowOnlyChangesAndPauses(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	night := settings.QuietHours{}
	for _, day := range settings.Weekdays {
		night[day] = []int{0, 1, 2}
	}
	rl := &recentLevels{list: []store.RecentChange{{Setting: levels.QuietHours, By: store.Who{Login: "alice"}, At: at.Add(-time.Hour), After: night}}}
	site, app := recentSite(t, func(fl *fakeLevels) LevelsStore { rl.fakeLevels = fl; return rl })
	for _, edit := range []func(*settings.Settings){
		func(st *settings.Settings) { st.AgentRules = []agentrules.Block{{Title: "Tests", Text: "a"}} },
		func(st *settings.Settings) { st.Sources = &settings.Sources{GitHub: true, Builtin: true} },
	} {
		if _, _, err := app.updateHeld(t.Context(), heldBy{login: "octo", id: 1}, "acme/app", edit); err != nil {
			t.Fatal(err)
		}
	}
	for i, e := range []events.Event{{Kind: events.PausedEverything, Agent: "bob", Detail: "until 2026-12-28T14:00:00Z"}, {Kind: events.ResumedEverything}, {Kind: events.AgentPaused, Agent: "bob", Detail: "builder-1"}} {
		e.Repo, e.At = "acme/app", at.Add(time.Duration(i)*time.Minute)
		app.Events.Add(e)
	}
	_, _, raw := panelHX(t, noFollow(), site, http.MethodGet, "/r/acme/app/panel/changes", nil)
	wantIn(t, "changes", panelText(raw), "House rules: added “Tests” octo ·", "Mergepace's own list: off → on octo ·", "Agent builder-1: paused bob ·",
		"Pause everything: resumed, as its time came Mergepace ·", "Pause everything: paused until Mon Dec 28, 14:00 UTC bob ·", "Hours: none → 00:00 to 03:00 every day (UTC)")
}

// The digest sent to an address has a name of its own, apart from the
// person's email, and says when the next one goes in the viewer's own time.
func TestDigestToAChatToolHasItsOwnName(t *testing.T) {
	t.Parallel()
	srv, _, db, c, _, recv := digestSite(t)
	_, page := get(t, c, srv.URL+"/settings?repo=acme/app&open=told")
	card := between(page, `id="digest"`, "</section>")
	wantAll(t, card, "A daily message to a chat tool")
	if strings.Contains(card, "The next one goes") || strings.Contains(strings.ToLower(card), "daily digest") {
		t.Errorf("nothing is sent yet, and the email's name isn't its:\n%s", card)
	}
	if code, body := pressDigest(t, c, srv, srv.URL, digestOptions(recv, "08:00", "Europe/Paris")); code != http.StatusOK || len(db.rows) != 1 {
		t.Fatalf("save: %d\n%s", code, body)
	}
	_, page = get(t, c, srv.URL+"/settings?repo=acme/app&open=told")
	if card := between(page, `id="digest"`, "</section>"); !regexp.MustCompile(`The next one goes <time datetime="[^"]+T0[67]:00:00Z"`).MatchString(card) {
		t.Errorf("no time in the viewer's zone:\n%s", card)
	}
}
