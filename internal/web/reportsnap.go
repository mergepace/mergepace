package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/lastbuilt"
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

// reportState is what the server holds for the Report.
type reportState struct {
	// reportFacts is the Report's saved git-host facts per repository.
	reportFacts snapCache[reportFacts]
	// readReportFactsFn replaces the router read of those facts (tests).
	readReportFactsFn func(ctx context.Context, repo string) (reportFacts, bool)
	// reportKept is the last finished numbers (reportNumbers).
	reportKept struct {
		once sync.Once
		*lastbuilt.Kept[numbersKey, *reportStatsView]
	}
}

// The Report's numbers are worked out from many saved rows on every visit. The
// last finished ones are kept in this copy's memory, so a visit shows them,
// with their age, when the new ones take longer than frameWait; the page then
// asks for the new ones, which are made behind it.
const (
	reportKeptMax   = 256 // answers kept, and at most this share of one owner:
	reportKeptShare = 64
	// reportKeptOldest is how old the numbers may be that a page draws at
	// first, and reportKeptNow how old they may be anywhere else, where nothing
	// asks again.
	reportKeptOldest = 24 * time.Hour
	reportKeptNow    = time.Minute
	// reportBuildFor bounds the work on one answer, as a page's build is.
	reportBuildFor = soonBuildFor
)

// numbersKey is everything an answer depends on but the counted rows
// themselves. A repository that is another one by the same name, a setting
// saved or someone who may not see the usage finds nothing kept.
type numbersKey struct {
	repo, id string
	days     int
	usage    bool
	since    time.Time // what counts begins here (HistorySince)
	settings [sha256.Size]byte
}

// numbersKeyOf is the key of repo's numbers, from what is kept only: it never
// asks the code host. ok is false when the repository's identity or its settings
// aren't known, and nothing is kept.
func numbersKeyOf(ctx context.Context, s *Server, repo string, days int, usage bool) (k numbersKey, ok bool) {
	ctx = keptIDsOnly(ctx)
	id := s.readRepoID(ctx, repo)
	st, known := s.settingsShown(ctx, repo)
	if id.id == "" || !known {
		return k, false
	}
	cfg, err := s.repoConfigSaved(ctx, repo)
	if err != nil {
		return k, false
	}
	both, err := json.Marshal([]any{st, cfg})
	if err != nil {
		return k, false
	}
	since, _ := HistorySince(s, repo)
	return numbersKey{repo: strings.ToLower(repo), id: id.key(), days: days, usage: usage, since: since.UTC(), settings: sha256.Sum256(both)}, true
}

// reportNumbers is the Report's numbers (reportStatsViewFor) and when they
// were read: new ones, or the last finished ones no older than oldest when the
// new ones aren't there within frameWait. The view is the caller's own.
func reportNumbers(ctx context.Context, s *Server, repo string, days int, seeUsage bool, mayUndo func() bool, facts *reportFacts, oldest time.Duration) (*reportStatsView, time.Time) {
	at := s.Now()
	v := &reportStatsView{}
	if key, ok := numbersKeyOf(ctx, s, repo, days, seeUsage); ok && s.statsStore() != nil {
		s.reportKept.once.Do(func() {
			s.reportKept.Kept = lastbuilt.New[numbersKey, *reportStatsView](reportKeptMax, reportKeptShare, func(k numbersKey) string { return ownerOf(k.repo) })
		})
		b, ok := s.reportKept.Get(ctx, key, lastbuilt.Ask[*reportStatsView]{
			Build: func(ctx context.Context) (*reportStatsView, bool) {
				v := s.reportStatsViewFor(ctx, repo, days, seeUsage, facts)
				read := v.Failed == "" && ctx.Err() == nil && (v.Usage == nil || !v.Usage.Failed)
				return v, read
			},
			Go:    func(f func()) { s.goBackground("report numbers", f) },
			Limit: reportBuildFor, Now: s.Now, Oldest: oldest,
			Late: func() <-chan time.Time { return s.frameAfter(pageWait(frameWait)) },
		})
		if ok {
			*v, at = *b.V, b.At
		} else {
			v.host, v.Failed = hostInfo(s.Router, repo), msgStatsFailed
		}
	} else {
		v = s.reportStatsViewFor(ctx, repo, days, seeUsage, facts)
	}
	// What the page adds for its viewer (withMakeTask) goes in lists of its own.
	v.Suggestions, v.More = slices.Clone(v.Suggestions), slices.Clone(v.More)
	v.Applied = reportAppliedOf(repo, days, v.window, mayUndo)
	return v, at
}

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
	// MainUntested: main's test runs were read and there is none, so nobody
	// can say how long it worked.
	MainUntested bool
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
	if st, err := s.Router.Status(ctx, repo); err == nil {
		f.MainUntested = st.MainUntested
	}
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
func requireSaved(ctx context.Context, s *Server, repo string) string {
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
