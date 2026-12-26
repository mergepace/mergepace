package web

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// approverKey is the identity approval a counts under, as its claims record
// it (keyClaimedIn): its key (approvals.Approval.SelfKey) when bound, its
// connector account ("account:<id>", #1633) otherwise. "" for a connector
// approval with no account.
func approverKey(a approvals.Approval) string {
	if a.Bound() {
		return a.SelfKey()
	}
	if a.MakerID > 0 {
		return lease.AccountHolder(a.MakerID)
	}
	return ""
}

// builders is who built a pull request (#481): account IDs and
// logins (lower case).
type builders struct {
	ids    map[int64]bool
	logins map[string]bool
	// unknown: who built it can't be told (#1634): an agent's pull request
	// no claim links to, by its text or its files, or one whose changed
	// files GitHub didn't list in full. Then no approval through Mergepace
	// counts under review.other_person; ids and logins still hold those
	// known (its author), whose GitHub reviews don't count.
	unknown bool
	// there, for a repository on another code host, is who built it by their
	// logins on that host; ids and logins are the main host's, and never
	// matched with an account there. nil on the main host.
	there map[string]bool
	// thereUnknown: someone who built it may have an account there that
	// can't be told, so no review there counts.
	thereUnknown bool
	noID         bool // a claim said its maker's login, not the account's ID
}

// reviewers are the logins of who built it as the repository's own host has
// them: the ones its reviews and comments are by.
func (b builders) reviewers() map[string]bool {
	if b.there != nil {
		return b.there
	}
	return b.logins
}

func (b *builders) add(id int64, login string) {
	if id > 0 {
		b.ids[id] = true
	}
	if l := strings.ToLower(strings.TrimSpace(login)); l != "" {
		b.logins[l] = true
	}
}

// approval says whether a comes from one of the builders, and names them:
// through a key whose maker is one (by account ID, or by the login the
// approval is stored under), or from their connector session
// ("login/name"). An approval through a key without a maker (the shared
// token, keys made without sign-in or before makers were kept) can't be
// told apart from a builder's, so it counts as one.
func (b builders) approval(a approvals.Approval) (string, bool) {
	if a.Bound() && a.MakerID == 0 {
		if a.TokenNonce == approvals.SharedToken {
			return "the server-wide access key", true
		}
		return "an access key without a known maker", true
	}
	if a.MakerID != 0 && b.ids[a.MakerID] {
		login, _, _ := strings.Cut(strings.TrimSpace(a.Agent), "/")
		return strings.TrimSpace(login), true
	}
	if login, _, ok := strings.Cut(strings.TrimSpace(a.Agent), "/"); ok && b.logins[strings.ToLower(strings.TrimSpace(login))] {
		return strings.TrimSpace(login), true
	}
	return "", false
}

// prTasks are the tasks pull request pd does: its branch's name, the issues
// its description closes ("Fixes #12") or is part of, the Mergepace tasks it
// fixes and the other tasks it says it finishes in any source's form
// ("Fixes LIN-482", "Done mp-7f3c1a": route.ClosingRefs, #874).
func prTasks(pd github.PullDetail) []string {
	var out []string
	if pd.Head.Ref != "" && pd.Head.Ref != pd.Base.Ref {
		out = append(out, pd.Head.Ref)
	}
	for _, n := range github.ClosedBy(pd.Body) {
		out = append(out, "#"+strconv.Itoa(n))
	}
	// "Part of #12": the router counts it the task's own pull request
	// (prTask), so a claim of #12 is this pull request's claim too.
	for _, n := range github.PartOf(pd.Body) {
		out = append(out, "#"+strconv.Itoa(n))
	}
	out = append(out, github.FixedTasks(pd.Body)...)
	return append(out, trackerRefs(pd.Body, out)...)
}

// trackerRefs is the refs body says it finishes (route.ClosingRefs) that
// aren't GitHub's "#N" and aren't among have already (case ignored), so a
// tracker's task ("Fixes LIN-482") is the pull request's task as "Fixes
// #12" is (#874). "#N" refs stay github.ClosedBy's, which skips a negated
// one ("doesn't fix #12"). Each is only a candidate: what counts is a claim
// of it ("Fixes the login bug" names "the", which nobody claimed).
func trackerRefs(body string, have []string) []string {
	seen := map[string]bool{}
	for _, t := range have {
		seen[strings.ToLower(t)] = true
	}
	var out []string
	for _, ref := range route.ClosingRefs(body) {
		if strings.HasPrefix(ref, "#") || seen[strings.ToLower(ref)] {
			continue
		}
		seen[strings.ToLower(ref)] = true
		out = append(out, ref)
	}
	return out
}

// textBuilders is who built pull request pd by its text alone (#481): the
// makers of the keys that claimed its tasks (prTasks; a connector
// session's own account), and always its author, with the claims of pd's
// tasks it found (claims). Decisions use prBuildersOf, which also finds
// the claims on the files it changes: a caller that knows pd's files counts the pull request linked
// by its text only through the claims among them that cover one of those
// files (#1990). Claims are read from the recent events and the saved
// event log; without the log it is errNoHistory (errNoDatabase on a
// server without a database), never "nobody".
func (s *Server) textBuilders(ctx context.Context, repo string, pd github.PullDetail) (b builders, claims []events.Event, err error) {
	b = builders{ids: map[int64]bool{}, logins: map[string]bool{}}
	b.add(pd.User.ID, pd.User.Login)
	tasks := prTasks(pd)
	if len(tasks) == 0 {
		return b, nil, nil
	}
	is := map[string]bool{}
	for _, t := range tasks {
		is[strings.ToLower(strings.TrimSpace(t))] = true
	}
	claim := func(e events.Event) {
		if e.Kind != events.ClaimGranted || !is[strings.ToLower(strings.TrimSpace(e.Task))] {
			return
		}
		b.addClaim(e.MakerID, e.Maker, e.Agent)
		claims = append(claims, e)
	}
	for _, e := range s.Events.Recent(repo, 2000) {
		claim(e)
	}
	if s.TaskClaims == nil {
		return b, claims, errNoDatabase
	}
	saved, err := s.TaskClaims(ctx, repo, tasks)
	if err != nil {
		if s.approveLimits().history.allow(repo, s.Now()) {
			s.Log.Warn("claim history unavailable; approvals through Mergepace don't count", "repo", repo, "err", err)
		}
		return b, claims, errNoHistory
	}
	for _, e := range saved {
		claim(e)
	}
	return b, claims, nil
}

// textLinks says whether one of claims (textBuilders) links a pull request
// changing files by its text (#1990): its paths are known and cover one of
// them. A claim without its paths doesn't link by its text: one Recent read
// back from the database (it reads no paths; the same claim from
// TaskClaims carries them, #2110), or one saved before paths were kept
// (#1634). The claims on the files find it if it covers them: stricter.
func textLinks(claims []events.Event, files []string) bool {
	for _, e := range claims {
		if e.Paths != "" && events.CoversAny(e.Paths.List(), files) {
			return true
		}
	}
	return false
}

// addClaim adds the maker of a claim (account ID and login) and, for a
// session named "login/name" (a connector session, or a key owner's name),
// that login, whoever's key it was.
// A claim that names no one (no maker ID, no maker login and no "login/"
// in its session's name, as a claim through the server-wide access key)
// makes the builders unknown (#1634): it may be anyone's, so no one's
// approval through Mergepace can be told apart from its builder's.
func (b *builders) addClaim(makerID int64, maker, agent string) {
	named := false
	b.noID = b.noID || makerID <= 0
	if makerID > 0 || strings.TrimSpace(maker) != "" {
		b.add(makerID, maker)
		named = true
	}
	if login, _, ok := strings.Cut(strings.TrimSpace(agent), "/"); ok && strings.TrimSpace(login) != "" {
		b.add(0, login)
		named = true
	}
	if !named {
		b.unknown = true
	}
}

// builtFrom is what tells who built a pull request (prBuildersOf): the
// pull request, the files it changes (partial: GitHub listed only some, at
// most 3,000), whether an agent opened it (replay.IsAgent), and how long a
// claim lasts in its repository (cfg.Leases.TTLMinutes; zero: the longest
// a claim may last).
type builtFrom struct {
	pd       github.PullDetail
	files    []string
	partial  bool
	agent    bool
	claimFor time.Duration
}

// builtFromPull reads what prBuildersOf needs about pd beyond what the
// caller has: the files it changes. cfg is the repository's settings.
func (s *Server) builtFromPull(ctx context.Context, repo string, pd github.PullDetail, cfg config.Config) (builtFrom, error) {
	owner, name, _ := strings.Cut(repo, "/")
	// The base commit too, as the merge decision reads it (prFactsWith):
	// a removed file is looked up there, not taken for a submodule.
	changes, err := pullReads(s, repo).PullChangesAt(ctx, owner, name, pd.Number, pd.Head.SHA, pd.Base.SHA)
	if err != nil {
		return builtFrom{}, err
	}
	return builtFrom{pd: pd, files: changes.Files, partial: changes.Entries < pd.ChangedFiles, agent: pullByAgent(pd, cfg), claimFor: claimFor(cfg)}, nil
}

// pullByAgent says whether an agent opened pd under cfg (replay.IsAgent):
// a fork's branch never is.
func pullByAgent(pd github.PullDetail, cfg config.Config) bool {
	return replay.IsAgent(pd.Author(), cfg)
}

// prBuildersOf is who built the pull request f.pd under review.other_person
// (#481, #1634): the people textBuilders finds from its text, and the makers
// of every claim that covered one of the files it changes (events.Covers)
// and was active at some time from one claim length before it was opened
// until now: claims held now, the claims this copy recorded, and the saved
// event log (events.Log.ClaimsOn). Claims are exclusive, so these are the
// claims of its work. Its builders are unknown (builders.unknown) when
// GitHub didn't list all its files (the makers of the claims on the files
// it did list are still builders), or when it is an agent's and no claim
// links to it, by files or by text (a claim of one of its tasks counts
// only when it covers one of its files, #1990). A claim history that is
// missing is errNoDatabase, one that can't be read errNoHistory, never
// "nobody", even when GitHub listed only some files; one with too many
// claims to read is errTooManyClaims.
// For a pull request on another code host, see buildersElsewhere.
func (s *Server) prBuildersOf(ctx context.Context, repo string, f builtFrom) (builders, error) {
	if src := sourceElsewhere(s.Router, repo); src != nil {
		return buildersElsewhere(ctx, s, repo, src, f)
	}
	return buildersHere(ctx, s, repo, f)
}

// builtElsewhere tells who built a change on another host (hostsource.Repo).
type builtElsewhere interface {
	BuiltBy(ctx context.Context, number int, users []int64) (hostsource.Built, error)
}

// buildersElsewhere is prBuildersOf on another code host. Who made the change
// there and who claimed its work here are matched by the sign-ins they linked.
// What can't be told counts for nobody.
func buildersElsewhere(ctx context.Context, s *Server, repo string, src route.Source, f builtFrom) (builders, error) {
	r, ok := src.(builtElsewhere)
	if !ok {
		return builders{ids: map[int64]bool{}, logins: map[string]bool{}, there: map[string]bool{}, unknown: true, thereUnknown: true}, nil
	}
	f.pd.User.ID, f.pd.User.Login = 0, "" // an account there
	b, err := buildersHere(ctx, s, repo, f)
	if err != nil {
		return b, err
	}
	built, err := r.BuiltBy(ctx, f.pd.Number, slices.Sorted(maps.Keys(b.ids)))
	if err != nil {
		return b, err
	}
	for _, id := range built.Users {
		b.ids[id] = true
	}
	b.there = map[string]bool{}
	for _, l := range built.Logins {
		b.there[strings.ToLower(l)] = true
	}
	// Not b.unknown: as on the main host, a review there still counts for a
	// change that no claim leads to.
	b.thereUnknown = built.Unknown || built.Unlinked || b.noID
	b.unknown = b.unknown || built.Unknown || b.noID
	return b, nil
}

// buildersHere is prBuildersOf by the claims, and who opened f.pd.
func buildersHere(ctx context.Context, s *Server, repo string, f builtFrom) (builders, error) {
	b, claims, err := s.textBuilders(ctx, repo, f.pd)
	if err != nil {
		return b, err
	}
	if f.partial {
		// The makers of the claims on the files GitHub did list are
		// builders too (#1990); who else built it can't be told, so it
		// stays unknown. When those claims can't be read either (or there
		// is no database), nothing is decided (fail closed, #2124): a
		// builder's own GitHub review mustn't count for want of knowing
		// it built the pull request.
		if _, err := s.fileBuilders(ctx, repo, f, &b); err != nil {
			return b, err
		}
		b.unknown = true
		return b, nil
	}
	linked, err := s.fileBuilders(ctx, repo, f, &b)
	if err != nil {
		return b, err
	}
	if textLinks(claims, f.files) {
		linked = true
	}
	if f.agent && !linked {
		b.unknown = true
	}
	return b, nil
}

// fileBuilders adds to b the makers of every claim that covered one of
// f.files and was active from one claim length (the longest a claim may
// last, or longer under f.claimFor) before f.pd was opened until now
// (prBuildersOf), and says whether there was one (linked).
func (s *Server) fileBuilders(ctx context.Context, repo string, f builtFrom, b *builders) (linked bool, err error) {
	now := s.Now()
	// The longest a claim may last, or the claim length in force if
	// longer: the length may have been shortened since f.pd was opened, and
	// a claim taken under the old one must still be found (stricter).
	length := max(f.claimFor, time.Duration(settings.MaxClaimMinutes)*time.Minute)
	from := openedAt(f.pd, now).Add(-length)
	if s.Router != nil && s.Router.Leases != nil {
		held, err := s.Router.Leases.ReadActive(repo, now)
		if err != nil {
			if s.approveLimits().history.allow(repo, now) {
				s.Log.Warn("claims unavailable; approvals through Mergepace don't count", "repo", repo, "err", err)
			}
			return linked, errNoHistory
		}
		for _, l := range held {
			if events.CoversAny(l.Paths, f.files) {
				id, login := s.holderMaker(l)
				b.addClaim(id, login, l.Agent)
				linked = true
			}
		}
	}
	// This copy's claims, with their paths, and how they ended. Claims
	// Recent read back from the database carry no paths (it doesn't read
	// them) and are left out here: ClaimsOn reads them with theirs.
	var mine []events.Event
	for _, e := range s.Events.Recent(repo, 2000) {
		if e.Kind != events.ClaimGranted || e.Paths != "" {
			mine = append(mine, e)
		}
	}
	for _, e := range events.ActiveClaims(mine, from, now) {
		if events.CoversAny(e.Paths.List(), f.files) {
			b.addClaim(e.MakerID, e.Maker, e.Agent)
			linked = true
		}
	}
	saved, err := s.Events.ClaimsOn(ctx, repo, f.files, from, now)
	if errors.Is(err, events.ErrTooManyClaims) {
		return linked, errTooManyClaims
	}
	if errors.Is(err, events.ErrNoSavedClaims) {
		return linked, errNoDatabase
	}
	if err != nil {
		if s.approveLimits().history.allow(repo, now) {
			s.Log.Warn("claim history unavailable; approvals through Mergepace don't count", "repo", repo, "err", err)
		}
		return linked, errNoHistory
	}
	for _, e := range saved {
		b.addClaim(e.MakerID, e.Maker, e.Agent)
		linked = true
	}
	return linked, nil
}

// openedAt is when pull request pd was opened (its created_at), or now if
// GitHub gives a later time. Unknown (GitHub didn't say) is the earliest
// time: every saved claim is read, finding more claims, never fewer
// (stricter; too many to read is errTooManyClaims).
func openedAt(pd github.PullDetail, now time.Time) time.Time {
	if pd.CreatedAt.After(now) {
		return now
	}
	return pd.CreatedAt
}

// claimFor is how long a claim lasts under cfg (the claim length in
// force), or zero when it doesn't say.
func claimFor(cfg config.Config) time.Duration {
	if cfg.Leases.TTLMinutes <= 0 {
		return 0
	}
	return time.Duration(cfg.Leases.TTLMinutes) * time.Minute
}

// maxSessionChecks bounds the claim-history lookups for one decision.
const maxSessionChecks = 20
