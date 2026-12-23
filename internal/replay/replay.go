// Package replay reads a repository's recent pull requests and CI runs and
// reports where work collided, where CI time was thrown away and how long the
// default branch stayed broken — then says what Mergepace would change.
package replay

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/stats"
)

// Data is everything a replay needs, fetched once.
type Data struct {
	Repo          string
	DefaultBranch string
	// RepoID is the host's stable ID of the repository, for the reads that
	// follow (a change's files).
	RepoID   string
	From, To time.Time
	Pulls    []Pull
	Runs     []codehost.Run
	// FilesPending is set while the pull requests carry no changed files yet.
	FilesPending bool
}

// Pull is a change (pull request) as replay keeps it: the host's neutral
// Change and the paths it touches, which are read apart from it.
type Pull struct {
	codehost.Change
	// Files are the paths the change touches; empty until they have been
	// read (Data.FilesPending).
	Files []string
}

// Host is what replay reads from a code host: the repository, the changes
// open at some point in a stretch of time and the runs created in it, and
// each change's files. Any adapter that reads windows is one.
type Host interface {
	// Repo reads a repository by path (owner/name), for its ID and default
	// branch.
	Repo(ctx context.Context, path string) (codehost.Repo, error)
	// ChangeFiles lists the paths a change touches.
	ChangeFiles(ctx context.Context, repoID string, number int) (codehost.Files, error)
	codehost.Windowed
}

// changedPaths reads a change's paths: the host's cheap read when it has one
// (codehost.PathLister: one read, as replay always made), else ChangeFiles.
func changedPaths(ctx context.Context, h Host, repoID string, number int) ([]string, error) {
	if pl, ok := h.(codehost.PathLister); ok {
		return pl.ChangedPaths(ctx, repoID, number)
	}
	files, err := h.ChangeFiles(ctx, repoID, number)
	return files.Paths, err
}

// Progress is called while fetching so a UI can show what's happening.
type Progress func(msg string)

// Fetch downloads pull requests (with their files) and workflow runs created
// in [from, to).
func Fetch(ctx context.Context, h Host, owner, name string, from, to time.Time, progress Progress) (Data, error) {
	d, err := FetchBasics(ctx, h, owner, name, from, to, progress)
	if err != nil {
		return d, err
	}
	return d, FetchFiles(ctx, h, &d, progress)
}

// FetchBasics downloads pull requests (without their changed files) and
// workflow runs created in [from, to). It is quick: everything but the files
// table of a report can be worked out from it. FetchFiles adds the files.
func FetchBasics(ctx context.Context, h Host, owner, name string, from, to time.Time, progress Progress) (Data, error) {
	if progress == nil {
		progress = func(string) {}
	}
	d := Data{Repo: owner + "/" + name, From: from, To: to, FilesPending: true}
	repo, err := h.Repo(ctx, owner+"/"+name)
	if err != nil {
		return d, err
	}
	d.DefaultBranch = repo.DefaultBranch
	d.RepoID = repo.ID

	progress("Reading pull requests")
	changes, err := h.ChangesBetween(ctx, repo.ID, from, to)
	if err != nil {
		return d, err
	}
	for _, c := range changes {
		// Keep pull requests that were open at some point in [from, to).
		if p := (Pull{Change: c}); keepInWindow(p, from, to) {
			d.Pulls = append(d.Pulls, p)
		}
	}

	progress("Reading CI runs")
	runs, err := h.RunsBetween(ctx, repo.ID, "", from, to)
	if err != nil {
		return d, err
	}
	d.Runs = runs
	return d, nil
}

// FetchFiles reads the changed files of d's pull requests, one request each,
// and clears d.FilesPending. It leaves d as it was if it fails. A change
// whose files the host no longer has (its commits are gone) is left without
// files, and progress says how many; when no change's files read, that is
// the error.
func FetchFiles(ctx context.Context, h Host, d *Data, progress Progress) error {
	if progress == nil {
		progress = func(string) {}
	}
	pulls := make([]Pull, len(d.Pulls))
	copy(pulls, d.Pulls)
	var gone int
	var goneErr error
	for i := range pulls {
		if i%10 == 0 {
			progress(fmt.Sprintf("Reading changed files: %d of %d pull requests", i, len(pulls)))
		}
		files, err := changedPaths(ctx, h, d.RepoID, pulls[i].Number)
		if errors.Is(err, codehost.ErrNotFound) {
			gone, goneErr = gone+1, err
			continue
		}
		if err != nil {
			return err
		}
		pulls[i].Files = files
	}
	if gone > 0 && gone == len(pulls) {
		return goneErr
	}
	if gone > 0 {
		progress(fmt.Sprintf("Left out of the same-file numbers: %d of %d pull requests, whose changed files can't be read any more", gone, len(pulls)))
	}
	d.Pulls, d.FilesPending = pulls, false
	return nil
}

// Report is the result of a replay. Durations are in hours or minutes as named.
type Report struct {
	Repo          string    `json:"repo"`
	DefaultBranch string    `json:"default_branch"`
	From          time.Time `json:"from"`
	To            time.Time `json:"to"`

	PullsOpened        int     `json:"pulls_opened"`
	PullsMerged        int     `json:"pulls_merged"`
	PullsClosed        int     `json:"pulls_closed_unmerged"`
	PullsOpen          int     `json:"pulls_still_open"`
	AgentPulls         int     `json:"agent_pulls"`
	MaxOpenAtOnce      int     `json:"max_open_at_once"`
	MergeHoursMedian   float64 `json:"merge_hours_median"`
	MergeHoursP90      float64 `json:"merge_hours_p90"`
	MergedPerDay       float64 `json:"merged_per_day"`
	PullsWithGenerated int     `json:"pulls_touching_generated_files"`

	// HotFiles and SameFileTimes are one count (#3266): pairs of agent
	// pull requests open at the same time that changed at least one same
	// file, generated files included. HotFiles lists the files that stand
	// out among them; SameFileTimes is how many pairs there are, each once
	// however many files it shares.
	HotFiles      []HotFile `json:"hot_files"`
	SameFileTimes int       `json:"same_file_times"`

	Runs              int     `json:"ci_runs"`
	RunsCancelled     int     `json:"ci_runs_cancelled"`
	RunsFailed        int     `json:"ci_runs_failed"`
	CancelledMinutes  float64 `json:"ci_minutes_before_cancel"`
	RunMinutesMedian  float64 `json:"ci_run_minutes_median"`
	RunMinutesP90     float64 `json:"ci_run_minutes_p90"`
	MainRuns          int     `json:"default_branch_runs"`
	MainRunsCancelled int     `json:"default_branch_runs_cancelled"`

	// RedMainHours is all the time the default branch was red, merge or
	// not, each workflow's stretches added up. FailingHours is the Report
	// page's measure (stats.MainTotals.Failing): from the merge that broke
	// the tests on the default branch to the next passing run, time several
	// workflows share counted once.
	RedMain      []Window `json:"red_default_branch"`
	RedMainHours float64  `json:"red_default_branch_hours"`
	FailingHours float64  `json:"default_branch_failing_hours"`

	Suggestions []Suggestion `json:"suggestions"`

	// FilesPending means the changed files are still being read, so
	// HotFiles, SameFileTimes and PullsWithGenerated are not filled in yet.
	FilesPending bool `json:"files_pending,omitempty"`
	// FilesFailed means they could not be read; those two are left empty.
	FilesFailed bool `json:"files_failed,omitempty"`
}

// HotFile is a file many open pull requests touched at the same time.
type HotFile struct {
	Path       string  `json:"path"`
	Pulls      int     `json:"pulls"`
	AvgOverlap float64 `json:"avg_overlap"`
	MaxOverlap int     `json:"max_overlap"`
	Generated  bool    `json:"generated"`
}

// Window is a stretch of time when the default branch's CI was red.
type Window struct {
	Workflow string    `json:"workflow"`
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Ongoing  bool      `json:"ongoing"`
}

// Hours is the window's length.
func (w Window) Hours() float64 { return w.To.Sub(w.From).Hours() }

// Suggestion is something Mergepace would change, with the evidence for it.
type Suggestion struct {
	Rule     string `json:"rule"`
	Title    string `json:"title"`
	Evidence string `json:"evidence"`
	// Kind is who acts (design, "Suggestions that act"); Target is the one
	// place to act, or TargetNone when this server has none yet.
	Kind   Kind   `json:"kind,omitempty"`
	Target Target `json:"target,omitempty"`
}

// Kind says who acts on a suggestion: one definition, in stats.
type Kind = stats.Kind

const (
	KindDone = stats.KindDone
	KindAuto = stats.KindAuto
	KindAsk  = stats.KindAsk
)

// Target is the one place a person acts on a suggestion.
type Target string

const (
	// TargetNone: the place doesn't exist on this server yet. The screen
	// says "Not available on this server yet" instead of a dead end.
	TargetNone Target = ""
	// TargetHandout: Rules › How work is handed out.
	TargetHandout Target = "handout"
	// TargetCIDoc: Mergepace's CI guide (the light first step).
	TargetCIDoc Target = "ci_doc"
)

// NotAvailable is what a screen says for a suggestion whose Target is
// TargetNone.
const NotAvailable = stats.NotAvailable

// Resolve returns the suggestion as a screen shows it. dispatcherOn is
// true when Mergepace starts the agents. A suggestion from a report saved
// before kinds existed gets its kind and target from its rule. Kind is
// never KindAuto in the result: nothing applies one yet, so it is KindAsk,
// whose action is Target (TargetNone says "not available").
func (s Suggestion) Resolve(dispatcherOn bool) Suggestion {
	s.Kind, s.Target = kindOf(s.Rule, dispatcherOn)
	if s.Rule == "pace" && s.Kind == KindDone {
		// Shown under "Already on", so it says what is happening, not what to do.
		s.Title = "New agent work starts only as fast as pull requests merge"
	}
	return s
}

// kindOf is the design's table for the replay's rules. A rule that isn't in
// it has no action, so it says so.
func kindOf(rule string, dispatcherOn bool) (Kind, Target) {
	switch rule {
	case "pace":
		if dispatcherOn {
			return KindDone, TargetNone
		}
		return KindAsk, TargetHandout
	case "ci":
		return KindAsk, TargetCIDoc
	case "routing":
		// As rule 9: Mergepace would apply routing.one_at_a_time itself
		// (not built), or the work is a task a person writes.
		return KindAsk, TargetNone
	}
	return KindAsk, TargetNone
}

// Shown is the suggestions a screen shows, resolved (Resolve). A suggestion
// for something Mergepace can't do yet (reverting the commit that breaks
// main) is left out, including in reports saved before it was hidden.
func (r *Report) Shown(dispatcherOn bool) []Suggestion {
	if r == nil {
		return nil
	}
	var out []Suggestion
	for _, s := range r.Suggestions {
		if s.Rule == "revert" {
			continue
		}
		out = append(out, s.Resolve(dispatcherOn))
	}
	return out
}

// Analyze turns fetched data into a report. now is used for pull requests and
// red windows that are still open.
func Analyze(d Data, cfg config.Config, now time.Time) Report {
	r := Report{Repo: d.Repo, DefaultBranch: d.DefaultBranch, From: d.From, To: d.To, FilesPending: d.FilesPending}
	end := d.To
	if now.Before(end) {
		end = now
	}

	// Pull requests. Data may include pull requests opened before the window
	// that were still open in it; they count for merges, overlap and "open at
	// once", but not as "opened".
	inWindow := func(t time.Time) bool { return !t.Before(d.From) && t.Before(d.To) }
	var mergeHours []float64
	for _, p := range d.Pulls {
		if !p.Created.Before(d.From) {
			r.PullsOpened++
		}
		switch {
		case !p.Merged.IsZero():
			if inWindow(p.Merged) {
				r.PullsMerged++
				mergeHours = append(mergeHours, p.Merged.Sub(p.Created).Hours())
			}
		case !p.Closed.IsZero():
			if inWindow(p.Closed) {
				r.PullsClosed++
			}
		default:
			r.PullsOpen++
		}
		if IsAgent(p.Change, cfg) {
			r.AgentPulls++
		}
		for _, f := range p.Files {
			if match.Any(cfg.Generated, f) {
				r.PullsWithGenerated++
				break
			}
		}
	}
	r.MergeHoursMedian = round1(percentile(mergeHours, 50))
	r.MergeHoursP90 = round1(percentile(mergeHours, 90))
	if days := d.To.Sub(d.From).Hours() / 24; days > 0 {
		r.MergedPerDay = round1(float64(r.PullsMerged) / days)
	}
	r.MaxOpenAtOnce = maxOpen(d.Pulls, d.From, end)
	agents := agentOpenPulls(d.Pulls, cfg, d.From, end)
	r.HotFiles = hotFiles(agents, cfg)
	r.SameFileTimes = sameFileTimes(agents)

	// CI runs.
	var runMinutes []float64
	for _, run := range d.Runs {
		r.Runs++
		started := run.Created
		if !run.Started.IsZero() {
			started = run.Started
		}
		mins := run.Updated.Sub(started).Minutes()
		switch {
		case run.Result == codehost.RunCancelled:
			r.RunsCancelled++
			r.CancelledMinutes += math.Max(0, mins)
		case runFailed(run):
			r.RunsFailed++
			runMinutes = append(runMinutes, mins)
		case run.Result == codehost.RunPassed:
			runMinutes = append(runMinutes, mins)
		}
		if run.Branch == d.DefaultBranch && run.Event == "push" {
			r.MainRuns++
			if run.Result == codehost.RunCancelled {
				r.MainRunsCancelled++
			}
		}
	}
	r.CancelledMinutes = math.Round(r.CancelledMinutes)
	r.RunMinutesMedian = round1(percentile(runMinutes, 50))
	r.RunMinutesP90 = round1(percentile(runMinutes, 90))

	r.RedMain = redWindows(d.Runs, d.DefaultBranch, end)
	for _, w := range r.RedMain {
		r.RedMainHours += w.Hours()
	}
	r.RedMainHours = round1(r.RedMainHours)
	r.FailingHours = math.Round(failingAfterMerge(r.RedMain, d).Hours()*100) / 100

	r.Suggestions = suggest(r)
	return r
}

// openSpan is when a pull request was open, clipped to [start, end].
func openSpan(p Pull, start, end time.Time) (time.Time, time.Time) {
	closed := end
	if !p.Closed.IsZero() && p.Closed.Before(end) {
		closed = p.Closed
	}
	opened := p.Created
	if opened.Before(start) {
		opened = start
	}
	return opened, closed
}

func maxOpen(pulls []Pull, start, end time.Time) int {
	type ev struct {
		t time.Time
		d int
	}
	var evs []ev
	for _, p := range pulls {
		a, b := openSpan(p, start, end)
		evs = append(evs, ev{a, 1}, ev{b, -1})
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].t.Equal(evs[j].t) {
			return evs[i].d < evs[j].d // close before open at the same instant
		}
		return evs[i].t.Before(evs[j].t)
	})
	cur, best := 0, 0
	for _, e := range evs {
		cur += e.d
		if cur > best {
			best = cur
		}
	}
	return best
}

// openPull is an agent pull request with changed files and when it was
// open, clipped to the window: the one set that "Times two pull requests
// changed the same file" and "Files changed by several pull requests at
// once" both count from (#3266), so the list never shows a file the tile
// didn't count.
type openPull struct {
	files []string // each once
	a, b  time.Time
}

func (x openPull) overlaps(y openPull) bool { return y.a.Before(x.b) && y.b.After(x.a) }

// agentOpenPulls is the agent pull requests among pulls that changed at
// least one file, generated files included: two pull requests that both
// change a lock file clash on it too.
func agentOpenPulls(pulls []Pull, cfg config.Config, start, end time.Time) []openPull {
	var ps []openPull
	for _, p := range pulls {
		if !IsAgent(p.Change, cfg) {
			continue
		}
		seen := map[string]bool{}
		var fs []string
		for _, f := range p.Files {
			if !seen[f] {
				seen[f] = true
				fs = append(fs, f)
			}
		}
		if len(fs) == 0 {
			continue
		}
		a, b := openSpan(p, start, end)
		ps = append(ps, openPull{fs, a, b})
	}
	return ps
}

// sameFileTimes counts the pairs of ps open at the same time that changed
// at least one same file. A pair counts once, however many files it shares.
func sameFileTimes(ps []openPull) int {
	n := 0
	for i := range ps {
		for j := i + 1; j < len(ps); j++ {
			if !ps[i].overlaps(ps[j]) {
				continue
			}
			if slices.ContainsFunc(ps[i].files, func(f string) bool { return slices.Contains(ps[j].files, f) }) {
				n++
			}
		}
	}
	return n
}

// hotFiles finds the files several of ps had open at the same time. Each
// listed file is in at least one pair sameFileTimes counts. Configured hot
// files are listed whenever that holds; others need at least 4 pull
// requests and an average overlap of 1 or more.
func hotFiles(ps []openPull, cfg config.Config) []HotFile {
	byFile := map[string][]int{}
	for i, p := range ps {
		for _, f := range p.files {
			byFile[f] = append(byFile[f], i)
		}
	}
	var out []HotFile
	for f, idx := range byFile {
		configured := match.Any(cfg.HotFiles, f)
		if len(idx) < 4 && !configured {
			continue
		}
		total, most := 0, 0
		for _, i := range idx {
			n := 0
			for _, j := range idx {
				if i != j && ps[i].overlaps(ps[j]) {
					n++
				}
			}
			total += n
			most = max(most, n)
		}
		avg := float64(total) / float64(len(idx))
		if most == 0 || (avg < 1 && !configured) {
			continue
		}
		out = append(out, HotFile{Path: f, Pulls: len(idx), AvgOverlap: round1(avg), MaxOverlap: most, Generated: match.Any(cfg.Generated, f)})
	}
	sort.Slice(out, func(i, j int) bool {
		si := out[i].AvgOverlap * float64(out[i].Pulls)
		sj := out[j].AvgOverlap * float64(out[j].Pulls)
		if si != sj {
			return si > sj
		}
		return out[i].Path < out[j].Path
	})
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}

// redWindows finds stretches where a workflow on the default branch failed
// and hadn't yet passed again. Each workflow is followed on its own.
func redWindows(runs []codehost.Run, branch string, end time.Time) []Window {
	byWf := map[string][]codehost.Run{}
	for _, r := range runs {
		if r.Branch != branch || r.Event != "push" {
			continue
		}
		if !runFailed(r) && r.Result != codehost.RunPassed {
			continue
		}
		byWf[r.Name] = append(byWf[r.Name], r)
	}
	var out []Window
	for wf, rs := range byWf {
		sort.Slice(rs, func(i, j int) bool { return rs[i].Created.Before(rs[j].Created) })
		var start *time.Time
		for _, r := range rs {
			t := r.Created
			if runFailed(r) && start == nil {
				start = &t
			}
			if r.Result == codehost.RunPassed && start != nil {
				out = append(out, Window{Workflow: wf, From: *start, To: r.Updated})
				start = nil
			}
		}
		if start != nil {
			out = append(out, Window{Workflow: wf, From: *start, To: end, Ongoing: true})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].From.Before(out[j].From) })
	return out
}

// failingAfterMerge is the Report page's "main's tests failed"
// (stats.AddBreaks, stats.MainTotals.Failing) worked out from the red
// windows: the windows of all workflows joined into stretches when main was
// red (time they share counts once), and a stretch counts in full when the
// failing run that started it tested a merge, none of it otherwise. Mergepace
// records one main_red per stretch, naming the pull request whose merge
// commit made main red, so a merge while main was already red doesn't
// count. A run tested a merge when a pull request merged after the previous
// push run on the default branch (of another commit) and by the time the run
// started; when the pull request's merge commit is known, a run tested it
// only if the run's head commit is that merge commit.
func failingAfterMerge(windows []Window, d Data) time.Duration {
	ws := slices.Clone(windows)
	sort.SliceStable(ws, func(i, j int) bool { return ws[i].From.Before(ws[j].From) })
	var total time.Duration
	for i := 0; i < len(ws); {
		first, to := ws[i], ws[i].To
		for i++; i < len(ws) && !ws[i].From.After(to); i++ {
			if ws[i].To.After(to) {
				to = ws[i].To
			}
		}
		if testedMerge(first, d) {
			total += to.Sub(first.From)
		}
	}
	return total
}

// testedMerge reports whether the failing run that opened w tested a merge
// of a pull request (failingAfterMerge).
func testedMerge(w Window, d Data) bool {
	var opening *codehost.Run
	for i, r := range d.Runs {
		if r.Branch == d.DefaultBranch && r.Event == "push" && r.Name == w.Workflow && r.Created.Equal(w.From) && runFailed(r) {
			opening = &d.Runs[i]
			break
		}
	}
	if opening == nil {
		return false
	}
	since := d.From
	for _, r := range d.Runs {
		if r.Branch != d.DefaultBranch || r.Event != "push" || !r.Created.Before(opening.Created) {
			continue
		}
		if opening.SHA != "" && r.SHA == opening.SHA {
			continue // the same commit, another workflow
		}
		if r.Created.After(since) {
			since = r.Created
		}
	}
	for _, p := range d.Pulls {
		if p.Merged.IsZero() {
			continue
		}
		if p.MergeSHA != "" && opening.SHA != "" {
			// The merge commit is known: the run tested this merge only
			// if it ran on that commit.
			if strings.EqualFold(p.MergeSHA, opening.SHA) {
				return true
			}
			continue
		}
		// Merge commit unknown (data saved before it was kept): by time.
		if p.Merged.After(since) && !p.Merged.After(opening.Created) {
			return true
		}
	}
	return false
}

// runFailed reports whether a run failed in a way IsFailure counts: its own
// steps, a timeout or a start-up failure. A run the host calls failed for
// another reason (skipped, neutral, action required) counts as neither
// failed nor passed, as before.
func runFailed(r codehost.Run) bool {
	return r.Result == codehost.RunFailed && r.Failure != codehost.FailureOther
}

// IsFailure reports whether a run conclusion means the code didn't pass.
func IsFailure(conclusion string) bool {
	return conclusion == "failure" || conclusion == "timed_out" || conclusion == "startup_failure"
}

func suggest(r Report) []Suggestion {
	var s []Suggestion
	if r.MergeHoursMedian > 0 && r.MergeHoursP90 > 3*r.MergeHoursMedian {
		s = append(s, Suggestion{
			Rule:     "pace",
			Title:    "Start new agent work at the pace pull requests land",
			Evidence: fmt.Sprintf("Your pull requests usually merge in %s (slow ones: over %s), and up to %d were open at once. Starting work faster than that makes them pile up and clash.", FormatHours(r.MergeHoursMedian), FormatHours(r.MergeHoursP90), r.MaxOpenAtOnce),
		})
	}
	for i, h := range r.HotFiles {
		if i >= 3 || h.AvgOverlap < 3 {
			break
		}
		title := "Route work so fewer pull requests touch " + h.Path + " at once"
		if h.Generated {
			title = "Generate " + h.Path + " in CI instead of committing it"
		}
		s = append(s, Suggestion{
			Rule:     "routing",
			Title:    title,
			Evidence: fmt.Sprintf("%d pull requests touched it; each overlapped with %.1f others on average (up to %d).", h.Pulls, h.AvgOverlap, h.MaxOverlap),
		})
	}
	if r.Runs > 0 && float64(r.RunsCancelled)/float64(r.Runs) > 0.2 {
		s = append(s, Suggestion{
			Rule:     "ci",
			Title:    "Wait briefly after a push before starting heavy CI",
			Evidence: CancelledLine(r) + ".",
		})
	}
	if r.MainRuns > 0 && float64(r.MainRunsCancelled)/float64(r.MainRuns) > 0.3 {
		s = append(s, Suggestion{
			Rule:     "ci",
			Title:    "Run " + r.DefaultBranch + "'s CI once per batch of merges",
			Evidence: fmt.Sprintf("%d of %d runs on %s were cancelled by the next merge.", r.MainRunsCancelled, r.MainRuns, r.DefaultBranch),
		})
	}
	// "Revert the commit that breaks main" isn't suggested until Mergepace
	// can revert by itself (design, "Suggestions that act").
	return s
}

func percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	i := int(math.Ceil(p/100*float64(len(s)))) - 1
	if i < 0 {
		i = 0
	}
	return s[i]
}

func round1(x float64) float64 { return math.Round(x*10) / 10 }
