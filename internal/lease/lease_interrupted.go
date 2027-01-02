package lease

import (
	"strings"
	"time"
)

// EndInterrupted is the End reason of a claim whose run stopped with its
// work not handed in (docs/design/resume/README.md, section 4; #1473). It is
// only a memory of whose claim it was: Ended and ReadEnds leave it out, so
// a run that wakes up before its task went on is told, as before, to ask for
// the task again. Once another agent continues the task (WentOn) it becomes
// EndTakenOver, and the run is told to stop.
const EndInterrupted = "interrupted"

// InterruptedFor is how long a stopped run's record is kept, before and
// after its task went on: a run out of credits can wake up days later.
const InterruptedFor = 7 * 24 * time.Hour

// NoteInterrupted remembers that l's run stopped with its work not handed
// in. A claim whose end already has a reason its run is told keeps that one,
// and one whose run stopped (StoppedRun) is remembered as long.
func (s *Store) NoteInterrupted(l Lease) error {
	if l.ID == "" || l.Task == "" {
		return nil
	}
	now := s.now()
	e, told, err := s.Ended(l.ID, now)
	switch {
	case err != nil || told && !StoppedRun(e.Reason):
		return err
	case !told:
		e = endOf(l, EndInterrupted, now)
	}
	e.Expires = now.Add(InterruptedFor)
	return s.change(l.Repo, func([]Lease) (Changes, error) { return Changes{End: []End{e}}, nil })
}

// WentOn says that agent continues task in repo: each other agent's claim on
// it that ended with its run stopped is taken over, so that run is told so
// at its next call, however late it wakes up. It returns how many were.
func (s *Store) WentOn(repo, task, agent string) (int, error) {
	now := s.now()
	ends, err := s.readEnds(repo, now)
	if err != nil {
		return 0, err
	}
	var over []End
	for _, e := range ends {
		if (e.Reason == EndInterrupted || StoppedRun(e.Reason)) && strings.EqualFold(e.Task, task) && !SameAgent(e.Agent, agent) {
			e.Reason, e.At, e.Expires = EndTakenOver, now, now.Add(InterruptedFor)
			over = append(over, e)
		}
	}
	if len(over) == 0 {
		return 0, nil
	}
	return len(over), s.change(repo, func([]Lease) (Changes, error) { return Changes{End: over}, nil })
}

// ReadEveryEnd is ReadEnds with the claims whose run stopped too
// (EndInterrupted): for finding whose claim it was, never for what its run is
// told.
func (s *Store) ReadEveryEnd(repo string, now time.Time) ([]End, error) {
	return s.readEnds(repo, now)
}
