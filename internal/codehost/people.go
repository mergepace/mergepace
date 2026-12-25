package codehost

import "strconv"

// Order puts the writers likeliest to have write access first: listed,
// contributors, unknown, then outsiders. It only orders lookups.
func (s Standing) Order() int {
	switch s {
	case StandingListed:
		return 0
	case StandingContributor:
		return 1
	case StandingOutsider:
		return 3
	}
	return 2
}

// AccountNumber is account ID id as a number, or 0 (not known) for a host
// whose IDs aren't numbers.
func AccountNumber(id string) int64 {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
