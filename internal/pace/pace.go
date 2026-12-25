// Package pace decides how many agents should work at once, from how fast
// their pull requests are landing. It works like network congestion control:
// add one agent at a time while work lands on time, and cut back quickly when
// the queue backs up or the default branch breaks.
package pace

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// Signals is what the controller looks at, measured over a recent window.
type Signals struct {
	// MergeHours is the median time from opening a pull request to merging it.
	MergeHours float64
	// OpenPulls is how many agent pull requests are open now.
	OpenPulls int
	// Unreviewed is how many of OpenPulls wait for a reviewer that hasn't
	// started yet (#681). They wait for a review, not to be merged, so they
	// don't count as a backlog that holds builders back.
	Unreviewed int
	// CIQueue is how many CI jobs are waiting for a runner.
	CIQueue int
	// Runners is how many CI runners can take jobs; 0 means unknown, and the
	// queue is then ignored.
	Runners int
	// MainRed is true while the default branch's CI is failing.
	MainRed bool
	// Merge is the merge ceiling (merge.go), when it is known: the target
	// is then at most Merge.Agents(). Nil keeps today's pace.
	Merge *MergeCeiling
	// Merges is how many agent pull requests merged in the last
	// MergeWindow (0 when unknown): with Merge it gives the open pull
	// request limit (OpenLimitOf).
	Merges int
	// OldestOpenHours is how long the oldest open agent pull request has
	// been open, in hours (0 when none is open or it isn't known).
	// MergeHours counts only pull requests that merged, so a stalled one
	// never shows there; the reason says it instead (#6458).
	OldestOpenHours float64
}

// Limits bound the controller.
type Limits struct {
	TargetMergeHours float64
	Min, Max         int
}

// Decision is the new agent count and the reason, in plain words: a
// sentence about the team, without its capital letter and full stop, so
// it can follow other words ("…right now: pull requests are merging on
// time, so one more agent can work.").
type Decision struct {
	Agents int
	Reason string
	// MergesPerHour is the merges an hour the ceiling allows, when it is
	// what lowered Agents (Reason says so); 0 otherwise.
	MergesPerHour int
}

// Next returns how many agents should work in the next window, given how many
// work now. It never goes below Min or above Max.
func Next(current int, s Signals, l Limits) Decision {
	d := next(current, s, l)
	if s.Merge != nil && !s.MainRed {
		d, _ = capped(d, *s.Merge, l)
	}
	return d
}

func next(current int, s Signals, l Limits) Decision {
	clamp := func(n int) int {
		if n < l.Min {
			return l.Min
		}
		if n > l.Max {
			return l.Max
		}
		return n
	}
	// Pull requests waiting for a reviewer to start aren't waiting to be
	// merged: a builder can't make them merge sooner, a reviewer can.
	backlog := s.OpenPulls - s.Unreviewed
	switch {
	case s.MainRed:
		// Don't add work on top of a broken default branch; keep the agents
		// fixing it busy and let the rest finish what they have.
		return Decision{Agents: clamp(current), Reason: "the main branch is broken, so the number of agents stays the same until it's fixed"}
	case s.MergeHours > 2*l.TargetMergeHours:
		return Decision{Agents: clamp(int(math.Floor(float64(current) / 2))), Reason: "pull requests take more than twice the target time to merge, so half as many agents can work"}
	case s.Runners > 0 && s.CIQueue > 4*s.Runners:
		return Decision{Agents: clamp(current - 1), Reason: "the CI queue is long for the runners it has, so one fewer agent can work"}
	case s.MergeHours > l.TargetMergeHours:
		return Decision{Agents: clamp(current), Reason: "pull requests are merging a bit slower than the target, so the number of agents stays the same"}
	case s.OpenPulls > 3*current && current > 0 && backlog <= 3*current:
		// Plenty wait, and most of them wait for a reviewer: the
		// dispatcher starts reviewers (up to "Reviewers at once"), so
		// builders needn't wait for them.
		return Decision{Agents: clamp(current + 1), Reason: "pull requests are waiting for reviewers, which Mergepace starts, so one more agent can work"}
	case backlog > 3*current && current > 0:
		return Decision{Agents: clamp(current), Reason: "plenty of pull requests are already waiting to be merged, so the number of agents stays the same"}
	case l.TargetMergeHours > 0 && s.OldestOpenHours > StalledFactor*l.TargetMergeHours:
		// Those that merge do so on time, but one has sat open far
		// longer: never say "on time" over a stall (#6458). The number
		// still goes up: agents are what moves a stalled pull request.
		return Decision{Agents: clamp(current + 1), Reason: fmt.Sprintf("the pull requests that merge do so on time, but the oldest open one has waited %s, so one more agent can work", hoursText(s.OldestOpenHours))}
	default:
		return Decision{Agents: clamp(current + 1), Reason: "pull requests are merging on time, so one more agent can work"}
	}
}

// StalledFactor times the target merge time is how long the oldest open
// agent pull request may wait before the pace reason names it (#6458).
const StalledFactor = 3

// hoursText is h in whole hours, "1 hour" or "7 hours" (at least 1).
func hoursText(h float64) string {
	n := max(int(math.Round(h)), 1)
	if n == 1 {
		return "1 hour"
	}
	return fmt.Sprintf("%d hours", n)
}

// oneMore ends each Reason that lets one more agent work.
const oneMore = "so one more agent can work"

// AtMost reports whether d only says "one more agent can work" while the
// agents already working (current) are the most the repository allows
// (l.Max): the target can't go up, so the reason would contradict itself.
func AtMost(d Decision, current int, l Limits) bool {
	return strings.HasSuffix(d.Reason, oneMore) && current >= l.Max && d.Agents <= current
}

// NoReviewerReason is the reason said instead of one that lets one more
// agent work, while pull requests wait for a review and no reviewer can be
// started (#3145): more agents wouldn't get them merged.
const NoReviewerReason = "pull requests are waiting for a review and no reviewer can be started, so more agents won't get them merged"

// WithoutReviewer is reason while pull requests wait for a review and no
// reviewer can be started: a reason that lets one more agent work becomes
// NoReviewerReason; any other stays, since it doesn't promise more.
func WithoutReviewer(reason string) string {
	if strings.HasSuffix(reason, oneMore) {
		return NoReviewerReason
	}
	return reason
}

// Runner wait: how long CI jobs wait for a runner (launch design, "From 1
// agent to 1,000 or more", step 3 of the pace). While the median is over
// RunnerWaitMax no new builder starts: more work only lengthens the line.
const (
	// RunnerWaitWindow is how far back job waits are counted.
	RunnerWaitWindow = 30 * time.Minute
	// RunnerQueuedWindow is how far back a job that still waits is counted:
	// longer, since the longest waits are the ones that say the most, but
	// not for ever (a job no runner will ever take).
	RunnerQueuedWindow = 2 * time.Hour
	// RunnerWaitMax is the median wait above which no new builder starts.
	RunnerWaitMax = 10 * time.Minute
	// RunnerKindMin is how many jobs one kind of runner needs before its
	// own wait counts: fewer say too little.
	RunnerKindMin = 5
)
