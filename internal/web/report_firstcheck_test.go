package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// fakeFirstChecks answers FirstCheckCounts from fixed counts for the
// period asked for (the one that ends latest) and the one before.
type fakeFirstChecks struct {
	*fakeReportUsage
	cur, before stats.FirstChecks
	err         error
	mu          sync.Mutex
	asked       [][2]time.Time
}

func (f *fakeFirstChecks) FirstCheckCounts(_ context.Context, _ string, from, to time.Time) (stats.FirstChecks, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, [2]time.Time{from, to})
	if f.err != nil {
		return stats.FirstChecks{}, f.err
	}
	if len(f.asked) == 1 {
		return f.cur, nil
	}
	return f.before, nil
}

func firstCheckReport(t *testing.T, f *fakeFirstChecks) string {
	t.Helper()
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	j.Days = 7
	base, app := reportSite(t, j)
	app.Now = func() time.Time { return statsNow }
	app.Usage = f
	u, err := url.Parse(base + "/r/acme/app/report?days=7")
	if err != nil {
		t.Fatal(err)
	}
	body := reportPanelOf(t, noFollow(), u, weekrows.Agents)
	return body
}

// The Report says how many new tasks passed the check first time, for the
// period and the one before, as a count while there are fewer than 20.
func TestReportShowsFirstChecks(t *testing.T) {
	t.Parallel()
	f := &fakeFirstChecks{fakeReportUsage: usageRows(), cur: stats.FirstChecks{Passed: 3, Failed: 2}, before: stats.FirstChecks{Passed: 1, Failed: 1}}
	body := firstCheckReport(t, f)
	want := "3 of 5 new tasks passed the check on the first try (the 7 days before: 1 of 2 new tasks)."
	_, card, _ := strings.Cut(body, `id="firstcheck-card"`)
	card, _, _ = strings.Cut(card, "</section>")
	if !strings.Contains(card, want) || strings.Contains(card, "%)") {
		t.Errorf("line missing, or a percentage under 20 tasks:\n%s", body)
	}
	f.mu.Lock()
	asked := f.asked
	f.mu.Unlock()
	if len(asked) != 2 || !asked[1][1].Equal(asked[0][0]) || !asked[0][0].Before(asked[0][1]) {
		t.Errorf("periods asked = %v, want the period then the one before it, ending where it starts", asked)
	}
}

// With no new task that has a saved result there is no line; a failed read
// leaves it out with no error on the page.
func TestReportFirstChecksLeftOut(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]*fakeFirstChecks{
		"none":  {fakeReportUsage: usageRows()},
		"error": {fakeReportUsage: usageRows(), cur: stats.FirstChecks{Passed: 9}, err: errors.New("db down")},
	} {
		body := firstCheckReport(t, f)
		if strings.Contains(body, "on the first try") || strings.Contains(body, "db down") {
			t.Errorf("%s: the page shows the line or the error:\n%s", name, body)
		}
	}
}
