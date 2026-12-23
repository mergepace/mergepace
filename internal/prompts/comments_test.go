package prompts

import (
	"strings"
	"testing"
)

// The comments agents post follow docs/design/messages/README.md ("Comments
// by agents"): result first, a word limit, details under "For engineers", and
// no comment for starting, merging the base in, a refused claim or what a
// check shows.
func TestRolesAskForOneCommentFormat(t *testing.T) {
	t.Parallel()
	if b := Builder("acme/app", ""); !strings.Contains(b, "at most 80 words") || !strings.Contains(b, "No names") {
		t.Errorf("builder text doesn't give the word limit and the no-names rule")
	}
	b := Builder("acme/app", "")
	for _, want := range []string{
		`"For engineers"`,
		"Don't comment that you started, merged the default branch in, had a claim refused, or what a check shows",
		"Fixed: <what>, in `<short SHA>`.",
		"Nothing to change: <why>.",
		"Can't go on: <why>.",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("builder text doesn't say %q", want)
		}
	}
	if !strings.Contains(b, "Then give the claim back (release_claim), and go back to step 2.") {
		t.Errorf("builder text doesn't say to give the claim back after the hand-off")
	}
	r := Reviewer("acme/app")
	for _, want := range []string{
		`with no comment unless there are follow-ups ("Approved ` + "`<short SHA>`" + `." and the list)`,
		`"Review on <the full SHA of that head>: Request changes"`,
		`"Review on <the full SHA of that head>: Approve"`,
	} {
		if !strings.Contains(r, want) {
			t.Errorf("reviewer text doesn't say %q", want)
		}
	}
	if p := Planner("acme/app", "", "", ""); !strings.Contains(p, `comment "Changed: <what> (<why>)."`) {
		t.Errorf("planner text doesn't say how to report a changed task")
	}
}
