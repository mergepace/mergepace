package web

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/pathsuggest"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/route"
)

// The helper's files for Up next (docs/design/recovery/README.md, "Other
// uses of the helper"; #160). A task with no Paths line, whose own text
// names no file (pathsuggest.go), may get a list from the repository's
// helper: made in the background after the cards were read (never on a
// page's request path), kept waiting in the database, and shown on the
// same row with the same "Use these" button, and Skip. The facts are the
// task's number and labels and the saved merges' file lists, checked
// against the repository's tree (pathsuggest.go). A person's press decides
// it, once.

const (
	// taskFilesAsks bounds the tasks one read of the cards asks about, so
	// a long list with no files never spends the month's checks at once.
	taskFilesAsks = 2
	// taskFilesReadWait bounds a read of the saved suggestions.
	taskFilesReadWait = 2 * time.Second
)

// skipFilesGone and skipFilesFailed are what Skip answers when it can't.
const (
	skipFilesGone   = "That suggestion was used or skipped already, so nothing changed."
	skipFilesFailed = "Couldn't skip the suggestion just now. Try again in a minute."
)

// taskFilesOn says whether repo's helper may suggest files here: the use is
// on, and there is somewhere to keep what it says. Settings that can't be
// read say no.
func (s *Server) taskFilesOn(repo string) bool {
	if s.Router == nil || s.Recovery.Store == nil || s.Recovery.Uses.Store == nil {
		return false
	}
	cfg, err := s.Router.ConfigOf(repo)
	return err == nil && s.asking().Default(cfg).HelperUse(helperuse.TaskFiles)
}

// waitingTaskFiles is repo's waiting suggestions by task ("#12"), newest
// first; ok false when they can't be read.
func (s *Server) waitingTaskFiles(ctx context.Context, repo string) (map[string][]helperuse.Suggestion, bool) {
	ctx, cancel := context.WithTimeout(ctx, pageWait(taskFilesReadWait))
	defer cancel()
	list, err := s.Recovery.Uses.Waiting(ctx, repo, helperuse.TaskFiles)
	if err != nil {
		s.Log.Warn("task files: reading the waiting suggestions", "repo", repo, "err", err)
		return nil, false
	}
	out := map[string][]helperuse.Suggestion{}
	for _, x := range list {
		out[x.Change.Target] = append(out[x.Change.Target], x)
	}
	return out, true
}

// helperFiles is the files of the newest of a task's waiting suggestions
// that tree still has, and who suggested them; nil for none.
func helperFiles(waiting []helperuse.Suggestion, tree *codehost.Tree) (files []string, by string) {
	if len(waiting) == 0 || tree == nil {
		return nil, ""
	}
	sum, ok := taskFilesOf(waiting[0])
	if !ok {
		return nil, ""
	}
	exists := inTree(tree)
	for _, f := range sum.Files {
		if exists(f) {
			files = append(files, f)
		}
	}
	return files, sum.By
}

// inTree says whether a path is one of tree's files.
func inTree(tree *codehost.Tree) func(string) bool {
	have := make(map[string]bool, len(tree.Files))
	for _, f := range tree.Files {
		have[f] = true
	}
	return func(p string) bool { return have[p] }
}

// taskFilesFactsOf is what the helper may know about t: its number, its
// labels apart from the ones that only steer agents (they say nothing about
// files), and the file lists of the newest saved merges, each cut to files
// the tree still has. A merge that changed more files than a case lists for
// one says little about what belongs together and is left out. ok is false
// when the facts say nothing to go on, so no check is spent on a guess.
func taskFilesFactsOf(t route.Queued, steering []string, merges []pathsuggest.Merge, exists func(string) bool) (recovery.TaskFilesFacts, bool) {
	f := recovery.TaskFilesFacts{Task: t.Number}
	if t.Number <= 0 || t.Ref != "#"+strconv.Itoa(t.Number) {
		return f, false
	}
	for _, l := range t.Labels() {
		if !slices.ContainsFunc(steering, func(x string) bool { return strings.EqualFold(x, l) }) {
			f.Labels = append(f.Labels, l)
		}
	}
	for _, m := range merges {
		if len(f.Together) == recovery.MaxTaskFilesGroups {
			break
		}
		if len(m.Files) > recovery.MaxTaskFilesPerGroup {
			continue
		}
		var g []string
		for _, p := range m.Files {
			if exists(p) {
				g = append(g, p)
			}
		}
		if len(g) > 0 {
			f.Together = append(f.Together, g)
		}
	}
	return f, len(f.Labels) > 0 && len(f.Together) > 0
}

// askTaskFilesSoon asks repo's helper in the background about the first of
// tasks it wasn't asked about yet, at most taskFilesAsks of them. What it
// suggests is saved, and the cards are read again so open pages show it.
func (s *Server) askTaskFilesSoon(repo string, tasks []route.Queued, tree *codehost.Tree, merges []pathsuggest.Merge) {
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return
	}
	tc := cfg.Tasks
	steering := []string{tc.Label, tc.StrongLabel, tc.LightLabel, tc.QuestionLabel}
	exists := inTree(tree)
	var ask []recovery.TaskFilesFacts
	for _, t := range tasks {
		if len(ask) == taskFilesAsks {
			break
		}
		if f, ok := taskFilesFactsOf(t, steering, merges, exists); ok && !helperTried(s, (*recoveryMem).taskFilesMemory, taskFilesCacheKey(repo, f), taskFilesRetryAfter) {
			ask = append(ask, f)
		}
	}
	if len(ask) == 0 {
		return
	}
	s.goBackground("task files", func() {
		made := false
		for _, f := range ask {
			_, ok := s.MakeTaskFiles(background(context.Background(), "task files"), repo, f, exists)
			made = made || ok
		}
		if made {
			cardsAgain(s, s.changes.notify, repo)
		}
	})
}

// cardsAgain has repo's cards read again and its open pages told, as after
// an event (eventChanged). The cards come as an interface because their own
// read is what asks the helper: named directly, Go sees an endless loop
// between the two.
func cardsAgain(cards interface{ liveStale(repo string) bool }, notify func(repo string), repo string) {
	if !cards.liveStale(repo) {
		notify(repo)
	}
}

// decideTaskFiles marks every waiting suggestion for task applied or
// skipped by the person by (two server copies may each have made one).
// helperuse.ErrDecided when none waits.
func (s *Server) decideTaskFiles(ctx context.Context, repo, task, by string, applied bool) error {
	if s.Recovery.Uses.Store == nil {
		return helperuse.ErrDecided
	}
	list, ok := s.waitingTaskFiles(ctx, repo)
	if !ok {
		return errors.New("the waiting suggestions can't be read")
	}
	if len(list[task]) == 0 {
		return helperuse.ErrDecided
	}
	decide := s.Recovery.Uses.Skip
	if applied {
		decide = s.Recovery.Uses.Apply
	}
	for _, x := range list[task] {
		if _, err := decide(ctx, repo, x.ID, by, s.Now()); err != nil && !errors.Is(err, helperuse.ErrDecided) {
			return err
		}
	}
	return nil
}
