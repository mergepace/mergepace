package web

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/web/yoursettings"
)

// Settings' row, the panel's heading, its line, its list, its done card and
// Today say the same numbers, whatever is done, left, unread or blocked.
func TestSetupCountIsTheSameEverywhere(t *testing.T) {
	t.Parallel()

	set := func(rows []setupcheck.Row, key string, st setupcheck.State, problem string) {
		for i := range rows {
			if rows[i].Key == key {
				rows[i].State, rows[i].Problem = st, problem
			}
		}
	}
	// Each bit of a state changes one thing from "every step is done".
	changes := []func(rows []setupcheck.Row) []setupcheck.Row{
		func(rows []setupcheck.Row) []setupcheck.Row {
			set(rows, setupcheck.KeyRequired, setupcheck.Problem, string(setupcheck.RequirePlan))
			return rows
		},
		func(rows []setupcheck.Row) []setupcheck.Row {
			set(rows, setupcheck.KeyAgent, setupcheck.Unknown, "")
			return rows
		},
		func(rows []setupcheck.Row) []setupcheck.Row {
			set(rows, setupcheck.KeyTaskLabel, setupcheck.Problem, setupcheck.ProblemNoTaskLabel)
			for i := range rows {
				if rows[i].Key == setupcheck.KeyTaskLabel {
					rows[i].Label = "agent-ready"
				}
			}
			return rows
		},
		func(rows []setupcheck.Row) []setupcheck.Row {
			usage := row(setupcheck.KeyUsageReport, setupcheck.Problem, "Set up the usage report")
			usage.Problem = "usage_none"
			return append(rows, usage)
		},
		func(rows []setupcheck.Row) []setupcheck.Row {
			// "Repository files" is on Knowledge, not here: never counted.
			return append(rows, row(setupcheck.KeyReferences, setupcheck.Problem, "Agent rules name a file that is gone"),
				row(setupcheck.KeyRepoFiles, setupcheck.Problem, "Files are missing"))
		},
	}
	const firstDone, hand, saved = 1 << 5, 1 << 6, 1 << 7
	for state := range 1 << 8 {
		if state%3 != 0 && state&31 != 0 { // a third of them, and every state of the bits below
			continue
		}
		t.Run(fmt.Sprintf("%08b", state), func(t *testing.T) {
			t.Parallel()
			rows := requiredDone()
			for i, change := range changes {
				if state&(1<<i) != 0 {
					rows = change(rows)
				}
			}
			browser, site, app := doneApp(t, "admin", rows, state&firstDone == 0, state&hand == 0)
			if state&saved != 0 {
				p, _ := mergerule.Preset("small_changes")
				if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &p }); err != nil {
					t.Fatal(err)
				}
			}
			c := app.setupStateFor(context.Background(), "acme/app").Count
			_, page := get(t, browser, site+"/settings?repo=acme/app&open=setup")
			_, today := get(t, browser, site+"/r/acme/app/live")

			say := yoursettings.Setup(true, c)
			if at := between(page, `id="feature-setup"`, `</a>`); !strings.Contains(at, ">"+say.Value+"<") || !strings.Contains(at, say.Line) {
				t.Errorf("Settings' row, want %q and %q:\n%s", say.Value, say.Line, at)
			}
			if !strings.Contains(page, `<span class="hint">`+c.Line()+`</span>`) || !strings.Contains(page, fmt.Sprintf(`max="%d" value="%d"`, c.Need, c.NeedDone)) {
				t.Errorf("the panel's line isn't %q", c.Line())
			}
			d := &setupData{Count: c, Headline: "All set"}
			if want := d.Heading(); !strings.Contains(between(page, `<h2 tabindex="-1">`, `</h2>`), want) {
				t.Errorf("the panel's heading %q, want %q", between(page, `<h2 tabindex="-1">`, `</h2>`), want)
			}
			if n := strings.Count(page, `>To do</span>`); n != c.Steps()+c.Optional {
				t.Errorf("%d steps to do on the list, want %d", n, c.Steps()+c.Optional)
			}
			if n := strings.Count(page, `>Blocked by your plan</span>`); n != c.Blocked {
				t.Errorf("%d steps say the plan blocks them, want %d", n, c.Blocked)
			}
			for where, done := range map[string]bool{
				"the row": strings.Contains(say.Line, "Every needed step is done"), "the card": strings.Contains(page, "✓ Setup is done"),
				"the state": app.setupStepsDone(context.Background(), "acme/app"),
			} {
				if done != c.Done() {
					t.Errorf("%s says done %v, want %v", where, done, c.Done())
				}
			}
			if at := between(today, `id="waiting"`, `</section>`); strings.Contains(at, "Finish setup") != (c.Req() > 0 && !c.Done()) ||
				c.Req() > 0 && !c.Done() && !strings.Contains(at, plural(c.Req(), "step", "steps")+" left.") {
				t.Errorf("Today, want %d left:\n%s", c.Req(), at)
			}
		})
	}
}

// A step the plan blocks says so and is counted as nothing to do.
func TestSetupPlanBlockedStepIsNotToDo(t *testing.T) {
	t.Parallel()

	rows := requiredDone()
	rows[2].State, rows[2].Problem = setupcheck.Problem, string(setupcheck.RequirePlan)
	browser, site, app := doneApp(t, "admin", rows, true, true)
	st := app.setupStateFor(context.Background(), "acme/app")
	if !st.Done || st.Todo != 0 || st.Count.Blocked != 1 {
		t.Fatalf("%+v, want done with one step blocked", st)
	}
	_, page := get(t, browser, site+"/settings?repo=acme/app&open=setup")
	has(t, between(page, `id="feature-setup"`, `</a>`), ">Done<", "Every needed step is done. 1 step is blocked by your plan.")
	has(t, between(page, `id="setup-step-3"`, `</li>`), "Who may merge", "Blocked by your plan")
	lacks(t, between(page, `id="setup-step-3"`, `</li>`), "To do")
}

// Today names the optional steps, and the label as Setup does.
func TestSetupWordsOnToday(t *testing.T) {
	t.Parallel()

	names := &setupNames{Steps: []setupNeed{{Text: "Usage reports", Href: "/a#1"}, {Text: "A <second> account", Href: "/a#2"}}}
	if got, want := string(names.Line()), `Optional, when you like: <a href="/a#1">Usage reports</a>, <a href="/a#2">A &lt;second&gt; account</a>.`; got != want {
		t.Errorf("suggestion %s, want %s", got, want)
	}
	usage := row(setupcheck.KeyUsageReport, setupcheck.Problem, "Set up the usage report")
	usage.Problem = "usage_none"
	browser, site, _ := doneApp(t, "admin", append(requiredDone(), usage), true, true)
	_, today := get(t, browser, site+"/r/acme/app/live")
	has(t, between(today, `id="needs-suggestions"`, `</details>`), "Usage reports")
	lacks(t, today, "Setup step")

	missing := setupcheck.Rows(setupcheck.Facts{TaskLabel: "ready-for-agents", LabelExists: setupcheck.Yes, Labelled: setupcheck.Count(0)})
	setup := ""
	for _, r := range missing {
		if r.Key == setupcheck.KeyTaskLabel {
			setup = r.Detail
		}
	}
	card := overviewStatus(overviewIn{Repo: "acme/app", NoTasks: true, Over: overview{Label: "ready-for-agents"}})
	const label = "open issues labelled ready-for-agents"
	if !strings.Contains(setup, label) || !strings.Contains(card.Text, label) {
		t.Errorf("Setup says %q and Today %q, want both to say %q", setup, card.Text, label)
	}
}
