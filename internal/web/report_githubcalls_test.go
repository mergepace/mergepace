package web

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// #3943: Report › GitHub calls shows the calls pages made with signed-in
// people's own GitHub sign-in apart from the installation's: in a line of
// their own, never in the hour's total against the installation's limit,
// and also when the installation made none yet.
func TestReportCallsPeopleApart(t *testing.T) {
	t.Parallel()

	now := useReset.Add(-20 * time.Minute)
	use := github.HourUse{Calls: map[string]int{"merge check": 10}, Limit: 5000, Remaining: 4990, Reset: useReset,
		People: 40, PeopleFromCache: 25, AllCopies: true}
	lines := reportCallsText(use, true, nil, nil, now)
	const people = "Pages also made 40 calls with signed-in people's own GitHub sign-in (this copy of Mergepace), 25 of them answered from the cache. Those count against each person's own limit, not this installation's."
	if !slices.Contains(lines, people) {
		t.Fatalf("no line for the people's calls:\n%s", strings.Join(lines, "\n"))
	}
	if lines[0] != "This hour, for all your repositories on this GitHub account: 10 calls, against a limit of 5,000 an hour; 4,990 left until 13:00 UTC." {
		t.Fatalf("the people's calls count in the installation's: %q", lines[0])
	}
	// The installation made none yet: the line still shows.
	lines = reportCallsText(github.HourUse{People: 1, Remaining: -1}, true, nil, github.ErrNoCallStore, now)
	if len(lines) != 2 || lines[1] != "Pages also made 1 call with signed-in people's own GitHub sign-in (this copy of Mergepace). Those count against each person's own limit, not this installation's." {
		t.Fatalf("no installation calls: %q", lines)
	}
	// None: no line.
	for _, l := range reportCallsText(github.HourUse{Calls: map[string]int{"page": 1}, Remaining: -1}, true, nil, nil, now) {
		if strings.Contains(l, "people") {
			t.Fatalf("a people line with none: %q", l)
		}
	}
}
