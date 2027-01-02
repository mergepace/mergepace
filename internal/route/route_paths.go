package route

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
	"github.com/mergepace/mergepace/internal/taskcheck"
)

// The "Paths:" parser and the rule for a valid path are shared by every
// task source and live in taskhelp; these are the names route's callers use.
const (
	MaxPaths      = taskhelp.MaxPaths
	MaxPathLength = taskhelp.MaxPathLength
	MaxPathDepth  = taskhelp.MaxPathDepth
)

// PathsUnread is the entry of a task's Paths line that could not be read
// (ParsePathsChecked).
type PathsUnread = taskhelp.PathsUnread

// unreadHead starts a held-task message: "Paths line" or "Its After: line".
func unreadHead(u PathsUnread) string {
	if u.IsAfter() || u.Both() {
		return "Its " + u.Line()
	}
	return u.Line()
}

// droppedMark starts a PathsUnread whose entry was dropped.
const droppedMark = taskhelp.DroppedMark

// PathRule says in plain words what ValidPath accepts, for errors.
var PathRule = taskhelp.PathRule

// ParsePaths reads the files a task expects to touch from its text
// (taskhelp.ParsePaths).
func ParsePaths(body string) []string { return taskhelp.ParsePaths(body) }

// ParsePathsChecked is ParsePaths and also says which entry it could not
// read (taskhelp.ParsePathsChecked).
func ParsePathsChecked(body string) ([]string, PathsUnread) {
	return taskhelp.ParsePathsChecked(body)
}

// ValidPath reports whether s can be a repository path or glob
// (taskhelp.ValidPath).
func ValidPath(s string) bool { return taskhelp.ValidPath(s) }

// MaxAfter is the most tasks one task can wait for.
const MaxAfter = taskhelp.MaxAfter

// afterManyReason is why a task with more than MaxAfter refs on its After
// lines is not handed out (fail closed).
const afterManyReason = "Waits on more than 10 tasks: list at most 10 on its After lines"

// taskRef is a task ref the router knows: "#12" (an issue number).
var taskRef = taskhelp.TaskRef

// ParseAfter reads the tasks a task waits for from its text: lines like
// "After: #31" or "Depends on: #31, #40" (any case). A line counts when its
// text starts with a ref ("After: the review" and "After: none" don't).
// Every ref on it outside a note in brackets counts then, wherever it
// stands: "After: #31 (holds a.go), #40" and "After: #31 merges, then #40"
// both give #31 and #40, so no ref that reads as a blocker is dropped
// unread (#3146). Refs inside a note ("(see #99)") are the note's. Several
// lines add up, without repeats, to at most MaxAfter refs.
func ParseAfter(body string) []string {
	out := parseAfterAll(body)
	if len(out) > MaxAfter {
		out = out[:MaxAfter]
	}
	return out
}

// parseAfterAll is every distinct ref on the After lines of body.
func parseAfterAll(body string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		m := taskhelp.AfterLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		words := strings.FieldsFunc(taskhelp.OutsideNotes(m[1]), func(c rune) bool { return c == ',' || c == ' ' || c == '\t' })
		if len(words) == 0 || !taskhelp.RefStart.MatchString(strings.Trim(words[0], "`*")) {
			continue
		}
		for _, w := range words {
			w = taskhelp.AfterWord(w)
			if !taskRef.MatchString(w) || seen[w] {
				continue
			}
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

// ClaimPaths readies the paths an agent sends with a claim: a leading "./"
// is trimmed, as ParsePaths does. ok is false when any path is one
// ValidPath refuses; then nothing should be recorded.
func ClaimPaths(paths []string) (out []string, ok bool) {
	out = make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimPrefix(p, "./")
		if !ValidPath(p) {
			return nil, false
		}
		out = append(out, p)
	}
	return out, true
}

// Queued is a ready task not taken yet, and whether it could start now.
type Queued struct {
	Task
	// WaitsFor names the work holding its files ("PR #12", also for a task
	// waiting for a pull request add_files found, addfiles_wait.go), the tasks it
	// waits for ("#31", "#31 (can't read it)", "each other: #31, #32") or
	// NeedsPersonWaits, NeedsFixWaits, ReviewRoundsWaits or TooBigWaits,
	// or EditedAfterLabelWaits' words, empty if free.
	WaitsFor string `json:"waits_for,omitempty"`
	// PathsNeedLook says the task has no Paths line, or some of its paths
	// match no file at the default branch.
	PathsNeedLook bool `json:"paths_need_look,omitempty"`
	// Check is what taskcheck.Check reads, built from the task list the
	// router already read (no extra read of the git host): the start of its
	// text, its Paths and its After: numbers. Only for the tasks in
	// Queue.Tasks, and not in the JSON answer.
	Check taskcheck.Task `json:"-"`
	// AfterMissing are its After: numbers the git host says don't exist
	// (404 or 410), apart from ones it couldn't read. The task waits for
	// both alike. Not in the JSON answer.
	AfterMissing []int `json:"-"`
	// PR is, for a task in Queue.HeldInWork, the lowest-numbered open pull
	// request of the repository's own (not a fork's) that says it closes
	// it, whoever opened it (#1084). Not in the JSON answer.
	PR int `json:"-"`
	// Place is what else sets its place in the list, kept because a saved
	// queue loses the task's own marks (Turn). Not in the JSON answer.
	Place Place `json:"-"`
}

// MaxQueue is the most queued tasks Queue lists.
const MaxQueue = 20

// MaxHeldQueue is the most tasks held for a person (NeedsPersonWaits,
// NeedsFixWaits, GivenBackWaits, ErrorAgainWaits) Queue lists, also past the MaxQueue cut,
// so each one can be allowed wherever it sits in the queue.
const MaxHeldQueue = 50

// waitsForPerson says a task waits for a person to act on it.
func waitsForPerson(waitsFor string) bool {
	return waitsFor == NeedsPersonWaits || waitsFor == ForPersonWaits || waitsFor == NeedsFixWaits || waitsFor == GivenBackWaits || waitsFor == ErrorAgainWaits
}

// Queue is what comes next in a repository.
type Queue struct {
	// IssuesDoneElsewhere lists the open issues a merged pull request
	// closes that the git host left open (the router passes them over), oldest
	// merge first, at most MaxDoneElsewhere, from the task list just read
	// and the merged list: no extra reads.
	IssuesDoneElsewhere []IssueDoneElsewhere
	Tasks               []Queued // up to MaxQueue, plus held ones up to MaxHeldQueue, in the order agents get them
	// HeldInWork are the tasks held for a person's allow (NeedsPersonWaits
	// or NeedsFixWaits) that Tasks leaves out because an open pull request
	// of the repository's own already does them (#978), whoever opened it,
	// drafts included (#1084): claim_task still refuses their files that
	// steer agents until a person allows them. At most MaxHeldQueue.
	HeldInWork []Queued
	// Ready counts the free tasks no agent holds that could all be claimed
	// at once: in hand-out order, a task whose Paths overlap one already
	// counted is listed but not counted.
	Ready int
	// Waits counts every task that hasn't started by what it waits for, not
	// only the ones Tasks lists (waitcounts.go).
	Waits WaitCounts
	// ReadySince is when the oldest task Ready counts was written (zero for
	// none, or when one of them doesn't say).
	ReadySince time.Time
	Titles     map[string]string // every ready issue's title by reference ("#12")
	// FreeTier is the tier of the first task that waits for nothing,
	// among all of them (not only the first MaxQueue); empty for none or
	// the fix-main task.
	FreeTier string
	// FreeTiers counts the free tasks Ready counts by tier (not only the
	// first MaxQueue), by the tier's name; the fix-main task is not counted.
	FreeTiers map[string]int
	// StartHeld counts, by tier, the free tasks FreeTiers counts that are
	// held for a live start (starthold.go): next_task passes them over for
	// any other agent, so they aren't there for one more start (#6034).
	StartHeld map[string]int
	// StoppedRuns are the start IDs of the runs that stopped before their
	// task was done, for the tasks Ready counts (interrupted.go): their
	// work waits for another agent (docs/design/resume/README.md, section 5).
	StoppedRuns []string
	// FileWaits counts, per claim or pull request and the Paths entry of
	// theirs that clashes, the tasks whose only wait is that clash (they
	// wait for nothing else), most tasks first, at most MaxFileWaits.
	FileWaits []FileWait
	// Folders lists the folders at the most open pull requests and claims
	// the repository allows (folders.go), with how many free tasks wait for
	// each, the most open first, at most MaxFolders.
	Folders []FolderLoad
	// PullBlocks lists, per open pull request, the tasks that wait only for
	// its files (in hand-out order, at most MaxPullBlockTasks each), the
	// pull request with the most first, at most MaxPullBlocks (#2480). It
	// comes from the same read as FileWaits: no extra calls.
	PullBlocks []PullBlock
	// PullChains is, per open pull request, how many tasks it unblocks
	// (#1166): the ones that wait only for it (PullBlocks, uncapped), and
	// every task whose After: line waits for one of those, whole chains
	// counted, each task once. From the same read: no extra calls.
	PullChains map[int]int
	// Security marks the open pull requests of the repository's own whose
	// task carries the security label (SecurityLabel), from the task list
	// already read: they go first in the merge line, never past a check.
	Security map[int]bool
	// SetAside lists the open pull requests whose task is set aside after
	// too many review rounds (SetAsideNote): they hold no files, so tasks
	// sharing their files aren't counted in FileWaits or PullBlocks.
	SetAside []int
	// NothingStartable is one line saying why no task can start now, when
	// ready tasks exist and every one is held ("Nothing to start: 4 tasks
	// wait for an Allow, 5 for files of PR #4596"); empty when Ready > 0 or
	// there are no ready tasks. The dispatcher shows it as its held line.
	NothingStartable string
}

// MaxPullBlocks is the most entries Queue.PullBlocks lists, and
// MaxPullBlockTasks the most tasks each lists.
const (
	MaxPullBlocks     = 20
	MaxPullBlockTasks = 10
)

// PullBlock is the tasks that wait only for the files of one open pull
// request.
type PullBlock struct {
	PR    int
	Tasks []string // task references ("#12")
	// Author is who opened the pull request and Agent whether it is an
	// agent's, from the open pull requests read from the git host (not
	// from the kept events, which lose the oldest). Author is "" when the
	// pull request isn't in that read: then nobody is known to have
	// opened it.
	Author string
	Agent  bool
}

// MaxFileWaits is the most entries Queue.FileWaits lists.
const MaxFileWaits = 10

// FileWait is some tasks that wait only for files held by one claim or
// pull request.
type FileWait struct {
	// Holder is what holds the files: the task ("#319") or pull request
	// ("#12") when known, else its source ("PR #12").
	Holder string `json:"holder"`
	// Entry is the holder's Paths entry that clashes with those tasks'.
	Entry string `json:"entry"`
	// Tasks is how many tasks wait only for it.
	Tasks int `json:"tasks"`
}

// Queue lists repo's ready tasks that no agent holds, in the order agents
// would get them, saying which ones wait for files in progress or for other
// tasks, and which
// ones' paths need a look. It changes nothing, and reuses cached reads like
// Next.
func (r *Router) Queue(ctx context.Context, repo string) (Queue, error) {
	snap, err := r.view(ctx, repo)
	if err != nil {
		return Queue{}, hostErr(err)
	}
	tasks, err := r.openTasks(ctx, repo)
	if err != nil {
		return Queue{}, hostErr(err)
	}
	q := Queue{Titles: map[string]string{}, FreeTiers: map[string]int{}, StartHeld: map[string]int{}}
	q.IssuesDoneElsewhere = r.issuesDoneElsewhere(strings.ToLower(repo), tasks, snap.merged)
	files, filesOK := r.treeFor(ctx, repo, snap.branch)
	active, err := r.Leases.ReadActive(repo, r.now())
	if err != nil {
		return Queue{}, err
	}
	busy := r.busy(snap, active, "", "")
	leased := r.taken(repo, snap, active)
	var aside map[int]bool
	var written []time.Time // when each task Ready counts was written
	// While main is red, the fix-main task comes first, unless someone
	// holds it or main is red only because CI runners were lost. It holds
	// no files, so its paths never need a look.
	if snap.signals.MainRed && snap.lost == nil && !snap.deployOnly {
		fix := r.fixMainTaskFor(repo, snap, "")
		q.Titles[fix.Ref] = fix.Title
		if !leased[fix.Ref] {
			q.Tasks = append(q.Tasks, Queued{Task: *fix})
			q.Ready++
			written = append(written, fix.Order)
		}
	}
	// Tasks held for a person (needsperson.go), or edited after they were
	// labelled (editedafterlabel.go), aren't free: no agent is started for
	// them.
	if cfg, err := r.cfg(repo); err == nil {
		tasks = r.markNeedsPerson(ctx, repo, cfg, tasks)
	}
	tasks = r.markEdited(ctx, repo, tasks)
	// Nor are tasks set aside after too many review rounds, or held as too
	// big (taskholds.go). When those can't be read, next_task hands
	// nothing out; the queue shows the tasks as they are.
	if marked, err := r.markTaskHolds(ctx, repo, snap, tasks); err != nil {
		r.logger().Warn("route: couldn't read the review rounds or task sizes for the queue", "repo", repo, "err", err)
	} else {
		tasks = marked
		// A set-aside task's open pull request holds no files.
		if aside = setAsidePulls(snap, marked); len(aside) > 0 {
			busy = withoutAside(busy, aside)
			q.SetAside = slices.Sorted(maps.Keys(aside))
		}
	}
	// Nor are tasks waiting for an open pull request add_files found
	// (addfiles_wait.go): Next skips them.
	// Files reserved for a task whose wait ended are its own, and held for
	// every other task.
	ws := r.readWaits(ctx, repo, snap)
	tasks = r.markPathsWait(ctx, repo, markReserved(markPRWaits(tasks, ws.waits), ws.reserved, ws.since))
	busy = append(busy, r.heldFor(repo, ws)...)
	tasks = r.markAfterRefs(ctx, repo, snap, tasks)
	detail := r.orderWaitsDetail(ctx, repo, snap, tasks)
	waits := map[int]string{}
	for n, w := range detail {
		waits[n] = w.text
	}
	released, err := r.heldAfterRelease(repo, snap, leased, r.now())
	if errors.Is(err, errReleaseDue) {
		// A release's grace ended since snap was read. The queue makes no
		// extra git host read for it: the task stays held, the strict
		// answer (next_task reads again and decides on that).
		strict := *snap
		strict.afterRelease = true
		snap = &strict
		released, err = r.heldAfterRelease(repo, snap, leased, r.now())
	}
	if err != nil {
		return Queue{}, err
	}
	// The same check next_task makes (holdOf), for any tier.
	cfg, _ := r.cfg(repo)
	hc := &holdCtx{r: r, key: strings.ToLower(repo), cfg: cfg, snap: snap, busy: busy, released: released, waits: waits}
	fileWaits := map[FileWait]int{}
	folderWaits := map[string]int{}
	pullBlocks := map[int][]string{}
	heldBy := map[string]*heldTally{}
	// Paths of the free tasks counted so far: once one is claimed, a later
	// free task that shares a file waits for it, so it isn't counted (#3981).
	var counted []string
	heldListed := 0
	// The tasks held for live starts, as next_task reads them (#6034). When
	// they can't be read the queue fails (fail closed): a start made on a
	// count that includes them could find nothing.
	sh, err := r.readStartHolds(ctx, repo, "")
	if err != nil {
		return Queue{}, err
	}
	for _, task := range tasks {
		ref := task.Ref
		q.Titles[ref] = task.Title
		if leased[ref] {
			if pr := openPullDoing(snap, ref); task.needsPerson && len(q.HeldInWork) < MaxHeldQueue && pr > 0 {
				waits := NeedsPersonWaits
				if task.PathsUnread != "" {
					waits = NeedsFixWaits
				}
				in := Queued{Task: task, WaitsFor: waits, PR: pr}
				in.Paths = slices.Clone(task.Paths) // the cached list stays as read
				q.HeldInWork = append(q.HeldInWork, in)
			}
			continue
		}
		t := Queued{Task: task, Place: placeOf(task, cfg.Tasks.Focus)}
		t.Paths = slices.Clone(task.Paths) // the cached list stays as read
		if h := hc.holdOf(t.Task); h.class != heldNone {
			t.WaitsFor = h.waits
			q.Waits.add(h)
			if first := h.missingFirst(ref); first != "" {
				addHeld(heldBy, afterMissingPhrase, first, false)
			} else {
				addHeld(heldBy, heldPhrase(h), ref, h.class == heldAfter || h.class == heldFiles)
			}
			if h.skip.pr != 0 {
				pullBlocks[h.skip.pr] = append(pullBlocks[h.skip.pr], ref)
			} else if h.class == heldAfter && len(h.missing)+len(h.notInTool) == 0 {
				// Waits only for one open pull request's task (#5593).
				if pr := afterOnlyPR(h.waits, snap.inFlight, aside); pr != 0 {
					pullBlocks[pr] = append(pullBlocks[pr], ref)
				}
			}
			if h.clash {
				noteFileWait(fileWaits, t.Task, busy)
			}
			if h.skip.Kind == SkipFolderBusy {
				folderWaits[h.skip.folder]++
			}
		} else {
			tier := cmp.Or(task.Tier, TierStandard)
			if q.FreeTier == "" {
				q.FreeTier = tier
			}
			if len(lease.OverlapAny(t.Paths, counted)) == 0 {
				counted = append(counted, t.Paths...)
				q.FreeTiers[tier]++
				if sh != nil && sh.others[ref] {
					q.StartHeld[tier]++
				}
				q.Ready++
				if stop := ws.interrupted[strings.ToLower(ref)]; stop.Start != "" {
					q.StoppedRuns = append(q.StoppedRuns, stop.Start)
				}
				written = append(written, task.Order)
			} else {
				q.Waits.Files++
			}
		}
		held := waitsForPerson(t.WaitsFor)
		if len(q.Tasks) < MaxQueue || (held && heldListed < MaxHeldQueue) {
			if held {
				heldListed++
			}
			t.PathsNeedLook = len(t.Paths) == 0 || (filesOK && len(unmatched(t.Paths, files)) > 0)
			t.Check = CheckTask(task)
			t.AfterMissing = detail[task.Number].missing
			q.Tasks = append(q.Tasks, t)
		}
	}
	claimedTitles(q.Titles, active, snap.open)
	q.Waits.Ready = q.Ready
	q.FileWaits = sortFileWaits(fileWaits)
	q.Folders = hc.folders().busyFolders(cfg.OpenPerFolder(), folderWaits)
	q.PullBlocks = sortPullBlocks(pullBlocks, snap.inFlight)
	q.PullChains = pullChains(pullBlocks, tasks, snap.inFlight)
	q.Security = securityPulls(tasks, snap.inFlight)
	if q.Ready == 0 {
		q.NothingStartable = nothingStartable(heldBy)
	} else {
		// A time nobody knows is zero, before every other.
		q.ReadySince = slices.MinFunc(written, time.Time.Compare)
	}
	return q, nil
}

// openPullDoing is the lowest-numbered open pull request, not a fork's,
// that says it closes the issue ref, whoever opened it (an agent, or a
// person's own chat before it claimed the task, #1084); 0 for none. A
// fork's names nothing: anyone can open one (outside text is data).
func openPullDoing(snap *snapshot, ref string) int {
	n, pr := issueNumber(ref), 0
	if n <= 0 {
		return 0
	}
	for _, f := range snap.inFlight {
		if f.PR != 0 && !f.fork && slices.Contains(f.closes, n) && (pr == 0 || f.PR < pr) {
			pr = f.PR
		}
	}
	return pr
}

// claimedTitles adds to titles the title of each claimed task it lacks (a
// task without the label, say one claimed by hand, #723): the title of the
// lowest-numbered open pull request of the repository's own that says it
// closes the task, from the list already read (no extra reads). A fork's
// pull request names nothing: anyone can open one. A task no pull request
// closes keeps no title, and its card shows its number. Titles are outside
// text: shown as text, never acted on.
func claimedTitles(titles map[string]string, active []lease.Lease, open []codehost.Change) {
	for _, l := range active {
		if titles[l.Task] != "" {
			continue
		}
		pr := 0
		for _, c := range open {
			if c.FromFork || strings.TrimSpace(c.Title) == "" || !closesTask(c.Closes, l.Task) {
				continue
			}
			if pr == 0 || c.Number < pr {
				pr, titles[l.Task] = c.Number, c.Title
			}
		}
	}
}

// UnreadPaths is a ready task held because its Paths line can't be read.
type UnreadPaths struct {
	Ref   string
	Entry string
	// Fix says how to write the entry so it can be read (PathsUnread.Fix).
	Fix string
	// After is true when the line that can't be read is the After: line.
	After bool
	// Both is true when neither the Paths line nor the After: line can be
	// read (After is then false).
	Both bool
	// Since is when the task was written (Task.Order).
	Since time.Time
}

// PathsUnread lists repo's ready tasks that aren't handed out because their
// Paths line can't be read (#3391), from the cached task list: no extra
// reads. The list can be empty when the tasks can't be read.
func (r *Router) PathsUnread(ctx context.Context, repo string) []UnreadPaths {
	tasks, err := r.openTasks(ctx, repo)
	if err != nil {
		return nil
	}
	var out []UnreadPaths
	for _, t := range tasks {
		if t.PathsUnread != "" && !t.PathsUnread.Dropped() {
			out = append(out, UnreadPaths{Ref: t.Ref, Entry: t.PathsUnread.Entry(), Fix: t.PathsUnread.Fix(), After: t.PathsUnread.IsAfter(), Both: t.PathsUnread.Both(), Since: t.Order})
		}
	}
	return out
}

// SecurityLabel is the label that makes a task a security fix: its pull
// request goes first in the merge line.
const SecurityLabel = "security"

// pullChains counts, per pull request of blocks (the tasks that wait only
// for it), those tasks and every task whose After: line waits for one of
// them, on and on, each task once: a task met twice, or tasks that wait for
// each other, end the walk. The pull request's own tasks never count.
func pullChains(blocks map[int][]string, tasks []Task, open []InFlight) map[int]int {
	if len(blocks) == 0 {
		return nil
	}
	waitsFor := map[string][]string{} // task -> the tasks whose After: names it
	for _, t := range tasks {
		for _, ref := range t.after {
			k := strings.ToLower(strings.TrimSpace(ref))
			waitsFor[k] = append(waitsFor[k], strings.ToLower(t.Ref))
		}
	}
	out := make(map[int]int, len(blocks))
	for pr, direct := range blocks {
		seen := map[string]bool{}
		for _, f := range open {
			if f.PR == pr {
				for _, n := range f.closes {
					seen["#"+strconv.Itoa(n)] = true
				}
			}
		}
		next := lowerRefs(direct)
		count := 0
		for len(next) > 0 {
			ref := next[len(next)-1]
			next = next[:len(next)-1]
			if seen[ref] {
				continue
			}
			seen[ref] = true
			count++
			next = append(next, waitsFor[ref]...)
		}
		out[pr] = count
	}
	return out
}

// securityPulls marks the open pull requests, not a fork's, that say they
// close a task whose SecurityLabel someone with write access added
// (Task.securityOK, #1381). A fork's names nothing: anyone can open one.
// nil when none.
func securityPulls(tasks []Task, open []InFlight) map[int]bool {
	sec := map[int]bool{}
	for _, t := range tasks {
		if t.Number > 0 && t.securityOK {
			sec[t.Number] = true
		}
	}
	var out map[int]bool
	for _, f := range open {
		if f.PR <= 0 || f.fork || !slices.ContainsFunc(f.closes, func(n int) bool { return sec[n] }) {
			continue
		}
		if out == nil {
			out = map[int]bool{}
		}
		out[f.PR] = true
	}
	return out
}

// sortPullBlocks lists m as PullBlocks: the pull request with the most
// tasks first (then the lowest number), within the caps.
func sortPullBlocks(m map[int][]string, open []InFlight) []PullBlock {
	var out []PullBlock
	for pr, tasks := range m {
		b := PullBlock{PR: pr, Tasks: tasks[:min(len(tasks), MaxPullBlockTasks)]}
		for _, f := range open {
			if f.PR == pr {
				b.Author, b.Agent = f.author, f.agent
				break
			}
		}
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b PullBlock) int {
		return cmp.Or(cmp.Compare(len(b.Tasks), len(a.Tasks)), cmp.Compare(a.PR, b.PR))
	})
	return out[:min(len(out), MaxPullBlocks)]
}

// noteFileWait counts t as waiting only for the files of the first of busy
// it clashes with, under that one's Paths entry that overlaps t's.
func noteFileWait(into map[FileWait]int, t Task, busy []InFlight) {
	for _, b := range busy {
		if ownReservation(t, b) {
			continue
		}
		if len(lease.OverlapAny(t.Paths, b.Paths)) == 0 {
			continue
		}
		holder := b.holds
		if b.PR != 0 {
			holder = "#" + strconv.Itoa(b.PR)
		}
		if holder == "" {
			holder = b.Source
		}
		for _, e := range b.Paths {
			if len(lease.OverlapAny(t.Paths, []string{e})) > 0 {
				into[FileWait{Holder: holder, Entry: e}]++
				return
			}
		}
	}
}

// sortFileWaits lists m (Tasks left zero in the keys) as FileWaits, most
// tasks first, at most MaxFileWaits.
func sortFileWaits(m map[FileWait]int) []FileWait {
	var out []FileWait
	for k, n := range m {
		k.Tasks = n
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b FileWait) int {
		return cmp.Or(cmp.Compare(b.Tasks, a.Tasks), cmp.Compare(a.Holder, b.Holder), cmp.Compare(a.Entry, b.Entry))
	})
	return out[:min(len(out), MaxFileWaits)]
}

// AddFiles answers (Router.AddFiles).
const (
	// FilesAdded: every path asked for is in the claim now.
	FilesAdded = "added"
	// FilesNeedQuestion: some paths are risky files, agent rules,
	// .mergepace.yml or CI files (couldMatchAny), which a claim never
	// gets without a person: ask on the task. Nothing clashed.
	FilesNeedQuestion = "needs_question"
)

// MaxClaimFiles is the most paths a claim may list once files are added
// to it (AddFiles): what a claim's event keeps (events.MaxClaimPaths).
const MaxClaimFiles = 200

// ErrTooManyFiles is AddFiles' refusal when the claim would list more than
// MaxClaimFiles paths. Nothing changed.
var ErrTooManyFiles = fmt.Errorf("a claim lists at most %d paths", MaxClaimFiles)

// AddResult is AddFiles' answer.
type AddResult struct {
	// Status is FilesAdded, Conflict (some paths are in progress
	// elsewhere) or FilesNeedQuestion.
	Status string `json:"status"`
	Reason string `json:"reason"`
	// Task is the claim's task, and Paths every path it lists now.
	Task  string   `json:"task"`
	Paths []string `json:"paths"`
	// Added are the paths this call added; paths the claim already
	// covered are neither added nor refused.
	Added []string `json:"added,omitempty"`
	// AllowedByPaths are the risky files of Added that were added because
	// the task's Paths line allows them (#5115).
	AllowedByPaths []string `json:"allowed_by_paths,omitempty"`
	// Conflicts are the paths in progress elsewhere, with who holds them
	// (as claim_task's skipped).
	Conflicts []Skip `json:"conflicts,omitempty"`
	// NeedsQuestion are the paths only a person can add (FilesNeedQuestion).
	NeedsQuestion []string `json:"needs_question,omitempty"`
	// WaitsFor are the open pull requests the task now waits for, because
	// they hold files under Conflicts (addfiles_wait.go): next_task and
	// claim_task skip the task until each merges or closes.
	WaitsFor []int `json:"waits_for,omitempty"`
	// SharedWith are the open pull requests that change files Added too:
	// only the fix-main task adds such files (addfiles_fixmain.go, #6492),
	// and each of them will need main merged in once the fix lands.
	SharedWith []int `json:"shared_with,omitempty"`
	// Lease is the claim as it is now.
	Lease *lease.Lease `json:"-"`
}

// couldMatchAny reports whether path p could reach a file on list (#2749):
// repo's risky-files list (it sets the tier, so a light task can't grow
// into a strong one), or NeedsPersonFiles (agent rules, .mergepace.yml and
// CI, #1636). Decided on the safe side, as CouldMatch is: a glob that
// might match counts.
func couldMatchAny(p string, list []string) bool {
	for _, f := range list {
		if CouldMatch(p, f) {
			return true
		}
	}
	return false
}

// askPerson is add_files' rule for one path p that a claim's files don't
// cover yet (#5115), shared with claim_task (claimfiles.go): ask is true
// when only a person can add it (an agent-rules or CI file, or a risky file
// the task's Paths line doesn't allow); byLine is true when it is a risky
// file that line allows. line is the task's Paths line (taskPathsLine),
// asked only for a risky file.
func askPerson(p string, risky []string, line func() ([]string, bool)) (ask, byLine bool) {
	if couldMatchAny(p, NeedsPersonFiles) {
		return true, false
	}
	if !couldMatchAny(p, risky) {
		return false, false
	}
	if paths, ok := line(); ok && allowedByPathsLine(paths, p) {
		return false, true
	}
	return true, false
}

// allowedByPathsLine reports whether the task's Paths line (paths, from
// taskPathsLine) allows the risky path p to be added (#5115): p is one of
// its entries as written, or a plain file (no glob) one of its entries
// matches. A glob p only counts as an exact entry, since a glob can reach
// more than the entry that matches it ("a/**" against "a/*").
func allowedByPathsLine(paths []string, p string) bool {
	if slices.Contains(paths, p) {
		return true
	}
	return !strings.ContainsAny(p, "*?[") && match.Any(paths, p)
}

// taskPathsLine is the Paths line of task ref as the task list holds it
// now (readTaskLists: the shared read every claim uses, reused for at most
// CacheFor and read again after an issue webhook, so a line edited after
// the claim was made counts), for AddFiles' risky files (#5115). ok is
// false when the line can't be trusted as a person's: the task isn't in
// the list (closed, waiting for an answer, or a claim on a branch name),
// the list can't be read, part of the line can't be read, or its paths
// aren't a Paths line (ones a person kept on Today, a docs task's own).
// Files reserved for the task (addfiles_wait.go) are left out: add_files
// put them there, not a person.
func (r *Router) taskPathsLine(ctx context.Context, repo, ref string) (paths []string, ok bool) {
	tasks, held, _, err := r.readTaskLists(ctx, repo, false)
	if err != nil {
		r.logger().Warn("route: couldn't read the tasks; risky files still need a person", "repo", repo, "err", err)
		return nil, false
	}
	for _, t := range slices.Concat(tasks, held) {
		if !strings.EqualFold(t.Ref, ref) {
			continue
		}
		if t.late || t.keptPaths || t.PathsUnread != "" {
			return nil, false
		}
		return slices.DeleteFunc(slices.Clone(t.Paths), func(p string) bool { return slices.Contains(t.reserved, p) }), true
	}
	return nil, false
}

// AddFiles adds paths (already checked by ClaimPaths) to claim id, held by
// the caller (the holder in ctx, WithHolder; the same rule as
// lease.Store.RenewBy), without anyone being asked (#2749). A path the
// claim already covers is left as it is. Of the rest:
//   - an agent-rules or CI file (NeedsPersonFiles) isn't added, nor is a
//     risky file the task's current Paths line doesn't allow
//     (taskPathsLine, allowedByPathsLine; #5115): the answer lists them
//     under NeedsQuestion. A risky file the line allows is added as any
//     other, and listed under AllowedByPaths too;
//   - a path that overlaps work in progress elsewhere (another claim, or an
//     open pull request other than the task's own, as Claim checks) isn't
//     added: the answer names who holds it, under Conflicts. For the
//     fix-main task only, an open pull request doesn't count: the path is
//     added and the pull request named under SharedWith, and a claim's
//     refusal is recorded on the fixer's start (addfiles_fixmain.go);
//   - every other path is added, and saved with the claim, so the next
//     next_task and claim_task (on any server copy) route around it;
//     unless an open pull request holds one of the paths: then the task
//     now waits for that pull request (savePRWaits), the claim is to be
//     given back, and nothing is added.
//
// The paths that can be added are added even when others can't, so the
// agent only asks about what is left. A claim that isn't the caller's, or
// has ended, is lease.ErrNotFound; one that would list more than
// MaxClaimFiles paths is ErrTooManyFiles, and nothing is added.
func (r *Router) AddFiles(ctx context.Context, id string, paths []string) (AddResult, error) {
	holder := HolderFrom(ctx)
	now := r.now()
	l, ok, err := r.Leases.Lookup(id, now)
	if err != nil {
		return AddResult{}, err
	}
	if !ok || !l.MayBeHeldBy(holder) {
		return AddResult{}, lease.ErrNotFound
	}
	risky := r.riskyPaths(ctx, l.Repo)
	// A risky file the task's Paths line allows is added as any other
	// (#5115): a person with write access wrote that line. Agent rules,
	// .mergepace.yml and CI files never are, whatever the line says. The
	// line is read only when a risky file is asked for.
	line := sync.OnceValues(func() ([]string, bool) { return r.taskPathsLine(ctx, l.Repo, l.Task) })
	var want, question, allowed []string
	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p] || slices.Contains(l.Paths, p) || match.Any(l.Paths, p) {
			continue
		}
		seen[p] = true
		ask, byLine := askPerson(p, risky, line)
		if ask {
			question = append(question, p)
			continue
		}
		if byLine {
			allowed = append(allowed, p)
		}
		want = append(want, p)
	}
	if len(want) == 0 {
		return AddResult{Status: addStatus(nil, question), Reason: addReason(nil, nil, question, nil), Task: l.Task, Paths: l.Paths,
			NeedsQuestion: question, Lease: &l}, nil
	}
	snap, err := r.decisionSnapshot(ctx, l.Repo)
	if err != nil {
		return AddResult{}, err
	}
	own := ownPulls(snap, l.Task, l.Agent)
	var ownPaths []string
	for _, f := range snap.inFlight {
		if _, mine := own[f.PR]; f.PR != 0 && mine {
			ownPaths = append(ownPaths, f.Paths...)
		}
	}
	skipOwn := skipOwnOrNewer(own, r.fixersWaiting(l.Repo))
	unlock := r.lockRepo(l.Repo)
	defer unlock()
	active, err := r.Leases.ReadActive(l.Repo, now)
	if err != nil {
		return AddResult{}, err
	}
	others := slices.DeleteFunc(slices.Clone(active), func(a lease.Lease) bool { return a.ID == l.ID })
	busy := r.busyExcept(snap, others, l.Agent, holder, "", skipOwn)
	if len(own) == 0 {
		busy = append(busy, r.fixHolds(snap)...)
	}
	// Files reserved for another task whose wait ended (addfiles_wait.go)
	// are held for this one too.
	busy = append(withoutAside(busy, r.asideNow(ctx, l.Repo, snap)), r.heldFor(l.Repo, r.readWaits(ctx, l.Repo, snap))...)
	// The fix-main task isn't held back by open pull requests, only by
	// live claims (addfiles_fixmain.go, #6492).
	busy, pulls := splitOpenPulls(l.Task, busy)
	var free []string
	var conflicts []Skip
	for _, p := range want {
		if s, hit := firstClashOwn(Task{Ref: l.Task, Paths: []string{p}}, busy, ownPaths); hit {
			conflicts = append(conflicts, s)
			continue
		}
		free = append(free, p)
	}
	if len(l.Paths)+len(free) > MaxClaimFiles {
		return AddResult{}, ErrTooManyFiles
	}
	// An open pull request holds some: the task now waits for it, and the
	// claim is to be given back, so nothing is added to it.
	waitsFor := r.savePRWaits(ctx, l.Repo, l.Task, conflicts, now)
	if len(waitsFor) > 0 {
		free = nil
	}
	added := []string(nil)
	if len(free) > 0 {
		// Inside the change: another server copy's claim on these files
		// since the read above refuses the whole add.
		check := func(cur lease.Lease, others []lease.Lease) error {
			if len(cur.Paths)+len(free) > MaxClaimFiles {
				return ErrTooManyFiles
			}
			var busy []InFlight
			for _, o := range others {
				if exactly(o, l.Agent, holder) || len(o.Paths) == 0 {
					continue
				}
				busy = append(busy, InFlight{Source: o.Agent + " on " + o.Task, Paths: o.Paths, holds: o.Task})
			}
			if s, hit := firstClash(Task{Ref: l.Task, Paths: free}, busy); hit {
				return &clash{skip: s}
			}
			return nil
		}
		nl, got, err := r.Leases.AddPaths(l.ID, holder, free, now, check)
		if c, ok := asClash(err); ok && c.wait == nil && !c.sameTask {
			reason := addReason(nil, []Skip{c.skip}, question, nil)
			if l.Task == FixMainRef {
				r.noteFixMainRefusal(ctx, l, own, []Skip{c.skip})
				reason = fixMainAddReason(nil, []Skip{c.skip}, question, nil)
			}
			return AddResult{Status: Conflict, Reason: reason, Task: l.Task, Paths: l.Paths,
				Conflicts: []Skip{c.skip}, NeedsQuestion: question, Lease: &l}, nil
		}
		if err != nil {
			return AddResult{}, err
		}
		l, added = nl, got
	}
	var byLine []string
	for _, p := range added {
		if slices.Contains(allowed, p) {
			byLine = append(byLine, p)
		}
	}
	reason := addReason(added, conflicts, question, waitsFor)
	var shared []int
	if l.Task == FixMainRef {
		shared = sharedWith(added, pulls)
		r.noteFixMainRefusal(ctx, l, own, conflicts)
		reason = fixMainAddReason(added, conflicts, question, shared)
	}
	if len(byLine) > 0 {
		reason += " " + strings.Join(byLine, ", ") + ": allowed by " + l.Task + "'s Paths line."
	}
	return AddResult{Status: addStatus(conflicts, question), Reason: reason, Task: l.Task, Paths: l.Paths,
		Added: added, AllowedByPaths: byLine, Conflicts: conflicts, NeedsQuestion: question, WaitsFor: waitsFor, SharedWith: shared, Lease: &l}, nil
}
