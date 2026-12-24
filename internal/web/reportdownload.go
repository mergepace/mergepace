package web

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
)

// reportRetrySeconds is report.json's Retry-After while its report is
// being read.
const reportRetrySeconds = 5

// downloadMaxAge is how old the stored report may be to be downloaded while
// a newer read runs. After a quiet time the last one can be days old: the
// page may show it with its age, a file can't say so.
const downloadMaxAge = 24 * time.Hour

// reportJSON is "Download the data (JSON)" on the Report: the stored report
// for ?days= as a file, with the same access and period as the page. While
// there is no report yet, its changed files are still being read (their
// numbers would be zeros that look real), or it is old and a newer one is
// being read (downloadWaits), it answers 202 {"status":"reading"} with
// Retry-After, and starts the read when none runs (not for a request
// another site makes: that starts nothing), so a script that asks again
// gets the file (#3062). The page's button waits for the same
// (reportBody.Downloadable).
//
// Its stats and default_branch_failing_hours are the page's: for the period
// that ends today, from the same saved facts.
func (s *Server) reportJSON(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	n := s.days(r, repo)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	start := r.Header.Get("Sec-Fetch-Site") != "cross-site"
	c, ok, _ := s.latestOrStart(repo, n, start)
	if !ok || !c.Done || c.Err != "" || c.Report == nil || c.Report.FilesPending || downloadWaits(s, repo, n, c) {
		w.Header().Set("Retry-After", strconv.Itoa(reportRetrySeconds))
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"status":"reading"}`+"\n")
		return
	}
	facts, _ := s.reportFactsFor(r, repo)
	rep, st := *c.Report, s.reportStats(r, repo, n, s.Now(), facts)
	if st != nil && st.State != statsNoDatabase && st.State != statsFailed && st.State != statsNoDataYet {
		rep.FailingHours = math.Round(st.Wasted.mainTotals().RedAfterMerge.Hours()*100) / 100
	}
	out := struct {
		*replay.Report
		Stats *statsAnswer `json:"stats,omitempty"`
	}{&rep, st}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s-report-%dd.json\"", strings.ReplaceAll(repo, "/", "-"), n))
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
}

// downloadWaits reports whether shown, the stored report of repo over days,
// is too old to download now because a newer one is being read. When that
// read ends without a report, the old one is offered again.
func downloadWaits(s *Server, repo string, days int, shown job) bool {
	to := shown.Report.To
	return !to.IsZero() && s.Now().Sub(to) > downloadMaxAge && newerReadRuns(s, repo, days, shown.Started)
}
