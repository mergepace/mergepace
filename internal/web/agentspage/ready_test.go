package agentspage

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/web/ui"
)

func builder(id string, paused bool) launcher.Launcher {
	return launcher.Launcher{ID: id, Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Paused: paused}
}

// #1577: one answer to whether an agent can start, with the one press that
// helps: Connect an agent, or Resume for a paused one, never both.
func TestNoAgentReady(t *testing.T) {
	t.Parallel()
	shared := builder("b", true)
	shared.Level = "org"
	for name, c := range map[string]struct {
		r                  Ready
		admin              bool
		title, label, post string
		stuck              bool
	}{
		"not known":         {Ready{}, true, "", "", "", false},
		"one starts":        {ReadyOf([]launcher.Launcher{builder("a", true), builder("b", false)}, true), true, "", "", "", false},
		"none":              {ReadyOf(nil, true), true, "No agent is connected", "Connect an agent", "", true},
		"none, by hand":     {Ready{Known: true, ByHand: true}, true, "Nothing here starts an agent by itself", "Connect an agent", "", false},
		"one paused":        {ReadyOf([]launcher.Launcher{builder("a", true)}, true), true, "The connection that starts agents is paused", "Resume", "/r/acme/app/agents/launcher-resume", true},
		"paused, not yours": {ReadyOf([]launcher.Launcher{builder("a", true)}, true), false, "The connection that starts agents is paused", "Resume", "", true},
		"two paused":        {ReadyOf([]launcher.Launcher{builder("a", true), builder("b", true)}, true), true, "All connections are paused", "Resume", "", true},
	} {
		if got := c.r.Title(); got != c.title || (got == "") != (c.r.Line() == "") {
			t.Errorf("%s: title %q, line %q, want %q", name, got, c.r.Line(), c.title)
		}
		if c.r.Stuck() != c.stuck {
			t.Errorf("%s: stuck %v", name, !c.stuck)
		}
		a := c.r.Action("/r/acme/app", c.admin)
		if a == nil {
			a = &ui.Action{}
		}
		if a.Label != c.label || a.Post != c.post || c.label != "" && !a.Primary {
			t.Errorf("%s: action %+v", name, a)
		}
	}
}

// The day an agent last asked is said after a day: the weekday, then the date.
func TestAskedSince(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC) // a Monday
	for ago, want := range map[time.Duration]string{23 * time.Hour: "", 4 * 24 * time.Hour: "Thursday", 7 * 24 * time.Hour: "21 December"} {
		if got := AskedSince(now.Add(-ago), now); got != want {
			t.Errorf("%s ago: %q, want %q", ago, got, want)
		}
	}
	if got := AskedSince(time.Time{}, now); got != "" {
		t.Errorf("never asked: %q", got)
	}
}

// #1577: a job that is on says that it waits for an agent, never "On", and
// that its connection is paused when that is why.
func TestNoAgentRows(t *testing.T) {
	t.Parallel()
	say := func(f Facts, id, value string) *ui.Row {
		row := &ui.Row{Value: value}
		f.Read = true
		f.Say(id, row)
		return row
	}
	for _, id := range []string{Builders, "reviewers"} {
		if row := say(Facts{Has: map[launcher.Role]bool{jobs[id]: true}}, id, "On"); row.Value != "Waits for an agent" || row.Tone == ui.ToneOK {
			t.Errorf("%s: %+v", id, row)
		}
		if row := say(Facts{Starts: map[launcher.Role]bool{jobs[id]: true}}, id, ""); row.Value != "On" {
			t.Errorf("%s can start: %+v", id, row)
		}
		if row := say(Facts{Waits: map[launcher.Role]bool{jobs[id]: true}}, id, ""); row.Value != "Paused" {
			t.Errorf("%s is paused: %+v", id, row)
		}
	}
	if row := say(Facts{}, "qa", "On"); row.Pill == nil || row.Pill.Text != "Waits for an agent" {
		t.Errorf("qa: %+v", row)
	}
	if row := say(Facts{Now: 3, Fewer: "tests fail on main"}, "atonce", "8"); row.Line != "Now 3: tests fail on main." {
		t.Errorf("at once: %+v", row)
	}
}

// #1577: with rules that ask an agent to review, no reviewer means that no
// code change can merge.
func TestNoAgentReviews(t *testing.T) {
	t.Parallel()
	reviewer := launcher.Launcher{ID: "r", Role: launcher.RoleReviewer}
	held := reviewer
	held.Paused = true
	for name, c := range map[string]struct {
		asked, here bool
		ls          []launcher.Launcher
		want        string
	}{
		"none":         {true, false, []launcher.Launcher{builder("a", false)}, "No reviewer agent is connected. Until there is one, a person approves each change your rules want reviewed."},
		"paused":       {true, false, []launcher.Launcher{held}, "The reviewer agent is paused. Until you resume it, a person approves each change your rules want reviewed."},
		"one":          {true, false, []launcher.Launcher{reviewer}, ""},
		"comes itself": {true, true, nil, ""},
		"never asked":  {false, false, nil, ""},
	} {
		if got := ReadyOf(c.ls, true).Reviews(c.asked, c.ls, c.here); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// The headline stays short enough for two lines at 1280 px; the rest goes
// in the line under it.
func TestReadyHeadlineIsShort(t *testing.T) {
	t.Parallel()
	r := ReadyOf([]launcher.Launcher{builder("a", true), builder("b", true)}, true)
	if n := len(r.Title()); n == 0 || n > 40 {
		t.Errorf("title %q is %d characters", r.Title(), n)
	}
	if r.Line() == "" {
		t.Error("the line under the headline is empty")
	}
}

func TestBudgetNoteSaysHowTextIsCounted(t *testing.T) {
	t.Parallel()
	want := "You used 1.3M in the last 7 days. Text an agent writes counts 5 times, text it reads again counts a tenth."
	if got := BudgetNote("1.3M"); got != want {
		t.Errorf("BudgetNote = %q, want %q", got, want)
	}
	if got := BudgetNote(""); got != "" {
		t.Errorf("with no usage known BudgetNote = %q, want none", got)
	}
}

func TestFewerDoesNotClaimSomeoneSetTheNumber(t *testing.T) {
	t.Parallel()
	got := Fewer(2, 8, "pull requests are merging on time, so one more agent can work")
	if want := "Mergepace adds one at a time while changes merge on time, up to 8 for now"; got != want {
		t.Errorf("Fewer = %q, want %q", got, want)
	}
}
