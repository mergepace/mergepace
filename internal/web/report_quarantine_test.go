package web

import (
	"context"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeQuarantine is the stats store with a quarantine list, and failure
// counts that depend on how many days the Report asks for.
type fakeQuarantine struct {
	*fakeReportUsage
	list []store.QuarantinedTest
	// byDays is the count of each test, by the days between from and to.
	byDays map[int]map[string]int
}

func (f *fakeQuarantine) QuarantineFailures(_ context.Context, _ string, from, to time.Time) (map[string]int, []store.QuarantinedTest, error) {
	days := int(to.Sub(from).Round(24*time.Hour) / (24 * time.Hour))
	out := map[string]int{}
	for _, q := range f.list {
		out[q.Test] = f.byDays[days][q.Test]
	}
	return out, f.list, nil
}

func quarantineReport(t *testing.T, f *fakeQuarantine, days string) string {
	t.Helper()
	f.fakeReportUsage = usageRows()
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	j.Days = map[string]int{"3": 3, "7": 7, "14": 14}[days]
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = f
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days="+days)
	return html.UnescapeString(body)
}

// quarantineSection is the part of the page that is the quarantine card.
func quarantineSection(body string) string {
	i := strings.Index(body, `id="quarantine-fold"`)
	if i < 0 {
		return ""
	}
	if j := strings.Index(body[i:], "</details>"); j >= 0 {
		return body[i : i+j]
	}
	return body[i:]
}

// The Report lists each quarantined test with its issue and how often it
// failed; the period changes the count.
func TestReportQuarantineListed(t *testing.T) {
	t.Parallel()
	f := &fakeQuarantine{
		list: []store.QuarantinedTest{{Test: "TestSlow", Issue: 42}, {Test: "TestNew"}},
		byDays: map[int]map[string]int{
			3: {"TestSlow": 1}, 7: {"TestSlow": 4}, 14: {"TestSlow": 4},
		},
	}
	week := quarantineReport(t, f, "7")
	week = quarantineSection(week)
	for _, want := range []string{"Quarantined tests", "TestSlow", `href="https://github.com/acme/app/issues/42"`, "not filed yet", "<td>4</td>"} {
		if !strings.Contains(week, want) {
			t.Errorf("7 days: %q missing:\n%s", want, week)
		}
	}
	if three := quarantineSection(quarantineReport(t, f, "3")); !strings.Contains(three, "<td>1</td>") || strings.Contains(three, "<td>4</td>") {
		t.Errorf("3 days should count 1 failure, not 4:\n%s", three)
	}
	if long := quarantineSection(quarantineReport(t, f, "14")); !strings.Contains(long, "last 7 days") {
		t.Errorf("14 days should say the reads cover a week")
	}
}

// With nothing quarantined the section doesn't show.
func TestReportQuarantineEmpty(t *testing.T) {
	t.Parallel()
	if body := quarantineReport(t, &fakeQuarantine{}, "7"); strings.Contains(body, `id="quarantine-fold"`) {
		t.Errorf("an empty list was shown:\n%s", body)
	}
}
