// Package builderkinds says which kinds of work a builder's claim is given,
// with what builders are told for each (docs/design/kinds/builders.md,
// "How a builder gets it"): from the task's files and labels, the files
// added while working, and, for a fix, the pull request's files, the kind
// that asked for changes first. What a claim was given is saved with it
// (Store), so a kind changed later doesn't change work under way. Facts in,
// answer out: no server, no model, no call to another service, and never a
// task's own text.
package builderkinds

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// Given is one kind a claim was given: its name and what builders are told,
// as they were when it was given.
type Given struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// Store keeps what each claim was given, by repository and claim ID.
// ok is false when nothing is kept for the claim; a claim kept with none
// answers ok true and no kinds.
type Store interface {
	SaveClaimKinds(ctx context.Context, repo, lease string, kinds []Given) error
	ClaimKinds(ctx context.Context, repo, lease string) (kinds []Given, ok bool, err error)
}

// For is what a new claim is given: the kinds in force (ks) that the task's
// paths and labels call (reviewkinds.ForTask), at most
// reviewkinds.MaxForTask, in the list's order. asked, when not empty, is
// the kind whose review asked for changes on the pull request a fix is
// for: it goes first when the files call it. None when no kind is on for
// builders or none matches.
func For(ks []reviewkinds.Kind, t reviewkinds.Task, asked string) []Given {
	return given(reviewkinds.ForTask(askedFirst(ks, asked), t))
}

// Add is what a claim holds once files are added to it: saved, then the
// kinds the added paths call that saved lacks, while there is room
// (reviewkinds.MaxForTask in all). added are the new ones only, the ones
// the add_files answer gives.
func Add(saved []Given, ks []reviewkinds.Kind, paths []string) (all, added []Given) {
	all = slices.Clone(saved)
	for _, g := range For(ks, reviewkinds.Task{Paths: paths}, "") {
		if len(all) >= reviewkinds.MaxForTask {
			break
		}
		if !Has(all, g.Name) {
			all, added = append(all, g), append(added, g)
		}
	}
	return all, added
}

// Has reports whether gs holds a kind named name (case ignored).
func Has(gs []Given, name string) bool {
	return slices.ContainsFunc(gs, func(g Given) bool { return sameName(g.Name, name) })
}

// Names are gs' names, in order.
func Names(gs []Given) []string {
	out := make([]string, 0, len(gs))
	for _, g := range gs {
		out = append(out, g.Name)
	}
	return out
}

func askedFirst(ks []reviewkinds.Kind, asked string) []reviewkinds.Kind {
	if strings.TrimSpace(asked) == "" {
		return ks
	}
	i := slices.IndexFunc(ks, func(k reviewkinds.Kind) bool { return sameName(k.Name, asked) })
	if i <= 0 {
		return ks
	}
	out := make([]reviewkinds.Kind, 0, len(ks))
	out = append(out, ks[i])
	out = append(out, ks[:i]...)
	return append(out, ks[i+1:]...)
}

func given(ks []reviewkinds.Kind) []Given {
	var out []Given
	for _, k := range ks {
		out = append(out, Given{Name: strings.TrimSpace(k.Name), Text: strings.TrimSpace(k.Builders.Text)})
	}
	return out
}

func sameName(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// storeWait bounds each read or write of a Store.
const storeWait = 2 * time.Second

// Claims gives claims their kinds and keeps them: InForce reads a
// repository's kinds in force from saved settings, Store (nil: none, then
// the kinds are worked out again on each answer) keeps what each claim was
// given.
type Claims struct {
	InForce func(repo string) ([]reviewkinds.Kind, error)
	Store   Store
	Log     *slog.Logger
}

// Claim is a claim as far as its kinds go: its repository, ID and paths.
type Claim struct {
	Repo, ID string
	Paths    []string
}

// Assigned are the kinds claim c, of a task with labels, is given: what was
// kept for it, else those its paths and labels call now, then kept. None
// when the kinds in force can't be read (then nothing is kept, and the next
// answer tries again): a builder told nothing more is told what it is told
// today, and no rule depends on it. What was kept but can't be read isn't
// written over.
//
// A fix's claim holds the pull request's files, so it gets every kind they
// call. Which kind asked for changes isn't known until a kind's review can
// ask for them (#1234), so for now none goes first.
func (cs Claims) Assigned(ctx context.Context, c Claim, labels []string) []Given {
	kept, ok, unread := cs.kept(ctx, c)
	if ok {
		return kept
	}
	ks, err := cs.InForce(c.Repo)
	if err != nil {
		cs.Log.Warn("couldn't read the kinds of work for a claim", "repo", c.Repo, "err", err)
		return nil
	}
	given := For(ks, reviewkinds.Task{Paths: c.Paths, Labels: labels}, "")
	if !unread {
		cs.keep(ctx, c, given)
	}
	return given
}

// Added are the kinds paths, added to claim c (as it was before), bring
// that it wasn't given yet, kept with it.
func (cs Claims) Added(ctx context.Context, c Claim, paths []string) []Given {
	if len(paths) == 0 {
		return nil
	}
	ks, err := cs.InForce(c.Repo)
	if err != nil {
		cs.Log.Warn("couldn't read the kinds of work for added files", "repo", c.Repo, "err", err)
		return nil
	}
	kept, ok, unread := cs.kept(ctx, c)
	if !ok {
		// Nothing kept: what its paths called is what it was given.
		kept = For(ks, reviewkinds.Task{Paths: c.Paths}, "")
	}
	all, added := Add(kept, ks, paths)
	if len(added) > 0 && !unread {
		cs.keep(ctx, c, all)
	}
	return added
}

// kept is what was kept for c: ok false when nothing is, and unread true
// when it can't be read.
func (cs Claims) kept(ctx context.Context, c Claim) (kept []Given, ok, unread bool) {
	if cs.Store == nil {
		return nil, false, false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeWait)
	defer cancel()
	kept, ok, err := cs.Store.ClaimKinds(ctx, c.Repo, c.ID)
	if err != nil {
		cs.Log.Warn("reading a claim's kinds of work", "repo", c.Repo, "err", err)
		return nil, false, true
	}
	return kept, ok, false
}

// keep keeps given for c; a failed write is logged and the answer goes on.
func (cs Claims) keep(ctx context.Context, c Claim, given []Given) {
	if cs.Store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeWait)
	defer cancel()
	if err := cs.Store.SaveClaimKinds(ctx, c.Repo, c.ID, given); err != nil {
		cs.Log.Warn("keeping a claim's kinds of work", "repo", c.Repo, "err", err)
	}
}
