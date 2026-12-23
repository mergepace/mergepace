package learn

import "math"

// DecideShares judges an instruction trial by two shares: hits out of tasks on
// each side. Fewer hits is better. Under 230 tasks on a side the answer is
// Waiting (the caller drops the trial when its 60 days pass first). The test
// is a two-sided test of two shares; Kept needs under a 5% chance by luck, the
// share of hits down by 20% or more, and the guards.
func DecideShares(s Shares, g Guards) (Verdict, Why) {
	if v, w, done := g.check(Why{}); done {
		return v, w
	}
	_, w, _ := g.check(Why{})
	w.NewTasks, w.OldTasks = s.NewTasks, s.OldTasks
	if s.NewHits < 0 || s.OldHits < 0 || s.NewTasks < 0 || s.OldTasks < 0 || s.NewHits > s.NewTasks || s.OldHits > s.OldTasks {
		w.Code = "bad_numbers"
		return Dropped, w
	}
	if s.NewTasks < MinTasks || s.OldTasks < MinTasks {
		w.Code = "waiting_tasks"
		return Waiting, w
	}
	nn, on := float64(s.NewTasks), float64(s.OldTasks)
	w.NewValue, w.OldValue = float64(s.NewHits)/nn, float64(s.OldHits)/on
	if s.NewHits == 0 || s.OldHits == 0 { // zero can't be told from missing: never kept
		w.Code = "bad_numbers"
		return Dropped, w
	}
	if !(w.OldValue > 0) {
		w.Code = "not_better_enough"
		w.P = 1
		return Dropped, w
	}
	w.ChangePct = 100 * improvement(w.NewValue, w.OldValue, true)
	w.P = twoShareP(s.NewHits, s.NewTasks, s.OldHits, s.OldTasks)
	return effect(w)
}

// twoShareP is the two-sided p-value of the pooled z test of two shares.
func twoShareP(h1, n1, h2, n2 int) float64 {
	p := float64(h1+h2) / float64(n1+n2)
	se := math.Sqrt(p * (1 - p) * (1/float64(n1) + 1/float64(n2)))
	if !(se > 0) {
		return 1
	}
	z := (float64(h1)/float64(n1) - float64(h2)/float64(n2)) / se
	return math.Erfc(math.Abs(z) / math.Sqrt2)
}

// effect applies "big enough" and "not luck" to a filled-in Why and finishes
// the answer. The guards have already passed.
func effect(w Why) (Verdict, Why) {
	switch {
	case math.IsNaN(w.ChangePct) || math.IsNaN(w.P):
		w.Code = "bad_numbers"
	case w.ChangePct < 100*MinImprove-1e-9: // a hair of room for float rounding
		w.Code = "not_better_enough"
	case !(w.P < MaxLuck):
		w.Code = "luck"
	default:
		w.Code = "kept"
		return Kept, w
	}
	return Dropped, w
}
