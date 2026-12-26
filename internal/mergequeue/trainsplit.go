package mergequeue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
)

// A red train splits (docs/design/launch, "Merge train when the code host
// has no queue", "Red train"): its pull requests are cut in halves and each
// half is tested as its own train, made from the base branch's head at the
// time, down to single pull requests. A green half lands as any green train
// does (Land); a red one splits again. A single pull request that is red is
// tested once more, alone (a check that passes then was flaky, not its
// failure); red again, it is blamed: it leaves the train, and the rest go
// on. The halves wait one after another, so one train runs at a time per
// repository and each half is tested on what the halves before it landed.
//
// Everything here is decided from the saved train alone (Running's Halves,
// Retry and Blamed), so a restart or another server copy carries on the
// split where it was.

// Blamed is a pull request that failed alone, twice: it leaves the train,
// and Check names the check that failed.
type Blamed struct {
	TrainPull
	Check string
}

// FailedWhy is the fix start's reason for a pull request that failed alone
// in a train on check, e.g. "failed in train: test".
func FailedWhy(check string) string {
	if check == "" {
		check = "its tests"
	}
	return "failed in train: " + check
}

// Next is what follows a train's CI run: the halves still to test, first
// first, and whether the first one is a single pull request tested again
// (RetryCheck, the check that failed on its first run; "" for none).
type Next struct {
	Halves     [][]TrainPull
	RetryCheck string
	// RetryBase and RetryHead are the commits the failed first run tested
	// (the base branch's head and the pull request's), with RetryCheck.
	RetryBase, RetryHead string
	// Blamed is the pull request that failed alone twice, if this run
	// blamed one.
	Blamed *Blamed
	// Flaky is the pull request whose check failed alone once and passed
	// on the retry, if this run showed one.
	Flaky *Blamed
}

// Halve cuts pulls in two, in train order; the first half holds the extra
// one when they are odd. It returns new slices.
func Halve(pulls []TrainPull) (first, second []TrainPull) {
	mid := (len(pulls) + 1) / 2
	return slices.Clone(pulls[:mid]), slices.Clone(pulls[mid:])
}

// Red is what follows r's red run, failing on check: two or more pull
// requests split, tested before the halves already waiting; a single one is
// tested once more, alone; a single one red on its retry is blamed, and the
// halves waiting go on. suspect is the likely culprit (Suspect; 0 for
// none): when it is one of two or more pull requests, the others are
// tested together first and it alone after them, else they split in
// halves. The guess blames nobody: the suspect too is blamed only when it
// fails alone, twice.
func (r Running) Red(check string, suspect int) Next {
	rest := cloneHalves(r.Halves)
	switch {
	case len(r.Pulls) >= 2:
		first, second := Halve(r.Pulls)
		if i := slices.IndexFunc(r.Pulls, func(p TrainPull) bool { return p.Number == suspect }); suspect > 0 && i >= 0 {
			first = slices.Delete(slices.Clone(r.Pulls), i, i+1)
			second = []TrainPull{r.Pulls[i]}
		}
		return Next{Halves: append([][]TrainPull{first, second}, rest...)}
	case len(r.Pulls) == 1 && r.RetryCheck == "":
		if check == "" {
			check = "its tests"
		}
		return Next{Halves: append([][]TrainPull{slices.Clone(r.Pulls)}, rest...), RetryCheck: check,
			RetryBase: r.Base, RetryHead: r.Pulls[0].Head}
	case len(r.Pulls) == 1:
		return Next{Halves: rest, Blamed: &Blamed{TrainPull: r.Pulls[0], Check: check}}
	}
	return Next{Halves: rest}
}

// Green is what follows r's green run once it landed: the halves waiting go
// on, and a retry that passed shows a flaky check, but only when it tested
// the same commits as the failed first run: the same pull request head on
// the same base branch head (sameAsFirst). A pass on other commits says
// nothing about the first failure (#6271).
func (r Running) Green() Next {
	n := Next{Halves: cloneHalves(r.Halves)}
	if r.RetryCheck != "" && len(r.Pulls) == 1 && r.sameAsFirst() {
		n.Flaky = &Blamed{TrainPull: r.Pulls[0], Check: r.RetryCheck}
	}
	return n
}

// sameAsFirst says whether retry r tested exactly the commits its failed
// first run did: its base and its one pull request's head, both full SHAs
// and both as saved with the retry. A retry with none saved (one saved
// before they were) is not the same (fail closed).
func (r Running) sameAsFirst() bool {
	return len(r.Pulls) == 1 && FullSHA(r.RetryBase) && FullSHA(r.RetryHead) &&
		r.Base == r.RetryBase && r.Pulls[0].Head == r.RetryHead
}

// Waiting says whether pull request n waits in one of r's halves still to
// test (not in the part testing now).
func (r Running) Waiting(n int) (TrainPull, bool) {
	for _, h := range r.Halves {
		if i := slices.IndexFunc(h, func(p TrainPull) bool { return p.Number == n }); i >= 0 {
			return h[i], true
		}
	}
	return TrainPull{}, false
}

// AllPulls are every pull request r holds: the part testing now, then the
// halves still to test, in order.
func (r Running) AllPulls() []TrainPull {
	out := slices.Clone(r.Pulls)
	for _, h := range r.Halves {
		out = append(out, h...)
	}
	return out
}

// Without is halves with pull request n taken out; a half left empty goes.
func Without(halves [][]TrainPull, n int) [][]TrainPull {
	var out [][]TrainPull
	for _, h := range halves {
		h = slices.DeleteFunc(slices.Clone(h), func(p TrainPull) bool { return p.Number == n })
		if len(h) > 0 {
			out = append(out, h)
		}
	}
	return out
}

func cloneHalves(hs [][]TrainPull) [][]TrainPull {
	var out [][]TrainPull
	for _, h := range hs {
		if len(h) > 0 {
			out = append(out, slices.Clone(h))
		}
	}
	return out
}

// BuildHalf makes train n's branch in repository repoID from base (the
// base branch's head, a full SHA) and merges into it, in their order, the
// exact heads of pulls: a half of a red train, or a single pull request
// tested alone. One that conflicts (the base branch moved since it was
// tested) is left out and given to Fix. CI starts once, after the last
// merge, as for Build. When none merged, the branch is
// deleted and Built.Branch is "". Any other host error deletes the branch
// and is returned. The caller holds the repository's train lock.
func (t Train) BuildHalf(ctx context.Context, repoID string, n int, base string, pulls []TrainPull) (Built, error) {
	if t.Host == nil || !t.Host.Caps().Has(codehost.CapTrain) {
		return Built{}, codehost.ErrUnsupported
	}
	if len(pulls) == 0 || len(pulls) > config.MaxTrainSize {
		return Built{}, ErrBadSize
	}
	if !FullSHA(base) || n <= 0 {
		return Built{}, errors.New("a merge train starts from the base branch's exact head: read it again")
	}
	b := Built{Number: n, Branch: TrainBranch(n), Base: base, Head: base}
	if err := t.Host.CreateBranch(ctx, repoID, b.Branch, base); err != nil {
		return Built{}, fmt.Errorf("making %s: %w", b.Branch, err)
	}
	for _, p := range pulls {
		r := Ready{Number: p.Number, Head: p.Head}
		if p.Number <= 0 || !FullSHA(p.Head) {
			continue // never a head that isn't exact
		}
		if err := t.mergeStep(ctx, repoID, &b, r); err != nil {
			return Built{}, err
		}
	}
	if len(b.Pulls) == 0 {
		t.drop(ctx, repoID, b.Branch)
		b.Branch, b.Head = "", base
		return b, nil
	}
	if err := t.startCI(ctx, repoID, &b); err != nil {
		return Built{}, err
	}
	return b, nil
}

// Half is the next half of a split to test, as Running: the first of
// halves, built (b), with the halves after it waiting, retryCheck when it
// is a single pull request tested again (with from's RetryBase and
// RetryHead, the commits its first run tested), and the split's blamed pull
// requests and first train carried on.
func (b Built) Half(baseBranch string, at time.Time, rest [][]TrainPull, retryCheck string, from Running) Running {
	r := b.Running(baseBranch, at)
	r.Halves = cloneHalves(rest)
	if len(r.Pulls) == 1 {
		r.RetryCheck = retryCheck
		if retryCheck != "" {
			r.RetryBase, r.RetryHead = from.RetryBase, from.RetryHead
		}
	}
	r.Blamed = slices.Clone(from.Blamed)
	r.SplitOf = from.SplitOf
	if r.SplitOf == 0 {
		r.SplitOf = from.Number
	}
	return r
}

// Blame gives pull request b, which failed alone twice, to Fix with the
// reason "failed in train: <check>": it leaves the train.
func (t Train) Blame(ctx context.Context, b Blamed) {
	if t.Fix != nil {
		t.Fix(ctx, b.Number, FailedWhy(b.Check))
	}
}
