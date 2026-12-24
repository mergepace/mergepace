package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// The Report on the shared page snapshot (#6054, #6045). Everything the
// Report shows comes from saved rows except two facts that ask the git
// host through the router: where each wait on a blocker really ends
// (route.BlockerRoots) and what the merge limit is (mergeLimitFacts). Those
// two are saved per repository as page "report" (page_snaps), so a visit
// shows the saved numbers at once, "Updated 3 minutes ago · updating", and
// one read at a time per repository brings them up to date behind it.
// Actions (Undo, Apply) never use it: they decide from fresh data.
const (
	reportFresh    = 10 * time.Minute
	reportMaxAge   = 30 * time.Minute
	reportTimeout  = 30 * time.Second
	reportCoalesce = 30 * time.Second
	// reportFactsDays is the period the roots are worked out for: the
	// longest the Report offers, so every shorter one finds its blockers.
	reportFactsDays = 30
)

// reportFacts are the git-host facts of one repository's Report.
type reportFacts struct {
	// Roots is BlockerRoots' answer for every blocker waited on in the
	// longest period; nil when the router couldn't answer.
	Roots map[string]route.BlockerRoot
	// MergeLimit and MergeCI are mergeLimitFacts' answer.
	MergeLimit int
	MergeCI    float64
	// OpenTasks are the first open tasks of the queue (route.MaxQueue at
	// most) as rule 26 reads them, with the agent runs each took in the
	// period; nil when the router couldn't answer. Test runs per task are
	// not known here and stay 0.
	OpenTasks []stats.FlowTask
	// OpenPulls are the open pull requests as the router last saw them;
	// PullsKnown is false when it couldn't say, or a fork's is open (those
	// aren't listed). A pull request known not to be open is never named as
	// the one to merge first.
	OpenPulls  []int
	PullsKnown bool
	// Require is requireState's answer ("" when the git host couldn't say):
	// saved so a visit never asks for it.
	Require string
}

// pullEnded says whether the pull request pr is known not to be open.
func (f *reportFacts) pullEnded(pr int) bool {
	return f.PullsKnown && !slices.Contains(f.OpenPulls, pr)
}

// rootsFor is statsFacts.BlockerRoots from the saved facts: only the
// blockers asked for, and none the read didn't know (they stay as they are).
func (f *reportFacts) rootsFor(waiting map[string][]string) map[string]route.BlockerRoot {
	out := make(map[string]route.BlockerRoot, len(waiting))
	for b := range waiting {
		if r, ok := f.Roots[b]; ok {
			out[b] = r
		}
	}
	return out
}

// reportSnap is the Report's page snapshot.
var reportSnap = &snapPage[reportFacts]{
	page:     "report",
	job:      "report-facts",
	fresh:    reportFresh,
	maxAge:   reportMaxAge,
	timeout:  reportTimeout,
	coalesce: reportCoalesce,
	cache:    func(s *Server) *snapCache[reportFacts] { return &s.reportFacts },
	read:     readReportFacts,
	// A read the router couldn't answer would replace good facts.
	keep:   func(d reportFacts) bool { return d.Roots != nil },
	encode: encodeReportFacts,
	decode: decodeReportFacts,
}

// readReportFacts reads repo's two facts from the router.
func readReportFacts(s *Server, ctx context.Context, repo string) (reportFacts, bool) {
	if s.readReportFactsFn != nil {
		return s.readReportFactsFn(ctx, repo)
	}
	var f reportFacts
	if s.Router == nil {
		return f, false
	}
	f.MergeLimit, f.MergeCI = s.mergeLimitFacts(ctx, repo)
	if s.GitHub != nil && s.App != nil {
		f.Require = s.requireState(ctx, repo)
	}
	x := s.statsStore()
	if x == nil {
		return f, false
	}
	now := s.Now()
	from, to := statsPeriod(reportFactsDays, now)
	rows, err := readStatsRows(ctx, x, []string{repo}, from, to, now)
	if err != nil {
		return f, false
	}
	f.OpenTasks = openFlowTasks(ctx, s.Router, repo, rows.tasks)
	if pulls, _, ok := s.Router.CachedOpenPulls(repo); ok && !s.Router.CachedHasForks(repo) {
		f.PullsKnown = true
		for _, p := range pulls {
			f.OpenPulls = append(f.OpenPulls, p.Number)
		}
	}
	blockers(rows.blockers, rows.tasks, nil, false, func(waiting map[string][]string) map[string]route.BlockerRoot {
		f.Roots = s.Router.BlockerRoots(ctx, repo, waiting)
		return f.Roots
	})
	return f, false
}

// openFlowTasks is repo's queued tasks as rule 26 reads them. The agent runs
// of a task are its rounds an agent took, from the saved task rows.
func openFlowTasks(ctx context.Context, rt *route.Router, repo string, rounds []store.StatsTask) []stats.FlowTask {
	q, err := rt.Queue(ctx, repo)
	if err != nil {
		return nil
	}
	runs := map[string]int{}
	for _, r := range rounds {
		if !r.Taken.IsZero() {
			runs[r.Task]++
		}
	}
	out := make([]stats.FlowTask, 0, len(q.Tasks))
	for _, t := range q.Tasks {
		out = append(out, stats.FlowTask{Ref: t.Ref, Title: t.Title, Paths: t.Paths, AgentRuns: runs[t.Ref]})
	}
	return out
}

// reportFactsFor is repo's facts for a visit on r: the last read at once,
// however old, never waiting for the git host. updated says how old the
// facts are ("… 3 minutes ago · updating") for data a minute old or more. With
// none yet (a first visit) the facts are empty (no blocker rewritten, no
// merge limit) and the read behind it fills them in.
func (s *Server) reportFactsFor(r *http.Request, repo string) (f *reportFacts, updated string) {
	res, has := reportSnap.entryFor(s, r, repo)
	if !has {
		return &reportFacts{}, ""
	}
	d := res.d
	if res.age < time.Minute || !res.saved && !res.updating {
		return &d, ""
	}
	updated = "Waits and merge limits are from " + agoText(res.age)
	if res.updating {
		updated += " · updating"
	}
	return &d, updated
}

// WaitReportReads waits for the reads of the Report's facts in flight (tests).
func (s *Server) WaitReportReads() { s.reportFacts.WG.Wait() }

// reportFactsGob encodes and decodes the saved data (snapGob).
var reportFactsGob = newSnapGob[reportFacts]()

var (
	encodeReportFacts = reportFactsGob.encode
	decodeReportFacts = reportFactsGob.decode
)

// requireSaved is requireState's answer from memory or the saved answers
// only, never from the git host: "" when none is kept. The Report reads it
// on a visit, so a visit makes no call.
func (s *Server) requireSaved(ctx context.Context, repo string) string {
	s.mu.Lock()
	var c requireEntry
	var ok bool
	if s.requires != nil {
		c, ok = s.requires.Get(strings.ToLower(repo))
	}
	s.mu.Unlock()
	if ok && c.state != "" {
		return c.state
	}
	if st, _, _, ok := s.savedAccessFact(ctx, factRequire, repo, ""); ok && requireStates[st] {
		return st
	}
	return ""
}
