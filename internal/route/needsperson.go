package route

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/match"
)

// The needs_person hold (launch design, "A ready-made team" part 4, "Ideas
// without the owner"): with the ideas setting at decide, agents may write
// tasks themselves, so Mergepace itself (not only the planner) keeps a
// floor. A task whose Paths line is missing or can't be read, or has a
// path or glob that
// could reach the files that steer agents, Mergepace
// or CI (NeedsPersonFiles), isn't handed out or claimed until a signed-in person
// with write access allows it. "Could reach" is decided on the files that
// exist (#4630): an entry that names such a file (or a folder of them)
// directly is held, and a glob or a folder only when it reaches one on the
// default branch (heldPath); when that tree can't be read, NeedsPerson's
// safe-side answer holds. The allow is saved per repository and task
// with the Paths line it was given for (PathsKey): once that line changes,
// it no longer counts. A line that can't be read stays held even once
// allowed: the files it reaches can't be told, so it isn't handed out
// until the issue is corrected (as with ideas at ask).

// SkipNeedsPerson is a Skip.Kind and a task_held Detail: a person must
// allow the task before it is handed out.
const SkipNeedsPerson = "needs_person"

// NeedsPersonWaits is a held task's Queued.WaitsFor ("Waits for a person
// to allow it").
const NeedsPersonWaits = "a person to allow it"

// NeedsFixWaits is the Queued.WaitsFor of a task held because its Paths
// line can't be read ("Waits for its Paths line to be corrected"): an
// allow doesn't release it.
const NeedsFixWaits = "its Paths line to be corrected"

// needsPersonWith is the Skip.With of a task held with a Paths line that
// can be read.
const needsPersonWith = "a person must allow it on Today first: its Paths line is missing or could change agent rules, .mergepace.yml or CI"

// plannerUnreadWith is the Skip.With of a task Mergepace wrote for a
// planner whose saved record can't be read (Task.plannerUnread).
const plannerUnreadWith = "a person must allow it on Today first: Mergepace couldn't read its record of writing this task for a planner run"

// NeedsPersonFiles are the files a task may not reach without a person's
// allow while ideas is decide: the files that steer agents (AGENTS.md,
// CLAUDE.md, CLAUDE.local.md and the other agents' rules files, and
// .mcp.json, the MCP servers that decide an agent's tools, in any folder),
// Mergepace's own settings file, and CI files. Matched ignoring case. Only add to it:
// removing a pattern lets agents hand out more work on their own.
var NeedsPersonFiles = []string{
	// Agent rules, in any folder.
	"**/AGENTS.md", "**/CLAUDE.md", "**/AGENT.md", "**/GEMINI.md", "**/CONVENTIONS.md",
	"**/.claude/**", "**/.cursor/**", "**/.codex/**", "**/.cursorrules", "**/.windsurfrules",
	"**/.clinerules", "**/.clinerules/**", "**/.roo/**", "**/.aider.conf.yml", "**/.aiderignore", "**/.continue/**",
	"**/.amazonq/**", "**/.junie/**", "**/.windsurf/**", "**/.kiro/**", "**/.gemini/**", "**/.grok/**",
	"**/CLAUDE.local.md",
	// The MCP servers an agent gets (its tools), in any folder.
	"**/.mcp.json",
	// Mergepace's settings.
	config.FileName,
	// CI (and the code host's own settings for the repository).
	".github/**", "**/.github/**", ".circleci/**", "**/.gitlab-ci.yml", ".gitlab/**", "**/Jenkinsfile",
	".buildkite/**", "**/azure-pipelines.yml", "**/bitbucket-pipelines.yml", ".travis.yml",
	".drone.yml", ".woodpecker/**",
}

// NeedsPerson reports whether a task with these Paths needs a person's
// allow while ideas is decide: there are none (no Paths line), or one
// could match one of NeedsPersonFiles. Decided on the safe side: a glob
// that might match counts, and so does one that can't be read (a "\",
// which a code host reads as a folder separator and path.Match as an
// escape, a "{a,b}" choice, or a "[!x]" class, which shells, gitignore and
// code hosts read as "not x" and path.Match as "! or x").
func NeedsPerson(paths []string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, p := range paths {
		for _, f := range NeedsPersonFiles {
			if CouldMatch(p, f) {
				return true
			}
		}
	}
	return false
}

// CouldMatch reports whether some file could be matched both by a task's
// path p and by pattern f (each a path or glob with "**" for any number of
// folders), ignoring case. A plain path also covers everything under it,
// as claims read it ("docs" holds docs/AGENTS.md). Unsure counts as yes:
// two wildcard parts are told apart only by their fixed start and end, and
// a part that can't be read matches anything, and so does a path with a
// "\", a brace ("{.github,src}/**") or a "[!" class ("[!x]GENTS.md"),
// which are read differently by different tools.
func CouldMatch(p, f string) bool {
	p = strings.ToLower(strings.TrimSpace(p))
	if strings.ContainsAny(p, "\\{}") || strings.Contains(p, "[!") {
		return true
	}
	for strings.HasPrefix(p, "./") {
		p = strings.TrimLeft(strings.TrimPrefix(p, "./"), "/")
	}
	dir := strings.HasSuffix(p, "/")
	p = strings.Trim(p, "/")
	f = strings.ToLower(f)
	if p == "" || p == "." {
		return true // the whole repository
	}
	ps, fs := collapse(strings.Split(p, "/")), collapse(strings.Split(f, "/"))
	if !strings.ContainsAny(p, "*?[\\") {
		last := ps[len(ps)-1]
		if !dir && strings.Contains(strings.TrimPrefix(last, "."), ".") {
			return match.Glob(f, p) // a file
		}
		// A plain path that looks like a folder ("docs", ".github",
		// "web/src/"; a file such as "Makefile" is taken for one too,
		// which can only hold more) covers the files under it.
		return match.Glob(f, p) || match.Within(f, p)
	}
	if segsMeet(ps, fs) {
		return true
	}
	// A glob whose last part could name a folder ("packages/web*",
	// "docs/sub?") reaches the files under it too, as a plain folder does:
	// no dot after its last wildcard means it could be one.
	last := ps[len(ps)-1]
	tail := last[strings.LastIndexAny(last, "*?]")+1:]
	if dir || !strings.Contains(tail, ".") {
		return segsMeet(append(slices.Clone(ps), "**"), fs)
	}
	return false
}

// collapse turns runs of "**" into one; they mean the same thing.
func collapse(segs []string) []string {
	out := segs[:0:0]
	for _, s := range segs {
		if s == "**" && len(out) > 0 && out[len(out)-1] == "**" {
			continue
		}
		out = append(out, s)
	}
	return out
}

// segsMeet reports whether one path could match both segment lists, where
// a "**" segment stands for any number of segments.
func segsMeet(a, b []string) bool {
	memo := make([][]uint8, len(a)+1) // 0 unknown, 1 yes, 2 no
	for i := range memo {
		memo[i] = make([]uint8, len(b)+1)
	}
	var m func(i, j int) bool
	m = func(i, j int) bool {
		if v := memo[i][j]; v != 0 {
			return v == 1
		}
		var ok bool
		switch {
		case i == len(a) && j == len(b):
			ok = true
		case i < len(a) && a[i] == "**":
			ok = m(i+1, j) || (j < len(b) && m(i, j+1))
		case j < len(b) && b[j] == "**":
			ok = m(i, j+1) || (i < len(a) && m(i+1, j))
		case i == len(a) || j == len(b):
			ok = false
		default:
			ok = segMeets(a[i], b[j]) && m(i+1, j+1)
		}
		memo[i][j] = 2
		if ok {
			memo[i][j] = 1
		}
		return ok
	}
	return m(0, 0)
}

// segMeets reports whether one file or folder name could match both
// segment patterns (path.Match syntax). A pattern that can't be read
// matches anything.
func segMeets(a, b string) bool {
	wa, wb := strings.ContainsAny(a, "*?[\\"), strings.ContainsAny(b, "*?[\\")
	switch {
	case !wa && !wb:
		return a == b
	case !wa:
		return segMatch(b, a)
	case !wb:
		return segMatch(a, b)
	}
	// Both have wildcards: different fixed starts or ends can't meet.
	pa, sa := fixedEnds(a)
	pb, sb := fixedEnds(b)
	return (strings.HasPrefix(pa, pb) || strings.HasPrefix(pb, pa)) &&
		(strings.HasSuffix(sa, sb) || strings.HasSuffix(sb, sa))
}

func segMatch(pattern, name string) bool {
	ok, err := path.Match(pattern, name)
	return ok || err != nil
}

// fixedEnds is the text of a segment pattern before its first wildcard and
// after its last one; none for a pattern with a class ("[a-z]") or an
// escape, which is then taken to match anything.
func fixedEnds(s string) (prefix, suffix string) {
	if strings.ContainsAny(s, "[\\") {
		return "", ""
	}
	return s[:strings.IndexAny(s, "*?")], s[strings.LastIndexAny(s, "*?")+1:]
}

// PathsKey is the key an allow is saved with: the task's Paths, in order,
// hashed. A changed Paths line gives another key, so an allow given for
// the old one no longer counts.
func PathsKey(paths []string) string {
	sum := sha256.Sum256([]byte(strings.Join(paths, "\n")))
	return hex.EncodeToString(sum[:])
}

// markNeedsPerson returns tasks with needsPerson set on those held for a
// person (see the top of this file), when cfg's ideas setting is decide;
// otherwise tasks as given. Whether a Paths line reaches NeedsPersonFiles
// is decided on the files the default branch holds (rulesOnBranch, read
// only when a task needs it). The list is copied before it is marked (the
// cached list stays as read). A task whose Paths line can't be read is
// held whatever its allow says. Allows that can't be read count as none
// (fail closed), as do all of them when TaskAllows isn't set. A task that
// counts only because Mergepace wrote it for a planner start (plannerOnly,
// plannertasks.go) is held the same way whatever the ideas setting says: a
// planner reads outside text.
func (r *Router) markNeedsPerson(ctx context.Context, repo string, cfg config.Config, tasks []Task) []Task {
	decide := cfg.IdeasLevel() == config.IdeasDecide
	if !decide && !slices.ContainsFunc(tasks, isPlannerOnly) {
		return tasks
	}
	tree := &rulesOnBranch{r: r, ctx: ctx, repo: repo}
	var refs []string
	holds := make([]bool, len(tasks))
	for i, t := range tasks {
		if (decide || t.plannerOnly) && held(t) && tree.holds(t) {
			holds[i] = true
			refs = append(refs, t.Ref)
		}
	}
	if len(refs) == 0 {
		return tasks
	}
	allowed := r.allows(ctx, repo, refs)
	out := make([]Task, len(tasks))
	copy(out, tasks)
	for i, t := range out {
		if holds[i] && !allowedFor(t, allowed) {
			out[i].needsPerson = true
		}
	}
	return out
}

// rulesOnBranch reads, once and only when a task needs it, which of repo's
// default-branch files are NeedsPersonFiles.
type rulesOnBranch struct {
	r     *Router
	ctx   context.Context
	repo  string
	read  bool
	ok    bool
	files []string
}

// holds reports whether t, which NeedsPerson holds on the safe side, is
// held on the files that exist: its planner row or Paths line can't be
// read, its Paths line is missing, or one entry heldPath holds.
func (b *rulesOnBranch) holds(t Task) bool {
	if t.plannerUnread || t.PathsUnread != "" || len(t.Paths) == 0 {
		return true
	}
	return slices.ContainsFunc(t.Paths, b.heldPath)
}

// heldPath reports whether the Paths entry p holds its task: it could
// reach a NeedsPersonFiles file (CouldMatch) and either names one, or a
// folder of them, directly (a new AGENTS.md or .github counts before it
// exists), has a part tools read differently, or reaches one that exists
// on the default branch. When that branch's tree can't be read (no lister,
// the branch not known yet, a failed or cut-short read), every entry that
// could reach one holds (fail closed).
func (b *rulesOnBranch) heldPath(p string) bool {
	if !slices.ContainsFunc(NeedsPersonFiles, func(f string) bool { return CouldMatch(p, f) }) {
		return false
	}
	if namesRulesFile(p) || unreadableEntry(p) {
		return true
	}
	if !b.read {
		b.read = true
		b.files, b.ok = b.r.rulesFiles(b.ctx, b.repo)
	}
	if !b.ok {
		return true
	}
	return slices.ContainsFunc(b.files, func(x string) bool { return CouldMatch(p, x) })
}

// HeldBy names the file behind a hold (#4696): the first file of a task's
// Paths line that holds it, as the default branch spells it
// ("docs/AGENTS.md"), or the Paths entry itself when it names a rules file
// that doesn't exist yet, has a part tools read differently, or when the
// branch's tree can't be read (the entry that could reach one). Empty for a
// task with no Paths line (nothing to name) or none that holds it. Reads
// only the cached tree.
func (r *Router) HeldBy(ctx context.Context, repo string, paths []string) string {
	b := &rulesOnBranch{r: r, ctx: ctx, repo: repo}
	for _, p := range paths {
		if !b.heldPath(p) {
			continue
		}
		p = strings.TrimSpace(p)
		if namesRulesFile(p) || unreadableEntry(p) || !b.ok {
			return p
		}
		tree, ok := r.treeFor(ctx, repo, r.knownBranch(repo))
		if !ok {
			return p
		}
		set := match.CompileSet(needsPersonLower)
		for _, x := range tree {
			if set.Any(strings.ToLower(x)) && CouldMatch(p, x) {
				return x
			}
		}
		return p
	}
	return ""
}

// unreadableEntry reports whether p has a part tools read differently (a
// "\", a "{a,b}" choice or a "[!x]" class): CouldMatch counts it as
// reaching anything, and so does the hold, whatever the tree holds.
func unreadableEntry(p string) bool {
	return strings.ContainsAny(p, "\\{}") || strings.Contains(p, "[!")
}

// namesRulesFile reports whether p, a plain path (no wildcard), is one of
// NeedsPersonFiles or a folder whose every file is ("tools/.claude",
// ".github"), ignoring case: held whether or not it exists yet.
func namesRulesFile(p string) bool {
	p = strings.ToLower(strings.TrimSpace(p))
	for strings.HasPrefix(p, "./") {
		p = strings.TrimLeft(strings.TrimPrefix(p, "./"), "/")
	}
	p = strings.Trim(p, "/")
	if p == "" || p == "." || strings.ContainsAny(p, "*?[") {
		return false
	}
	for _, f := range needsPersonLower {
		if match.Glob(f, p) {
			return true
		}
		if dir, ok := strings.CutSuffix(f, "/**"); ok && match.Glob(dir, p) {
			return true
		}
	}
	return false
}

// rulesTree is the NeedsPersonFiles (lower case) one tree of a repository
// holds, kept with the tree it was worked out from.
type rulesTree struct {
	tree  []string // the tree's shared path list (treeFor)
	files []string
}

// rulesFiles is the folders and files (lower case) on repo's default
// branch that are NeedsPersonFiles, worked out once per tree read and kept
// while that tree is the one in force; ok false when the tree can't be
// read (treeFor) or the default branch isn't known yet.
func (r *Router) rulesFiles(ctx context.Context, repo string) ([]string, bool) {
	tree, ok := r.treeFor(ctx, repo, r.knownBranch(repo))
	if !ok {
		return nil, false
	}
	key := strings.ToLower(repo)
	r.mu.Lock()
	c, seen := r.rulesInLocked().Get(key)
	r.mu.Unlock()
	if seen && sameList(c.tree, tree) {
		return c.files, true
	}
	set := match.CompileSet(needsPersonLower)
	var files []string
	for _, x := range tree {
		if x = strings.ToLower(x); set.Any(x) {
			files = append(files, x)
		}
	}
	r.mu.Lock()
	r.rulesInLocked().Put(key, rulesTree{tree: tree, files: files})
	r.mu.Unlock()
	return files, true
}

// rulesInLocked returns r.rulesIn, made on first use: at most maxTrees
// repositories, evicted per organization like r.changedAt. The caller holds
// r.mu.
func (r *Router) rulesInLocked() *listcache.LRU[string, rulesTree] {
	if r.rulesIn == nil {
		r.rulesIn = listcache.NewLRU[string, rulesTree](maxTrees, maxTrees, repoOwner)
	}
	return r.rulesIn
}

// sameList reports whether a and b are the same shared list, not only
// equal ones: a tree read again is a new list.
func sameList(a, b []string) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// needsPersonLower is NeedsPersonFiles in lower case: matching ignores
// case.
var needsPersonLower = func() []string {
	out := make([]string, len(NeedsPersonFiles))
	for i, f := range NeedsPersonFiles {
		out[i] = strings.ToLower(f)
	}
	return out
}()

// allowedFor reports whether allowed (task → the PathsKey its allow was
// saved for) holds an allow for t's Paths line as it reads now. A line
// that can't be read is never allowed: the files it reaches can't be told.
func allowedFor(t Task, allowed map[string]string) bool {
	k, ok := allowed[t.Ref]
	return ok && t.PathsUnread == "" && k == PathsKey(t.Paths)
}

// TaskAllow is what TaskAllowOf found about one of a repository's ready
// tasks.
type TaskAllow struct {
	// Found: the task is one of the repository's ready tasks.
	Found bool
	// Unread: its Paths line can't be read, so it can't be allowed.
	Unread bool
	// Key is the PathsKey of its Paths line as Mergepace reads it: what an
	// allow is saved for.
	Key string
	// Allowed: a person allowed it for that Paths line.
	Allowed bool
	// PlannerOnly: it counts as a task only because Mergepace wrote it for
	// a planner start, so it is held for a person whatever the ideas
	// setting says (markNeedsPerson).
	PlannerOnly bool
	// PlannerUnread: as PlannerOnly, but its saved record couldn't be
	// read, so it is held until a person allows it or the record reads
	// again.
	PlannerUnread bool
}

// TaskAllowOf reads whether a person allowed repo's ready task ref for its
// Paths line as Mergepace reads it now (the task list cached within the
// task cache time), as next_task does, for the merge side of the
// needs_person hold: a pull request from a task no person allowed that
// changes NeedsPersonFiles needs a person. A task it can't find, a Paths
// line that can't be read and allows that can't be read all count as not
// allowed (fail closed); err is set only when the tasks can't be read.
func (r *Router) TaskAllowOf(ctx context.Context, repo, ref string) (TaskAllow, error) {
	tasks, _, err := r.readTasks(ctx, repo, false)
	if err != nil {
		return TaskAllow{}, hostErr(err)
	}
	for _, t := range tasks {
		if t.Ref != ref {
			continue
		}
		a := TaskAllow{Found: true, Unread: t.PathsUnread != "", Key: PathsKey(t.Paths), PlannerOnly: t.plannerOnly, PlannerUnread: t.plannerUnread}
		if !a.Unread {
			a.Allowed = allowedFor(t, r.allows(ctx, repo, []string{ref}))
		}
		return a, nil
	}
	return TaskAllow{}, nil
}

// PullHold is whether an agent's pull request needs a person to merge
// (PullNeedsPerson): Needs, with the changed files behind it (Files), and
// NoTask when it names no task Mergepace can find, so there is no allow to
// count.
type PullHold struct {
	Needs  bool
	Files  []string
	NoTask bool
	// PlannerUnread: it needs a person because the task's planner record
	// couldn't be read, not (only) because of the files it changes.
	PlannerUnread bool
}

// PullNeedsPerson is the merge side of the needs_person hold, for an
// agent's pull request of task (its ref, "" for none) that changes changed
// (partial: that list was cut). It needs a person when it changes
// NeedsPersonFiles, or a cut list may, and no person allowed its task for
// the Paths line Mergepace reads now (TaskAllowOf), exactly where handing
// the task out holds it (markNeedsPerson): with ideas at decide, any task,
// and one Mergepace can't find (NoTask); at any other level, a task that
// counts only because Mergepace wrote it for a planner start, as handing
// it out holds one (#964). Fail closed: when the tasks can't be read, it
// needs a person at every level where a planner's task can count.
func (r *Router) PullNeedsPerson(ctx context.Context, repo string, cfg config.Config, task string, changed []string, partial bool) PullHold {
	files := NeedsPersonChanged(changed)
	if len(files) == 0 && !partial {
		return PullHold{}
	}
	decide := cfg.IdeasLevel() == config.IdeasDecide
	if !decide && r.PlannerTasks == nil {
		return PullHold{} // no task can count as a planner's
	}
	if task == "" {
		// A task of no one: only decide holds it.
		return PullHold{Needs: decide, Files: files, NoTask: decide}
	}
	a, err := r.TaskAllowOf(ctx, repo, task)
	if err != nil {
		// Whether the task exists can't be told either: Today keeps its
		// Allow, which reads the task again when pressed.
		r.logger().Warn("route: the task's allow can't be read; its pull request needs a person", "repo", repo, "task", task, "err", err)
		return PullHold{Needs: true, Files: files}
	}
	if !decide && (!a.Found || !a.PlannerOnly) {
		return PullHold{}
	}
	if a.PlannerUnread && !a.Allowed {
		r.logger().Warn("route: the task's planner record can't be read; its pull request needs a person", "repo", repo, "task", task)
	}
	return PullHold{Needs: !a.Allowed, Files: files, NoTask: !a.Found, PlannerUnread: a.PlannerUnread && !a.Allowed}
}

// NeedsPersonChanged are the files of changed (a pull request's) that are
// NeedsPersonFiles, matched as NeedsPerson matches a task's Paths (ignoring
// case, on the safe side).
func NeedsPersonChanged(changed []string) []string {
	var out []string
	for _, f := range changed {
		if NeedsPerson([]string{f}) {
			out = append(out, f)
		}
	}
	return out
}

// isPlannerOnly says whether t counts only as a task Mergepace wrote for a
// planner start (held for a person whatever ideas says).
func isPlannerOnly(t Task) bool { return t.plannerOnly }

// held reports whether t needs a person's allow while ideas is decide. A
// task whose planner row can't be read (plannerUnread) is held at every
// level, whatever its Paths line says.
func held(t Task) bool {
	return t.plannerUnread || t.PathsUnread != "" || NeedsPerson(t.Paths)
}

// needsPersonSkip is the Skip for t, held for a person. Its key changes
// with the Paths line, the entry that can't be read included.
func needsPersonSkip(t Task) Skip {
	if t.PathsUnread != "" {
		return Skip{Task: t.Ref, Kind: SkipNeedsPerson, heldKey: PathsKey(append(slices.Clone(t.Paths), "\x00"+string(t.PathsUnread))),
			With: unreadHead(t.PathsUnread) + " can't be read: " + t.PathsUnread.Entry() + ". Ask for the issue's " + t.PathsUnread.Line() + " to be corrected (" + t.PathsUnread.Fix() + "): allowing it on Today won't release it."}
	}
	if t.plannerUnread {
		return Skip{Task: t.Ref, With: plannerUnreadWith, Kind: SkipNeedsPerson, heldKey: PathsKey(t.Paths)}
	}
	return Skip{Task: t.Ref, With: needsPersonWith, Kind: SkipNeedsPerson, heldKey: PathsKey(t.Paths)}
}

// allows reads the allows saved for refs in repo (task → its PathsKey);
// none when they can't be read.
func (r *Router) allows(ctx context.Context, repo string, refs []string) map[string]string {
	if r.TaskAllows == nil {
		return nil
	}
	got, err := r.TaskAllows(ctx, repo, refs)
	if err != nil {
		r.logger().Warn("route: the allows for held tasks can't be read; they stay held", "repo", repo, "err", err)
		return nil
	}
	return got
}

// claimNeedsPerson is claim_task's answer for task when it is one of
// repo's ready tasks held for a person (ok true). The cached list answers
// only when it holds the task: a task a source owns that the cached list
// doesn't hold, or holds as free, is decided on a fresh read, so a task
// opened or relabelled since, or whose Paths line was edited to a risky
// one, isn't claimed on an old list. When that read fails, the claim is
// refused (fail closed). A ref no source owns isn't a task. Either way, a
// claim whose own paths could reach agent rules, .mergepace.yml or CI
// outside the Paths line of the task it claims, or inside the Paths line
// of a task no person allowed, is refused too (claimPathsHeld). With ideas
// at any other level, only a task the cached list holds as Mergepace's own
// for a planner start (plannerOnly) is refused this way.
func (r *Router) claimNeedsPerson(ctx context.Context, repo, task string, paths []string) (Result, bool, error) {
	cfg, err := r.cfg(repo)
	if err != nil {
		return Result{}, false, err
	}
	decide := cfg.IdeasLevel() == config.IdeasDecide
	if !decide && r.PlannerTasks == nil {
		return Result{}, false, nil
	}
	tasks, _, err := r.readTasks(ctx, repo, false)
	if err != nil {
		return Result{}, false, hostErr(err)
	}
	if res, ok := r.heldClaim(ctx, repo, cfg, task, paths, tasks); ok {
		return res, true, nil
	}
	if !decide {
		// Only a task Mergepace wrote for a planner is held without
		// decide, as the cached list reads it: any other claim goes on
		// as before.
		return Result{}, false, nil
	}
	owned := false
	for _, src := range r.sources(repo, cfg) {
		if src.Owns(task) {
			owned = true
			break
		}
	}
	if !owned {
		// Not a task: the claim's own paths are held all the same
		// (needsperson_claim.go).
		res, ok := r.claimPathsHeld(ctx, repo, task, paths, Task{}, false)
		return res, ok, nil
	}
	fresh, _, err := r.readTasks(ctx, repo, true)
	if err != nil {
		r.logger().Warn("route: the tasks can't be read to check a claim isn't held for a person; refused", "repo", repo, "task", task, "err", err)
		asked := Task{Ref: task, Paths: paths}
		return Result{Status: Wait, Why: NoFreeTask, Task: &asked,
			Reason: "Couldn't read " + task + " from the git host to check whether a person must allow it first. Try again in a minute."}, true, nil
	}
	if res, ok := r.heldClaim(ctx, repo, cfg, task, paths, fresh); ok {
		return res, true, nil
	}
	t, listed := listedTask(fresh, task)
	res, ok := r.claimPathsHeld(ctx, repo, task, paths, t, listed)
	return res, ok, nil
}

// heldClaim is claim_task's refusal for task when tasks lists it as held
// for a person (ok true).
func (r *Router) heldClaim(ctx context.Context, repo string, cfg config.Config, task string, paths []string, tasks []Task) (Result, bool) {
	for _, t := range tasks {
		if t.Ref != task {
			continue
		}
		if !r.markNeedsPerson(ctx, repo, cfg, []Task{t})[0].needsPerson {
			return Result{}, false
		}
		asked := Task{Ref: task, Paths: paths}
		return Result{Status: Wait, Why: NoFreeTask, Reason: needsPersonReason(t), Task: &asked,
			Skipped: []Skip{needsPersonSkip(t)}}, true
	}
	return Result{}, false
}

// needsPersonReason is claim_task's answer when t is held for a person. A
// Paths line that can't be read stays held even once allowed, so the
// answer says to correct it instead.
func needsPersonReason(t Task) string {
	if t.PathsUnread != "" {
		return t.Ref + " isn't handed out: its " + t.PathsUnread.Line() + " can't be read (" + t.PathsUnread.Entry() + "), so the files it reaches can't be told. The issue's " + t.PathsUnread.Line() + " must be corrected first (" + t.PathsUnread.Fix() + "); allowing it on Today won't release it. Pick another task, or stop."
	}
	if t.plannerUnread {
		return t.Ref + " isn't handed out yet: Mergepace couldn't read its record of writing this task for a planner run, so whether it still counts can't be told. A person with write access must allow it on the repository's Today page first, or it goes on once that record can be read again. Pick another task, or stop."
	}
	return t.Ref + " isn't handed out yet: its Paths line is missing or could change agent rules, .mergepace.yml or CI, so a person with write access must allow it on the repository's Today page first. Pick another task, or stop."
}
