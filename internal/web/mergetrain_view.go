package web

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// How trains show on Today, in Report and in repo_status (launch design,
// "Merge train when the code host has no queue", "Screens"; #5872). Today
// has one line per running train, and each pull request in one says "In
// train" with the train's link.

// trainView is one running train as Today shows it.
type trainView struct {
	Number int
	// Line is "Tested together: #1431, #1432, #1433 testing (4 min)".
	Line string
	// Href is the train's branch on the code host.
	Href string
	PRs  []int
	// State is its state in a word ("testing"), Started when it began
	// (zero when unknown): the merge line's minutes left (mergeline).
	State   string
	Started time.Time
}

// trainStateWord is a saved train's state in words for a person.
func trainStateWord(state string) string {
	switch state {
	case store.MergeTrainLanding:
		return "merging"
	case store.MergeTrainBuilding:
		return "building"
	}
	return "testing"
}

// trainViewOf is run as Today shows it at now.
func trainViewOf(run mergequeue.Running, state, web, repo string, now time.Time) trainView {
	v := trainView{Number: run.Number, PRs: run.Numbers(), State: trainStateWord(state), Started: run.Started}
	v.Line = fmt.Sprintf("Tested together: %s %s", trainRefs(v.PRs), trainStateWord(state))
	if !run.Started.IsZero() && now.After(run.Started) {
		v.Line += " (" + trainAge(now.Sub(run.Started)) + ")"
	}
	if run.Branch != "" {
		v.Href = web + "/" + repo + "/tree/" + run.Branch
	}
	return v
}

// trainAge is how long a train has run, in whole minutes ("4 min"), or
// "under a minute".
func trainAge(d time.Duration) string {
	if m := int(d.Minutes()); m >= 1 {
		return strconv.Itoa(m) + " min"
	}
	return "under a minute"
}

// trainViews is repo's running trains for Today, the one on the base branch
// first, then each on top of the one before (#1170): none (nil) when trains
// are off or none runs. It reads what this copy knows (trainKnownOf), never
// the code host.
func (s *Server) trainViews(repo string) []trainView {
	var out []trainView
	for _, t := range trainsShown(s, repo) {
		out = append(out, trainViewOf(t.run, t.state, s.webBase(), repo, s.Now()))
	}
	return out
}

// trainRows is a line for each running train, as shared rows (Today's
// Pull requests on their way).
func (d liveData) trainRows() []uiRow {
	var out []uiRow
	for _, t := range d.Trains {
		out = append(out, uiRow{Title: t.Line, Href: t.Href})
	}
	return out
}

// markInTrain says "Tested together" on pull request pr's row when a running
// train holds it, with the train's link where the row has no other action
// and a pill where it has none.
func (d liveData) markInTrain(r *uiRow, pr int) {
	for _, t := range d.Trains {
		if !slices.Contains(t.PRs, pr) {
			continue
		}
		if r.Pill == nil {
			r.Pill = &uiPill{Text: "Tested together"}
		} else {
			r.Line += " · Tested together"
		}
		if r.Action == nil && t.Href != "" {
			r.Action = &uiAction{Label: "See the tests", Href: t.Href}
		}
		return
	}
}

// trainOut is a running train as repo_status lists it.
type trainOut struct {
	Number       int    `json:"number"`
	State        string `json:"state"`
	Branch       string `json:"branch,omitempty"`
	PullRequests []int  `json:"pull_requests"`
	// Minutes is how long it has run.
	Minutes int `json:"minutes"`
	// On is the train it is tested on top of (#1170); 0 for the one on
	// the base branch.
	On int `json:"on,omitempty"`
}

// trainsOut is repo's running trains for repo_status, from what this copy
// knows (no read of the code host); nil when none runs.
func (s *Server) trainsOut(repo string) []trainOut {
	var out []trainOut
	for _, k := range trainsShown(s, repo) {
		t := trainOut{Number: k.run.Number, State: k.state, Branch: k.run.Branch, PullRequests: k.run.Numbers(), On: k.run.On}
		if !k.run.Started.IsZero() {
			t.Minutes = max(0, int(s.Now().Sub(k.run.Started).Minutes()))
		}
		out = append(out, t)
	}
	return out
}

// trainsShown is repo's running trains as this copy knows them: the one on
// the base branch (trainShown), then the ones on top of it that hold pull
// requests.
func trainsShown(s *Server, repo string) []trainStacked {
	run, state, ok := s.trainShown(repo)
	if !ok {
		return nil
	}
	out := []trainStacked{{run: run, state: state}}
	for _, a := range trainKnownAbove(s, repo) {
		if len(a.run.Pulls) > 0 {
			out = append(out, a)
		}
	}
	return out
}

// trainShown is repo's running train and its saved state, as this copy
// knows them (trainKnownOf); ok is false when none runs.
func (s *Server) trainShown(repo string) (run mergequeue.Running, state string, ok bool) {
	run, ok = s.trainKnownOf(repo)
	if !ok || len(run.Pulls) == 0 {
		return mergequeue.Running{}, "", false
	}
	state = store.MergeTrainTesting
	st := s.train()
	st.mu.Lock()
	if k, found := st.known.Get(strings.ToLower(repo)); found {
		state = k.state
	}
	st.mu.Unlock()
	return run, state, true
}
