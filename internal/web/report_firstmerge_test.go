package web

import (
	"context"
	"errors"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
)

// fakeFirstMerge is the stats store with the saved first run and first merge.
type fakeFirstMerge struct {
	*fakeReportUsage
	code, taken, merged time.Time
	err                 error
}

func (f *fakeFirstMerge) OnboardingTimes(context.Context, string) (time.Time, time.Time, time.Time, error) {
	return f.code, f.taken, f.merged, f.err
}

func firstMergeReport(t *testing.T, f *fakeFirstMerge) string {
	t.Helper()
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	j.Days = 7
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = f
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	return html.UnescapeString(body)
}

// With a first run step before the first merge, the Report says how long
// it took; every other case leaves the line out (never 0 or "unknown").
func TestReportFirstMerge(t *testing.T) {
	t.Parallel()
	at := statsNow.Add(-72 * time.Hour)
	tests := []struct {
		name string
		f    *fakeFirstMerge
		want bool
	}{
		{"code then first merge", &fakeFirstMerge{code: at, taken: at.Add(time.Minute), merged: at.Add(130 * time.Minute)}, true},
		{"no first run step", &fakeFirstMerge{taken: at, merged: at}, false},
		{"no first merge yet", &fakeFirstMerge{code: at, taken: at}, false},
		{"code recorded by a visit, no task taken", &fakeFirstMerge{code: at, merged: at.Add(40 * time.Minute)}, false},
		{"merge before the first run", &fakeFirstMerge{code: at, taken: at, merged: at.Add(-time.Hour)}, false},
		{"read failed", &fakeFirstMerge{code: at, taken: at, merged: at.Add(time.Hour), err: errors.New("db down")}, false},
	}
	for _, tt := range tests {
		tt.f.fakeReportUsage = usageRows()
		body := firstMergeReport(t, tt.f)
		if got := strings.Contains(body, `data-line="first-merge"`); got != tt.want {
			t.Errorf("%s: line shown = %v, want %v", tt.name, got, tt.want)
		}
		if tt.want && !strings.Contains(body, "2 h 10 min after the first run") {
			t.Errorf("%s: the time is missing:\n%s", tt.name, body)
		}
	}
}
