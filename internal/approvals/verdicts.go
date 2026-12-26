package approvals

import "strings"

// CommentVerdict is one review verdict written as a comment on a commit
// ("Review on <head>: Approve" or "…: Request changes"): who wrote it, and
// whether it asks for changes. Asks is true only for an unedited request:
// an approval, or an edited verdict of either kind (its text may have been
// changed by someone else), asks for nothing.
type CommentVerdict struct {
	Login string
	Asks  bool
}

// StandingRequests is the one rule for requests for changes written as
// comments (#37), which the dispatcher and the merge decision both read:
// each account's newest verdict comment counts, so a request stands until
// the same account's newer verdict withdraws it, and someone else's
// approval never lifts it, as for reviews. Logins compare without case.
// Every agent an account runs writes as that account, so they count as
// one: a reviewer agent's second look lifts its own first one.
//
// vs are the verdict comments on one commit in the order the code host
// lists them (oldest first; of two written in the same second, the later
// listed is the newer). It answers the places in vs of the requests that
// stand, newest first. Who may write is the caller's to look up: a request
// from an account that can't write holds nothing, and looking up only
// these never spends a lookup on an approval.
//
// It only ever holds more than "the newest verdict, whoever wrote it,
// wins": when that newest verdict asks, its author's newest verdict is
// that request, so it stands here too.
func StandingRequests(vs []CommentVerdict) []int {
	seen := map[string]bool{}
	var out []int
	for i := len(vs) - 1; i >= 0; i-- {
		l := strings.ToLower(strings.TrimSpace(vs[i].Login))
		if l == "" || seen[l] {
			continue // no author, or an older verdict of theirs: their newest stands
		}
		seen[l] = true
		if vs[i].Asks {
			out = append(out, i)
		}
	}
	return out
}
