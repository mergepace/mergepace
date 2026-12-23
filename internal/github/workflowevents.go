package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// Whether a repository's CI runs on its merge queue's event (#4790; launch
// design, "Batching through the code host's own queue"): GitHub Actions
// runs a workflow on the events its `on:` names, so the workflow files at
// the default branch's head say it. The files the tree Mergepace already
// keeps lists under .github/workflows are read at that commit, once: the
// answer for one commit never changes, so it is saved with the repository
// and commit (WorkflowEventStore) and read again only when the head moves.
// Nothing here reads anything while the repository has no queue: the
// caller asks only then (SetupReader.QueueEvent).

// workflowsDir is where GitHub Actions' workflow files are.
const workflowsDir = ".github/workflows/"

// workflowFilesMax is how many workflow files one answer reads at most: a
// repository with more isn't checked (the answer stays NotRead), so one
// repository never costs more than this many calls per head.
const workflowFilesMax = 30

// WorkflowEvent is the saved answer for one repository, commit and event.
type WorkflowEvent string

// The saved answers. Unreadable is a file at that commit that isn't a
// workflow GitHub can run (broken YAML, no `on:`): it stays so for that
// commit, so it is saved too, and reads as NotRead.
const (
	WorkflowRuns       WorkflowEvent = "yes"
	WorkflowDoesntRun  WorkflowEvent = "no"
	WorkflowUnreadable WorkflowEvent = "unreadable"
)

// check is the Setup fact for a saved answer; anything else is NotRead.
func (a WorkflowEvent) check() setupcheck.Check {
	switch a {
	case WorkflowRuns:
		return setupcheck.Yes
	case WorkflowDoesntRun:
		return setupcheck.No
	}
	return setupcheck.NotRead
}

// WorkflowEventStore keeps the answers in the database, so a restart or
// another server copy never reads them again: one per repository and
// event, for the newest commit checked. found is false when none is saved.
type WorkflowEventStore interface {
	WorkflowEvent(ctx context.Context, repo, event string) (commit string, answer WorkflowEvent, found bool, err error)
	SaveWorkflowEvent(ctx context.Context, repo, commit, event string, answer WorkflowEvent) error
}

// workflowEventsKept is how many repositories' answers one copy keeps in
// memory (the newest commit each).
const workflowEventsKept = 5000

// WorkflowEvents answers whether repo's CI runs on a queue's event. Known
// answers from what is saved only (for pages); Check reads the workflow
// files when nothing is saved for the head yet (for the Setup check).
type WorkflowEvents struct {
	Client *Client
	// Saved, optional, keeps the answers in the database; without it they
	// are kept in this copy's memory only.
	Saved WorkflowEventStore
	// Kept gives the file list Mergepace keeps of repo's default branch at
	// its head, with the commit it was read at, while it is current; it
	// never reads the code host.
	Kept func(repo string) (*codehost.Tree, bool)
	// Tree gives the same list, read through the shared tree cache when
	// the head moved (the push webhook says so) or nothing is kept.
	Tree func(ctx context.Context, repo string) (*codehost.Tree, bool)

	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu      sync.Mutex
	mem     map[string]workflowEventKept // lower-case repo + "|" + event
	reading map[string]time.Time         // Ensure's reads: when each may start again
}

type workflowEventKept struct {
	commit string
	answer WorkflowEvent
}

func workflowEventKey(repo, event string) string { return strings.ToLower(repo) + "|" + event }

// latest is the newest answer saved for repo and event: from the database
// when there is one (another copy may have saved a newer one), else from
// this copy's memory.
func (w *WorkflowEvents) latest(ctx context.Context, repo, event string) (workflowEventKept, bool) {
	if w.Saved != nil {
		commit, a, found, err := w.Saved.WorkflowEvent(ctx, repo, event)
		if err == nil && found && commit != "" {
			w.keep(repo, commit, event, a)
			return workflowEventKept{commit: commit, answer: a}, true
		}
		if err == nil {
			return workflowEventKept{}, false
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	k, ok := w.mem[workflowEventKey(repo, event)]
	return k, ok
}

// savedAt is the answer saved for repo at commit: this copy's memory
// first, then the database.
func (w *WorkflowEvents) savedAt(ctx context.Context, repo, commit, event string) (WorkflowEvent, bool) {
	w.mu.Lock()
	k, ok := w.mem[workflowEventKey(repo, event)]
	w.mu.Unlock()
	if ok && k.commit == commit {
		return k.answer, true
	}
	if w.Saved == nil {
		return "", false
	}
	if k, ok := w.latest(ctx, repo, event); ok && k.commit == commit {
		return k.answer, true
	}
	return "", false
}

// keep remembers an answer in memory, at most workflowEventsKept
// repositories (one is dropped to make room).
func (w *WorkflowEvents) keep(repo, commit, event string, a WorkflowEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	key := workflowEventKey(repo, event)
	if w.mem == nil {
		w.mem = map[string]workflowEventKept{}
	}
	if _, ok := w.mem[key]; !ok && len(w.mem) >= workflowEventsKept {
		for k := range w.mem {
			delete(w.mem, k)
			break
		}
	}
	w.mem[key] = workflowEventKept{commit: commit, answer: a}
}

// Known is whether repo's CI runs on event, from what is saved: the answer
// at the newest head checked. It never reads the code host. NotRead when
// nothing is saved, or the file list kept shows a newer head that isn't
// checked yet.
func (w *WorkflowEvents) Known(ctx context.Context, repo, event string) setupcheck.Check {
	k, ok := w.known(ctx, repo, event)
	if !ok {
		return setupcheck.NotRead
	}
	return k.answer.check()
}

// KnownCommit is the commit Known's answer stands for: the one its files
// were read at, or a later one it was carried to (Carry). "" when Known has
// none.
func (w *WorkflowEvents) KnownCommit(ctx context.Context, repo, event string) string {
	k, _ := w.known(ctx, repo, event)
	return k.commit
}

func (w *WorkflowEvents) known(ctx context.Context, repo, event string) (workflowEventKept, bool) {
	if w == nil || strings.TrimSpace(event) == "" {
		return workflowEventKept{}, false
	}
	k, ok := w.latest(ctx, repo, event)
	if !ok {
		return workflowEventKept{}, false
	}
	if w.Kept != nil {
		if t, ok := w.Kept(repo); ok && t != nil && t.Commit != "" && t.Commit != k.commit {
			return workflowEventKept{}, false // the head moved: not checked yet
		}
	}
	return k, true
}

// Check is whether repo's CI runs on event at the default branch's head,
// reading the workflow files there when nothing is saved for that commit
// yet, and saving what they say. A read that fails (the code host didn't
// answer, or a file couldn't be read) is not saved and leaves NotRead, so
// the next check tries again; a file that isn't a workflow GitHub can run
// is saved as unreadable (NotRead) until the head moves.
func (w *WorkflowEvents) Check(ctx context.Context, repo, event string) (setupcheck.Check, error) {
	if w == nil || w.Tree == nil || strings.TrimSpace(event) == "" {
		return setupcheck.NotRead, nil
	}
	t, ok := w.Tree(ctx, repo)
	if !ok || t == nil || t.Commit == "" {
		return setupcheck.NotRead, errors.New("the file list of the default branch couldn't be read")
	}
	if a, ok := w.savedAt(ctx, repo, t.Commit, event); ok {
		return a.check(), nil
	}
	a, err := w.read(ctx, repo, t, event)
	if err != nil {
		return setupcheck.NotRead, err
	}
	if a == "" {
		return setupcheck.NotRead, nil // the list doesn't say: nothing to save
	}
	w.keep(repo, t.Commit, event, a)
	if w.Saved != nil {
		if err := w.Saved.SaveWorkflowEvent(ctx, repo, t.Commit, event, a); err != nil {
			return a.check(), fmt.Errorf("saving it: %w", err)
		}
	}
	return a.check(), nil
}

// Carry keeps the answer read at commit before for commit after, when files
// (every file changed between the two, as a push event lists them) holds no
// workflow file: the answer can't differ then, so nothing is read. It does
// nothing when a workflow file changed, or the saved answer isn't before's:
// carried is false then.
func (w *WorkflowEvents) Carry(ctx context.Context, repo, event, before, after string, files []string) (carried bool) {
	if w == nil || before == "" || after == "" || slices.ContainsFunc(files, func(f string) bool { return strings.HasPrefix(f, workflowsDir) }) {
		return false
	}
	a, ok := w.savedAt(ctx, repo, before, event)
	if !ok {
		return false
	}
	w.keep(repo, after, event, a)
	if w.Saved != nil {
		// Not saved: the next check reads the files at after.
		_ = w.Saved.SaveWorkflowEvent(ctx, repo, after, event, a)
	}
	return true
}

const (
	// workflowEventRetry is how long Ensure waits before it starts another
	// read of one repository's event.
	workflowEventRetry = time.Minute
	// workflowEventTimeout bounds one read Ensure starts.
	workflowEventTimeout = 30 * time.Second
)

// Ensure starts Check for repo and event in the background, for a caller
// that found NotRead and must not wait: at most one a minute for each, so a
// read that fails isn't tried on every ask. ctx gives the read its caller
// and priority; its end doesn't stop the read.
func (w *WorkflowEvents) Ensure(ctx context.Context, repo, event string) {
	if w == nil || strings.TrimSpace(event) == "" {
		return
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	key, at := workflowEventKey(repo, event), now()
	w.mu.Lock()
	defer w.mu.Unlock()
	if at.Before(w.reading[key]) {
		return
	}
	for k, next := range w.reading {
		if !at.Before(next) {
			delete(w.reading, k)
		}
	}
	if len(w.reading) >= workflowEventsKept {
		return // the next ask tries again
	}
	if w.reading == nil {
		w.reading = map[string]time.Time{}
	}
	w.reading[key] = at.Add(workflowEventRetry)
	safe.Go("workflow events", func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), workflowEventTimeout)
		defer cancel()
		_, _ = w.Check(ctx, repo, event) // not read: NotRead stays, asked again
	})
}

// workflowFiles are t's workflow files; complete is false when the list
// may leave some out (cut short), or there are more than workflowFilesMax.
// A list cut at codehost.MaxTreeEntries keeps the shallower files first, so
// it holds every workflow file once it holds a file in a deeper folder: a
// large repository is no reason not to know.
func workflowFiles(t *codehost.Tree) (files []string, complete bool) {
	for _, f := range t.Files {
		rest, ok := strings.CutPrefix(f, workflowsDir)
		if !ok || strings.Contains(rest, "/") {
			continue // GitHub runs only the files right in the folder
		}
		if strings.HasSuffix(rest, ".yml") || strings.HasSuffix(rest, ".yaml") {
			files = append(files, f)
		}
	}
	whole := t.AllFiles <= len(t.Files) || slices.ContainsFunc(t.Files, func(f string) bool {
		return strings.Count(f, "/") > strings.Count(workflowsDir, "/")
	})
	complete = t.Complete && whole && len(files) <= workflowFilesMax
	if len(files) > workflowFilesMax {
		files = nil
	}
	return files, complete
}

// read reads t's workflow files at t.Commit: WorkflowRuns when one runs on
// event, WorkflowDoesntRun when none does, WorkflowUnreadable when one
// can't be read as a workflow, and "" when the list may leave out a file
// that would (nothing is read then, as the answer isn't known).
func (w *WorkflowEvents) read(ctx context.Context, repo string, t *codehost.Tree, event string) (WorkflowEvent, error) {
	files, complete := workflowFiles(t)
	if !complete {
		return "", nil
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !ValidRepo(owner, name) {
		return "", fmt.Errorf("%q isn't owner/name", repo)
	}
	answer := WorkflowDoesntRun
	for _, path := range files {
		body, _, found, err := w.Client.FileAt(ctx, owner, name, t.Commit, path)
		switch {
		case err != nil:
			// Not saved, so the next check tries again: a refusal or a
			// failed call, or a path that isn't a readable file.
			return "", fmt.Errorf("%s: %w", path, err)
		case !found:
			return "", nil // the list and the commit disagree: not known
		}
		runs, err := RunsOn(body, event)
		switch {
		case err != nil:
			answer = WorkflowUnreadable
		case runs && answer != WorkflowUnreadable:
			answer = WorkflowRuns
		}
	}
	return answer, nil
}

// PushEventPrefix starts an event that asks about pushes to one branch
// ("push:mergepace/train/1"): the workflow runs on it when its `on: push`
// has no branch filter, or a filter that lets that branch through.
const PushEventPrefix = "push:"

// RunsOn reports whether the workflow file body runs on event: its `on:`
// names it as a word (`on: merge_group`), in a list (`on: [pull_request,
// merge_group]`) or as a key (`on:` with `merge_group:` under it). An event
// that starts with PushEventPrefix asks about a push to that branch, so
// branch filters count (a path filter doesn't let it count: fail closed).
// A body that isn't YAML, or has no `on:`, is an error: GitHub doesn't run
// it.
func RunsOn(body []byte, event string) (bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return false, fmt.Errorf("not a workflow: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return false, errors.New("not a workflow: no top-level keys")
	}
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		// YAML 1.1 readers take a bare on as true; GitHub reads it as on.
		if k := top.Content[i]; k.Kind == yaml.ScalarNode && (k.Value == "on" || k.Value == "true" && k.Tag == "!!bool") {
			if branch, ok := strings.CutPrefix(event, PushEventPrefix); ok {
				return onPushTo(top.Content[i+1], branch)
			}
			return onNames(top.Content[i+1], event)
		}
	}
	return false, errors.New("not a workflow: no on:")
}

// onNames reports whether the value of `on:` names event.
func onNames(n *yaml.Node, event string) (bool, error) {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Value == event, nil
	case yaml.SequenceNode:
		for _, c := range n.Content {
			if c.Kind != yaml.ScalarNode {
				return false, errors.New("not a workflow: on: lists something that isn't an event")
			}
			if c.Value == event {
				return true, nil
			}
		}
		return false, nil
	case yaml.MappingNode:
		for i := 0; i < len(n.Content); i += 2 {
			if c := n.Content[i]; c.Kind == yaml.ScalarNode && c.Value == event {
				return true, nil
			}
		}
		return false, nil
	}
	return false, errors.New("not a workflow: on: isn't an event, a list or a map")
}

// onPushTo reports whether the value of `on:` runs on a push to branch:
// `push` as a word, in a list, or as a key with no filter that keeps the
// branch out. Filters Mergepace can't weigh (paths, or a branch pattern it
// doesn't read) say no, so a train never starts on a guess.
func onPushTo(n *yaml.Node, branch string) (bool, error) {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	if n.Kind != yaml.MappingNode {
		return onNames(n, "push")
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if k := n.Content[i]; k.Kind != yaml.ScalarNode || k.Value != "push" {
			continue
		}
		v := n.Content[i+1]
		if v.Kind == yaml.AliasNode && v.Alias != nil {
			v = v.Alias
		}
		if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
			return true, nil // `push:` with nothing under it: every push
		}
		if v.Kind != yaml.MappingNode {
			return false, errors.New("not a workflow: on: push: isn't a map")
		}
		return pushFilterAllows(v, branch), nil
	}
	return false, nil
}

// pushFilterAllows applies the branch filters of a `push:` map to branch.
func pushFilterAllows(m *yaml.Node, branch string) bool {
	var branches, ignore []string
	hasBranches, hasTags := false, false
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		switch k.Value {
		case "branches":
			hasBranches = true
			branches = scalarList(v)
		case "branches-ignore":
			ignore = scalarList(v)
		case "tags":
			hasTags = true
		case "paths", "paths-ignore":
			return false // may skip the train's commit: not counted
		}
	}
	switch {
	case hasBranches:
		ok := false
		for _, p := range branches {
			if neg, found := strings.CutPrefix(p, "!"); found {
				if branchMatches(neg, branch) {
					ok = false
				}
			} else if branchMatches(p, branch) {
				ok = true
			}
		}
		return ok
	case hasTags && len(ignore) == 0:
		return false // tags only: no branch pushes
	}
	for _, p := range ignore {
		if branchMatches(p, branch) {
			return false
		}
	}
	return true
}

// scalarList is a YAML word or list of words, as a list.
func scalarList(n *yaml.Node) []string {
	if n.Kind == yaml.ScalarNode {
		return []string{n.Value}
	}
	var out []string
	for _, c := range n.Content {
		if c.Kind == yaml.ScalarNode {
			out = append(out, c.Value)
		}
	}
	return out
}

// branchMatches is GitHub's branch filter match for the patterns Mergepace
// reads: `**` any text, `*` any text but "/", and everything else literal.
// A pattern with other special characters ([, ], ?, +) never matches, so
// the answer is "no" and the person is asked to write a plain one.
func branchMatches(pattern, branch string) bool {
	if strings.ContainsAny(pattern, "[]?+") {
		return false
	}
	return globMatch(pattern, branch)
}

func globMatch(p, s string) bool {
	switch {
	case p == "":
		return s == ""
	case strings.HasPrefix(p, "**"):
		rest := strings.TrimLeft(p, "*")
		for i := 0; i <= len(s); i++ {
			if globMatch(rest, s[i:]) {
				return true
			}
		}
		return false
	case p[0] == '*':
		for i := 0; i <= len(s); i++ {
			if globMatch(p[1:], s[i:]) {
				return true
			}
			if i < len(s) && s[i] == '/' {
				break
			}
		}
		return false
	}
	return s != "" && p[0] == s[0] && globMatch(p[1:], s[1:])
}
