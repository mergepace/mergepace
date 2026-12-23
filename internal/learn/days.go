package learn

import "math"

// DecideDays judges a numbers trial from its pairs of days. pairs is the whole
// trial, in order; with fewer than 7 pairs the answer is Waiting (unless the
// guards already stop it). It is judged once, at the end. lowerIsBetter says
// which way the goal goes (a shorter wait is better).
//
// The test: for each pair, the new day's value minus the old day's. If the
// change did nothing, which day of a pair got the new value was luck, so
// swapping the two days of any pair is equally likely. All 2^n swaps are tried
// and the chance of a difference at least this big, either way, is the share
// of swaps that give one. Kept needs that chance under 5%, the goal better by
// 20% or more, at least 6 pairs with work on both days, and the guards.
func DecideDays(pairs []Day, lowerIsBetter bool, g Guards) (Verdict, Why) {
	var w Why
	if v, w2, done := g.check(w); done {
		return v, w2
	}
	if len(pairs) < TrialPairs {
		w.Code = "waiting_days"
		w.Pairs = usable(pairs)
		return Waiting, w
	}
	pairs = pairs[:TrialPairs]
	var diffs []float64
	var sumN, sumO float64
	for _, p := range pairs {
		if !p.HasNew || !p.HasOld || !(p.New > 0) || !(p.Old > 0) || math.IsInf(p.New, 0) || math.IsInf(p.Old, 0) {
			continue
		}
		diffs = append(diffs, p.New-p.Old)
		sumN += p.New
		sumO += p.Old
	}
	n := len(diffs)
	_, w, _ = g.check(Why{})
	w.Pairs = n
	if n < MinPairs {
		w.Code = "not_enough_days"
		return Dropped, w
	}
	w.NewValue, w.OldValue = sumN/float64(n), sumO/float64(n)
	w.ChangePct = 100 * improvement(w.NewValue, w.OldValue, lowerIsBetter)
	w.P = swapP(diffs)
	return effect(w)
}

func usable(pairs []Day) int {
	n := 0
	for _, p := range pairs {
		if p.HasNew && p.HasOld && p.New > 0 && p.Old > 0 {
			n++
		}
	}
	return n
}

// swapP is the exact two-sided chance, over all swaps of the pairs, of a total
// difference as far from zero as the one seen.
func swapP(diffs []float64) float64 {
	n := len(diffs)
	var seen float64
	for _, d := range diffs {
		seen += d
	}
	seen = math.Abs(seen)
	scale := 0.0
	for _, d := range diffs {
		scale += math.Abs(d)
	}
	eps := 1e-9 * scale
	far := 0
	total := 1 << n
	for mask := 0; mask < total; mask++ {
		var s float64
		for i, d := range diffs {
			if mask>>i&1 == 1 {
				s -= d
			} else {
				s += d
			}
		}
		if math.Abs(s) >= seen-eps {
			far++
		}
	}
	return float64(far) / float64(total)
}
