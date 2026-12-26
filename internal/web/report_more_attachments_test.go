package web

import (
	"html"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/attachments"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
)

// Stats says how many of the tasks handed out in the last 30 days had a
// file, by type, and how many came from someone who can't write, from the
// saved facts (#1261); the line is left out without them.
func TestReportCountsAttachedFiles(t *testing.T) {
	t.Parallel()
	pic := attachments.File{Name: "a.png", Kind: attachments.Picture}
	st := newMemAttached(
		attachments.Saved{Task: "#1", At: statsNow.Add(-time.Hour), Author: attachments.NotWriter, Files: []attachments.File{pic}},
		attachments.Saved{Task: "#2", At: statsNow.Add(-2 * time.Hour), Author: attachments.Writer, Files: []attachments.File{{Name: "b.docx", Kind: attachments.Word}}},
		attachments.Saved{Task: "#3", At: statsNow.Add(-3 * time.Hour), Author: attachments.Writer},
		attachments.Saved{Task: "#4", At: statsNow.Add(-40 * 24 * time.Hour), Author: attachments.NotWriter, Files: []attachments.File{pic}},
	)
	j := readyJob(&replay.Report{DefaultBranch: "main"})
	j.Days = 7
	base, app := reportSite(t, j)
	settleBackground(t, app)
	app.Now = func() time.Time { return statsNow }
	app.Usage = usageRows()
	app.Launch.Store = st
	_, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7")
	body = html.UnescapeString(body)
	if !strings.Contains(body, `data-more="`+stats.MoreAttached+`"`) {
		t.Fatalf("the attached files line is missing:\n%s", body)
	}
	for _, want := range []string{"Tasks with attached files (30 days):</strong> 2 of 3", "1 with a picture, 1 with a Word file · 1 from someone who can't write here"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	st.mu.Lock()
	st.fail = true
	st.mu.Unlock()
	if _, body := getReport(t, noFollow(), base+"/r/acme/app/report?days=7"); strings.Contains(body, `data-more="`+stats.MoreAttached+`"`) {
		t.Error("the line is shown though the saved facts can't be read")
	}
}
