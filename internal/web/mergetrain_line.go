package web

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/mergeline"
)

// trainLine is repo_status's train line (#6452): the merge train running
// now, with its pull requests, or why none runs, in words, so a person or an
// agent sees why approved pull requests are updated one by one instead.
// It reads only what is saved (the running train, the ready marks, the
// settings and the Setup facts), never the code host.
func (s *Server) trainLine(ctx context.Context, repo string) string {
	if line := trainsRunningLine(trainsShown(s, repo), s.Now()); line != "" {
		return line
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
		return "None: Mergepace couldn't read which pull requests are ready to be tested together; it tries again with the next check."
	}
	nums := make([]int, 0, len(ready))
	for _, r := range ready {
		nums = append(nums, r.Number)
	}
	switch len(nums) {
	case 0:
		return "None: no approved pull request is waiting for its base branch to be brought up to date."
	case 1:
		return fmt.Sprintf("None: only one pull request is ready (#%d), and testing together needs two. It is brought up to date on its own unless another is ready first.", nums[0])
	}
	line := fmt.Sprintf("None yet: %s are ready, and the next check tests them together.", trainRefs(nums))
	return line + s.trainFirstWords(ctx, repo, ready)
}

// trainsRunningLine says which trains run at now: the one on the base branch
// first, then the ones on top of it (trainsShown, read once: a train may end
// at any moment); "" for none.
func trainsRunningLine(trains []trainStacked, now time.Time) string {
	var line strings.Builder
	for i, t := range trains {
		say := " On top of it: %s being tested together, %s"
		if i == 0 {
			say = "Running: %s being tested together, %s"
		}
		fmt.Fprintf(&line, say, trainRefs(t.run.Numbers()), trainStateWord(t.state))
		if i == 0 && !t.run.Started.IsZero() && now.After(t.run.Started) {
			line.WriteString(" (" + trainAge(now.Sub(t.run.Started)) + ")")
		}
		line.WriteString(".")
	}
	return line.String()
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
		return "testing pull requests together is off for this repository (merge.train)."
	}
	if possible, _ := s.trainPossible(repo); !possible {
		return "the code host's merge queue is on (merge.queue), so it tests pull requests together instead."
	}
	if s.trainStore() == nil {
		return "this server keeps no database, so it can't save which pull requests are tested together."
	}
	if h := s.trainHost(); h == nil || !h.Caps().Has(codehost.CapTrain) {
		return "Mergepace can't make a branch to test pull requests together on this code host."
	}
	f := s.trainFacts(ctx, repo)
	switch {
	case f.UpToDate == setupcheck.Yes:
		return "the code host asks pull requests to be up to date before they merge, so testing together couldn't save any test runs. Setup says how to change it."
	case f.CI == setupcheck.No:
		return fmt.Sprintf("CI doesn't run on pushes to %s branches yet. Setup says how to turn it on.", mergequeue.TrainPrefix)
	case f.UpToDate != setupcheck.No:
		return "Mergepace hasn't read yet whether the code host asks pull requests to be up to date; it reads it in the background."
	case f.CI != setupcheck.Yes:
		return fmt.Sprintf("Mergepace hasn't read yet whether CI runs on pushes to %s branches; Setup reads it.", mergequeue.TrainPrefix)
	}
	return "Mergepace can't test pull requests together here now."
}

// mergeLineSince is how far back the trains that landed count for the
// minutes a train takes.
const mergeLineSince = 14 * 24 * time.Hour

// mergeLineFor is the merge line on Work (#1171): d's running trains, with
// the minutes left, then the ready pull requests that wait outside a train,
// each with its reason (mergeline.Line). It reads only what is saved: the
// page's snapshot d, the saved ready marks, the saved trains and the
// router's queue, never the code host. Nothing ready and no train: the
// empty view, and the block isn't drawn.
func mergeLineFor(ctx context.Context, s *Server, d liveData, now time.Time) mergeline.View {
	repo := d.Repo
	typical := trainTypical(ctx, s, repo, now)
	trains := make([]mergeline.Train, 0, len(d.Trains))
	for _, t := range d.Trains {
		trains = append(trains, mergeline.Train{Number: t.Number, Refs: trainRefs(t.PRs), State: t.State, Started: t.Started, Typical: typical})
	}
	return mergeline.Line(trains, mergeLineNext(ctx, s, d, now), now, s.mergeWait(repo))
}

// trainTypical is how long repo's trains that landed in the last
// mergeLineSince ran (mergeline.Median), from the saved ended trains; 0 when
// none landed or they can't be read.
func trainTypical(ctx context.Context, s *Server, repo string, now time.Time) time.Duration {
	ended, ok, err := s.trainHistoryFor(ctx, repo, now.Add(-mergeLineSince))
	if !ok || err != nil {
		return 0
	}
	var landed []time.Duration
	for _, t := range ended {
		if t.Why == store.MergeTrainLanded {
			landed = append(landed, t.Ended.Sub(t.Started))
		}
	}
	return mergeline.Median(landed)
}

// mergeLineNext is the places of the ready pull requests of d that no
// train holds and whose waiting time is saved (readyMarks); none when the
// marks can't be read.
func mergeLineNext(ctx context.Context, s *Server, d liveData, now time.Time) []mergequeue.Place {
	var open []int
	for _, p := range d.Over.Pulls {
		inTrain := slices.ContainsFunc(d.Trains, func(t trainView) bool { return slices.Contains(t.PRs, p.Number) })
		if p.Phase == stats.PhaseReady && !p.YouMerge && !inTrain {
			open = append(open, p.Number)
		}
	}
	if len(open) == 0 {
		return nil
	}
	ready, err := s.readyMarks(ctx, d.Repo, now)
	if err != nil {
		return nil
	}
	l := lineFactsOf(ctx, s, d.Repo)
	var out []mergequeue.Place
	for _, r := range ready {
		if slices.Contains(open, r.Number) {
			out = append(out, l.place(r.Number, false, r.Since))
		}
	}
	return out
}

// mergeLineRows is v as shared rows: a row for each train and each waiting
// pull request (linked to its page in repo), and "and 7 more" as the last.
func mergeLineRows(repo string, v mergeline.View) []uiRow {
	var out []uiRow
	for _, t := range v.Trains {
		out = append(out, uiRow{Title: t.Title, Line: t.Line})
	}
	for _, n := range v.Next {
		out = append(out, uiRow{Title: n.Title, Line: n.Line, Href: whyPRPath(repo, n.Number)})
	}
	if v.More != "" {
		out = append(out, uiRow{Title: v.More})
	}
	return out
}
