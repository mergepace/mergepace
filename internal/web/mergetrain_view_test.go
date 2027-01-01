package web

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// A running train is one line on Today with its pull requests and state, and
// each pull request in it says "Tested together" with the train's link (#5872).
func TestTodayShowsTheTrain(t *testing.T) {
	t.Parallel()
	app, _, _, _ := trainSite(t)
	ready(app, 1, 2)
	views := app.trainViews("acme/app")
	if len(views) != 1 {
		t.Fatalf("train lines %+v, want one", views)
	}
	v := views[0]
	if !strings.HasPrefix(v.Line, "Tested together: #1 and #2 testing") || !slices.Equal(v.PRs, []int{1, 2}) {
		t.Errorf("line %q prs %v", v.Line, v.PRs)
	}
	if !strings.HasSuffix(v.Href, "/acme/app/tree/mergepace/train/1") {
		t.Errorf("link %q, want the train's branch", v.Href)
	}
	d := liveData{Trains: views}
	rows := d.trainRows()
	if len(rows) != 1 || rows[0].Title != v.Line || rows[0].Href != v.Href {
		t.Errorf("rows %+v", rows)
	}
	in := uiRow{Title: "#1 a"}
	d.markInTrain(&in, 1)
	if in.Pill == nil || in.Pill.Text != "Tested together" || in.Action == nil || in.Action.Href != v.Href {
		t.Errorf("pull request in the train: %+v", in)
	}
	out := uiRow{Title: "#3 c"}
	d.markInTrain(&out, 3)
	if out.Pill != nil || out.Action != nil {
		t.Errorf("pull request outside the train marked: %+v", out)
	}
	// A pill already there (blocks tasks) stays; the card says it in its line.
	busy := uiRow{Line: "Ready", Pill: &uiPill{Text: "Blocks 2 tasks", Tone: toneWarn}, Action: &uiAction{Label: "Open", Href: "/x"}}
	d.markInTrain(&busy, 2)
	if busy.Pill.Text != "Blocks 2 tasks" || busy.Line != "Ready · Tested together" || busy.Action.Href != "/x" {
		t.Errorf("busy row %+v", busy)
	}
}

// repo_status lists the running train; with none running it lists none.
func TestRepoStatusListsTheTrain(t *testing.T) {
	t.Parallel()
	app, _, _, _ := trainSite(t)
	if got := app.trainsOut("acme/app"); len(got) != 0 {
		t.Fatalf("trains %+v before any runs", got)
	}
	ready(app, 1, 2)
	got := app.trainsOut("acme/app")
	if len(got) != 1 || got[0].Number != 1 || got[0].State != store.MergeTrainTesting || got[0].Branch != "mergepace/train/1" ||
		!slices.Equal(got[0].PullRequests, []int{1, 2}) {
		t.Fatalf("trains %+v", got)
	}
}

func TestTrainViewWords(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	run := mergequeue.Running{Number: 4, Branch: "mergepace/train/4", Started: start,
		Pulls: []mergequeue.TrainPull{{Number: 1431}, {Number: 1432}, {Number: 1433}}}
	v := trainViewOf(run, store.MergeTrainTesting, "https://host.example", "acme/app", start.Add(4*time.Minute+10*time.Second))
	if v.Line != "Tested together: #1431, #1432 and #1433 testing (4 min)" {
		t.Errorf("line %q", v.Line)
	}
	if got := trainViewOf(run, store.MergeTrainLanding, "https://host.example", "acme/app", start.Add(10*time.Second)).Line; got != "Tested together: #1431, #1432 and #1433 merging (under a minute)" {
		t.Errorf("landing line %q", got)
	}
}
