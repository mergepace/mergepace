package route

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// TaskSource is where a repository's ready tasks come from (design:
// docs/design/tasks/README.md, "TaskSource"). GitHubIssues is the first;
// the built-in list and other trackers come later, each in its own adapter.
// Refs never overlap across sources: each source owns one form of ref.
type TaskSource interface {
	// Name is the source's name in Task.SourceName: "github", "builtin", …
	Name() string
	// Tasks lists repo's ready tasks, in the source's own order.
	Tasks(ctx context.Context, repo string) ([]Task, error)
	// Owns says whether ref is in this source's form.
	Owns(ref string) bool
	// Done is called when a pull request that names ref merges, only on the
	// source that Owns ref.
	Done(ctx context.Context, repo, ref string) error
}

// ConnectedSource is a source a repository turns on by connecting it (a
// tracker with a key), not with a switch in its settings: Tasks answers none
// for a repository that isn't connected. One that can't be read never stops
// the tasks of the others (readSources); it keeps and says why itself.
type ConnectedSource interface {
	TaskSource
	// Connected says whether repo is connected to it.
	Connected(ctx context.Context, repo string) (bool, error)
}

// RefStater is what a TaskSource gives, besides TaskSource, so a task of
// another source can wait for one of its tasks ("After: ENG-12"): whether
// it is done. Without it, a task that names one of the source's refs waits
// with "can't read it".
type RefStater interface {
	// RefState is RefOpen, RefClosed, RefCanceled or RefClosedUnsaid for
	// ref, which the source Owns. It answers ErrRefNotHere for a ref in its
	// form that it doesn't hold (the other team's or project's key, a
	// repository that isn't connected to it), so the next source of that
	// form is asked, and ErrRefMissing for one it holds no such task of.
	// ErrRefMissing means deleted: a source whose key can no longer see the
	// team, project or list answers another error.
	RefState(ctx context.Context, repo, ref string) (string, error)
}

// What RefState answers.
const (
	RefOpen   = "open"
	RefClosed = "closed" // the work is done
	// RefCanceled: it ended and the work wasn't done (canceled, won't do).
	RefCanceled = "canceled"
	// RefClosedUnsaid: it is closed in a tool that doesn't say whether the
	// work was done.
	RefClosedUnsaid = "closed_unsaid"
)

var (
	// ErrRefNotHere: the ref is in the source's form but not the source's.
	ErrRefNotHere = errors.New("the ref is not this source's")
	// ErrRefMissing: the source says the task doesn't exist.
	ErrRefMissing = errors.New("the source has no such task")
)

// issueNumber is the issue number in a "#12" ref, or 0 for any other ref.
func issueNumber(ref string) int {
	m := taskRef.FindStringSubmatch(ref)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// sources is the task sources the router reads: TaskSources, or GitHub
// issues over Src when none are set, by the labels of cfg (the settings in
// force the caller read). Of TaskSources, those cfg turns on are read;
// when cfg says nothing of sources (Tasks.Sources nil), every one is,
// except the built-in list (*Builtin), which is read only once turned on
// (it is off by default). A GitHubIssues in TaskSources with no Label is
// the server's GitHub source: it reads Src and cfg's labels, as the
// default source does.
func (r *Router) sources(repo string, cfg config.Config) []TaskSource {
	if len(r.TaskSources) > 0 {
		var on []TaskSource
		for _, s := range r.TaskSources {
			if _, ok := s.(ConnectedSource); ok {
				continue // no switch in cfg: see taskSources
			}
			if g, ok := s.(GitHubIssues); ok && g.Src == nil && !r.hasIssues(repo) {
				continue // this code host has no issues to read
			}
			_, builtin := s.(*Builtin)
			if (cfg.Tasks.Sources == nil && !builtin) || cfg.SourceOn(s.Name()) {
				on = append(on, r.withConfig(repo, s, cfg))
			}
		}
		return on
	}
	if !cfg.SourceOn(config.SourceGitHub) || !r.hasIssues(repo) {
		return nil
	}
	return []TaskSource{r.withConfig(repo, GitHubIssues{}, cfg)}
}

// hasIssues reports whether the code host lists issues.
func (r *Router) hasIssues(repo string) bool {
	_, ok := r.SrcOf(repo).(IssueList)
	return ok
}

// taskSources is the sources the tasks handed out are read from: sources,
// and, for the built-in list when it is off for people's tasks, only the
// tasks Mergepace makes itself (missing repository files, docs/design/tasks,
// "Sources"), and every ConnectedSource, before the built-in list so a task
// both have is the tracker's. Everything else about sources (who is asked)
// stays with sources.
func (r *Router) taskSources(repo string, cfg config.Config) []TaskSource {
	var on, own []TaskSource
	for _, s := range r.sources(repo, cfg) {
		if _, ok := s.(*Builtin); ok {
			own = append(own, s)
		} else {
			on = append(on, s)
		}
	}
	for _, s := range r.TaskSources {
		if c, ok := s.(ConnectedSource); ok {
			on = append(on, c)
		}
	}
	on = append(on, own...)
	for _, s := range r.TaskSources {
		if b, ok := s.(*Builtin); ok && !slices.ContainsFunc(on, func(o TaskSource) bool { return o == TaskSource(b) }) {
			on = append(on, repoFilesOnly{b})
		}
	}
	return on
}

// withConfig is s with cfg's labels (the task, urgent and agents' labels)
// when s is a GitHubIssues with no Label (and Src and Approvals, the
// router's TaskTexts, when it has none), else s.
func (r *Router) withConfig(repo string, s TaskSource, cfg config.Config) TaskSource {
	g, ok := s.(GitHubIssues)
	if !ok || g.Label != nil {
		return s
	}
	if g.Src == nil {
		g.Src, _ = r.SrcOf(repo).(IssueList)
	}
	g.Label = func(string) string { return cfg.Tasks.Label }
	if g.Urgent == nil {
		g.Urgent = func(string) string { return cfg.Tasks.UrgentLabel }
	}
	if g.Held == nil {
		g.Held = func(string) []string { return cfg.Agents.Labels }
	}
	if g.Approvals == nil {
		g.Approvals = r.TaskTexts
	}
	if g.Planner == nil {
		g.Planner = r.PlannerTasks
	}
	if g.Self == nil {
		g.Self = r.SelfLogin
	}
	return g
}

// NoSourceOn says no task source is on for repo: every switch in cfg is off
// and no tracker is connected. One whose connection can't be looked up
// counts as connected, so nobody is told to turn on what may be on.
func (r *Router) NoSourceOn(ctx context.Context, repo string, cfg config.Config) bool {
	return len(r.sources(repo, cfg)) == 0 && !r.trackerConnected(ctx, repo)
}

// trackerConnected says whether repo is connected to a ConnectedSource, or
// that can't be looked up.
func (r *Router) trackerConnected(ctx context.Context, repo string) bool {
	for _, s := range r.TaskSources {
		if c, ok := s.(ConnectedSource); ok {
			if on, err := c.Connected(ctx, repo); on || err != nil {
				return true
			}
		}
	}
	return false
}

// NoSourceReason is the answer when no task source is on for a repository
// (tasks design, "When no source is on").
const NoSourceReason = "No task sources are on for this repository; turn one on in Work"

// NoTrackerTasks is the answer when the only sources are connected trackers
// and they have nothing ready.
const NoTrackerTasks = "This repository's connected task tracker has no task ready for an agent."

// readSources reads every source for repo and merges their tasks into the
// order agents get them (mergeTasks). A source that fails fails the read,
// except a ConnectedSource, whose tasks then wait while the others go on. A
// ref two sources have is the first one's.
func readSources(ctx context.Context, srcs []TaskSource, repo string, focus, first []string) ([]Task, error) {
	if len(srcs) == 0 {
		return nil, nil
	}
	if len(srcs) == 1 {
		tasks, err := srcs[0].Tasks(ctx, repo)
		if err != nil {
			return nil, err
		}
		return mergeTasks(tasks, focus, first), nil
	}
	var all []Task
	seen := map[string]bool{}
	for _, s := range srcs {
		tasks, err := s.Tasks(ctx, repo)
		if err != nil {
			if _, ok := s.(ConnectedSource); ok && ctx.Err() == nil {
				continue
			}
			return nil, err
		}
		for _, t := range tasks {
			if !seen[t.Ref] {
				seen[t.Ref] = true
				all = append(all, t)
			}
		}
	}
	return mergeTasks(all, focus, first), nil
}

// mergeTasks orders tasks the way agents get them (launch design, "Focus
// order"): Mergepace-made tasks (fix main, SourceName "mergepace") except
// docs and release-notes tasks, which go last of all (Task.late), then
// urgent ones (Priority 3), then tasks with the first focus label, the
// second, and so on, then the tasks of routing.first (first lists their
// refs, in order), then Priority (higher first), then Order (oldest
// first), then Ref. "#" + digits refs compare by number (#9 before #10);
// other refs of the same source keep the source's order, and refs of
// different sources compare as text. The sort is stable.
func mergeTasks(tasks []Task, focus, first []string) []Task {
	rank := make(map[string]int, len(tasks))
	top := make(map[string]int, len(tasks))
	for i, t := range tasks {
		k := t.Ref + "\x00" + t.SourceName
		rank[k], top[k] = focusRank(t, focus), firstRank(t, first)
		tasks[i].focus = rank[k]
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		a, b := tasks[i], tasks[j]
		if a.late != b.late { // docs and release notes: after everything else
			return b.late
		}
		if ma, mb := a.SourceName == "mergepace", b.SourceName == "mergepace"; ma != mb {
			return ma
		}
		if ua, ub := a.Urgent(), b.Urgent(); ua != ub {
			return ua
		}
		if !a.Urgent() {
			if ra, rb := rank[a.Ref+"\x00"+a.SourceName], rank[b.Ref+"\x00"+b.SourceName]; ra != rb {
				return ra < rb
			}
			if ta, tb := top[a.Ref+"\x00"+a.SourceName], top[b.Ref+"\x00"+b.SourceName]; ta != tb {
				return ta < tb
			}
		}
		return taskLess(a, b)
	})
	return tasks
}

// focusRank is the position of the first focus label the task carries, or
// len(focus) when it carries none (so unfocused tasks come last).
func focusRank(t Task, focus []string) int {
	for i, f := range focus {
		for _, l := range t.labels {
			if strings.EqualFold(strings.TrimSpace(l), strings.TrimSpace(f)) {
				return i
			}
		}
	}
	return len(focus)
}

// firstRank is the position of the task's ref in first (routing.first), or
// len(first) when it isn't listed.
func firstRank(t Task, first []string) int {
	for i, f := range first {
		if strings.EqualFold(t.Ref, f) {
			return i
		}
	}
	return len(first)
}

// firstRefs are the refs of the tasks routing.first still hands out first
// at now, in order (config.ActiveFirst).
func firstRefs(list []config.FirstTask, now time.Time) []string {
	var refs []string
	for _, f := range config.ActiveFirst(list, now) {
		refs = append(refs, f.Ref)
	}
	return refs
}

func taskLess(a, b Task) bool {
	if a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	if !a.Order.Equal(b.Order) {
		return a.Order.Before(b.Order)
	}
	na, nb := issueNumber(a.Ref), issueNumber(b.Ref)
	switch {
	case na > 0 && nb > 0:
		return na < nb
	case a.SourceName == b.SourceName:
		return false // keep the source's own order
	}
	return strings.Compare(a.Ref, b.Ref) < 0
}
