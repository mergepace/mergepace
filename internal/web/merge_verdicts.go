package web

import (
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/lease"
)

// verdictComments is askingComments (asking), and the newest unedited
// comment approving head (approving: the exact "Review on <head>: Approve"
// line, as hasLine reads it, in a comment that doesn't also ask for changes)
// by an account with write access: it is a review event too, so the stats
// count the pull request as reviewed (#2756). One is enough for that: the
// newest writer's. Approving comments are looked at
// after every asking one, so they never use up lookups the asking ones
// need, and an outsider's (skipVerdict) is skipped without a lookup, as
// commentAsking skips it. Each person is looked up once in all: the answer
// for their asking comments stands for their approving ones.
func verdictComments(comments []codehost.Note, head string, own map[string]bool, writer func(string) (ok, checked bool)) (asking, approving []codehost.Note) {
	asked := map[string]bool{} // lowercased login → may write, as looked up once
	mayWrite := func(login string) bool {
		l := strings.ToLower(login)
		ok, seen := asked[l]
		if !seen {
			w, checked := writer(login)
			ok = w && checked
			asked[l] = ok
		}
		return ok
	}
	for _, late := range []bool{false, true} {
		for i := len(comments) - 1; i >= 0; i-- { // newest first
			c := comments[i]
			if c.Login == "" || skipVerdict(c, own) != late || !c.Unedited || !asksChanges(c.Body, head, false) {
				continue
			}
			if mayWrite(c.Login) {
				asking = append(asking, c)
			}
		}
	}
	approve := "Review on " + head + ": Approve"
	for i := len(comments) - 1; i >= 0; i-- { // newest first
		c := comments[i]
		if c.Login == "" || skipVerdict(c, own) || !c.Unedited ||
			asksChanges(c.Body, head, false) || !hasLine(c.Body, approve) {
			continue
		}
		if mayWrite(c.Login) {
			approving = []codehost.Note{c}
			break
		}
	}
	sort.SliceStable(asking, func(i, j int) bool { return asking[i].At.Before(asking[j].At) })
	return asking, approving
}

// standingAsks is where, in comments (oldest first), the requests for
// changes on head that still stand are, newest first: the rule the
// dispatcher (commentVerdict) and the merge decision (commentAskingFirst)
// share (approvals.StandingRequests, #37). A verdict is "Review on <head>:
// Approve" (hasLine) or a request (asksChanges); each account's newest one
// counts, and an edited one asks for nothing (its text can't be trusted),
// so it only withdraws its own author's request.
func standingAsks(comments []codehost.Note, head string) []int {
	approve := "Review on " + head + ": Approve"
	var vs []approvals.CommentVerdict
	var at []int // vs[j] is comments[at[j]]
	for i, c := range comments {
		asks := asksChanges(c.Body, head, !c.Unedited)
		if c.Login == "" || (!asks && !hasLine(c.Body, approve)) {
			continue
		}
		vs = append(vs, approvals.CommentVerdict{Login: c.Login, Asks: asks && c.Unedited})
		at = append(at, i)
	}
	out := approvals.StandingRequests(vs)
	for j, k := range out {
		out[j] = at[k]
	}
	return out
}

// head12 is a commit's first 12 characters, as events carry it.
func head12(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// changesAskedFor is Server.ChangesAskedFor, 5 s when it isn't set.
func (s *Server) changesAskedFor() time.Duration {
	if s.ChangesAskedFor > 0 {
		return s.ChangesAskedFor
	}
	return 5 * time.Second
}

// changesAsked says, for the stats only (Facts.ChangesAsked), whether a
// counted reviewer asks for changes on head: a trusted reviewer account's
// latest review (trustedAsks: those asking on head), a person's latest review
// (people and latest as for approvals), or a request for changes by comment
// that still stands (commentAsksChanges: until its own author approves). A review asking for changes no longer counts once
// the same login wrote an unedited "Review on <head>: Approve" comment after
// it (approvedLater). comments reads the comments once (the verdict
// comments are always looked at, so every call reads them) and later calls
// reuse that read; its bool is false when they couldn't be read. It runs after every
// approval is counted, so its permission lookups only use what the
// approvals left of the cap, and it never fails: a lookup that errs or is
// past the cap counts as not asking, and the others are still checked.
//
// It is best-effort: its reads and lookups run under a short deadline
// (Server.ChangesAskedFor) and the lookup cap (maxReviewerChecks), and
// whatever they can't tell counts as not asking. So when they time out, Stuck now
// falls back to "could be merged" for a pull request someone did ask
// changes on.
//
// It also returns when the newest verdict asking for changes was given
// (zero when nothing asks), and by whom (by, the login the hold names): the
// newest of the reviews asking and the verdict comment asking. People are looked up newest review first, and no more
// once a verdict already found is at least as new as every review left.
// Outsiders' approving verdict comments are skipped without a lookup, except
// from own (skipVerdict); their comments asking for changes are looked up
// after everyone else's (commentAsking). Outsiders' reviews asking for
// changes on head (late) are still looked up, after the people's reviews:
// the dispatcher holds the head for any asker who can write
// (changeRequest), and a writer can show as an outsider (#524).
func changesAsked(trustedAsks []codehost.Review, people []string, latest map[string]codehost.Review, late []codehost.Review, head string, own map[string]bool, writer func(string) (ok, checked bool), comments func() ([]codehost.Note, bool)) (asked bool, at time.Time, by string) {
	a := changesAskedWith(trustedAsks, people, latest, late, head, own, writer, comments)
	return a.asked, a.at, a.by
}

// verdictAsked is what changesAskedWith found: whether a counted reviewer
// asks for changes, when and who, and line, the first line of what they
// wrote (reviewLine: outside text, shown as their words, never acted on).
type verdictAsked struct {
	asked bool
	at    time.Time
	by    string
	line  string
}

// changesAskedWith is changesAsked, with the first line of the verdict that
// asks, so it is kept where the verdict is (#1807) and the change's page
// quotes it with no read of its own.
func changesAskedWith(trustedAsks []codehost.Review, people []string, latest map[string]codehost.Review, late []codehost.Review, head string, own map[string]bool, writer func(string) (ok, checked bool), comments func() ([]codehost.Note, bool)) verdictAsked {
	var a verdictAsked
	stands := func(r codehost.Review) bool {
		cs, ok := comments()
		return ok && !approvedLater(cs, r, head)
	}
	found := func(t time.Time, login, body string) {
		if !a.asked || t.After(a.at) {
			a = verdictAsked{asked: true, at: t, by: login, line: reviewLine(body)}
		}
	}
	for _, r := range trustedAsks {
		if (!a.asked || r.At.After(a.at)) && stands(r) {
			found(r.At, r.Login, r.Body)
		}
	}
	// The verdict comments come before the people's reviews: a comment
	// asking that is newer than every review saves their lookups. Their
	// write-access lookups take cap slots first, so near the cap a person's
	// asking review may go unseen (best-effort, as above).
	var lateComments []codehost.Note
	if cs, ok := comments(); ok {
		c, yes, late := commentAskingFirst(cs, head, own, writer)
		if yes {
			found(c.At, c.Login, c.Body)
		}
		lateComments = late
	}
	var reviews []codehost.Review
	for _, l := range people {
		if r := latest[l]; r.Verdict == codehost.RequestChanges && r.SHA == head {
			reviews = append(reviews, r)
		}
	}
	check := func(reviews []codehost.Review) {
		reviews = append([]codehost.Review(nil), reviews...)
		sort.SliceStable(reviews, func(i, j int) bool { return reviews[i].At.After(reviews[j].At) })
		for _, r := range reviews {
			if a.asked && !r.At.After(a.at) {
				break // newest first: no review left is newer than what is found
			}
			ok, checked := writer(r.Login)
			if !checked {
				continue // the cap is reached or the lookup failed: others may already be known
			}
			if ok && stands(r) {
				found(r.At, r.Login, r.Body)
			}
		}
	}
	check(reviews)
	check(late) // outsiders last, so they can't use up the lookups first
	// Outsiders' comments asking for changes come after everything else
	// (#2046): newest first, the first that a writer wrote asks, and none
	// older than what is already found is looked up.
	for _, c := range lateComments {
		if a.asked && !c.At.After(a.at) {
			break
		}
		if ok, checked := writer(c.Login); ok && checked {
			found(c.At, c.Login, c.Body)
			break
		}
	}
	return a
}

// reviewLineMax is how many characters of a review's first line are kept.
const reviewLineMax = 160

// reviewLine is the first line of a review's text that says something, as
// plain text on one line (#1807): the verdict line itself ("Review on
// <head>: Request changes"), headings' and lists' marks, emphasis and
// rules left out, cut to reviewLineMax characters with "…". "" when there
// is none. Outside text: the page shows it as the reviewer's words, never
// as instructions, and nothing acts on it.
func reviewLine(body string) string {
	for _, l := range strings.Split(body, "\n") {
		l = strings.Map(func(r rune) rune {
			switch {
			case r == '*' || r == '_' || r == '`':
				return -1
			case unicode.IsControl(r) || unicode.IsSpace(r):
				return ' '
			}
			return r
		}, l)
		l = strings.TrimLeft(strings.TrimSpace(l), "#>-+ ")
		l = strings.Join(strings.Fields(l), " ")
		low := strings.ToLower(l)
		if l == "" || strings.Trim(l, "-=~ ") == "" ||
			strings.Contains(low, "review on ") && (strings.Contains(low, ": request changes") || strings.Contains(low, ": approve")) {
			continue
		}
		if r := []rune(l); len(r) > reviewLineMax {
			l = strings.TrimSpace(string(r[:reviewLineMax-1])) + "…"
		}
		return l
	}
	return ""
}

// approvedLater reports whether r's author wrote an unedited "Review on
// <head>: Approve" comment after r (an edited one proves nothing about its
// author). A full list (commentsMax) may be missing the newest comments, so
// it can't tell and says yes: the review then asks for nothing.
func approvedLater(comments []codehost.Note, r codehost.Review, head string) bool {
	if len(comments) >= commentsMax {
		return true
	}
	approve := "Review on " + head + ": Approve"
	for _, c := range comments { // every one: the list is capped, and its order isn't relied on
		if !c.At.After(r.At) {
			continue
		}
		if strings.EqualFold(c.Login, r.Login) && c.Unedited && hasLine(c.Body, approve) {
			return true
		}
	}
	return false
}

// commentAsksChanges reports whether a request for changes written as a
// comment on head ("Review on <head>: Request changes", read as the
// dispatcher reads it) still stands from an account with write access:
// each account's newest verdict comment counts, so only the same account's
// later "Review on <head>: Approve" withdraws it (standingAsks, #37). Any
// such account counts, the pull request's author included (their own
// "Request changes" comment shows the pull request in Stuck now): it is for
// the stats only. An edited verdict proves nothing about its author, so it
// asks for nothing. writer looks up write access (within the decision's
// cap); a request whose author it can't check counts as not asking, and the
// list being full (commentsMax: the newest comments may be missing) asks
// for nothing. comments are oldest first. It also returns when that
// request was written (zero when it asks for nothing).
func commentAsksChanges(comments []codehost.Note, head string, writer func(string) (ok, checked bool)) (bool, time.Time) {
	c, yes := commentAsking(comments, head, nil, writer)
	return yes, c.At
}

// commentAsking is commentAsksChanges, giving the comment that asks (the
// zero Comment and false when none does).
//
// Only requests are looked up, never an approval: an approval only
// withdraws its own author's request, which needs no lookup. A writer can
// show as an outsider (#524), and the dispatcher holds the head for their
// request for changes, so an outsider's (skipVerdict) request that stands
// is looked up after everyone else's, newest first (#2046). A lookup it can't make there still asks for nothing (and
// the caller's writer marks the reading unsure, so the hold stays).
func commentAsking(comments []codehost.Note, head string, own map[string]bool, writer func(string) (ok, checked bool)) (codehost.Note, bool) {
	c, yes, late := commentAskingFirst(comments, head, own, writer)
	if yes {
		return c, true
	}
	for _, c := range late {
		ok, checked := writer(c.Login)
		if !checked {
			return codehost.Note{}, false
		}
		if ok {
			return c, true
		}
	}
	return codehost.Note{}, false
}

// commentAskingFirst is commentAsking without the outsiders' lookups: the
// newest request that stands (standingAsks) from an account found to
// write, or else late, the outsiders' requests that stand, newest first,
// still to look up.
func commentAskingFirst(comments []codehost.Note, head string, own map[string]bool, writer func(string) (ok, checked bool)) (c codehost.Note, yes bool, late []codehost.Note) {
	if len(comments) >= commentsMax {
		return codehost.Note{}, false, nil
	}
	for _, i := range standingAsks(comments, head) { // newest first
		c := comments[i]
		if skipVerdict(c, own) {
			late = append(late, c)
			continue // no lookup now: an outsider's request last
		}
		// A lookup that can't be made counts this request as not asking
		// (best-effort; writer marks the reading unsure, so the hold
		// stays), and the other people's requests are still checked.
		if ok, checked := writer(c.Login); ok && checked {
			return c, true, nil
		}
	}
	return codehost.Note{}, false, late
}

// reviewerTally counts reviewer approvals one per identity. A GitHub
// account, the agent sessions it runs through the connector ("rev" and
// "rev/reviewer") and the access keys it made are one group: the account's
// own approval (on GitHub, as a trusted account or by comment), its sessions
// and its tokens together count as many as its sessions and tokens, and at
// least 1. All of an account's connector sessions are one reviewer (#1633):
// agents pick their own names, so a name tells nothing about who is behind
// it. So "rev" plus "rev/reviewer" is 1 reviewer, and so is "rev/a" plus
// "rev/b". All approvals through one token count as one reviewer,
// whatever agent names were sent with them, and a token joins only its
// maker's group, never the account a sent name looks like.
//
// A login can be renamed (#2024), so a group is keyed by logins and, when
// an approval through Mergepace knows it, by the account ID
// (lease.AccountHolder) too: groups that share a login or an account ID
// are one group. So "old/a" and "new/b" of account 1 are one reviewer, and
// a GitHub approval by "new" joins them. Joining groups only ever counts
// fewer reviewers, never more (two accounts that used one login count as
// one, as when only logins were known).
type reviewerTally struct {
	order    []string                   // group keys, in the order first seen
	pos      map[string]int             // group key → its index in order
	parent   map[string]string          // group key → the key it was joined to (none for a group's own key)
	account  map[string]string          // group key → the account's login, when it approved
	sessions map[string][]*tallySession // group key → its sessions and tokens that approved, each once
}

// tallySession is one counted session or token in a group.
type tallySession struct {
	id    string   // "connector" for the account's connector sessions, or "token:<nonce>"
	maker string   // a token's maker ("" for the server-wide access key, or a token made without sign-in)
	names []string // the agent names sent through a token
	// byAccount: a token whose maker's account ID is known but not their
	// login (a name sent without "login/"), when maker is "".
	byAccount bool
}

// group notes key and returns the key of the group it is in now.
func (t *reviewerTally) group(key string) string {
	if t.pos == nil {
		t.pos, t.parent = map[string]int{}, map[string]string{}
		t.account, t.sessions = map[string]string{}, map[string][]*tallySession{}
	}
	if _, ok := t.pos[key]; !ok {
		t.pos[key] = len(t.order)
		t.order = append(t.order, key)
	}
	return t.root(key)
}

// root is the key of the group key is in.
func (t *reviewerTally) root(key string) string {
	for {
		p, ok := t.parent[key]
		if !ok {
			return key
		}
		if pp, ok := t.parent[p]; ok {
			t.parent[key] = pp // shorten the path
		}
		key = p
	}
}

// join makes the groups of a and b one group, kept under the key seen
// first, and returns that key. Their sessions with the same id become one
// (an account's connector sessions count once), so joining never counts
// more reviewers.
func (t *reviewerTally) join(a, b string) string {
	ra, rb := t.group(a), t.group(b)
	if ra == rb {
		return ra
	}
	if t.pos[rb] < t.pos[ra] {
		ra, rb = rb, ra
	}
	t.parent[rb] = ra
	if login, ok := t.account[rb]; ok {
		if _, has := t.account[ra]; !has {
			t.account[ra] = login
		}
		delete(t.account, rb)
	}
	for _, s := range t.sessions[rb] {
		t.addTo(ra, s.id, s.maker, s.names...)
		if s.byAccount {
			for _, o := range t.sessions[ra] {
				if o.id == s.id {
					o.byAccount = true
				}
			}
		}
	}
	delete(t.sessions, rb)
	return ra
}

// addTo records names under the session or token id in the group key.
func (t *reviewerTally) addTo(key, id, maker string, names ...string) {
	for _, o := range t.sessions[key] {
		if o.id != id {
			continue
		}
		if o.maker == "" {
			o.maker = maker // a token seen first without its maker's login
		}
	next:
		for _, name := range names {
			for _, n := range o.names {
				if sameAgent(n, name) {
					continue next
				}
			}
			o.names = append(o.names, name)
		}
		return
	}
	t.sessions[key] = append(t.sessions[key], &tallySession{id: id, maker: maker, names: append([]string(nil), names...)})
}

// loginKey is the group key of a GitHub login. Its prefix is its own, not
// lease.AccountHolder's "account:": a numeric login such as "12345" is
// another account than account ID 12345 (#2101).
func loginKey(login string) string {
	return "login:" + strings.ToLower(strings.TrimSpace(login))
}

// accountGroup returns the group of login, joined with that of account ID
// id when it is known (id > 0).
func (t *reviewerTally) accountGroup(login string, id int64) string {
	if id > 0 {
		return t.join(loginKey(login), lease.AccountHolder(id))
	}
	return t.group(loginKey(login))
}

// addAccount records an approval by GitHub account login whose account ID
// isn't known: see addAccountOf.
func (t *reviewerTally) addAccount(login string) { t.addAccountOf(login, 0) }

// addAccountOf records an approval by GitHub account login, of account ID
// id (0 when not known). With the ID it joins that account's group, so a
// renamed account's approval and its sessions under the old login count
// once (#2101).
func (t *reviewerTally) addAccountOf(login string, id int64) {
	key := t.accountGroup(login, id)
	if _, ok := t.account[key]; !ok {
		t.account[key] = login
	}
}

// addApproval records an approval made through Mergepace: bound to a
// token (addToken) or by a connector session (addSession). One that may
// not count (approvals.Approval.Counts) is ignored.
func (t *reviewerTally) addApproval(a approvals.Approval) {
	switch {
	case !a.Counts():
	case a.Bound():
		maker, name := "", strings.TrimSpace(a.Agent)
		if a.MakerID != 0 {
			if login, rest, ok := strings.Cut(name, "/"); ok {
				maker, name = strings.TrimSpace(login), strings.TrimSpace(rest)
			}
		}
		t.addToken(a.TokenNonce, maker, max(a.MakerID, 0), name)
	default:
		t.addSessionOf(a.Agent, a.MakerID)
	}
}

// addSession records an approval by a connector session (login/name)
// whose account ID isn't known: see addSessionOf.
func (t *reviewerTally) addSession(name string) { t.addSessionOf(name, 0) }

// addSessionOf records an approval by a connector session (login/name) of
// account ID id (0 when not known), which joins that login's group and,
// when id is known, that account's group (#2024). All of an account's
// connector sessions count once, whatever their names (#1633). A name
// without a login in front adds nothing: only a session from the signed-in
// account says whose it is.
func (t *reviewerTally) addSessionOf(name string, id int64) {
	name = strings.TrimSpace(name)
	login, rest, ok := strings.Cut(name, "/")
	if !ok || strings.TrimSpace(login) == "" || strings.TrimSpace(rest) == "" {
		return
	}
	t.addTo(t.accountGroup(login, id), connectorSessions, "", name)
}

// connectorSessions is the tallySession id of an account's connector
// sessions.
const connectorSessions = "connector"

// addToken records an approval through the token with this nonce, made by
// maker ("" for none) of account ID makerID (0 when not known), sent as
// agent name. A token with a maker joins the maker's group; one whose
// maker's account ID is known but not its login (a name sent without
// "login/") joins that account's group (#2101); one without either is a
// group of its own. Either way the token counts once.
func (t *reviewerTally) addToken(nonce, maker string, makerID int64, name string) {
	id := "token:" + nonce
	var key string
	switch {
	case maker != "":
		key = t.accountGroup(maker, makerID)
	case makerID > 0:
		key = t.group(lease.AccountHolder(makerID))
	default:
		key = t.group(id)
	}
	t.addTo(key, id, maker, name)
	if maker == "" && makerID > 0 {
		for _, s := range t.sessions[key] {
			if s.id == id {
				s.byAccount = true
			}
		}
	}
}

// has reports whether login's group already counts: see hasOf.
func (t *reviewerTally) has(login string) bool { return t.hasOf(login, 0) }

// hasOf reports whether the group of login, or of account ID id when it is
// known (id > 0), already counts.
func (t *reviewerTally) hasOf(login string, id int64) bool {
	keys := []string{loginKey(login)}
	if id > 0 {
		keys = append(keys, lease.AccountHolder(id))
	}
	for _, k := range keys {
		key := t.root(k)
		_, a := t.account[key]
		_, s := t.sessions[key]
		if a || s {
			return true
		}
	}
	return false
}

// count is how many different reviewers approved.
func (t *reviewerTally) count() int {
	n := 0
	for _, key := range t.order {
		if _, joined := t.parent[key]; joined {
			continue
		}
		if _, a := t.account[key]; a || len(t.sessions[key]) > 0 {
			n += max(len(t.sessions[key]), 1)
		}
	}
	return n
}

// list names one entry per counted reviewer: a group's sessions and tokens
// when it has any, otherwise its account.
func (t *reviewerTally) list() []string {
	var out []string
	for _, key := range t.order {
		if _, joined := t.parent[key]; joined {
			continue
		}
		if ss := t.sessions[key]; len(ss) > 0 {
			for _, s := range ss {
				out = append(out, s.label())
			}
			continue
		}
		if login, ok := t.account[key]; ok {
			out = append(out, login)
		}
	}
	return out
}

// label is how the merge check and can_merge name a counted session or
// token, after "Approved by": "rev/reviewer (through Mergepace)", or for a
// token "reviewer (through an access key made by rev)".
func (s *tallySession) label() string {
	names := strings.Join(s.names, ", ")
	if !strings.HasPrefix(s.id, "token:") {
		return names + " (through Mergepace)"
	}
	switch {
	case s.maker != "":
		return names + " (through an access key made by " + s.maker + ")"
	case s.byAccount:
		return names + " (through a person's access key)"
	case s.id == "token:"+approvals.SharedToken:
		return names + " (through the server-wide access key)"
	}
	return names + " (through an access key made without sign-in)"
}

// maxReviewerChecks bounds the permission lookups for one decision.
const maxReviewerChecks = 10

// Reviewers and verdicts are looked up (#1651) in the order of their
// standing (codehost.Standing, as the dispatcher reads it): the listed ones
// first, then contributors, then those the host says nothing about (all
// still looked up); outsiders last, and only when they ask for changes.
//
// CONTRIBUTOR is looked up: GitHub shows a member whose organization
// membership is private as a contributor to tokens that can't see private
// memberships, the GitHub App's included (#524, see mayHaveWritten). Such an
// account (often the owner's) can write, so skipping it would drop its
// approvals and its requests for changes. Contributors come after the
// listed writers, so they can't crowd them out of the lookups.

// skipVerdict says whether a verdict comment is an outsider's: its author is
// an outsider (outsider) and not one of own, the accounts left out of the
// merge rules (the pull request's author, whoever made the head, the agent
// accounts, keyed by lowercased login), which are looked up in their place.
// Those can show as NONE to the App's token (#524), and the dispatcher
// still looks them up (writerOwn). An outsider's approving verdict is
// skipped without a lookup; their "Request changes" is looked up after
// everyone else's (#2046), as the dispatcher does, so neither drops the
// changes-asked hold (#881) a writer shown as an outsider asked for.
func skipVerdict(c codehost.Note, own map[string]bool) bool {
	return c.Standing == codehost.StandingOutsider && !own[strings.ToLower(c.Login)]
}

// hasLine reports whether body has line on a line of its own (bold or code
// marks around it are fine), outside code blocks and HTML comments.
func hasLine(body, line string) bool {
	return hasLineWhere(body, func(t string) bool { return t == line })
}

// asksChanges reports whether body asks for changes on head, on a line of
// its own (as hasLine reads it): "Review on <head>: Request changes", or
// the same line with one word before "review", e.g. "Second review on
// <head>: Request changes" (#2703), as a team's second reviewer may write
// it. Only requests for changes are read this way: reading more of them
// can only hold a pull request, never let one merge. An approval is only
// ever the exact "Review on <head>: Approve" line. An edited comment
// (edited) is read with the exact line only: the form with a word before
// "review" was never read before, and an edited verdict can lift an older
// request, so reading it there would loosen.
func asksChanges(body, head string, edited bool) bool {
	exact := "Review on " + head + ": Request changes"
	rest := " on " + head + ": Request changes"
	return hasLineWhere(body, func(t string) bool {
		if t == exact {
			return true
		}
		if edited {
			return false
		}
		word, ok := strings.CutSuffix(t, rest)
		if !ok {
			return false
		}
		if w, ok := strings.CutSuffix(word, " review"); ok {
			word = w
		} else if w, ok := strings.CutSuffix(word, " Review"); ok {
			word = w
		} else {
			return false
		}
		return oneWord(word)
	})
}

// oneWord reports whether w is one word: letters and digits only.
func oneWord(w string) bool {
	if w == "" {
		return false
	}
	for _, r := range w {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// hasLineWhere reports whether body has a line, outside code blocks and
// HTML comments, that is (trimmed, bold or code marks around it taken off)
// one is true for.
func hasLineWhere(body string, is func(line string) bool) bool {
	inFence, inComment := false, false
	for _, l := range strings.Split(body, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~"):
			inFence = !inFence
			continue
		case inComment:
			inComment = !strings.Contains(t, "-->")
			continue
		case strings.HasPrefix(t, "<!--"):
			inComment = !strings.Contains(t, "-->")
			continue
		case inFence:
			continue
		}
		if is(strings.TrimSpace(strings.Trim(t, "*_`"))) {
			return true
		}
	}
	return false
}
