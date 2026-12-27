package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
)

// approveRefusedByRun records (recordApproveRefused) that agent, through
// the connector as account maker, was refused for the account rule, only
// when agent's name ends with the ID of a reviewer start of repo
// (reviewerStart, as the hand-out's reviewerRun requires) whose own run
// signs in as that account (startAccount: the account it called in as, or
// the one that took it through start_info, #2948; ReviewersCantApprove
// counts only those). Made-up names record nothing, so they
// can't fill the events kept longer (#2015). A refusal already noted
// (refusedNotes) reads no starts.
func (s *Server) approveRefusedByRun(ctx context.Context, repo string, pr int, agent string, maker int64) {
	_, id, ok := launcher.StartIDFromAgent(strings.TrimSpace(agent))
	if !ok || maker == 0 || s.refusedNotes().seen(repo, approveRefusedKey(repo, id, pr), s.Now()) {
		return
	}
	st, ok := s.reviewerStart(ctx, repo, id)
	if !ok || startAccount(st, true) != maker {
		return
	}
	s.recordApproveRefused(repo, pr, agent, st.ID, maker, true)
}

// refusedReviewed is the Detail of an account-rule events.ApproveRefused
// recorded when the run's own approval was refused: it reviewed the pull
// request and found nothing blocking (#3216). One the hand-out records,
// before any review, has none.
const refusedReviewed = "reviewed"

// recordApproveRefused records that agent's connector session (a run of
// reviewer start startID), signed in as account maker, can't approve pull
// request pr in repo because the account claimed tasks there
// (events.ApproveRefused, #1901): by approve (approveRefusedByRun), and by
// the hand-out (noteAccountRefused), where a reviewer run on such an
// account is refused first. Once per start and pull request while the
// event's once-key is remembered, whatever name carries the start's ID
// (#2015). Noted (refusedNotes) when recorded now and when it was already
// recorded (#2146): the once-key doesn't expire, so a refusal noted only
// when recorded would read the starts on every repeat after its note
// expires. One that can't be recorded at all isn't noted. reviewed says
// the run's own approval was refused (approveRefusedByRun), so it did
// review: Detail refusedReviewed then. A refusal while GitHub didn't
// answer (githubUnanswered, #3144) is recorded with Holder
// refusedGitHubUnanswered, under its own once-key and note, so it holds no
// launcher (ReviewersCantApprove) and a refusal of the same start and pull
// request once GitHub answers is still recorded.
func (s *Server) recordApproveRefused(repo string, pr int, agent, startID string, maker int64, reviewed bool) {
	agent = strings.TrimSpace(agent)
	key := approveRefusedKey(repo, startID, pr)
	e := events.Event{Repo: repo, Kind: events.ApproveRefused, PR: pr, Agent: agent, MakerID: maker}
	if reviewed {
		e.Detail = refusedReviewed
	}
	if s.githubUnanswered(repo, startID) {
		e.Holder = refusedGitHubUnanswered
		key += refusedGitHubKey
	}
	recorded, already := s.Events.AddOnceSeen(e,
		"approve_refused "+key, s.Now().Add(-time.Hour))
	if recorded || already {
		s.refusedNotes().note(repo, key, s.Now())
	}
}

// refusedGitHubUnanswered is the Holder of an account-rule
// events.ApproveRefused recorded while GitHub didn't answer
// (githubUnanswered, #3144): the run may have had a working approval key
// that Mergepace couldn't check, so the refusal holds no reviewer launcher
// (ReviewersCantApprove). An account-rule refusal has no other Holder (only
// a base change's does, and that one has no account), so nothing else
// reads it. It is never shown. refusedGitHubKey ends its once-key and note.
const (
	refusedGitHubUnanswered = "github:unanswered"
	refusedGitHubKey        = " github"
)

// keyUnansweredFor is how long a reviewer start whose approval key couldn't
// be checked because GitHub didn't answer (noteKeyUnanswered) counts as
// such for its refusals: about one run.
const keyUnansweredFor = 30 * time.Minute

// noteKeyUnanswered notes, for this server, that reviewer start startID's
// approval key couldn't be used in repo because GitHub didn't answer whether
// its maker still has write access (mcpApprovalKey, #3144).
func (s *Server) noteKeyUnanswered(repo, startID string) {
	if id := strings.ToLower(strings.TrimSpace(startID)); id != "" {
		s.approveLimits().unanswered.note(repo, id, s.Now())
	}
}

// githubUnanswered says whether a refusal of reviewer start startID in repo
// now comes while GitHub isn't answering: GitHub's API limit holds back
// reads for repo (gitHubHeld), or the start's approval key couldn't be
// checked with GitHub in the last keyUnansweredFor on this server
// (noteKeyUnanswered). It never calls GitHub.
func (s *Server) githubUnanswered(repo, startID string) bool {
	if id := strings.ToLower(strings.TrimSpace(startID)); id != "" && s.approveLimits().unanswered.seen(repo, id, s.Now()) {
		return true
	}
	return s.gitHubHeld(repo)
}

// refusedNotes remembers, for this server, the reviewer starts and pull
// requests whose account refusal was recorded in the last hour
// (recordApproveRefused), so a refusal asked again reads neither the starts
// nor the events kept longer (#2015). Its own per server (#2115), capped
// per repository (#2146); one forgotten falls back to AddOnce's own
// once-key.
func (s *Server) refusedNotes() *repoNotes { return s.approveLimits().refused }

// approveRefusedKey is refusedNotes' and AddOnce's key for start startID's
// refusal on pull request pr in repo.
func approveRefusedKey(repo, startID string, pr int) string {
	return fmt.Sprintf("%s %s #%d", strings.ToLower(strings.TrimSpace(repo)), strings.ToLower(strings.TrimSpace(startID)), pr)
}

// approveBound is approve for an approval bound to b: an access key, or a
// connector session's account.
func (s *Server) approveBound(ctx context.Context, repo string, pr int, agent, head string, b binding) (approvals.Approval, error) {
	a, _, err := s.approveBoundRules(ctx, repo, pr, agent, head, b)
	return a, err
}

// approveBoundRules is approveBound that also returns the rules for agents it
// recorded the approval's rules version from, so the answer carries that same
// read (approveAnswerRules), never a second one that may differ (#2599).
func (s *Server) approveBoundRules(ctx context.Context, repo string, pr int, agent, head string, b binding) (approvals.Approval, rulesPart, error) {
	return s.approveWith(ctx, repo, pr, agent, head, b, nil)
}

// baseChangeSkew is how far this server's clock may be ahead of GitHub's
// when baseChangedRefusal compares its own times with GitHub's: the same
// as approvals.Approval.OnBase allows.
const baseChangeSkew = approvals.BaseChangeSkew

// baseChangedRefusal refuses agent's approval of p's head when p's base
// branch changed at or after the time agent is known to have read it
// (reviewedSince, #1836): the diff it read was against another branch. A
// timeline that can't be read, or is longer than Mergepace reads, refuses
// too (fail closed). nil when the base didn't change since. The timeline is
// read first, so a pull request whose base never changed needs no lookup
// of when the review was handed out. b is the approval's binding: a
// refusal covers only a later approval through the same key or account
// (toldBaseChanged, #2042). ns is agent's start, read at most once
// (newNamedStart; nil reads it here).
func (s *Server) baseChangedRefusal(ctx context.Context, repo string, p github.PullDetail, agent string, b binding, ns *namedStart) error {
	owner, name, _ := strings.Cut(repo, "/")
	changes, err := pullReads(s, repo).PullBaseChanges(ctx, owner, name, p.Number)
	if errors.Is(err, github.ErrTimelineTooLong) {
		return &approveError{fmt.Sprintf("Pull request #%d has a longer history than Mergepace reads, so it can't tell whether its base branch changed after you reviewed it: no new approval can count, from an agent or on GitHub. Open a new pull request for this change, or have someone who can bypass the branch's rules merge it by hand.", p.Number)}
	}
	if err != nil {
		s.Log.Warn("couldn't read when the pull request's base branch changed; not taking the approval", "repo", repo, "pr", p.Number, "err", err)
		return &approveError{fmt.Sprintf("Mergepace can't read whether pull request #%d's base branch changed after you reviewed it, so it can't take the approval just now. Try again in a few minutes.", p.Number)}
	}
	if len(changes) == 0 {
		return nil
	}
	since := s.reviewedSince(ctx, repo, p.Number, p.Head.SHA, agent, b, ns)
	// GitHub gives whole seconds: a change in the same second counts as
	// after, and so does one up to baseChangeSkew before, in case this
	// server's clock is ahead of GitHub's. With no time known (zero),
	// every change counts.
	known := !since.IsZero()
	if known {
		since = since.Add(-baseChangeSkew).Truncate(time.Second)
	}
	var last time.Time
	for _, c := range changes {
		if !c.Before(since) && c.After(last) {
			last = c
		}
	}
	if last.IsZero() {
		return nil
	}
	// A run this refusal already told about the new base (below) was asked
	// to review it again against that base: the changes it was told about,
	// up to the newest one that refusal named, are covered. GitHub's time
	// against GitHub's time, so no skew applies; only a newer change
	// refuses again.
	covered := s.toldBaseChanged(repo, p.Number, p.Head.SHA, p.Base.Ref, agent, b)
	if !covered.IsZero() && !last.After(covered) {
		return nil
	}
	s.recordBaseChangeRefused(repo, p.Number, p.Head.SHA, p.Base.Ref, agent, b, last, covered.IsZero())
	if !known {
		return &approveError{fmt.Sprintf("Pull request #%d's base branch changed to %s, and Mergepace can't tell whether you reviewed it before or after that. Review it again against %s, then approve it.", p.Number, p.Base.Ref, p.Base.Ref)}
	}
	return &approveError{fmt.Sprintf("Pull request #%d now merges into %s, not the branch you reviewed it against. Review it again against %s, then approve it.", p.Number, p.Base.Ref, p.Base.Ref)}
}

// baseRefusedPrefix starts the Detail of the events.ApproveRefused that
// recordBaseChangeRefused records ("base <head> <unix> <base>", the time
// the newest base change the refusal named, in GitHub's time, and the base
// as baseRefusedName writes it), telling it from one for the account rule
// (#1901), which has no Detail and an account.
const baseRefusedPrefix = "base "

// baseRefusedName is base as a base-change refusal's Detail holds it: the
// branch name, or, when the Detail would be longer than the event log keeps
// (300 bytes), "sha256:" and the name's SHA-256 in hex, so a long name is
// never cut and can still be matched exactly (#2042). A branch name can't
// hold ":", so the two never meet.
func baseRefusedName(head, base string) string {
	const keep = 300
	if len(baseRefusedPrefix)+len(head)+1+20+1+len(base) <= keep {
		return base
	}
	sum := sha256.Sum256([]byte(base))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// recordBaseChangeRefused records that agent was refused approving head of
// pull request pr because its base changed to base (#1836), the newest
// change at last (GitHub's time): the refusal asked it to review the pull
// request again against base, so a later approval of the same head on the
// same base, by the same run through the same key or account (b), counts
// when the base hasn't changed after last (toldBaseChanged). It is an
// events.ApproveRefused with no account (MakerID 0: ReviewersCantApprove,
// which reads only refusals of an account, ignores it), its Holder the
// binding's (binding.self), kept longer and saved for every server copy.
// Once per agent, head, base and newest base change, so asking again
// without a new change records nothing more; but when no earlier refusal
// can be read (fresh: it was never made, or it has left the events kept
// longer), it is recorded again, so the run is never refused for good
// (#2042), at most once per baseRefusedAgain (#2067): a run asking in a
// loop can't push other events kept longer out.
func (s *Server) recordBaseChangeRefused(repo string, pr int, head, base, agent string, b binding, last time.Time, fresh bool) {
	agent = strings.TrimSpace(agent)
	now := s.Now()
	e := events.Event{At: now, Repo: repo, Kind: events.ApproveRefused, PR: pr, Agent: agent, Holder: b.self(),
		Detail: fmt.Sprintf("%s%s %d %s", baseRefusedPrefix, head, last.Unix(), baseRefusedName(head, base))}
	key := fmt.Sprintf("approve_refused_base %s %s #%d %s %d %s", strings.ToLower(agent), b.self(), pr, strings.ToLower(head), last.Unix(), baseRefusedName(head, base))
	if fresh {
		// The key names the window, so a key remembered from an earlier
		// record that has since left the events doesn't stop this one.
		s.Events.AddOnce(e, fmt.Sprintf("%s again %d", key, now.UnixNano()/int64(baseRefusedAgain)), now.Add(-baseRefusedAgain))
		return
	}
	s.Events.AddOnce(e, key, time.Time{})
}

// baseRefusedAgain is how often, at most, a base-change refusal that no
// earlier one can be read for is recorded again (recordBaseChangeRefused).
const baseRefusedAgain = 5 * time.Minute

// toldBaseChanged is the newest base change (GitHub's time) that agent's
// run was told about when refused approving head of pull request pr because
// its base changed to base (recordBaseChangeRefused), through the same key
// or account (b; #2042): matched by its start ID when the name has one,
// else by the exact name (case folded). Zero when never, or when the
// record can't be read (fail closed).
func (s *Server) toldBaseChanged(repo string, pr int, head, base, agent string, b binding) time.Time {
	agent = strings.TrimSpace(agent)
	holder := b.self() // "" (a key with no ID) matches only records with none
	_, startID, hasStart := launcher.StartIDFromAgent(agent)
	want := baseRefusedName(head, base)
	var covered time.Time
	for _, e := range s.Events.KeptLonger(repo) {
		if e.Kind != events.ApproveRefused || e.PR != pr || e.MakerID != 0 || e.Holder != holder {
			continue
		}
		rest, ok := strings.CutPrefix(e.Detail, baseRefusedPrefix)
		if !ok {
			continue
		}
		f := strings.SplitN(rest, " ", 3)
		if len(f) != 3 || !strings.EqualFold(f[0], head) || f[2] != want {
			continue
		}
		unix, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil || unix <= 0 {
			continue
		}
		var same bool
		if hasStart {
			_, id, ok := launcher.StartIDFromAgent(strings.TrimSpace(e.Agent))
			same = ok && strings.EqualFold(id, startID)
		} else {
			same = strings.EqualFold(strings.TrimSpace(e.Agent), agent)
		}
		if t := time.Unix(unix, 0).UTC(); same && t.After(covered) {
			covered = t
		}
	}
	return covered
}

// reviewedSince is the earliest time agent can be known to have read
// pull request pr at head (#1836), from what Mergepace itself recorded,
// never from what the builder writes: for a run Mergepace started for this
// pull request (its name ends with the start's ID) through the approval's
// own binding b (startIsBinding, #2067), when the start was made, or the
// first hand-out of that head to the run (events.ReviewHandedOut by its
// start ID) when that is earlier. Nothing can be handed to a run before its
// start was made, and the start's record is never pushed out the way the
// events kept longer are, so no earlier hand-out can be missed (#2042).
//
// Else zero: every base change counts (fail closed). A start made for
// another pull request says nothing about when this one was read, and
// start IDs show on the board, so any name can carry a newer one: a start
// counts only for the key or account it was made for. A run without a
// start ID could have been handed the review before the oldest event still
// kept, and a push is recorded when its webhook arrives, which can be
// late, so neither tells when it read the pull request (#2042). Such a run
// is asked to review again against the new base, and its next approval
// counts (toldBaseChanged). A start or its owner that can't be read counts
// as unknown, logged at most once a minute per repository. ns is agent's
// start, read at most once (newNamedStart; nil reads it here).
func (s *Server) reviewedSince(ctx context.Context, repo string, pr int, head, agent string, b binding, ns *namedStart) time.Time {
	if ns == nil {
		ns = newNamedStart(agent)
	}
	startID := ns.id
	if startID == "" {
		return time.Time{}
	}
	st, found, err := ns.read(ctx, s, repo)
	if err != nil {
		if s.approveLimits().starts.allow(repo, s.Now()) {
			s.Log.Warn("couldn't read the start an approval names; counting the base change", "repo", repo, "start", startID)
		}
		return time.Time{}
	}
	if !found || st.At.IsZero() || st.PR != pr {
		// Unknown: the review could be older than anything kept (fail
		// closed), as is a start made for another pull request (#2042).
		return time.Time{}
	}
	if !s.startIsBinding(ctx, repo, st, b) {
		return time.Time{}
	}
	since := st.At
	for _, e := range s.Events.KeptLonger(repo) {
		if e.Kind != events.ReviewHandedOut || e.PR != pr {
			continue
		}
		h, id, ok := strings.Cut(e.Detail, " ")
		if ok && strings.EqualFold(h, head) && strings.EqualFold(id, startID) && e.At.Before(since) {
			since = e.At
		}
	}
	return since
}

// approverRefusal is why agent, approving through binding b, can't approve
// in repo: its name, or another name of its run (same start ID, #2857),
// claimed a task there (claimedUnder), or its key or connector account
// did (keyClaimedIn, under any name). binding{} reads the
// connector account from ctx (connectorBinding), so a connector session's
// hand-out is checked by its account too. nil when neither did. A lookup
// that fails is returned as is: the caller refuses (fail closed).
// approveBound refuses with it and with startNameRefusal, and the
// hand-outs (reviewerRun, by the run's own binding) hand a head only to a
// run neither refuses, so a run is never handed a head it couldn't approve.
func (s *Server) approverRefusal(ctx context.Context, repo, agent string, b binding) error {
	if b == (binding{}) {
		b = connectorBinding(ctx)
	}
	claimed, run, err := s.claimedUnder(ctx, repo, agent)
	if err != nil {
		return err
	}
	if run != "" {
		return &approveError{fmt.Sprintf("%s is a name of start %s, and that run has claimed tasks in this repository (under some agent name), so it can't approve pull requests here. Approve from another run, not the one that built it.", agent, run)}
	}
	if claimed {
		return &approveError{agent + " has claimed tasks in this repository, so it can't approve pull requests here: a reviewer session that never claims tasks must review it."}
	}
	switch claimed, err := s.keyClaimedIn(ctx, repo, b.self()); {
	case err != nil:
		return err
	case claimed && b.connector:
		return errAccountClaimed
	case claimed && b.grouped:
		// A setup group (#654): the keys approved together on one machine,
		// whose agents could read every key there.
		return &approveError{"This key was set up together with a key that has claimed tasks in this repository (one setup group: agents on that machine could read both keys), so it can't approve pull requests here. Your reviewer runs with the builder's keys, so its approvals don't count. Add the reviewer from another machine."}
	case claimed:
		return &approveError{"This key has claimed tasks in this repository (under some agent name), so it can't approve pull requests here, under any name. Approve with a key that never claims tasks here: for an agent you run, make a reviewer key on the repository's Agents tab; for a CI job, use the start of a separate reviewer launcher that never started builders here."}
	}
	return nil
}

// startNameRefusal is why agent, approving through binding b, can't
// approve in repo (#2115, #2145): its name ends with the ID of a start of
// repo made for another account's run, whose approvals the name would pass
// as that run's. It applies to every approval not bound to that very
// start: a start key for its own start, and a worker key the start was
// answered to (launcher.Start.Holder), are bound to it and taken; anything
// else (a connector session, a reviewer key, a start or worker key naming
// another start, the server-wide key) is checked by its account: the
// connector session's, or the key's maker (b.maker, b.login). The start's
// owner is read as startIsBinding reads it (startOwner), but each case is
// told apart, so the answer is true for it:
//   - owner known and not the binding's account (a binding with no
//     account, such as the server-wide key, is nobody's): refused;
//   - owner known and the binding's account: taken;
//   - no owner (a launcher without runs_as whose run hasn't called in or
//     kept no account): taken from any account, as before (not in scope
//     of #2145: nobody's in particular);
//   - the start, or its owner, can't be read just now: refused, try again
//     (fail closed);
//   - whose run it is can't be told (errLauncherGone, errRunsAsDisputed,
//     errOwnerUnknown): refused (fail closed), saying why.
//
// A start ID no start of repo has, or a name without one, isn't checked.
// ns is agent's start, read at most once (newNamedStart, or knownStart for
// one already read; nil reads it here).
func (s *Server) startNameRefusal(ctx context.Context, repo, agent string, b binding, ns *namedStart) error {
	if ns == nil {
		ns = newNamedStart(agent)
	}
	id := ns.id
	if id == "" {
		return nil
	}
	if !b.connector && b.start != "" && strings.EqualFold(b.start, id) {
		return nil // a start key's own start
	}
	retry := &approveError{fmt.Sprintf("Mergepace can't tell whose start %s is just now (your agent name ends with its ID), so it can't take the approval. Try again in a minute.", id)}
	st, found, err := ns.read(ctx, s, repo)
	switch {
	case err != nil:
		if s.approveLimits().starts.allow(repo, s.Now()) {
			s.Log.Warn("couldn't read the start an approval's agent name names; the approval is refused until it can be read", "repo", repo, "start", id, "err", err)
		}
		return retry
	case !found:
		return nil
	}
	// No exemption for the worker key the start was answered to (#2205):
	// no route hands approve or the hand-out a worker key's binding (the
	// API refuses a worker key outside /api/v1/work/, /api/v1/starts/
	// and /api/v1/notifications, and the connector binds connector
	// sessions), so it would only loosen a path nothing takes. Its run
	// approves with its start key (b.start, above).
	own := "your own session's name"
	if !b.connector {
		own = "your own agent name, without another run's start ID"
	}
	owner, err := s.startOwner(ctx, st)
	switch {
	case errors.Is(err, errLauncherGone):
		return &approveError{fmt.Sprintf("Your agent name ends with %s, the ID of a start whose launcher was removed before its run called in, so Mergepace can't tell whose run it was and doesn't take the approval. Approve under %s.", id, own)}
	case errors.Is(err, errRunsAsDisputed):
		return &approveError{fmt.Sprintf("Your agent name ends with %s, the ID of a start whose launcher runs as a login GitHub now gives to another account than its runs used, so Mergepace can't tell whose run it is and doesn't take the approval. Approve under %s; whoever runs this server removes the launcher and adds it again with the right runs_as.", id, own)}
	case errors.Is(err, errOwnerUnknown):
		return &approveError{fmt.Sprintf("Your agent name ends with %s, the ID of a start whose launcher runs as another login than the start called in as, so Mergepace can't tell whose run it was and doesn't take the approval. Approve under %s.", id, own)}
	case err != nil:
		// errRunsAsUnread, or the launcher can't be read.
		return retry
	case owner.login == "":
		return nil // nobody's in particular: as before
	case owner.is(usageFrom{login: b.login, id: b.maker}): // a binding with no account is nobody
		return nil
	}
	return &approveError{fmt.Sprintf("Your agent name ends with %s, the ID of a start Mergepace made for another account's run, so the approval isn't taken. Approve under %s.", id, own)}
}

// errAccountClaimed refuses a connector approval from an account whose
// connector sessions claimed tasks in the repository, under any name (#1633).
var errAccountClaimed = &approveError{"Your connector sessions have claimed tasks in this repository, so approvals through the connector from your account don't count here. Make a reviewer key on the repository's Agents tab for your reviewer agent."}

// sameNameError is the refusal when an agent name already approved the
// commit through another binding (earlier): the second approval would not
// be kept, so it must not be answered "approved".
func sameNameError(earlier approvals.Approval) error {
	name := strings.TrimSpace(earlier.Agent)
	if earlier.Bound() {
		return &approveError{fmt.Sprintf("Another access key already approved this commit as %s: use a different agent name.", name)}
	}
	return &approveError{fmt.Sprintf("A connector session already approved this commit as %s: use a different agent name.", name)}
}
