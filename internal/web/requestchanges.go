package web

import (
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/wording"
)

// "Couldn't try it" (docs/design/kinds/tryit.md, "When it can't try";
// #1524): a Try the app run that couldn't start the app says so with
// request_changes and couldnt_try, its reason as findings. It is saved as a
// change request marked CouldntTry, and it is neither an approval nor a
// request for changes: it starts no builder and lifts nothing. Advice
// only, the pull request goes on and the check says so; needed, the kind's
// approval is still missing, so the pull request waits for it or a
// person's, and Needs you says why (needsperson_tryit.go).

// couldntTryProp is request_changes' couldnt_try.
var couldntTryProp = map[string]any{"type": "boolean",
	"description": "Only for the Try the app reviewer: true when you couldn't start the app, with why in findings. It asks for no change."}

// couldntTryNotTryIt is request_changes' refusal of couldnt_try from a run
// of another kind.
func couldntTryNotTryIt(kind string) string {
	return fmt.Sprintf("Only the %s reviewer sends couldnt_try. This run reviews for %s: send your findings without it, or send nothing when nothing has to change.",
		reviewkinds.TryItName, strings.TrimSpace(kind))
}

// couldntTryAnswer is request_changes' answer for r, a saved "couldn't try
// it".
func couldntTryAnswer(r approvals.ChangeRequest) map[string]any {
	msg := fmt.Sprintf("Saved: the %s reviewer couldn't try %s. That is no approval and no request for changes; the merge check says so. This kind is advice only here, so nothing waits for it. Stop now.", r.Kind, short(r.SHA))
	if !r.Advice {
		msg = fmt.Sprintf("Saved: the %s reviewer couldn't try %s. That is no approval and no request for changes: #%d waits for this kind's approval or a person's, and Today's Needs you says why. Stop now.", r.Kind, short(r.SHA), r.PR)
	}
	return map[string]any{"status": "couldnt_try", "repo": r.Repo, "pr": r.PR, "head": r.SHA, "kind": r.Kind, "advice": r.Advice, "couldnt_try": true, "message": msg}
}

// couldntTryShown are the "couldn't try it"s the check shows for a head
// sha, from asks (the pull request's saved requests): each advice only
// kind's newest on sha, and each needed kind's newest on sha while its line
// in lines still waits. A kind approved, by a run or a person, shows none.
func couldntTryShown(asks []approvals.ChangeRequest, advice []string, lines []approvals.KindLine, sha string) []approvals.ChangeRequest {
	var out []approvals.ChangeRequest
	onHead := func(kind string) {
		if r, ok := approvals.NewestCouldntTry(asks, kind); ok && strings.EqualFold(r.SHA, sha) {
			out = append(out, r)
		}
	}
	for _, k := range advice {
		onHead(k)
	}
	for _, l := range lines {
		if l.State == approvals.KindWaiting {
			onHead(l.Kind)
		}
	}
	return out
}

// couldntTryLine is the check's line for a kind that couldn't try the
// head: "Try the app: couldn't start it".
func couldntTryLine(kind string) string { return strings.TrimSpace(kind) + ": couldn't start it" }

// couldntTryOf is the "couldn't try it" in asks for kind, when there is
// one.
func couldntTryOf(asks []approvals.ChangeRequest, kind string) (approvals.ChangeRequest, bool) {
	for _, r := range asks {
		if r.CouldntTry && approvals.SameKind(r.Kind, kind) {
			return r, true
		}
	}
	return approvals.ChangeRequest{}, false
}

// couldntTryFact is the check's line for a needed kind's line l: "Try the
// app: couldn't start it" when its reviewer couldn't try the head (asks
// holds one for it), else l's own.
func couldntTryFact(l approvals.KindLine, asks []approvals.ChangeRequest) message.Fact {
	if _, ok := couldntTryOf(asks, l.Kind); ok && l.State == approvals.KindWaiting {
		return message.Fact{Mark: '!', Text: couldntTryLine(l.Kind)}
	}
	return message.Fact{Mark: l.Mark(), Text: l.Text()}
}

// couldntTryCheck adds r, a "couldn't try it" the check shows, to c: an
// advice only kind's as a line of its own, which holds nothing, and its
// reason under "For engineers", quoted as the outside text it is.
func couldntTryCheck(c *checkmsg.Check, r approvals.ChangeRequest) {
	if r.Advice {
		c.Message.Facts = append(c.Message.Facts, message.Fact{Mark: '!', Text: couldntTryLine(r.Kind) + " (advice only: nothing waits for it)"})
	}
	c.Message.Detail = append(c.Message.Detail, "Why the "+strings.TrimSpace(r.Kind)+" reviewer couldn't try "+short(r.SHA)+": "+message.Quote(r.Findings, 600))
}

// couldntTryHeld fills c's words when every needed kind that holds the
// head is one whose reviewer couldn't try it (waiting, all names in
// asks): it says so, and that a person may approve instead. It reports
// whether it did.
func couldntTryHeld(c *checkmsg.Check, waiting []string, asks []approvals.ChangeRequest) bool {
	if len(waiting) == 0 {
		return false
	}
	for _, k := range waiting {
		if _, ok := couldntTryOf(asks, k); !ok {
			return false
		}
	}
	n := len(waiting)
	c.Message.What = "the " + wording.AndList(waiting) + " " + wording.Plural(n, "reviewer", "reviewers") + " couldn't start the app"
	c.Message.Why = "This repository needs " + wording.Plural(n, "that kind of reviewer", "those kinds of reviewers") + " to approve it, on top of the rules, and " +
		wording.Plural(n, "it", "they") + " couldn't try this commit."
	c.Message.Next = "A person with write access may approve it instead, or connect an agent that can start the app. Today's Needs you has both."
	return true
}
