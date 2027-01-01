package workerstate

import (
	"fmt"
	"time"
)

// What a computer is, as far as its worker's last sign of life says.
type Presence string

const (
	// Working: it holds a task or waits for one, and signs of life are recent.
	Working Presence = "working"
	// Quiet: it holds a task and has sent no sign for QuietAfter. GiveBackAt
	// says when the task goes to the next agent.
	Quiet Presence = "quiet"
	// GiveBack: quiet for QuietGrace as well: its task goes to the next agent.
	GiveBack Presence = "give_back"
	// Left: it holds no task and stopped waiting; listed for LeftListed.
	Left Presence = "left"
	// Gone: left longer ago than LeftListed, or with no sign ever: not listed.
	Gone Presence = "gone"
)

const (
	// QuietAfter is how long without a sign of life, with a task, is quiet.
	QuietAfter = 5 * time.Minute
	// QuietGrace is how long a quiet computer keeps its task before it is
	// given back.
	QuietGrace = 10 * time.Minute
	// LeftListed is how long a computer that left stays listed.
	LeftListed = 24 * time.Hour
)

// Seen is what Mergepace knows of one computer.
type Seen struct {
	// LastSign is the worker's last sign of life; zero when it never sent one
	// (an older version): such a worker is never quiet.
	LastSign time.Time
	// HoldsTask is whether the computer holds a task; Waiting whether its
	// worker still waits for one.
	HoldsTask, Waiting bool
	// HeardSince is when this server started to hear workers (its start):
	// time before it doesn't count, so after a restart the limits start again.
	// Zero when unknown.
	HeardSince time.Time
}

// Verdict is Judge's answer. GiveBackAt is set for Quiet only.
type Verdict struct {
	Presence   Presence
	WentQuiet  time.Time
	GiveBackAt time.Time
}

// Judge says what a computer is at now, from times alone.
func Judge(s Seen, now time.Time) Verdict {
	if s.HoldsTask {
		if s.LastSign.IsZero() {
			return Verdict{Presence: Working}
		}
		// Time the server couldn't hear anyone doesn't count.
		last := s.LastSign
		if s.HeardSince.After(last) {
			last = s.HeardSince
		}
		quietAt := last.Add(QuietAfter)
		giveAt := quietAt.Add(QuietGrace)
		switch {
		case !now.Before(giveAt):
			return Verdict{Presence: GiveBack, WentQuiet: quietAt, GiveBackAt: giveAt}
		case !now.Before(quietAt):
			return Verdict{Presence: Quiet, WentQuiet: quietAt, GiveBackAt: giveAt}
		}
		return Verdict{Presence: Working}
	}
	if s.Waiting {
		return Verdict{Presence: Working}
	}
	if s.LastSign.IsZero() || !now.Before(s.LastSign.Add(LeftListed)) {
		return Verdict{Presence: Gone}
	}
	return Verdict{Presence: Left}
}

// QuietLine is what the pages say of a quiet computer; times are shown as
// given (the caller picks the zone).
func QuietLine(computer string, wentQuiet, giveBackAt time.Time) string {
	return fmt.Sprintf("%s went quiet at %s. Its task is given to the next agent at %s.",
		computer, wentQuiet.Format("15:04"), giveBackAt.Format("15:04"))
}

// LeftLine is what the pages say of a computer that left.
func LeftLine(computer string, lastSign time.Time) string {
	return fmt.Sprintf("%s, last here %s.", computer, lastSign.Format("15:04"))
}
