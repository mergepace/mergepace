package web

import (
	"context"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeMergeFlow is the stats store with saved events.
type fakeMergeFlow struct {
	*fakeReportUsage
	evs []stats.Event
}

func (f *fakeMergeFlow) StatsEventsBetween(context.Context, string, time.Time, time.Time, []int, []string) ([]stats.Event, error) {
	return f.evs, nil
}

func mergeFlowReport(t *testing.T, extraMerged int) string {
	t.Helper()
	f := &fakeMergeFlow{fakeReportUsage: usageRows()}
	for i := range extraMerged {
		opened := statsNow.Add(-time.Duration(50+i) * time.Hour)
		f.pulls = append(f.pulls, store.StatsPull{Repo: "acme/app", PR: 100 + i, Opened: opened, Ended: opened.Add(time.Hour),
			Outcome: stats.OutcomeMerged, Parts: map[string]store.StatsPart{stats.PartMerge: {Seconds: 600, Starts: 1}}})
	}
	red := statsNow.Add(-30 * time.Hour)
	ev := func(kind, detail string, after time.Duration, pr int) stats.Event {
		return stats.Event{Event: events.Event{Repo: "acme/app", Kind: kind, Detail: detail, PR: pr, At: red.Add(after)}}
	}
	f.evs = []stats.Event{ev(events.MainRed, "aaaaaaaaaaaa", 0, 0), ev(events.MainGreen, "aaaaaaaaaaaa", 6*time.Minute, 0), ev(events.PRMerged, "", 36*time.Minute, 11)}
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	j.Days = 7
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = f
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	return html.UnescapeString(body)
}

// With 5 or more merges, the Report's More shows the merge flow numbers it can
// tell: the false stop as 36 minutes; the trains weren't read, so that line is
// left out rather than shown as 0.
func TestReportMergeFlow(t *testing.T) {
	t.Parallel()
	body := mergeFlowReport(t, 3)
	for _, key := range []string{"ready_to_merged", "false_stop"} {
		if !strings.Contains(body, `data-more="`+key+`"`) {
			t.Errorf("line %s missing:\n%s", key, body)
		}
	}
	if !strings.Contains(body, "36 min") {
		t.Errorf("the false stop of 36 minutes is missing")
	}
	if strings.Contains(body, `data-more="empty_trains"`) {
		t.Error("trains weren't read: the line must be left out")
	}
}

// With fewer than 5 merges nothing of it is shown.
func TestReportMergeFlowFewMerges(t *testing.T) {
	t.Parallel()
	body := mergeFlowReport(t, 0)
	for _, key := range []string{"ready_to_merged", "false_stop", "runs_per_merged", "empty_trains"} {
		if strings.Contains(body, `data-more="`+key+`"`) {
			t.Errorf("line %s shown with fewer than 5 merges", key)
		}
	}
}
