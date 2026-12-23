package stats

import "time"

// FlowInputOf turns the saved daily flow facts (FlowDay) into what flow
// rules 21 and 23 read. It is pure: the caller reads the days of the
// period (so days outside it never arrive) and passes them in.
//
// Only the numbers a saved row holds are filled; every other field stays
// zero, so a rule that needs it doesn't show (fail closed). Today no row
// holds a source for rules 20 (catch-ups), 22 (pull requests waiting
// together, whether the train is on), 24 (merges per main run or deploy)
// and 25 (the open limit being full), so those rules stay hidden. Rule 21
// shows as an ask: whether folders-first is on isn't saved either.
func FlowInputOf(days []FlowDay) FlowInput {
	var f FlowInput
	var waitSecs float64
	for _, d := range days {
		f.FolderWaits.Times += d.FolderWaits
		waitSecs += d.FolderWaitSeconds
		f.FolderWaits.Longest = max(f.FolderWaits.Longest, secondsDuration(d.FolderWaitLongest))
		for folder, n := range d.Folders {
			if n <= 0 {
				continue
			}
			if f.Folders == nil {
				f.Folders = map[string]int{}
			}
			f.Folders[folder] += n
		}
		if d.TrainsFormed > 0 {
			f.TrainForming = true
		}
		for code, n := range d.TrainSkipped {
			if n <= 0 {
				continue
			}
			if f.TrainSkipped == nil {
				f.TrainSkipped = map[string]int{}
			}
			f.TrainSkipped[code] += n
		}
		f.Deploys += d.Deploys
		f.TestRuns += d.TestRunsQueued
		f.QueuedTotal += secondsDuration(d.QueuedSeconds)
		f.QueuedLongest = max(f.QueuedLongest, secondsDuration(d.QueuedLongest))
	}
	f.FolderWaits.Total = secondsDuration(waitSecs)
	return f
}

func secondsDuration(s float64) time.Duration {
	if s <= 0 {
		return 0
	}
	return time.Duration(s * float64(time.Second))
}
