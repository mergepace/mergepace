package web

import (
	"html"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
)

// The Report says what stopped runs cost (#1475): the tasks interrupted, how
// many went on, the work lost and how soon agents were back after a reset.
func TestReportInterrupted(t *testing.T) {
	t.Parallel()
	ev := func(kind, task, detail string, ago time.Duration) stats.Event {
		return stats.Event{Event: events.Event{Repo: "acme/app", Kind: kind, Task: task, Detail: detail, At: statsNow.Add(-ago)}}
	}
	f := &fakeMergeFlow{fakeReportUsage: usageRows(), evs: []stats.Event{
		ev(events.RunInterrupted, "#5", "4", 30*time.Hour), ev(events.ClaimGranted, "#5", "", 29*time.Hour),
		ev(events.RunInterrupted, "#6", "3", 28*time.Hour), ev(events.CreditsBack, "", "6", 27*time.Hour)}}
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	j.Days = 7
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = f
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	body = html.UnescapeString(body)
	for _, want := range []string{`data-more="interrupted"><strong>Tasks interrupted:</strong> 2 <span class="hint">1 continued · 7 min of work lost`,
		`data-more="credits_back"><strong>Back at work after a limit reset:</strong> 6 min`} {
		if !strings.Contains(body, want) {
			t.Errorf("the Report lacks %q", want)
		}
	}
	f.evs = nil
	if _, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7"); strings.Contains(body, `data-more="interrupted"`) {
		t.Error("with no stop the line is left out")
	}
}
