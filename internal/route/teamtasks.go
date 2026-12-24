package route

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/match"
)

// Docs tasks and release-notes tasks (launch design, "A ready-made team",
// part 2): tasks Mergepace makes itself from merges, handed to builders at
// tier light after every other task. No AI call decides anything: a docs
// task is a merge that changed watched paths and no docs; release notes are
// due by the calendar or a count of merges.

// DocsRefPrefix starts a docs task's ref: "mergepace:docs-12" is the docs
// task for pull request #12.
const DocsRefPrefix = "mergepace:docs-"

// ReleaseNotesRef is the release-notes task's ref.
const ReleaseNotesRef = "mergepace:release-notes"

// NoDocsNeeded is the release_claim reason that closes a docs task.
const NoDocsNeeded = "no_docs_needed"

const (
	// docsWindow is how far back merges make docs tasks: a docs task not
	// done within it ends by itself. task_closed events are kept longer
	// than this (events.KeepClosedFor), so a closed one never comes back.
	docsWindow = 24 * time.Hour
	// MaxDocsPerDay caps the docs tasks made for one day's merges (UTC).
	MaxDocsPerDay = 10
	// maxListedFiles caps the watched files a docs task's text names.
	maxListedFiles = 10
	// releaseWeek is how often weekly release notes are due, and how far
	// back the first release notes reach when the file has no commits.
	releaseWeek = 7 * 24 * time.Hour
	// releaseLookback caps how far back release notes reach, so the read
	// stays bounded however old the file's last change is.
	releaseLookback = 30 * 24 * time.Hour
	// maxReleasePulls caps the pull requests one release-notes task lists
	// (the newest are kept).
	maxReleasePulls = 200
	// releaseCacheFor is how long a release-notes read is reused; a merge
	// of the release notes themselves ends it sooner (teamTasks).
	releaseCacheFor = 10 * time.Minute
	// maxMergedFiles caps the merged pull requests whose files are kept.
	maxMergedFiles = 2000
)

// TeamSource is the optional part of a Source that docs and release-notes
// tasks read: merged pull requests with the Mergepace tasks they fix
// (github.Client.MergedSince), and when a file last changed
// (github.Client.LastChange). A Source without it makes neither.
type TeamSource interface {
	MergedChanges(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error)
	LastChange(ctx context.Context, owner, name, path string) (time.Time, bool, error)
}

// DocsRef is the ref of the docs task for pull request n.
func DocsRef(n int) string { return DocsRefPrefix + strconv.Itoa(n) }

// IsDocsRef reports whether ref is a docs task's ("mergepace:docs-12").
func IsDocsRef(ref string) bool {
	n, ok := strings.CutPrefix(strings.ToLower(ref), DocsRefPrefix)
	if !ok || n == "" || n[0] == '0' || len(n) > 9 {
		return false
	}
	_, err := strconv.Atoi(n)
	return err == nil
}

// teamKey is the part of the task cache's key that the team task settings
// make: a changed setting reads a new list.
func teamKey(c config.Config) string {
	return strings.Join([]string{c.DocsTasks, strings.Join(c.Docs.Paths, "\x01"), strings.Join(c.Docs.Watch, "\x01"),
		c.ReleaseNotes, c.ReleaseNotesPath}, "\x00")
}

// releaseState is a repository's release-notes read (releaseCacheFor).
type releaseState struct {
	at    time.Time
	key   string    // the settings it was read with (teamKey)
	since time.Time // since when the notes are due
	task  *Task     // nil: none due
}

// teamTasks are repo's docs and release-notes tasks, last in the order
// agents get them. They need a TeamSource; a failed read leaves them out
// rather than failing the whole list (they are the least urgent work).
func (r *Router) teamTasks(ctx context.Context, repo string, c config.Config) []Task {
	weekly, every, release := c.ReleaseNotesEvery()
	docs := c.DocsTasksOn()
	src, ok := r.SrcOf(repo).(TeamSource)
	if !ok || (!docs && !release) {
		return nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	now := r.now()
	merged, err := src.MergedChanges(ctx, owner, name, now.Add(-docsWindow))
	if err != nil {
		return nil
	}
	var out []Task
	if docs {
		out = append(out, r.docsTasks(ctx, repo, c, merged, now)...)
	}
	if release {
		if t := r.releaseTask(ctx, src, repo, c, weekly, every, merged, now); t != nil {
			out = append(out, *t)
		}
	}
	return out
}

// docsTasks are the docs tasks for merged (the last docsWindow's merges,
// oldest first): one for each merge that changed a docs.watch path and no
// docs.paths path, at most MaxDocsPerDay per day of merges, leaving out
// the ones done (a merged pull request fixes the task) or closed
// (task_closed).
func (r *Router) docsTasks(ctx context.Context, repo string, c config.Config, merged []codehost.Change, now time.Time) []Task {
	done := map[string]bool{}
	for _, p := range merged {
		for _, f := range p.Fixes {
			done[f] = true
		}
	}
	closed := r.closedTasks(repo)
	perDay := map[string]int{}
	var out []Task
	for _, p := range merged {
		if p.Merged.IsZero() || now.Sub(p.Merged) >= docsWindow || fixesTeamTask(p) {
			continue
		}
		files, err := r.mergedFiles(ctx, repo, p)
		if err != nil {
			continue
		}
		var watched []string
		docsChanged := false
		for _, f := range files {
			if match.Any(c.Docs.Paths, f) {
				docsChanged = true
				break
			}
			if match.Any(c.Docs.Watch, f) {
				watched = append(watched, f)
			}
		}
		if docsChanged || len(watched) == 0 {
			continue
		}
		day := p.Merged.UTC().Format(time.DateOnly)
		if perDay[day] >= MaxDocsPerDay {
			continue
		}
		perDay[day]++ // the cap counts the tasks made, done or not
		ref := DocsRef(p.Number)
		if done[ref] || closed[ref] {
			continue
		}
		out = append(out, docsTask(p, watched, c.Docs.Paths))
	}
	return out
}

// docsTask is the docs task for p, which changed watched and no docs.
func docsTask(p codehost.Change, watched, docsPaths []string) Task {
	n := strconv.Itoa(p.Number)
	var b strings.Builder
	fmt.Fprintf(&b, "Pull request #%s merged with changes to watched files and none to the docs (%s).\n\n", n, strings.Join(docsPaths, ", "))
	b.WriteString("Changed:")
	for i, f := range watched {
		if i == maxListedFiles {
			fmt.Fprintf(&b, "\n- and %d more", len(watched)-maxListedFiles)
			break
		}
		fmt.Fprintf(&b, "\n- %s", cleanLine(f))
	}
	fmt.Fprintf(&b, "\n\nRead what #%s changed and update the docs so they say it, in plain words. "+
		"If the docs need no change, call release_claim with reason %q and a one-line why: Mergepace then closes this task.", n, NoDocsNeeded)
	b.WriteString("\n\n" + fixesLine(DocsRef(p.Number)))
	return Task{Ref: DocsRef(p.Number), Title: "Docs for #" + n, Body: b.String(),
		DoneWhen: "The docs say what #" + n + " changed, in plain words.", Paths: append([]string(nil), docsPaths...),
		Order: p.Merged, SourceName: "mergepace", Tier: TierLight, late: true}
}

// fixesTeamTask reports whether p says it fixes a task Mergepace made
// (docs, release notes, fix main): its own changes need no docs task, and
// it isn't listed in release notes.
func fixesTeamTask(p codehost.Change) bool {
	for _, f := range p.Fixes {
		if strings.HasPrefix(f, "mergepace:") {
			return true
		}
	}
	return false
}

// releaseCacheLocked returns r.release, made on first use: at most
// maxCachedPulls repositories, evicted per organization like r.changedAt.
// The caller holds r.mu.
func (r *Router) releaseCacheLocked() *listcache.LRU[string, releaseState] {
	if r.release == nil {
		r.release = listcache.NewLRU[string, releaseState](maxCachedPulls, maxCachedPulls, repoOwner)
	}
	return r.release
}

// releaseTask is the release-notes task when one is due, else nil: weekly,
// when a week passed since the release notes file last changed and
// something merged since; or every merges, once that many merged since.
// With no change to the file, the notes reach back a week. The read is
// reused for releaseCacheFor, unless merged (the last docsWindow's merges)
// shows release notes merged since it.
func (r *Router) releaseTask(ctx context.Context, src TeamSource, repo string, c config.Config, weekly bool, every int,
	merged []codehost.Change, now time.Time) *Task {
	key, lower := strings.ToLower(repo), teamKey(c)
	r.mu.Lock()
	st, ok := r.releaseCacheLocked().Get(key)
	r.mu.Unlock()
	if ok && st.key == lower && now.Sub(st.at) < releaseCacheFor && !notesMergedSince(merged, st.since) {
		return st.task
	}
	owner, name, _ := strings.Cut(repo, "/")
	since, found, err := src.LastChange(ctx, owner, name, c.ReleaseNotesPath)
	if err != nil {
		return nil
	}
	if !found {
		since = now.Add(-releaseWeek)
	}
	since = maxTime(since, now.Add(-releaseLookback))
	list, err := src.MergedChanges(ctx, owner, name, since)
	if err != nil {
		return nil
	}
	var nums []int
	for _, p := range list {
		if !p.Merged.IsZero() && p.Merged.After(since) && !fixesTeamTask(p) {
			nums = append(nums, p.Number)
		}
	}
	var t *Task
	if len(nums) > 0 && ((weekly && now.Sub(since) >= releaseWeek) || (!weekly && len(nums) >= every)) {
		t = notesTask(since, nums, c.ReleaseNotesPath)
	}
	r.mu.Lock()
	r.releaseCacheLocked().Put(key, releaseState{at: now, key: lower, since: since, task: t})
	r.mu.Unlock()
	return t
}

// notesMergedSince reports whether merged has release notes merged after
// since.
func notesMergedSince(merged []codehost.Change, since time.Time) bool {
	for _, p := range merged {
		if p.Merged.IsZero() || !p.Merged.After(since) {
			continue
		}
		for _, f := range p.Fixes {
			if f == ReleaseNotesRef {
				return true
			}
		}
	}
	return false
}

// notesTask is the release-notes task for the pull requests nums (oldest
// first) merged since.
func notesTask(since time.Time, nums []int, path string) *Task {
	date := since.UTC().Format(time.DateOnly)
	var b strings.Builder
	fmt.Fprintf(&b, "Write the release notes for what merged since %s in %s: what changed for the people who use it, in plain words, newest first.\n\n", date, path)
	if len(nums) > maxReleasePulls {
		fmt.Fprintf(&b, "Merged (the newest %d of %d):", maxReleasePulls, len(nums))
		nums = nums[len(nums)-maxReleasePulls:]
	} else {
		b.WriteString("Merged:")
	}
	for i, n := range nums {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, " #%d", n)
	}
	b.WriteString("\n\nOnly write the notes: tagging and publishing a release stay a person's step (or the repository's own CI).")
	b.WriteString("\n\n" + fixesLine(ReleaseNotesRef))
	return &Task{Ref: ReleaseNotesRef, Title: "Release notes since " + date, Body: b.String(),
		DoneWhen: path + " says what the pull requests merged since " + date + " changed, in plain words.",
		Paths:    []string{path}, Order: since, SourceName: "mergepace", Tier: TierLight, late: true}
}

// fixesLine tells the builder to name ref in its pull request's
// description: that line holds the task while the pull request is open and
// marks it done when it merges.
func fixesLine(ref string) string {
	return "Write \"Fixes " + ref + "\" in the pull request's description: while it is open, no one else is given this task, and when it merges the task is done."
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// mergedFiles is a merged pull request's files, read once (a merged pull
// request's files don't change) and kept for at most maxMergedFiles pull
// requests in all.
func (r *Router) mergedFiles(ctx context.Context, repo string, p codehost.Change) ([]string, error) {
	key := strings.ToLower(repo) + "#" + strconv.Itoa(p.Number)
	r.mu.Lock()
	files, ok := r.mergedCacheLocked().Get(key)
	r.mu.Unlock()
	if ok {
		return files, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	files, err := r.SrcOf(repo).PullFiles(ctx, owner, name, p.Number)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.mergedCacheLocked().Put(key, files)
	r.mu.Unlock()
	return files, nil
}

// mergedCacheLocked returns r.merged, made on first use: at most
// maxMergedFiles pull requests, evicted per organization like r.changedAt
// (the key's repository comes before the "#"). The caller holds r.mu.
func (r *Router) mergedCacheLocked() *listcache.LRU[string, []string] {
	if r.merged == nil {
		r.merged = listcache.NewLRU[string, []string](maxMergedFiles, maxMergedFiles, repoOwner)
	}
	return r.merged
}

// closedTasks are the tasks Mergepace closed in repo (task_closed events
// kept longer than docsWindow), by ref.
func (r *Router) closedTasks(repo string) map[string]bool {
	out := map[string]bool{}
	for _, e := range r.Events.KeptLonger(repo) {
		if e.Kind == events.TaskClosed {
			out[strings.ToLower(e.Task)] = true
		}
	}
	return out
}

// CloseDocsTask closes the docs task ref in repo for agent, who found that
// the docs need no change (release_claim reason no_docs_needed), with a
// one-line why: a task_closed event, which keeps the task out of the list
// (also after a restart: the event is saved and read back). It refuses
// any other task, and a why that is empty or longer than MaxCloseWhy.
func (r *Router) CloseDocsTask(repo, ref, agent, why string) error {
	if !IsDocsRef(ref) {
		return fmt.Errorf("Only a docs task (%s…) can be closed with reason %q. Give the claim back without a reason instead.", DocsRefPrefix, NoDocsNeeded)
	}
	why = cleanLine(why)
	if why == "" || len([]rune(why)) > MaxCloseWhy {
		return fmt.Errorf("Say in one line (1 to %d characters) why the docs need no change.", MaxCloseWhy)
	}
	if r.Events == nil {
		return fmt.Errorf("This server keeps no event log, so it can't close the task. Give the claim back without a reason.")
	}
	r.Events.Add(events.Event{At: r.now(), Repo: repo, Kind: events.TaskClosed, Agent: agent, Task: strings.ToLower(ref),
		Detail: NoDocsNeeded + ": " + why})
	r.mu.Lock()
	delete(r.tasks, strings.ToLower(repo))
	r.mu.Unlock()
	return nil
}

// MaxCloseWhy is the longest why CloseDocsTask takes.
const MaxCloseWhy = 200
