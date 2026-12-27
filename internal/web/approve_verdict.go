package web

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// Approval answers (approve_pr, POST /api/v1/approve).
const (
	approvedStatus     = "approved"      // the approval adds a reviewer for this commit
	sameReviewerStatus = "same_reviewer" // taken, but it counts with an earlier approval as one reviewer
	notCountedStatus   = "not_counted"   // taken, but it doesn't count now (message says why)
)

// approvalVerdict is what the merge rules' count makes of an approval a
// once it was recorded (#2886), so approve_pr's answer says what can_merge
// will count.
type approvalVerdict struct {
	// same: a adds no reviewer, as it counts with earlier as one reviewer
	// (same_reviewer).
	same    bool
	earlier approvals.Approval
	// kept is the approval kept for a when it isn't a itself: an earlier
	// one of the same stable name through the same binding, under another
	// start ID (approvals.Decide keeps that one and records nothing new).
	kept approvals.Approval
	// why, when not same, is why a doesn't count now (a skip* reason):
	// not_counted.
	why string
}

// approvalVerdict decides a's answer as the merge rules count (#1484,
// #2886): mergepaceApprovalsOn takes the approvals of this commit one by
// one (each name, key, connector account and run once, in the order they
// are listed, so approvals made at the same moment go by that order), and
// a's answer is what it did with a's own row: the row under a's name, or
// the earlier row of the same stable name through the same binding that
// approvals.Decide kept instead of a. It is same when an earlier approval
// it counts with as one reviewer was handed first (one of the same stable
// name under another start ID, agentname.Same; one of the same run under
// another name, sameRun, #2792; one through the same access key, setup
// group or connector account under another name), or when a's row was
// skipped as the same reviewer as an earlier one, even one that doesn't
// count itself (one run is one reviewer, whether or not its other
// approvals count). It has why when a's row was skipped for a reason of its
// own (its session claimed a task, its key was cancelled, ...). An
// earlier approval that doesn't count (its session claimed a task, its
// maker lost write access), and isn't the same run or name as a's row,
// doesn't make a "the same reviewer" (#1494). Neither is set when a adds a
// reviewer, is the same name approving again (a plain repeat), or when
// what decides it couldn't be read just now: the answer then stays
// "approved", as before, and can_merge says to try again. It only words
// the answer: the counting is mergepaceApprovalsOn's alone.
func (s *Server) approvalVerdict(ctx context.Context, a approvals.Approval) (v approvalVerdict) {
	if !a.Counts() {
		return v
	}
	name := strings.TrimSpace(a.Agent)
	owner, repoName, _ := strings.Cut(a.Repo, "/")
	writer := func(login string) (bool, error) {
		if s.GitHub == nil || login == "" {
			return false, nil
		}
		perm, _, err := pullReads(s, a.Repo).Permission(ctx, owner, repoName, login)
		if err != nil {
			return false, err
		}
		return perm == "admin" || perm == "maintain" || perm == "write", nil
	}
	// An approval saved by an older server copy during a rollout has no
	// base (""): it is compared too whenever it counts on a's base, as the
	// merge rules decide (approvals.Approval.OnBase, #1841), so a second
	// session of the same reviewer isn't answered "approved" against it.
	// The default branch and the timeline are read at most once, only for
	// such an approval; either one that can't be read leaves it out (it
	// doesn't count then either).
	defaultBranch, defaultRead := "", false
	var changedSince func(t time.Time) bool
	onBase := func(o approvals.Approval) bool {
		if o.Base != "" || a.Base == "" {
			return o.Base == a.Base
		}
		if !defaultRead {
			defaultRead = true
			changedSince = s.baseChangedSince(ctx, owner, repoName, a.PR)
			if s.GitHub != nil {
				if r, err := pullReads(s, a.Repo).GetRepo(ctx, owner, repoName); err == nil {
					defaultBranch = r.DefaultBranch
				}
			}
		}
		return o.OnBase(a.Base, defaultBranch, changedSince)
	}
	// own says whether o is a's row: a itself, or the earlier approval of
	// its stable name through its binding that was kept instead of it.
	// approvals.Decide keeps an earlier row only when it counts now (bound,
	// or made by a known account): one that doesn't (a connector approval
	// with no account, from before #1633) was never kept for a, so it isn't
	// a's row, and a's own row answers for a.
	own := func(o approvals.Approval) bool {
		if strings.EqualFold(strings.TrimSpace(o.Agent), name) {
			return true
		}
		return o.Base == a.Base && o.TokenNonce == a.TokenNonce && agentname.Same(o.Agent, name) &&
			o.Counts() && (o.Bound() || o.MakerID > 0)
	}
	related := func(o approvals.Approval) bool {
		_, run := sameRun(o.Agent, name)
		return run || sameReviewerName(o, a) || (o.Bound() == a.Bound() && approverKey(o) != "" && approverKey(o) == approverKey(a))
	}
	keep := func(o approvals.Approval) {
		if !strings.EqualFold(strings.TrimSpace(o.Agent), name) {
			v.kept = o
		}
	}
	// The approval just made is on a.SHA: nothing to carry over. It is
	// counted among those of its own kind (#1234).
	s.mergepaceApprovalsWhy(ctx, a.Repo, a.PR, a.SHA, carryFrom{kind: a.Kind}, nil, writer, onBase, func(o approvals.Approval) bool {
		if own(o) {
			keep(o)
			if v.kept.Agent != "" {
				// a counts as its kept row, which has another start ID:
				// the same reviewer as that one.
				v.same, v.earlier, v.kept = true, o, approvals.Approval{}
			}
			return true
		}
		if related(o) {
			v.same, v.earlier = true, o
			return true
		}
		return false
	}, func(o, by approvals.Approval, why string) {
		if v.same || v.why != "" || !own(o) {
			return
		}
		keep(o)
		if why == skipSame {
			v.same, v.earlier = true, by
			return
		}
		v.why = why
	})
	return v
}

// baseChangedSince is approvals.Approval.OnBase's changedSince for pull
// request pr: whether its base branch changed at or after t, as the merge
// decision tells it (GitHub's whole seconds: a change in the same second
// counts as after). The timeline is read at most once, on the first call;
// one that can't be read (or is longer than Mergepace reads) answers yes
// (fail closed).
func (s *Server) baseChangedSince(ctx context.Context, owner, name string, pr int) func(t time.Time) bool {
	var changes []time.Time
	read, known := false, false
	return func(t time.Time) bool {
		if !read {
			read = true
			if s.GitHub != nil {
				var err error
				changes, err = pullReads(s, owner+"/"+name).PullBaseChanges(ctx, owner, name, pr)
				known = err == nil
			}
		}
		return baseChangedAfter(changes, known, t, 0, true)
	}
}

// approveAnswer is the answer to an approval a: "approved", or, when it
// counts with an earlier approval as one reviewer or doesn't count now
// (approvalVerdict), says so and what is needed next.
func (s *Server) approveAnswer(ctx context.Context, a approvals.Approval) map[string]any {
	return s.approveAnswerRules(ctx, a, s.rulesFor(ctx, a.Repo), "")
}

// approveAnswerRules is approveAnswer with the rules rp already read: the ones
// the approval's rules version was recorded from (approveBoundRules).
// sent is the rules_version the caller last saw: when it is still the one
// recorded, the rules are left out of the answer (rulesPart.unlessSent). The
// version recorded on the approval doesn't depend on it.
func (s *Server) approveAnswerRules(ctx context.Context, a approvals.Approval, rp rulesPart, sent string) map[string]any {
	rp = rp.unlessSent(sent)
	out := map[string]any{"status": approvedStatus, "repo": a.Repo, "pr": a.PR, "head": a.SHA, "agent": a.Agent}
	// The rules for agents in force (rulesFor) and their references, as
	// can_merge gave them.
	if rp.RulesNote != "" {
		out["rules_version"], out["rules_note"] = rp.RulesVersion, rp.RulesNote
		if rp.RulesUnchanged {
			out["rules_unchanged"] = true
		} else {
			out["rules"] = rp.Rules
			// The references its rules_version covers the pins of, as
			// can_merge lists them (#4959).
			if len(rp.References) > 0 {
				out["references"] = rp.References
			}
			if len(rp.Skills) > 0 {
				out["skills"] = rp.Skills
			}
		}
	}
	v := s.approvalVerdict(ctx, a)
	switch {
	case v.same:
		out["status"] = sameReviewerStatus
		out["counts_with"] = shownName(strings.TrimSpace(v.earlier.Agent))
		out["message"] = sameReviewerMessage(a, v.kept, v.earlier)
	case v.why != "":
		out["status"] = notCountedStatus
		out["message"] = notCountedMessage(a, v.kept, v.why)
	}
	return out
}

// keptPart words, for an answer, that the approval kept for a is kept,
// an earlier one under another start ID (approvalVerdict's kept), or ""
// when it is a itself.
func keptPart(a, kept approvals.Approval) string {
	if strings.TrimSpace(kept.Agent) == "" {
		return ""
	}
	return fmt.Sprintf("this agent name already approved this commit through the same access key or connector account as %s, so Mergepace keeps that approval instead of this one, and ", shownName(strings.TrimSpace(kept.Agent)))
}

// notCountedMessage words a not_counted answer: why (a skip* reason) is
// why a, or the approval kept for it, doesn't count now.
func notCountedMessage(a, kept approvals.Approval, why string) string {
	return fmt.Sprintf("This approval adds no reviewer: %sit doesn't count now, because %s. If pull request #%d still needs another reviewer agent (can_merge says), that must be another reviewer; don't approve this commit again.", keptPart(a, kept), why, a.PR)
}

// sameReviewerMessage words a same_reviewer answer: a, or kept, the
// approval kept for it (keptPart), counts with earlier as one reviewer.
func sameReviewerMessage(a, kept, earlier approvals.Approval) string {
	lead := keptPart(a, kept)
	if lead != "" {
		a.Agent = kept.Agent // the run and name that decide are the kept approval's
	}
	why := fmt.Sprintf("it counts with the earlier approval by %s as one reviewer (the same agent name, whatever its start ID)", shownName(earlier.Agent))
	next := "a session with another name, through its own access key"
	run, sameStart := sameRun(earlier.Agent, a.Agent)
	switch {
	case sameAgent(earlier.Agent, a.Agent):
	case sameStart:
		why = fmt.Sprintf("it counts with the earlier approval by %s as one reviewer (the same run, start %s, whatever names or access keys it uses)", shownName(strings.TrimSpace(earlier.Agent)), run)
	case !a.Bound():
		why = fmt.Sprintf("it counts with the earlier approval by %s as one reviewer (all connector sessions of one GitHub account are one reviewer)", shownName(strings.TrimSpace(earlier.Agent)))
	default:
		why = fmt.Sprintf("it counts with the earlier approval by %s as one reviewer (the same access key)", shownName(strings.TrimSpace(earlier.Agent)))
	}
	switch {
	case lead != "":
		next = "another run, under an agent name that hasn't approved this commit yet"
	case sameStart:
		next = "another run, not this one"
	case !a.Bound():
		next = "a reviewer with its own reviewer key (the repository's Agents tab), or one from another GitHub account"
	}
	return fmt.Sprintf("This approval adds no reviewer: %s%s. If pull request #%d still needs another reviewer agent (can_merge says), that must be %s; don't approve this commit again.", lead, why, a.PR, next)
}

// sameReviewerName says whether approvals a and b are one reviewer by
// their names: the same agent once any launcher in their names is left out
// (agentname.Plain, so a launcher's own name, #2879, matches the name its
// run typed, and any other name of that agent), unless they were made
// through two different launchers (otherLaunchers).
func sameReviewerName(a, b approvals.Approval) bool {
	return sameAgent(agentname.Plain(a.Agent), agentname.Plain(b.Agent)) && !otherLaunchers(a, b)
}

// otherLaunchers says whether a and b were both made through launchers
// (throughLauncher), and through two different ones (#2879): then they are
// two reviewers even when their runs took one stable name: a launcher's
// runs share their own binding ("launcher:<id>" or "ci:<id>"), so each
// launcher is one reviewer, under its own launcher ID.
// Two runs of one launcher, or an approval not made through a launcher,
// stay one reviewer with any approval of the same name, as before.
func otherLaunchers(a, b approvals.Approval) bool {
	la, lb := throughLauncher(a), throughLauncher(b)
	return la != "" && lb != "" && la != lb
}

// throughLauncher is the ID of the launcher a was made through: a CI
// launcher (bound to "ci:<launcher>", only possible with sign-in off), or
// the launcher whose reviewer start's approval key made it ("launcher:
// <launcher>", #2375). "" for any other approval.
func throughLauncher(a approvals.Approval) string {
	if !a.Bound() {
		return ""
	}
	return nonceLauncher(a.TokenNonce)
}

// LaunchersWithIDsReader is a LauncherStore that reads a repository's
// launchers by their IDs (store.DB.RepoLaunchersWithIDs), however many the
// repository has. *store.DB is one. With a store that isn't, the approval
// check reads RepoLaunchers, which stops at maxRepoLaunchers: approvals
// through a launcher past it don't count (fail closed).
type LaunchersWithIDsReader interface {
	RepoLaunchersWithIDs(ctx context.Context, repo string, ids []string) ([]launcher.Launcher, error)
}

// maxLauncherIDs is the most IDs approvalLaunchers asks one
// RepoLaunchersWithIDs for: store.MaxLauncherIDs, the most it reads.
const maxLauncherIDs = store.MaxLauncherIDs

// approvalLaunchers is the set of IDs of repo's launchers that list's
// approvals through a CI launcher (throughLauncher) were made through and
// that still exist (#1704): nil when there are no such approvals. Without
// the launcher store there are no launchers. err says the launchers
// couldn't be read: then none of those approvals counts (fail closed).
func (s *Server) approvalLaunchers(ctx context.Context, repo string, list []approvals.Approval) (map[string]bool, error) {
	want := map[string]bool{}
	for _, a := range list {
		if id := throughLauncher(a); id != "" && a.Counts() {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	have := map[string]bool{}
	if s.Launch.Store == nil {
		return have, nil
	}
	var (
		ls  []launcher.Launcher
		err error
	)
	if r, ok := s.Launch.Store.(LaunchersWithIDsReader); ok {
		// By ID (#1750): RepoLaunchers stops at maxRepoLaunchers, so a
		// later launcher's approvals would stop counting.
		// In chunks of store.MaxLauncherIDs (#2205): one read refuses
		// more, which would leave every such approval out.
		ids := slices.Sorted(maps.Keys(want))
		for chunk := range slices.Chunk(ids, maxLauncherIDs) {
			var got []launcher.Launcher
			if got, err = r.RepoLaunchersWithIDs(ctx, repo, chunk); err != nil {
				break
			}
			ls = append(ls, got...)
		}
	} else {
		ls, err = s.Launch.Store.RepoLaunchers(ctx, repo)
	}
	if err != nil {
		return have, err
	}
	for _, l := range ls {
		if want[l.ID] && strings.EqualFold(l.Repo, repo) {
			have[l.ID] = true
		}
	}
	return have, nil
}

// mergepaceApprovalsOn hands take each approval of this commit made through
// Mergepace that may count (approvals.Approval.Counts: bound to an agent
// token, or a connector session) and whose session still may (hasn't
// claimed a task in the repository since, under its name, its bare name
// or another name of its run: claimedUnder, nor through its key or
// connector account under any name: keyClaimedIn), each name, key, connector account and run (start ID,
// sameRun: #2792) once (#1633), until take says it has enough. A
// connector approval saved without its account's ID isn't handed. The caller counts them, so a
// session that adds nothing (its account already counted) doesn't use up a
// place. Two kinds are skipped before any lookup, so they don't use up
// maxSessionChecks: names sent through a token already handed (they add
// nothing), and approvals through the server-wide access key on a GitHub
// App server (they never count). Each session's claim history is looked up
// once (its name, then its bare name), and only until take has enough. If
// a lookup fails, the sessions already handed still count and the rest
// don't (unknown history). Without the event log, none is handed.
//
// A connector session ("login/name", not bound to a token; also approvals
// stored before #384 through a key with an owner) counts only while login
// has write access: writer is the same check the tally uses for accounts.
// If it fails, the sessions already handed still count and the rest don't.
//
// An approval through an access key (throughKey) counts only while that
// key works (#1657): once it is cancelled or has expired, the approvals
// it made stop counting. If the key can't be read, it doesn't count
// (fail closed), and a warning says so. An approval through a CI
// launcher (throughLauncher) counts only while that launcher exists in
// the repository (#1704); if the launchers can't be read, it doesn't
// count.
// An approval through a key with a maker counts only while the maker
// still has write access, checked as for a write (makerMayWrite, #1719):
// while GitHub can't answer, a kept answer counts for at most permTTL,
// then the approval doesn't count.
//
// With review.other_person on (#481) the caller passes who built the pull
// request as built (prBuildersOf; nil otherwise): an approval from one of
// them is skipped. If who built it can't be told (builders.unknown), none
// is handed (#1634).
//
// unchecked says some approvals may have been left out only because
// something they need couldn't be read just now (the approvals themselves,
// their access keys or launchers, a write access check or a claim history,
// #1750): can_merge then says to try again in a minute. They still don't
// count (fail closed).
//
// It hands only the approvals onBase says were given on the base the pull
// request merges into now (#1631, approvals.Approval.OnBase); the others
// are skipped before any lookup. A nil onBase skips none.
func (s *Server) mergepaceApprovalsOn(ctx context.Context, repo string, pr int, sha string, built *builders, writer func(login string) (bool, error), onBase func(a approvals.Approval) bool, take func(a approvals.Approval) (enough bool)) (unchecked bool) {
	return s.mergepaceApprovalsCarried(ctx, repo, pr, sha, carryFrom{}, built, writer, onBase, take)
}

// mergepaceApprovalsCarried is mergepaceApprovalsOn that may look past
// sha (#5062): with carry-over on (carry) and no approval on sha that may
// count, the approvals are those of the pull request's newest approved
// head when sha carries them (headApprovals). They keep their own SHA, so
// take can tell, and are checked as any other.
func (s *Server) mergepaceApprovalsCarried(ctx context.Context, repo string, pr int, sha string, carry carryFrom, built *builders, writer func(login string) (bool, error), onBase func(a approvals.Approval) bool, take func(a approvals.Approval) (enough bool)) (unchecked bool) {
	return s.mergepaceApprovalsWhy(ctx, repo, pr, sha, carry, built, writer, onBase, take, nil)
}

// Why an approval mergepaceApprovalsOn looked at isn't handed (skipped's
// why): each finishes "it doesn't count now: ...". skipSame is the same
// reviewer as an earlier approval (skipped's by).
const (
	skipSame         = "same"
	skipSharedKey    = "it came through the server-wide access key, which can't approve on this server"
	skipNoAccount    = "it was saved without its GitHub account"
	skipOtherBase    = "it was given while the pull request merged into another branch"
	skipKeyGone      = "the access key it came through was cancelled or has expired"
	skipLauncherGone = "the CI launcher it came through was removed"
	skipTooMany      = "Mergepace checks at most 20 approvals on one commit, and it comes after them"
	skipNoWrite      = "whoever it counts for has no write access to the repository now"
	skipClaimed      = "its agent name, its run, its access key or its GitHub account claimed a task in this repository, and builders' approvals don't count"
	skipBuilt        = "it comes from whoever built the pull request"
)

// mergepaceApprovalsWhy is mergepaceApprovalsOn that also tells skipped,
// when set, of each approval looked at and not handed, and why: skipSame
// with by, the earlier approval it is the same reviewer as (one already
// looked up, counted or not, or one handed through its key or account),
// or another skip* reason. An approval left out only because something
// couldn't be read just now (unchecked) isn't told. Only approveAnswer
// listens, to word its answer as the count decides it (#2886).
func (s *Server) mergepaceApprovalsWhy(ctx context.Context, repo string, pr int, sha string, carry carryFrom, built *builders, writer func(login string) (bool, error), onBase func(a approvals.Approval) bool, take func(a approvals.Approval) (enough bool), skipped func(a, by approvals.Approval, why string)) (unchecked bool) {
	skip := func(a, by approvals.Approval, why string) {
		if skipped != nil {
			skipped(a, by, why)
		}
	}
	if built != nil && built.unknown {
		// Not unchecked (#2205): builders.unknown is never a read that
		// failed (prBuildersOf returns those as errors, and the decision
		// then fails), but what was read: a pull request no claim links
		// to, or files GitHub didn't list in full. Trying again in a
		// minute wouldn't change it, so the refusal doesn't say to.
		return false
	}
	var looked []approvals.Approval // sessions already looked up, good or not
	seen := func(a approvals.Approval) (approvals.Approval, bool) {
		for _, o := range looked {
			// One run Mergepace started is one reviewer, under any name
			// and through any key (sameRun, #2792). One name is one
			// reviewer too, except through two launchers (otherLaunchers,
			// #2879).
			if _, run := sameRun(o.Agent, a.Agent); run || sameReviewerName(o, a) {
				return o, true
			}
		}
		return approvals.Approval{}, false
	}
	handed := map[string]approvals.Approval{} // keys (approvals.Approval.SelfKey) already handed to take, and the approval handed
	// Every server copy's approvals, read from the database (#919). If
	// they can't be read, none is handed (fail closed).
	list, _, err := s.headApprovals(ctx, repo, pr, sha, carry)
	if err != nil {
		if s.approveLimits().approvals.allow(repo, s.Now()) {
			s.Log.Warn("couldn't read approvals made through Mergepace; none counts until they can be", "repo", repo, "pr", pr, "err", err)
		}
		return true
	}
	keys, keysErr := s.approvalKeys(ctx, list)
	if keysErr != nil && s.approveLimits().keys.allow(repo, s.Now()) {
		// Told apart from a key not found (#1704): those approvals may
		// count once the keys can be read; until then they don't.
		s.Log.Warn("couldn't check the access keys behind approvals made through Mergepace; their approvals don't count until they can be read", "repo", repo, "pr", pr, "err", keysErr)
	}
	launchers, launchersErr := s.approvalLaunchers(ctx, repo, list)
	if launchersErr != nil && s.approveLimits().launchers.allow(repo, s.Now()) {
		s.Log.Warn("couldn't read the launchers behind approvals made through Mergepace; their approvals don't count until they can be read", "repo", repo, "pr", pr, "err", launchersErr)
	}
	now := s.Now()
	for _, a := range list {
		// The server-wide access key can't approve on a GitHub App server, but an
		// approval through it saved before that (#423) would still be
		// listed for an unchanged head after a restart: it never counts,
		// so it is dropped before it takes a maxSessionChecks place or a
		// maker lookup.
		if s.App != nil && a.TokenNonce == approvals.SharedToken {
			skip(a, approvals.Approval{}, skipSharedKey)
			continue
		}
		if !a.Counts() {
			continue
		}
		if o, ok := seen(a); ok {
			skip(a, o, skipSame)
			continue
		}
		if o, ok := handed[approverKey(a)]; ok {
			skip(a, o, skipSame)
			continue
		}
		if !a.Bound() && a.MakerID <= 0 {
			// A connector approval not tied to an account (saved before
			// #1633): it can't be told from a builder's under a new name.
			skip(a, approvals.Approval{}, skipNoAccount)
			continue
		}
		if onBase != nil && !onBase(a) {
			// Given while the pull request merged into another branch
			// (#1631): it says nothing about what merges now. Checked
			// before any lookup, so it doesn't take a maxSessionChecks
			// place.
			skip(a, approvals.Approval{}, skipOtherBase)
			continue
		}
		if throughKey(a) {
			// The key it came through must still work: a cancelled,
			// expired or unreadable key's approvals don't count. Checked
			// before any lookup, so it doesn't take a maxSessionChecks
			// place.
			k, ok := keys[a.TokenNonce]
			if !ok && keysErr != nil {
				unchecked = true // may count once its key can be read
				continue
			}
			if !ok || !k.Live(now) {
				skip(a, approvals.Approval{}, skipKeyGone)
				continue
			}
		}
		if id := throughLauncher(a); id != "" && !launchers[id] {
			// Through a CI launcher that has been removed (or can't be
			// read): its approvals stop counting, as a cancelled key's
			// do (#1704).
			if launchersErr != nil {
				unchecked = true
			} else {
				skip(a, approvals.Approval{}, skipLauncherGone)
			}
			continue
		}
		if len(looked) >= maxSessionChecks {
			skip(a, approvals.Approval{}, skipTooMany)
			return unchecked
		}
		looked = append(looked, a)
		if a.Bound() {
			// An approval through a key counts only while its maker still
			// has write access (#388), not just when it came in. A key made
			// before the maker's account ID was stored names its maker in
			// the token record only; it is checked by that login. Merging
			// is a write, so the check is makerMayWrite: while GitHub
			// can't answer, no kept answer older than permTTL counts
			// (#1719, as #1677 for writes).
			maker, _, _ := strings.Cut(strings.TrimSpace(a.Agent), "/")
			if a.MakerID == 0 {
				maker = keys[a.TokenNonce].By
				// With the App on, a maker that can't be found means the
				// approval doesn't count (docs/design/access).
				if maker == "" && s.App != nil && s.GitHub != nil {
					skip(a, approvals.Approval{}, skipNoWrite)
					continue
				}
			}
			if s.makerChecked(maker, a.MakerID) {
				if ok, err := s.makerMayWrite(ctx, maker, a.MakerID, repo); err != nil || !ok {
					if err == nil {
						skip(a, approvals.Approval{}, skipNoWrite)
					}
					continue
				}
			}
		} else {
			// A connector session: its login must still have write access.
			login, _, _ := strings.Cut(strings.TrimSpace(a.Agent), "/")
			may := writer
			if sourceElsewhere(s.Router, repo) != nil {
				// Its login is of the main host, and says nothing on another:
				// it is asked by its account there.
				may = func(login string) (bool, error) { return s.makerMayWrite(ctx, login, a.MakerID, repo) }
			}
			ok, err := may(strings.TrimSpace(login))
			if err != nil {
				s.Log.Warn("write access check failed; the remaining approvals through Mergepace don't count", "repo", repo, "err", err)
				return true
			}
			if !ok {
				skip(a, approvals.Approval{}, skipNoWrite)
				continue
			}
		}
		claimed, _, err := s.claimedUnder(ctx, repo, a.Agent)
		if err != nil {
			return true // unknown history: this one and the rest don't count
		}
		if !claimed {
			// A key that claimed a task here under another name (#520),
			// another key of its setup group (#654), or a connector
			// session of the same account (#1633).
			if claimed, err = s.keyClaimedIn(ctx, repo, approverKey(a)); err != nil {
				return true
			}
		}
		a.Agent = strings.TrimSpace(a.Agent)
		if built != nil {
			if _, same := built.approval(a); same {
				skip(a, approvals.Approval{}, skipBuilt)
				continue
			}
		}
		if claimed {
			skip(a, approvals.Approval{}, skipClaimed)
			continue
		}
		handed[approverKey(a)] = a // a setup group, or one account's connector sessions, count as one reviewer
		if take(a) {
			return unchecked
		}
	}
	return unchecked
}
