package web

import (
	"context"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/replay"
)

// orgStateOf is "How it's going" from facts the server holds: main red
// first, then Setup, then no tasks, else all good.
func orgStateOf(red bool, setupTodo int, tasksKnown bool, tasks int) (string, string) {
	switch {
	case red:
		return goingRed, toneRed
	case setupTodo > 0:
		return goingSetup, toneAmber
	case tasksKnown && tasks == 0:
		return goingIdle, toneGrey
	}
	return goingOK, toneGreen
}

// orgRank orders the words problems first.
func orgRank(going string) int {
	switch going {
	case goingRed:
		return 0
	case goingSetup:
		return 1
	case goingPaused, goingNoStarts:
		return 2
	case goingIdle, goingUnread:
		return 3
	case goingOK:
		return 4
	}
	return 5
}

// storedReport is repo's newest finished report over days, from memory:
// it never starts a read.
func (s *Server) storedReport(repo string, days int) *replay.Report {
	rid := s.reportRepoID(repo)
	s.mu.Lock()
	defer s.mu.Unlock()
	var best *job
	for _, j := range s.jobs {
		if j.Days != days || !j.Done || j.Err != "" || j.Report == nil || !sameRepoRead(j, repo, rid) {
			continue
		}
		if best == nil || j.Started.After(best.Started) {
			best = j
		}
	}
	if best == nil {
		return nil
	}
	rep := *best.Report
	return &rep
}

// withCheckHeld keeps the pull requests whose merge check was made in
// the last 30 seconds, so overviewOf reuses it and reads nothing.
func (s *Server) withCheckHeld(repo string, open []codehost.Change) []codehost.Change {
	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []codehost.Change
	for _, p := range open {
		e, ok := s.merges[strings.ToLower(repo)+"#"+strconv.Itoa(p.Number)]
		if !ok || e.at.IsZero() || now.Sub(e.at) >= mergeCacheFor {
			continue
		}
		select {
		case <-e.done:
			out = append(out, p)
		default:
		}
	}
	return out
}

// heldMargin is how long before it runs out a held merge decision stops
// counting as held for All repositories (withKeptCheckHeld), so it can't
// run out between being picked and being reused.
const heldMargin = 5 * time.Second

// withKeptCheckHeld is withCheckHeld for a page reading only the kept
// repository IDs (keptIDsOnly): it keeps the pull requests whose held
// decision was made for the ID kept now, with heldMargin to spare, so
// overviewOf reuses each one. Under keptIDsOnly, an ID that is no longer
// kept reads as unknown; a decision made from that would say "ID unknown"
// and take the place of the fresh one held (decideMerge keeps decisions by
// ID). So when the kept ID can't be read, none is kept: the row shows no
// pull request needing you rather than replacing what the merge check
// decided.
func (s *Server) withKeptCheckHeld(ctx context.Context, repo string, open []codehost.Change) []codehost.Change {
	rid := s.readRepoID(ctx, repo)
	if rid.byID && rid.id == "" {
		return nil
	}
	want := rid.key()
	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []codehost.Change
	for _, p := range open {
		e, ok := s.merges[strings.ToLower(repo)+"#"+strconv.Itoa(p.Number)]
		if !ok || e.at.IsZero() || now.Sub(e.at) >= mergeCacheFor-heldMargin || e.repoID != want {
			continue
		}
		select {
		case <-e.done:
			out = append(out, p)
		default:
		}
	}
	return out
}

// orgRowFor works out one repository's row and its "Needs you" lines, and
// when its numbers were read (zero for a row of "—").
func (s *Server) orgRowFor(ctx context.Context, repo string) (orgRow, []orgNeed, time.Time) {
	row, needs, at := s.orgSnapshotRow(ctx, repo, orgBlankRow(repo))
	return s.withReport(row), needs, at
}

// withReport is row with the numbers of its repository's 7-day report,
// from memory, which is always the newest.
func (s *Server) withReport(row orgRow) orgRow {
	row.merged, row.TimeToMerge, row.hasReport, row.mergeHours = 0, "—", false, 0
	if rep := s.storedReport(row.Name, 7); rep != nil {
		row.merged, row.hasReport = rep.PullsMerged, true
		if rep.PullsMerged > 0 {
			row.TimeToMerge = replay.FormatHours(rep.MergeHoursMedian)
			row.mergeHours = rep.MergeHoursMedian
		}
	}
	return row
}

// Missing 7-day reports on All repositories (#1980): a visit starts at
// most one, and visits start none within orgReportGap of the last one
// started, so a page of many repositories (or many people opening it)
// never starts a burst of reads; they leave one replay slot (MaxRunning)
// free for people's own replays (addJobLeavingLocked, backgroundSlots): with
// a cap of 1 none is started, and the rows show "—" until someone opens
// the report. A report whose read failed isn't started again within
// orgReportRetry of the failure (job.Ended), not of its start.
const (
	orgReportGap   = 5 * time.Second
	orgReportRetry = 5 * time.Minute
)

// startOrgReport starts the 7-day report of the first of missing that has
// none being read and none failed within orgReportRetry, unless one was
// started within orgReportGap. It says whether one of missing's 7-day
// reports is being read now (the page then fetches its numbers again).
func (s *Server) startOrgReport(missing []string) bool {
	if len(missing) == 0 {
		return false
	}
	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	want := make(map[string]bool, len(missing))
	for _, r := range missing {
		want[strings.ToLower(r)] = true
	}
	// Each missing repository's newest 7-day report job.
	latest := map[string]*job{}
	reading := false
	for _, j := range s.jobs {
		k := strings.ToLower(j.Repo)
		if j.Days != 7 || !want[k] {
			continue
		}
		reading = reading || !j.Done
		if o := latest[k]; o == nil || j.Started.After(o.Started) {
			latest[k] = j
		}
	}
	if !s.orgReportAt.IsZero() && now.Sub(s.orgReportAt) < orgReportGap {
		return reading
	}
	for _, repo := range missing {
		if j := latest[strings.ToLower(repo)]; j != nil && (!j.Done || j.Err == "" || now.Sub(endedAt(j)) < orgReportRetry) {
			continue // being read, held meanwhile, or failed lately
		}
		j := &job{ID: newID(), Repo: repo, Days: 7, Started: now, Progress: "Starting"}
		if !s.addJobLeavingLocked(j, backgroundSlots) {
			break // the replay cap: a later visit starts it
		}
		s.orgReportAt = now
		if s.runReport != nil {
			s.runReport(j)
		} else {
			go s.run(j)
		}
		return true
	}
	return reading
}

// orgReading is the repositories of repos (lower case) that have a 7-day
// report being read now: their missing numbers are on the way.
func (s *Server) orgReading(repos []string) map[string]bool {
	want := make(map[string]bool, len(repos))
	for _, r := range repos {
		want[strings.ToLower(r)] = true
	}
	out := map[string]bool{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.jobs {
		if k := strings.ToLower(j.Repo); !j.Done && j.Days == 7 && want[k] {
			out[k] = true
		}
	}
	return out
}

// orgBlankRow is repo's row with no numbers: every one "—".
func orgBlankRow(repo string) orgRow {
	return orgRow{Name: repo, Link: repoPath(repo), Going: goingNone, Tone: toneGrey,
		Agents: "—", TimeToMerge: "—", Needs: "—", Setup: "—", SetupLink: setupAt(repo)}
}

// orgBuilt is one row of the page as built, with its "Needs you" lines
// and how old its numbers are.
type orgBuilt struct {
	row   orgRow
	needs []orgNeed
	at    time.Time
}

// orgRowSafe builds repo's row with build (orgRowFor), except that a row
// whose building panics is logged and shows what is kept for it (else no
// numbers), so one bad repository neither stops the server nor empties the
// page.
func (s *Server) orgRowSafe(ctx context.Context, repo string, build func(context.Context, string) (orgRow, []orgNeed, time.Time)) (b orgBuilt) {
	defer func() {
		if p := recover(); p != nil {
			s.Log.Error("All repositories: building a row failed; it shows what is kept for it",
				"repo", repo, "panic", p, "stack", string(debug.Stack()))
			b = orgBuilt{row: orgBlankRow(repo)}
			if k, ok := s.orgLast.get(repo, s.Now()); ok {
				b = orgBuilt{k.row, k.needs, k.at}
			}
		}
	}()
	r, n, at := build(ctx, repo)
	return orgBuilt{r, n, at}
}

// buildOrgRows builds each of repos' rows with build, orgWorkers at a
// time, in repos' order. build must not panic (orgRowSafe); a row whose
// context has ended shows what is kept for it (orgSnapshotRow), so every
// row is built, quickly, whatever happens to the visit.
func buildOrgRows(repos []string, build func(repo string) orgBuilt) []orgBuilt {
	rows := make([]orgBuilt, len(repos))
	next := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(orgWorkers, len(repos)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				rows[i] = build(repos[i])
			}
		}()
	}
	for i := range repos {
		next <- i
	}
	close(next)
	wg.Wait()
	return rows
}

// orgSnapshotRow is orgRowFor's numbers from the router's snapshot of
// repo, kept for later visits (orgKept); without a snapshot (or once ctx
// ends), the last row kept, else row as it is.
func (s *Server) orgSnapshotRow(ctx context.Context, repo string, row orgRow) (orgRow, []orgNeed, time.Time) {
	now := s.Now()
	kept := func() (orgRow, []orgNeed, time.Time) {
		if k, ok := s.orgLast.get(repo, now); ok {
			return k.row, k.needs, k.at
		}
		return row, nil, time.Time{}
	}
	if s.Router == nil || ctx.Err() != nil {
		return kept()
	}
	if _, _, ok := s.Router.CachedOpenPulls(repo); !ok {
		return kept() // nothing held now: no code-host read for it
	}
	// The overview's logic, over the pull requests whose merge check is
	// already held: a visit never starts a check, so it reads nothing.
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		return kept()
	}
	st, err := s.Router.Status(ctx, repo)
	if err != nil {
		return kept()
	}
	// The failing run's link is on the router's status, as on the
	// Overview (overviewFor): no code-host read for it (#2320).
	ov := s.overviewOf(ctx, repo, s.withKeptCheckHeld(ctx, repo, open), st.MainRed, mainFailingOf(st))
	// The same agents as the Overview's "agents working" tile: claims and
	// the runs Mergepace started that still run (#1879). One number, no
	// "of up to": the pace target counts builders on new tasks only, so
	// next to every agent working it would read "8 of up to 3".
	st = s.withStarts(ctx, repo, st)
	row.hasData = true
	row.agents = st.Agents
	row.Agents = strconv.Itoa(st.Agents)
	if _, _, ok := s.recentStarts(ctx, repo); !ok && s.Launch.Store != nil {
		// The runs Mergepace started couldn't be read just now (still
		// loading, or ctx ended), so st counts claims only and would miss
		// a run that holds none, such as one fixing a pull request. Keep
		// the number the Overview showed last rather than a smaller one
		// that looks real (#2922).
		if k, ok := s.orgLast.get(repo, s.Now()); ok && k.row.hasData && k.row.agents > st.Agents {
			row.agents = k.row.agents
			row.Agents = strconv.Itoa(k.row.agents)
			st.Agents = k.row.agents
		}
	}
	if st.Agents == 0 && st.MainRed {
		row.Agents = "Paused until fixed"
	}
	refs, _, tasksKnown := s.Router.CachedReadyTasks(repo)
	row.red = ov.MainRed != nil
	row.Going, row.Tone = orgStateOf(row.red, ov.SetupReq, tasksKnown, len(refs))
	if ov.SetupUnread && orgRank(row.Going) >= orgRank(goingIdle) { // nothing says it is fine yet
		row.Going, row.Tone = goingUnread, toneGrey
	}

	var needs []orgNeed
	if ov.MainRed != nil {
		needs = append(needs, mainRedNeed(repo, ov.MainRed))
	}
	for _, p := range ov.ForYou {
		needs = append(needs, orgNeed{Text: repo + " #" + strconv.Itoa(p.Number) + " " + p.Title + ": " + p.Needs, Link: p.Link})
	}
	for _, h := range s.heldNow(ctx, repo, tasksKnown) {
		needs = append(needs, orgNeed{Text: repo + ": task " + h.Ref + " " + h.Title + " " + heldWaits(h), Link: repoPath(repo)})
	}
	for _, r := range s.budgetReachedRows(ctx, repo) {
		needs = append(needs, orgNeed{Text: repo + ": " + r.Text, Link: r.Link})
	}
	// New test files waiting for an admin (#3677), as on Today, where
	// Accept and Ignore are.
	if p, ok := s.savedPatterns(ctx, repo); ok {
		for _, t := range p.Waiting {
			needs = append(needs, orgNeed{Text: repo + ": Looser: new test files found: " + t + ". Accept to count them as tests.", Link: repoPath(repo) + "#waiting"})
		}
	}
	if n := ov.SetupNeed; n != nil {
		needs = append(needs, orgNeed{Text: repo + ": " + n.Text, Link: n.Href})
	} else if ov.SetupReq > 0 {
		// Only the steps that need a person count, as on Today: optional
		// ones (usage reports, a second reviewer account) never do.
		needs = append(needs, orgNeed{Text: repo + ": " + plural(ov.SetupReq, "Setup step", "Setup steps") + " to do", Link: row.SetupLink})
	}
	row.setupTodo, row.setupUnread = ov.SetupReq, ov.SetupUnread
	row.needs = len(needs)
	if row.needs == 0 {
		row.Needs = "Nothing"
	} else {
		row.Needs = plural(row.needs, "item", "items")
	}
	switch {
	case ov.SetupTodo > 0:
		row.Setup = strconv.Itoa(ov.SetupTodo) + " to do"
	case ov.SetupUnread:
		row.Setup = "Checking"
	default:
		row.Setup = "Done"
	}
	s.orgLast.put(repo, row, needs, now)
	return row, needs, now
}

// mainRedNeed is All repositories' Needs you line while repo's main is
// red (m): it names the failing runs as Today does (#309) and links the
// failing run, or the repository when that isn't known.
func mainRedNeed(repo string, m *overviewMainRed) orgNeed {
	link := m.RunLink
	if link == "" {
		link = repoPath(repo)
	}
	return orgNeed{Text: repo + ": " + mainFailingWords(m.Failing).what + " on main", Link: link, red: true}
}
