package todayline

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/ui"
)

var noon = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func rowsOf(f Facts) ([]ui.LineRow, int) {
	c := Of(f)
	return c.Rows, c.More
}

// Each state of a pull request has one place on the line, one colour and
// one short word (docs/design/app, "The line").
func TestPlaces(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		pull  Pull
		red   bool
		place ui.Place
		state string
		words string
	}{
		"draft":              {Pull{Phase: stats.PhaseDraft}, false, ui.PlaceBuilding, ui.StateNext, "Draft"},
		"tests running":      {Pull{Phase: stats.PhaseTests}, false, ui.PlaceTests, ui.StateNow, "Testing"},
		"tests failed":       {Pull{Phase: stats.PhaseTestsFailed}, false, ui.PlaceTests, ui.StateHold, "Tests fail"},
		"no tests":           {Pull{Phase: stats.PhaseNoTests}, false, ui.PlaceTests, ui.StateStop, "Needs you"},
		"conflict":           {Pull{Phase: PhaseConflict}, false, ui.PlaceTests, ui.StateHold, "Conflict"},
		"unknown":            {Pull{Phase: "unknown"}, false, ui.PlaceTests, ui.StateHold, "Checking"},
		"a phase from later": {Pull{Phase: "brand_new"}, false, ui.PlaceTests, ui.StateHold, "Checking"},
		"review by an agent": {Pull{Phase: stats.PhaseReviewAgent}, false, ui.PlaceReview, ui.StateHold, "Waits for review"},
		"being reviewed":     {Pull{Phase: stats.PhaseReviewAgent, Reviewing: true}, false, ui.PlaceReview, ui.StateNow, "In review"},
		"review by people":   {Pull{Phase: stats.PhaseReviewPeople}, false, ui.PlaceReview, ui.StateStop, "Needs you"},
		"changes asked":      {Pull{Phase: stats.PhaseChangesAsked}, false, ui.PlaceReview, ui.StateHold, "Changes asked"},
		"being fixed":        {Pull{Phase: stats.PhaseChangesAsked, Fixing: true}, false, ui.PlaceReview, ui.StateNow, "Fixing"},
		"fix of the tests":   {Pull{Phase: stats.PhaseTestsFailed, Fixing: true}, false, ui.PlaceTests, ui.StateNow, "Fixing"},
		"held by the rules":  {Pull{Phase: stats.PhaseHeld}, false, ui.PlaceReview, ui.StateHold, "Held"},
		"ready":              {Pull{Phase: stats.PhaseReady}, false, ui.PlaceMerging, ui.StateNow, "Next to merge"},
		"ready, main red":    {Pull{Phase: stats.PhaseReady}, true, ui.PlaceMerging, ui.StateHold, "Held"},
		"ready, merges wait": {Pull{Phase: stats.PhaseReady, Held: true}, false, ui.PlaceMerging, ui.StateHold, "Held"},
		"ready for you":      {Pull{Phase: stats.PhaseReady, YouMerge: true}, false, ui.PlaceMerging, ui.StateStop, "Needs you"},
		"in a train":         {Pull{Phase: stats.PhaseReady, InTrain: true}, false, ui.PlaceMerging, ui.StateNow, "Merging"},
		"stuck in review":    {Pull{Phase: stats.PhaseChangesAsked, NeedsYou: true}, false, ui.PlaceReview, ui.StateStop, "Needs you"},
		"stuck, but fixing":  {Pull{Phase: stats.PhaseChangesAsked, NeedsYou: true, Fixing: true}, false, ui.PlaceReview, ui.StateStop, "Needs you"},
	} {
		place, state, words := PlaceOf(c.pull, c.red)
		if place != c.place || state != c.state || words != c.words {
			t.Errorf("%s: %d %s %q, want %d %s %q", name, place, state, words, c.place, c.state, c.words)
		}
	}
}

// One change is one row: a task whose pull request is open shows the pull
// request only, by its title, and an agent on a pull request adds no row.
func TestOneRowPerTask(t *testing.T) {
	t.Parallel()
	rows, more := rowsOf(Facts{Now: noon,
		Works: []Work{{Agent: "builder-1", Task: "#97", Title: "Roles for a team"}, {Agent: "builder-2", Task: "pr #171"}, {Agent: "builder-3", Task: "#98"}},
		Pulls: []Pull{{Number: 168, Tasks: []string{"#97"}, Title: "feat: roles", Who: "Agent", Phase: stats.PhaseTests}, {Number: 171, Phase: stats.PhaseDraft}}})
	if len(rows) != 3 || more != 0 {
		t.Fatalf("rows = %+v, more %d; want 3 and 0", rows, more)
	}
	if rows[0].Title != "Roles" || rows[0].Who != "Agent, #168" {
		t.Errorf("first row = %+v", rows[0])
	}
	// With no title, the number says which.
	if rows[1].Title != "A pull request with no title yet, #171" || rows[2].Title != "A task with no title yet, #98" || rows[2].Who != "builder-3" {
		t.Errorf("rows without a title = %+v, %+v", rows[1], rows[2])
	}
}

// What needs a person comes first, then what is closest to main, then the
// newest.
func TestOrder(t *testing.T) {
	t.Parallel()
	rows, _ := rowsOf(Facts{Now: noon,
		Works: []Work{{Agent: "a", Task: "#1", Since: noon.Add(-time.Hour)}, {Agent: "b", Task: "#2", Since: noon.Add(-time.Minute)}},
		Pulls: []Pull{{Number: 10, Phase: stats.PhaseTests}, {Number: 11, Phase: stats.PhaseTests}, {Number: 12, Phase: stats.PhaseReady},
			{Number: 13, Phase: stats.PhaseReviewAgent}}})
	rows2, _ := rowsOf(Facts{Now: noon, Pulls: []Pull{{Number: 10, Phase: stats.PhaseReady}, {Number: 5, Phase: stats.PhaseNoTests}}})
	want := []string{"A pull request with no title yet, #12", "A pull request with no title yet, #13", "A pull request with no title yet, #11", "A pull request with no title yet, #10", "A task with no title yet, #2", "A task with no title yet, #1"}
	for i, w := range want {
		if rows[i].Title != w {
			t.Errorf("row %d is %q, want %q", i+1, rows[i].Title, w)
		}
	}
	if rows2[0].Title != "A pull request with no title yet, #5" {
		t.Errorf("what needs you isn't first: %+v", rows2)
	}
}

func TestSixRows(t *testing.T) {
	t.Parallel()
	var f Facts
	for i := range 8 {
		f.Works = append(f.Works, Work{Agent: "a", Task: "#" + strconv.Itoa(i+1)})
	}
	if rows, more := rowsOf(f); len(rows) != 6 || more != 2 {
		t.Errorf("%d rows and %d more, want 6 and 2", len(rows), more)
	}
}

// A pill says minutes only when they are known, and a quiet or starting
// agent never reads as writing.
func TestMinutes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		w            Work
		words, state string
	}{
		{Work{Since: noon.Add(-25 * time.Minute)}, "Writing, 25 min", ui.StateNow},
		{Work{Since: noon.Add(-3 * time.Hour)}, "Writing, 3 h", ui.StateNow},
		{Work{Since: noon.Add(-10 * time.Second)}, "Writing", ui.StateNow},
		{Work{Since: noon.Add(time.Hour)}, "Writing", ui.StateNow}, // a clock ahead
		{Work{}, "Writing", ui.StateNow},
		{Work{Since: noon.Add(-time.Hour), Quiet: true}, "No news", ui.StateHold},
		{Work{Starting: true, Since: noon.Add(-time.Hour)}, "Starting", ui.StateNow},
		{Work{NeedsYou: true, Since: noon.Add(-time.Hour)}, "Needs you", ui.StateStop},
	} {
		c.w.Task = "#1"
		rows, _ := rowsOf(Facts{Now: noon, Works: []Work{c.w}})
		if rows[0].Words != c.words || rows[0].State != c.state {
			t.Errorf("%+v: %q %s, want %q %s", c.w, rows[0].Words, rows[0].State, c.words, c.state)
		}
	}
	rows, _ := rowsOf(Facts{Now: noon, Works: []Work{{Task: "#1", Since: noon.Add(-2 * time.Minute)}}})
	if got := rows[0].Label(); got != "Building: writing, 2 min" {
		t.Errorf("label = %q", got)
	}
}

// A very long title is cut on whole characters, so one change can't fill
// the page.
func TestLongTitleIsCut(t *testing.T) {
	t.Parallel()
	rows, _ := rowsOf(Facts{Pulls: []Pull{{Number: 1, Title: strings.Repeat("é", 300)}}})
	if got := []rune(rows[0].Title); len(got) != titleMax || got[titleMax-1] != '…' {
		t.Errorf("title is %d characters, ending in %q", len(got), got[len(got)-1])
	}
}

// The counts take in every change, past the six drawn; a draft and what
// waits for a person don't move.
func TestCounts(t *testing.T) {
	t.Parallel()
	f := Facts{MainRed: true, Pulls: []Pull{{Number: 1, Phase: stats.PhaseDraft}, {Number: 2, Phase: stats.PhaseNoTests}}}
	for i := range 7 {
		f.Pulls = append(f.Pulls, Pull{Number: 10 + i, Phase: stats.PhaseReady})
	}
	if c := Of(f); c.Count() != 9 || c.Moving != 7 || c.Held != 7 || len(c.Rows) != Shown {
		t.Errorf("counts = %d changes, %d moving, %d held, %d rows", c.Count(), c.Moving, c.Held, len(c.Rows))
	}
}

func TestPlainTitle(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"feat: Add a thing":  "Add a thing",
		"fix(web)!: Mend it": "Mend it",
		"Docs: words":        "words",
		"feat:":              "feat:",
		"Today: the line":    "Today: the line",
		"Fix the thing":      "Fix the thing",
		"  chore:  tidy  ":   "tidy",
	} {
		if got := PlainTitle(in); got != want {
			t.Errorf("PlainTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

// Main's tests are never called passing when nobody could read them, or when
// none has run (#1646).
func TestMainUnknownSaysWhy(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		unread, untested bool
		want             string
	}{
		{true, false, "Can't tell right now if tests pass on main"},
		{false, true, "No tests have run on main yet"},
		{false, false, ""},
	} {
		if got := MainUnknown(c.unread, c.untested); got != c.want {
			t.Errorf("unread %v, untested %v: %q, want %q", c.unread, c.untested, got, c.want)
		}
	}
}
