package mergequeue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration"
)

// Mergepace's own merge train, for a code host whose queue isn't on
// (docs/design/launch, "Merge train when the code host has no queue"): a
// branch made from the base branch's head, with ready pull requests merged
// into it, so CI tests them together in one run. This part builds the
// branch, Land (trainland.go) merges a green one; splitting a red one comes
// later.
//
// The host calls go through the host adapter (codehost.Host: CreateBranch,
// MergeInto, StartCI, SameTree, DeleteBranch). A host without codehost.CapTrain
// can't build one, and the train stays off for it.

// TrainName is the train kind's registered name.
const TrainName = "train"

// TrainPrefix starts every train branch: mergepace/train/<n>.
const TrainPrefix = "mergepace/train/"

// TrainBranch is the branch of train n.
func TrainBranch(n int) string { return TrainPrefix + strconv.Itoa(n) }

// TrainSpec describes the train kind on the integrations base.
func TrainSpec() integration.Spec {
	return integration.Spec{Name: TrainName, Title: "Mergepace merge train", Area: Area, Docs: "docs/merge-queue.md"}
}

// Ready is a pull request a train may hold: the merge rules allow it on its
// exact head, its own CI is green and it is approved as the rules ask. The
// caller decides that; the train only takes what it is given.
type Ready struct {
	Number int
	// Head is the exact commit the decision is about (a full SHA): the
	// train merges that commit, never the branch as it is later.
	Head string
	// Since is when it was first ready (the saved waiting time: a train
	// that ends, a new push or a restart keeps it); zero is unknown, which
	// counts as waiting longest.
	Since time.Time
	// Files are the paths it changes, as saved; they only name which pull
	// request in the train a conflicting one clashes with.
	Files []string
	// Waiting is how many other open pull requests or tasks wait for files
	// this one holds, whole After: chains counted. The caller fills it; 0
	// when unknown.
	Waiting int
	// Security: its claimed task carries the security label. The caller
	// fills it.
	Security bool
}

// Order ranks ready pull requests for a train, first first. It returns a
// new slice and leaves its argument as it was.
type Order func([]Ready) []Ready

// OldestReady is the order with nothing else known: the one ready longest
// first, then the lower number. Mergepace's own trains rank with LineOrder.
func OldestReady(rs []Ready) []Ready {
	out := slices.Clone(rs)
	slices.SortStableFunc(out, func(a, b Ready) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return cmp.Compare(a.Number, b.Number)
	})
	return out
}

// Left is a ready pull request a train left out because it conflicts.
type Left struct {
	Ready
	// With is the pull request in the train it conflicts with; 0 when it
	// can't be told (Why then names the train or the base branch).
	With int
	// Why is the fix start's reason, in plain words, e.g. "conflicts with
	// #12 in the train".
	Why string
}

// Built is a train branch Build made.
type Built struct {
	Number int
	// Branch is the train's branch; "" when no train was made (fewer than
	// two pull requests merged together), and then no branch is left.
	Branch string
	// Base is the base branch's head the train was made from, and Head the
	// train branch's head after the last merge.
	Base, Head string
	// Pulls are the pull requests in the train, in train order, and
	// Steps the train branch's head right after each merged in (Steps[i]
	// for Pulls[i]): what the base branch must hold once Mergepace merged
	// the train up to it (Land).
	Pulls []Ready
	Steps []string
	// Left are the ones left out because they conflict; each was given to
	// Fix.
	Left []Left
}

// Errors Build answers with.
var (
	// ErrTooFew: a train needs at least two ready pull requests.
	ErrTooFew = errors.New("a merge train needs at least two pull requests ready to merge")
	// ErrBadSize: the size is outside merge.train_size's range.
	ErrBadSize = fmt.Errorf("a merge train holds from %d to %d pull requests: check merge.train_size", config.MinTrainSize, config.MaxTrainSize)
)

// Train is the train kind: it builds train branches on a code host.
type Train struct {
	Host codehost.Host
	// Order ranks the ready pull requests; nil is OldestReady.
	Order Order
	// Fix starts a builder for a pull request the train left out, with the
	// reason in plain words. nil starts none.
	Fix func(ctx context.Context, pr int, why string)
}

// Name is the registered name.
func (Train) Name() string { return TrainName }

// Spec describes the kind.
func (Train) Spec() integration.Spec { return TrainSpec() }

// Build makes train n's branch in repository repoID from base (the base
// branch's head, a full SHA) and merges into it, in Order, up to size of
// the ready pull requests' exact heads. One that conflicts with the train is
// left out, given to Fix, and the next one is tried. The branch and its
// merges start no CI; once all were tried, CI starts once, on Built.Head.
// When fewer than two end up merged together, the branch is deleted and
// Built.Branch is "": a train of one tests nothing a single merge wouldn't. Any other host error deletes
// the branch and is returned. The caller holds the repository's train lock:
// one train at a time per repository.
func (t Train) Build(ctx context.Context, repoID string, n int, base string, size int, ready []Ready) (Built, error) {
	if t.Host == nil || !t.Host.Caps().Has(codehost.CapTrain) {
		return Built{}, codehost.ErrUnsupported
	}
	if size < config.MinTrainSize || size > config.MaxTrainSize {
		return Built{}, ErrBadSize
	}
	if !FullSHA(base) || n <= 0 {
		return Built{}, errors.New("a merge train starts from the base branch's exact head: read it again")
	}
	var cands []Ready
	for _, r := range ready {
		if r.Number > 0 && FullSHA(r.Head) {
			cands = append(cands, r) // never a head that isn't exact
		}
	}
	if len(cands) < 2 {
		return Built{}, ErrTooFew
	}
	order := t.Order
	if order == nil {
		order = OldestReady
	}
	b := Built{Number: n, Branch: TrainBranch(n), Base: base, Head: base}
	if err := t.Host.CreateBranch(ctx, repoID, b.Branch, base); err != nil {
		return Built{}, fmt.Errorf("making %s: %w", b.Branch, err)
	}
	for _, r := range order(cands) {
		if len(b.Pulls) == size {
			break
		}
		if err := t.mergeStep(ctx, repoID, &b, r); err != nil {
			return Built{}, err
		}
	}
	if len(b.Pulls) < 2 {
		t.drop(ctx, repoID, b.Branch)
		b.Branch, b.Head = "", base
		return b, nil
	}
	if err := t.startCI(ctx, repoID, &b); err != nil {
		return Built{}, err
	}
	return b, nil
}

// startCI starts the one CI run that tests b, once every pull request was
// tried (#1168): the branch and its merges started none, and only now is
// the commit CI tests known, as the last pull request in line may have
// conflicted. b.Head becomes that commit; Steps stay the merges' own
// commits, which hold the same files. An error deletes the branch.
func (t Train) startCI(ctx context.Context, repoID string, b *Built) error {
	head, err := t.Host.StartCI(ctx, repoID, b.Branch, b.Head)
	if err == nil && head == "" {
		err = errors.New("the code host didn't say which commit CI tests")
	}
	if err != nil {
		t.drop(ctx, repoID, b.Branch)
		return fmt.Errorf("starting CI on %s: %w", b.Branch, err)
	}
	b.Head = head
	return nil
}

// mergeStep merges r's exact head into b's branch, as the next step of
// building b. One that conflicts is left out (Built.Left) and given to Fix.
// Any other host error deletes the branch and is returned.
func (t Train) mergeStep(ctx context.Context, repoID string, b *Built, r Ready) error {
	head, err := t.Host.MergeInto(ctx, repoID, b.Branch, r.Head)
	if errors.Is(err, codehost.ErrConflict) {
		l := t.left(r, b.Pulls)
		b.Left = append(b.Left, l)
		if t.Fix != nil {
			t.Fix(ctx, r.Number, l.Why)
		}
		return nil
	}
	if err != nil {
		t.drop(ctx, repoID, b.Branch)
		return fmt.Errorf("merging %s into %s: %w", t.ref(r.Number), b.Branch, err)
	}
	b.Head = head
	b.Pulls = append(b.Pulls, r)
	b.Steps = append(b.Steps, head)
	return nil
}

// left says which pull request in the train r conflicts with: the first
// one, in train order, that changes a file r changes. Without one (files
// not saved, or a clash git found elsewhere) it names the whole train, or
// the base branch when the train holds nothing yet.
func (t Train) left(r Ready, in []Ready) Left {
	files := map[string]bool{}
	for _, f := range r.Files {
		files[f] = true
	}
	for _, p := range in {
		for _, f := range p.Files {
			if files[f] {
				return Left{Ready: r, With: p.Number, Why: "conflicts with " + t.ref(p.Number) + " in the train"}
			}
		}
	}
	if len(in) == 0 {
		return Left{Ready: r, Why: "conflicts with the base branch"}
	}
	refs := make([]string, len(in))
	for i, p := range in {
		refs[i] = t.ref(p.Number)
	}
	return Left{Ready: r, Why: "conflicts with the train (" + strings.Join(refs, ", ") + ")"}
}

// ref writes a pull request's number the host's way, e.g. "#12".
func (t Train) ref(n int) string { return t.Host.Info().Nouns.ChangeRef(n) }

// drop deletes a train branch that won't be used. It is best effort: a
// branch left behind holds nothing that merges, and the next train takes
// another number.
func (t Train) drop(ctx context.Context, repoID, branch string) {
	_ = t.Host.DeleteBranch(ctx, repoID, branch)
}
