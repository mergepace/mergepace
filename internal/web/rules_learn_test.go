package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
)

// The organization's Rules ask "Apply suggestions" with three choices, and
// the third only where the server offers it (#554).
func TestRulesApplySuggestionsChoices(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	_, page := o.get("/w/acme/rules?change=suggestions.apply")
	wantIn(t, "not offered", page, "Apply suggestions", "Ask me", "Safe ones by itself", "never tries merge rules")
	if strings.Contains(page, "Try changes and keep what helps") {
		t.Errorf("try shown where the server doesn't offer it:\n%s", page)
	}
	o2, _ := newProjectPageSite(t)
	o2.app.Config.Suggestions.TryOrgs = []string{"Acme"}
	_, page = o2.get("/w/acme/rules?change=suggestions.apply")
	wantIn(t, "offered", page, "Ask me", "Safe ones by itself", "Try changes and keep what helps")
}

// Picking try where it isn't offered saves nothing.
func TestRulesApplySuggestionsTryNotOffered(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	code, _ := o.post("/w/acme/rules", form("setting", "suggestions.apply", "act", "set", "value", "try", "v", "0"))
	if code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 0 {
		t.Fatalf("%d, %d saves; want a refusal and no save", code, len(o.fl.savesMade()))
	}
}

// Picking try asks "Looser:" first with each range filled in and saves
// nothing; "Use it" saves the choice and the ranges together.
func TestRulesApplySuggestionsTry(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	o.app.Config.Suggestions.TryOrgs = []string{"acme"}
	path := "/w/acme/rules"
	code, page := o.post(path, form("setting", "suggestions.apply", "act", "set", "value", "try", "v", "0"))
	if code != http.StatusOK || len(o.fl.savesMade()) != 0 {
		t.Fatalf("pick: %d, %d saves; want a question and no save\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "question", page, "Looser:", ">Use it<", "open pull requests per folder from 1 to 4")
	key := confirmOf(t, page)
	code, page = o.post(path, form("setting", "suggestions.apply", "act", "set", "value", "try", "v", "0", "confirm", key))
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || len(saves[0].changes) != 2 {
		t.Fatalf("use it: %d, %+v\n%s", code, saves, page)
	}
	if saves[0].changes[0].Setting != levels.SuggestionsApply || saves[0].changes[0].Value != "try" || saves[0].changes[1].Setting != levels.SuggestionsRanges {
		t.Fatalf("changes %+v", saves[0].changes)
	}
	r, _ := saves[0].changes[1].Value.(config.TrialRanges)
	if r.MaxOpenPerFolder != (config.TrialRange{Fewest: 1, Most: 4}) || !r.ReviewParallel.Set() || !r.Agents.Set() {
		t.Errorf("ranges %+v", r)
	}
}

// Ranges are half to double the value in force, inside the limits; ranges
// already in force are kept.
func TestLearnDefaultRanges(t *testing.T) {
	t.Parallel()
	server := serverLevelOf(config.Default())
	server.Settings[levels.ReviewParallel] = levels.Entry{Value: 3}
	server.Settings[levels.Agents] = levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 80}}
	eff, err := levels.Resolve(levels.Chain{}, server)
	if err != nil {
		t.Fatal(err)
	}
	got := learnDefaultRanges(eff)
	if got.ReviewParallel != (config.TrialRange{Fewest: 2, Most: 6}) || got.Agents != (config.TrialRange{Fewest: 40, Most: 100}) || got.MaxOpenPerFolder != (config.TrialRange{Fewest: 1, Most: 4}) {
		t.Errorf("%+v", got)
	}
	server.Settings[levels.SuggestionsRanges] = levels.Entry{Value: config.TrialRanges{ReviewParallel: config.TrialRange{Fewest: 3, Most: 3}}}
	eff, _ = levels.Resolve(levels.Chain{}, server)
	if got := learnDefaultRanges(eff); got.ReviewParallel != (config.TrialRange{Fewest: 3, Most: 3}) {
		t.Errorf("a range in force is kept: %+v", got)
	}
}

// A saved try where the server doesn't offer it reads as auto.
func TestLearnCurrentNotOffered(t *testing.T) {
	t.Parallel()
	if got := learnCurrent("try", false); got != config.SuggestionsAuto {
		t.Errorf("not offered: %s", got)
	}
	if got := learnCurrent("try", true); got != config.SuggestionsTry {
		t.Errorf("offered: %s", got)
	}
	if got := learnCurrent("sometimes", true); got != config.SuggestionsAsk {
		t.Errorf("unreadable: %s", got)
	}
}
