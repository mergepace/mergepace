package web

import (
	"context"
	"fmt"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// trainLine is repo_status's train line (#6452): the merge train running
// now, with its pull requests, or why none runs, in words, so a person or an
// agent sees why approved pull requests are updated one by one instead.
// It reads only what is saved (the running train, the ready marks, the
// settings and the Setup facts), never the code host.
func (s *Server) trainLine(ctx context.Context, repo string) string {
	if run, state, ok := s.trainShown(repo); ok {
		line := fmt.Sprintf("Running: merge train #%d with %s, %s", run.Number, trainRefs(run.Numbers()), trainStateWord(state))
		if !run.Started.IsZero() && s.Now().After(run.Started) {
			line += " (" + trainAge(s.Now().Sub(run.Started)) + ")"
		}
		return line + "."
	}
	if why := s.trainOffWhy(ctx, repo); why != "" {
		return "None: " + why
	}
	if why := s.trainPauseShown(ctx, repo); why != "" {
		return "None: " + why
	}
	if g, ok := s.train().gathers.Get(repo); ok && g.On(s.Now()) {
		return "None yet: " + g.Why()
	}
	ready, err := s.readyMarks(ctx, repo, s.Now())
	if err != nil {
		return "None: Mergepace couldn't read which pull requests are ready for a train; it tries again with the next check."
	}
	nums := make([]int, 0, len(ready))
	for _, r := range ready {
		nums = append(nums, r.Number)
	}
	switch len(nums) {
	case 0:
		return "None: no approved pull request is waiting for its base branch to be brought up to date."
	case 1:
		return fmt.Sprintf("None: only one pull request is ready (#%d), and a train needs two. It is brought up to date on its own unless another is ready first.", nums[0])
	}
	line := fmt.Sprintf("None yet: %s are ready, and the next check builds a train with them.", trainRefs(nums))
	return line + s.trainFirstWords(ctx, repo, ready)
}

// trainOffWhy is why no train may run for repo now, in words, or "" when
// one may (trainOn). Settings that can't be read, and facts not read yet,
// say so: a train stays off until they are known.
func (s *Server) trainOffWhy(ctx context.Context, repo string) string {
	if s.trainOn(ctx, repo) {
		return ""
	}
	cfg, ok := s.plannerSettingOf(repo)
	switch {
	case !ok:
		return "Mergepace hasn't read this repository's settings yet."
	case !cfg.TrainOn():
		return "merge trains are off for this repository (merge.train)."
	}
	if possible, _ := s.trainPossible(repo); !possible {
		return "the code host's merge queue is on (merge.queue), so it tests pull requests together instead."
	}
	if s.trainStore() == nil {
		return "this server keeps no database, so it can't save a train."
	}
	if h := s.trainHost(); h == nil || !h.Caps().Has(codehost.CapTrain) {
		return "Mergepace can't make a train's branch on this code host."
	}
	f := s.trainFacts(ctx, repo)
	switch {
	case f.UpToDate == setupcheck.Yes:
		return "the code host asks pull requests to be up to date before they merge, so a train couldn't save any test runs. Setup says how to change it."
	case f.CI == setupcheck.No:
		return fmt.Sprintf("CI doesn't run on pushes to %s branches yet. Setup says how to turn it on.", mergequeue.TrainPrefix)
	case f.UpToDate != setupcheck.No:
		return "Mergepace hasn't read yet whether the code host asks pull requests to be up to date; it reads it in the background."
	case f.CI != setupcheck.Yes:
		return fmt.Sprintf("Mergepace hasn't read yet whether CI runs on pushes to %s branches; Setup reads it.", mergequeue.TrainPrefix)
	}
	return "Mergepace can't run a train here now."
}
