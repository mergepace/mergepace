package web

import "sort"

// orgNeedsOrder puts security first, then a broken main, and keeps the
// order of the rest.
func orgNeedsOrder(needs []orgNeed) {
	sort.SliceStable(needs, func(i, j int) bool {
		if a, b := needs[i].item.First, needs[j].item.First; a != b {
			return a
		}
		return needs[i].red && !needs[j].red
	})
}
