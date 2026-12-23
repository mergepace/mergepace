package learn

import "hash/fnv"

// Side is the side of a trial a day or a start is on.
type Side string

// The two sides: the changed value or text, and no change.
const (
	SideNew Side = "new"
	SideOld Side = "old"
)

// TrialDays and TrialPairs are the length of a numbers trial: 14 UTC days, in
// 7 pairs of two days.
const (
	TrialDays  = 14
	TrialPairs = 7
)

// mix is splitmix64: a small, fixed way to spread a seed, so the same seed
// always gives the same sides.
func mix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// DaySide says which side day (0 to 13) is on. Days come in pairs (0 and 1,
// 2 and 3, ...): in each pair exactly one day is new, and the seed picks which.
// A day outside 0 to 13 is old.
func DaySide(seed uint64, day int) Side {
	if day < 0 || day >= TrialDays {
		return SideOld
	}
	firstIsNew := mix(seed^uint64(day/2+1))&1 == 1
	if (day%2 == 0) == firstIsNew {
		return SideNew
	}
	return SideOld
}

// StartSide says which side a start is on. The same seed and start ID always
// give the same side, and about half of the starts are new.
func StartSide(seed uint64, startID string) Side {
	h := fnv.New64a()
	_, _ = h.Write([]byte(startID))
	if mix(seed^h.Sum64())&1 == 1 {
		return SideNew
	}
	return SideOld
}
