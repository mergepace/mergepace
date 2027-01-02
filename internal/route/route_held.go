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
	"time"
)

// addStatus is AddFiles' Status: a clash first (it names who to wait for),
// then files only a person may allow, else FilesAdded.
func addStatus(conflicts []Skip, question []string) string {
	switch {
	case len(conflicts) > 0:
		return Conflict
	case len(question) > 0:
		return FilesNeedQuestion
	}
	return FilesAdded
}

// addReason says what AddFiles did and the one thing to do next. waitsFor
// are the open pull requests the task now waits for (savePRWaits): then
// the one thing is to give the claim back.
func addReason(added []string, conflicts []Skip, question []string, waitsFor []int) string {
	var b strings.Builder
	if len(added) > 0 {
		b.WriteString("Added to your claim: " + strings.Join(added, ", ") + ". List them in your pull request.")
	} else if len(conflicts) == 0 && len(question) == 0 {
		b.WriteString("Your claim already has these files.")
	}
	if len(conflicts) > 0 {
		var with []string
		for _, s := range conflicts {
			with = append(with, strings.Join(s.Conflicts, ", ")+" ("+s.With+")")
		}
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		b.WriteString("Not added, in progress elsewhere: " + strings.Join(with, "; ") + ".")
		if len(waitsFor) > 0 {
			b.WriteString(" " + waitsReason(waitsFor))
		} else {
			b.WriteString(" Wait for that work (add \"After: #N\" to the task) or ask on the task.")
		}
	}
	if len(question) > 0 {
		if b.Len() > 0 {
			b.WriteString(" ")
		}
		// Risky files: the task's Paths line allows them (#5115). Agent
		// rules and CI: only a person's answer on the task does.
		person := slices.DeleteFunc(slices.Clone(question), func(p string) bool { return !couldMatchAny(p, NeedsPersonFiles) })
		riskyOnly := slices.DeleteFunc(slices.Clone(question), func(p string) bool { return couldMatchAny(p, NeedsPersonFiles) })
		if len(riskyOnly) > 0 {
			b.WriteString("Not added, risky files the task's Paths line doesn't allow: " + strings.Join(riskyOnly, ", ") + ". Ask a person to add them to the task's Paths line (ask on the task, \"Question:\"), then call add_files again.")
		}
		if len(person) > 0 {
			if len(riskyOnly) > 0 {
				b.WriteString(" ")
			}
			b.WriteString("Not added, only a person can allow them (agent rules, .mergepace.yml or CI): " + strings.Join(person, ", ") + ". Ask on the task (\"Question:\") before you change them; a Paths line doesn't allow them.")
		}
	}
	return b.String()
}

// FixHold is why a builder Mergepace would start to fix an open pull
// request would be refused its claim now (FixClaimsHeld): By names what
// holds it as a person reads it ("PR #12", or "<agent> on <task>") and
// Blocker is its ref ("#12", or the claim's task) when it has one.
type FixHold struct {
	By      string
	Blocker string
}

// FixClaimsHeld asks, for each open pull request in fixes (its number to
// the task its fixer would claim), the questions claim_task asks before it
// grants a claim to a new builder for that task (#4032), so the dispatcher
// starts no builder that would be refused:
//   - the task waits for another open pull request, saved when add_files
//     refused a file that pull request holds (claimPRWait, #3522);
//   - another claim or open pull request holds a file the pull request
//     changes (FilesBusyAmong, #973), with waiting the pull requests that
//     need a fixer too.
//
// A claim on the task itself and the release grace are answered by the
// router's claims and HandedIn, which the dispatcher reads already. The
// checks are the claim's own functions, so the two never differ. held lists
// the held pull requests; unread the ones that couldn't be read (the caller
// fails closed: no fixer starts for them this run), with why. A context
// that ends leaves the rest unread.
func (r *Router) FixClaimsHeld(ctx context.Context, repo string, fixes map[int]string, waiting map[int]bool) (held map[int]FixHold, unread map[int]error) {
	if len(fixes) == 0 {
		return nil, nil
	}
	fail := func(pr int, err error) {
		if unread == nil {
			unread = map[int]error{}
		}
		unread[pr] = err
	}
	hold := func(pr int, h FixHold) {
		if held == nil {
			held = map[int]FixHold{}
		}
		held[pr] = h
	}
	prs := slices.Sorted(maps.Keys(fixes))
	// The saved waits, read once for the run (claim_task reads them once
	// per claim): one that can't be read holds no task, as for the claim.
	var snap *snapshot
	if ctx.Err() == nil {
		var err error
		if snap, err = r.view(ctx, repo); err != nil {
			for _, pr := range prs {
				fail(pr, hostErr(err))
			}
			return held, unread
		}
	}
	var waits map[string]PRWait
	if snap != nil {
		waits = r.prWaits(ctx, repo, snap)
	}
	for _, pr := range prs {
		if err := ctx.Err(); err != nil {
			fail(pr, err)
			continue
		}
		// The wait is saved under the name the builder claimed: the task, or
		// for a "Part of" pull request its branch (#5040).
		cands := []string{fixes[pr]}
		if snap != nil {
			for _, f := range snap.inFlight {
				if f.PR == pr {
					cands = append(cands, f.Branch)
				}
			}
		}
		heldByWait := false
		for _, task := range cands {
			if task == "" || task == FixMainRef {
				continue
			}
			if w, ok := waits[strings.ToLower(task)]; ok && w.PR != pr {
				// claimPRWait's answer, for the fixer's own pull request.
				res, _ := claimPRWait(task, nil, waits, map[int]string{pr: ""})
				if s := firstFilesSkip(res); s != nil {
					hold(pr, FixHold{By: s.With, Blocker: s.Blockers[0]})
					heldByWait = true
					break
				}
			}
		}
		if heldByWait {
			continue
		}
		by, blocker, busy, err := r.FilesBusyAmong(ctx, repo, pr, waiting)
		if err != nil {
			fail(pr, err)
			continue
		}
		if busy {
			hold(pr, FixHold{By: by, Blocker: blocker})
		}
	}
	return held, unread
}

// firstFilesSkip is res's first file clash naming what holds it, or nil.
func firstFilesSkip(res Result) *Skip {
	for i, s := range res.Skipped {
		if s.Kind == SkipFiles && len(s.Blockers) > 0 {
			return &res.Skipped[i]
		}
	}
	return nil
}

// Kept paths (#4123; ui design, "Setup in the fewest steps, and the same
// everywhere", §4): when a task has no Paths line, Today suggests files
// from its text and the repository's tree, and a person with write access
// keeps them with "Use these". The kept paths are saved (KeptPathsStore)
// and route the task as its paths from then on; nothing is written to the
// repository. A Paths line on the task, added later, wins: the kept ones
// are dropped then. The suggestion alone never sets them.

// KeptPathsStore keeps the paths kept for tasks in the database
// (*store.DB), so every server copy and a restart use the same ones.
type KeptPathsStore interface {
	// KeepTaskPaths keeps paths for task of repo, as pressed by by at at,
	// and bounds repo's rows by most.
	KeepTaskPaths(ctx context.Context, repo, task string, paths []string, by string, at time.Time, most int) error
	// KeptTaskPaths is repo's kept paths by task ref (lower case), at most
	// most of them.
	KeptTaskPaths(ctx context.Context, repo string, most int) (map[string][]string, error)
	// DropTaskPaths deletes what was kept for tasks of repo.
	DropTaskPaths(ctx context.Context, repo string, tasks []string) error
}

const (
	// MaxSuggestText is how much of a task's text with no Paths line is
	// kept for the suggestion (Task.SuggestText): the start of an issue's
	// body, where its files are named.
	MaxSuggestText = 8 << 10
	// MaxCheckText is how much of a task's text is kept for the task
	// checker (Task.checkText): over taskcheck.LongBody, so a long text
	// still reads as long, and a Done when list in the first part is found.
	MaxCheckText = 24 << 10
	// maxKeptTasks caps a repository's kept paths, and those one read uses.
	maxKeptTasks = 500
	// keptStoreWait bounds each database call, so a slow database never
	// holds a task list long.
	keptStoreWait = 3 * time.Second
	// keptMemory is how long a keep made on this copy is applied from
	// memory too, so a list read that began before it was saved has it.
	keptMemory = 2 * time.Minute
)

// keptNow is a keep made on this copy (Router.kept).
type keptNow struct {
	paths []string
	at    time.Time
}

// SuggestText is the task's text a files suggestion reads besides its
// title: its done-when, its body and its source's text, for a task with no
// Paths line (empty otherwise).
func (t Task) SuggestText() string {
	if !t.NoPathsLine() {
		return ""
	}
	return strings.Join([]string{t.DoneWhen, t.Body, t.text}, "\n")
}

// NoPathsLine reports whether t is a task from a source that has no Paths
// line and no kept paths, so files may be suggested for it. Mergepace's
// own tasks (fix main, docs) hold the files they mean to and never count.
func (t Task) NoPathsLine() bool {
	return len(t.Paths) == 0 && t.PathsUnread == "" && !t.keptPaths && t.SourceName != "mergepace"
}

// suggestText is body cut to MaxSuggestText, for Task.text, when the task
// has no Paths line; empty otherwise.
func suggestText(body string, paths []string, unread PathsUnread) string {
	if len(paths) > 0 || unread != "" {
		return ""
	}
	if len(body) > MaxSuggestText {
		body = body[:MaxSuggestText]
	}
	return body
}

// withKept sets the kept paths on the tasks of tasks and held that have no
// Paths line, and drops what was kept for tasks that have one now. Kept
// paths that can't be read are left out, with a warning: those tasks route
// with no paths, as without kept paths.
func (r *Router) withKept(ctx context.Context, repo string, tasks, held []Task) {
	if r.KeptPaths == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, keptStoreWait)
	defer cancel()
	kept, err := r.KeptPaths.KeptTaskPaths(ctx, repo, maxKeptTasks)
	if err != nil {
		r.logger().Warn("kept paths: read", "repo", repo, "err", err)
		kept = nil
	}
	key := strings.ToLower(repo)
	now := r.now()
	r.mu.Lock()
	for ref, k := range r.kept[key] {
		if now.Sub(k.at) >= keptMemory {
			delete(r.kept[key], ref)
			continue
		}
		if kept == nil {
			kept = map[string][]string{}
		}
		kept[ref] = k.paths
	}
	if len(r.kept[key]) == 0 {
		delete(r.kept, key)
	}
	r.mu.Unlock()
	if err != nil {
		markKeptUnread(tasks, kept)
		markKeptUnread(held, kept)
	}
	if len(kept) == 0 {
		return
	}
	drop := applyKept(tasks, kept, nil)
	drop = applyKept(held, kept, drop)
	if len(drop) > 0 && err == nil {
		if err := r.KeptPaths.DropTaskPaths(ctx, repo, drop); err != nil {
			r.logger().Warn("kept paths: drop", "repo", repo, "err", err)
		}
	}
}

// markKeptUnread marks the tasks with no Paths line that kept, all this copy
// knows while the saved ones can't be read, has nothing for.
func markKeptUnread(tasks []Task, kept map[string][]string) {
	for i := range tasks {
		if _, ok := kept[strings.ToLower(tasks[i].Ref)]; !ok && tasks[i].NoPathsLine() {
			tasks[i].keptUnread = true
		}
	}
}

// applyKept sets kept's paths (by lower-case ref) on the tasks that have
// no Paths line, and adds to drop the refs of those that have one: it wins.
func applyKept(tasks []Task, kept map[string][]string, drop []string) []string {
	for i := range tasks {
		t := &tasks[i]
		p, ok := kept[strings.ToLower(t.Ref)]
		switch {
		case !ok || t.SourceName == "mergepace":
		case len(t.Paths) == 0 && t.PathsUnread == "":
			t.Paths, t.keptPaths, t.text = slices.Clone(p), true, ""
		default:
			drop = append(drop, t.Ref)
		}
	}
	return drop
}

// KeepPaths keeps paths for task ref of repo, as pressed by by: from then
// on they route it, on every server copy, until a Paths line on the task
// replaces them. The caller checked who may (write access) and that paths
// are what Mergepace suggested; KeepPaths checks each path can be one and
// saves them, then sets them on the task list this copy holds (no read of
// the git host). Without a KeptPathsStore it keeps nothing.
func (r *Router) KeepPaths(ctx context.Context, repo, ref string, paths []string, by string) error {
	if r.KeptPaths == nil {
		return errors.New("route: kept paths need the database")
	}
	if ref == "" || len(paths) == 0 || len(paths) > MaxPaths {
		return errors.New("route: kept paths need a task and 1 to " + strconv.Itoa(MaxPaths) + " paths")
	}
	for _, p := range paths {
		if !ValidPath(p) {
			return fmt.Errorf("route: %q can't be a task's path: %s", p, PathRule)
		}
	}
	now := r.now()
	sctx, cancel := context.WithTimeout(ctx, keptStoreWait)
	defer cancel()
	if err := r.KeptPaths.KeepTaskPaths(sctx, repo, ref, paths, by, now, maxKeptTasks); err != nil {
		return err
	}
	cfg, cfgErr := r.cfg(repo)
	// The save is done: work the tier out even if the request ends now.
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), keptStoreWait)
	risky := r.riskyPaths(rctx, repo)
	kinds, kindsErr := r.kindsFor(rctx, repo)
	rcancel()
	key, low := strings.ToLower(repo), strings.ToLower(ref)
	kept := map[string][]string{low: slices.Clone(paths)}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.kept == nil {
		r.kept = map[string]map[string]keptNow{}
	}
	if r.kept[key] == nil {
		r.kept[key] = map[string]keptNow{}
	}
	r.kept[key][low] = keptNow{paths: kept[low], at: now}
	c, ok := r.tasks[key]
	if !ok {
		return nil
	}
	if cfgErr != nil || kindsErr != nil {
		// The tier can't be worked out again: the next read sets both.
		delete(r.tasks, key)
		return nil
	}
	patch := func(list []Task) []Task {
		i := slices.IndexFunc(list, func(t Task) bool { return strings.EqualFold(t.Ref, ref) })
		if i < 0 || !list[i].NoPathsLine() {
			return list
		}
		list = slices.Clone(list) // others may hold the cached list
		applyKept(list[i:i+1], kept, nil)
		if !list[i].late {
			tc := cfg.Tasks
			list[i].Tier = newTiers(risky, tc.StrongLabel, tc.LightLabel).withKinds(kinds).of(list[i].labels, list[i].Paths)
		}
		return list
	}
	c.tasks, c.held = patch(c.tasks), patch(c.held)
	r.tasks[key] = c
	return nil
}

// heldPhrase is how nothingStartable words a hold: what the tasks wait for.
func heldPhrase(h hold) string {
	switch h.class {
	case heldPerson:
		if h.skip.Kind == SkipEditedAfterLabel {
			return "a maintainer to label them again (edited after they were labelled)"
		}
		return "an Allow"
	case heldForPerson:
		return "a person to do them (For: a person)"
	case heldUnread:
		return "their Paths or After: line to be corrected"
	case heldAfter:
		return "the tasks they come after (After:)"
	case heldFiles:
		if h.skip.Kind == SkipFolderBusy {
			return "pull requests to merge in " + h.skip.folder + ", a busy folder"
		}
		if h.skip.pr != 0 {
			return "files of PR #" + strconv.Itoa(h.skip.pr)
		}
		return "files in progress"
	case heldAside:
		if h.skip.Kind == SkipGivenBack {
			return GivenBackWaits
		}
		if h.skip.Kind == SkipAlreadyDone {
			return AlreadyDoneWaits
		}
		return "a person (set aside)"
	case heldPaths:
		return "a planner to work out their files"
	case heldReleased:
		return "a claim just given back"
	case heldDone:
		return "their issue to be closed (done by a merged pull request)"
	case heldStronger:
		return "a stronger agent"
	}
	return h.waits
}

// afterMissingPhrase is the heldBy key of tasks whose After: names an issue
// that doesn't exist; nothingStartable words it on its own.
const afterMissingPhrase = "an After: issue that doesn't exist"

// afterMissingFirst is how the first such task is named: "#5200 (After
// #999)".
func afterMissingFirst(ref string, missing []int) string {
	return ref + " (After " + refList(missing) + ")"
}

// afterMissingSentence tells a person to fix the line: "1 task names an
// After: issue that doesn't exist: #5200 (After #999). Fix its After:
// line."
func afterMissingSentence(n int, first string) string {
	if n == 1 {
		return "1 task names an After: issue that doesn't exist: " + first + ". Fix its After: line."
	}
	return strconv.Itoa(n) + " tasks name an After: issue that doesn't exist, the first: " + first + ". Fix their After: lines."
}

// heldTally counts the tasks held for one reason: how many, the first one
// (named so a person or the planner can act on it), and whether the reason
// is a wait that ends by itself (After:, files), the only kind that may be
// folded into "others".
type heldTally struct {
	n     int
	first string
	folds bool
}

// addHeld counts task ref under phrase.
func addHeld(by map[string]*heldTally, phrase, ref string, folds bool) {
	h := by[phrase]
	if h == nil {
		h = &heldTally{first: ref, folds: folds}
		by[phrase] = h
	}
	h.n++
}

// maxHeldPhrases is the most waits that end by themselves (After:, files)
// nothingStartable names; the rest are counted together.
const maxHeldPhrases = 4

// nothingStartable words the held tasks by what they wait for, most first:
// "Nothing to start: 4 tasks wait for an Allow (#12), 5 for files of PR #4596".
// Every reason a person could act on is named with its first task, however
// many there are; only After: and file waits are folded past
// maxHeldPhrases. Empty when none are held.
func nothingStartable(by map[string]*heldTally) string {
	if len(by) == 0 {
		return ""
	}
	type kv struct {
		what string
		*heldTally
	}
	var list []kv
	for k, h := range by {
		list = append(list, kv{k, h})
	}
	slices.SortFunc(list, func(a, b kv) int { return cmp.Or(cmp.Compare(b.n, a.n), cmp.Compare(a.what, b.what)) })
	var keep []kv
	more, shown := 0, 0
	for _, e := range list {
		if e.folds {
			if shown >= maxHeldPhrases {
				more += e.n
				continue
			}
			shown++
		}
		keep = append(keep, e)
	}
	var parts []string
	var missing *heldTally
	for _, e := range keep {
		if e.what == afterMissingPhrase {
			missing = e.heldTally
			continue
		}
		i := len(parts)
		what := e.what
		if !e.folds {
			what += " (" + e.first + ")"
		}
		switch {
		case i > 0:
			parts = append(parts, strconv.Itoa(e.n)+" for "+what)
		case e.n == 1:
			parts = append(parts, "1 task waits for "+what)
		default:
			parts = append(parts, strconv.Itoa(e.n)+" tasks wait for "+what)
		}
	}
	if more > 0 {
		parts = append(parts, strconv.Itoa(more)+" more for files or the tasks they come after (After:)")
	}
	out := "Nothing to start: " + strings.Join(parts, ", ")
	if missing != nil {
		if len(parts) == 0 {
			out = "Nothing to start."
		} else {
			out += "."
		}
		out += " " + afterMissingSentence(missing.n, missing.first)
	}
	return out
}
