package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
)

// binding ties an approval to what it came through: an access key (the
// token's nonce, approvals.SharedToken for the server-wide access key, and
// its maker's account ID), or a connector session (connector: no nonce,
// maker is the signed-in account's ID, #1633). group is the key the
// self-review rule counts it as (agenttoken.Claims.SelfKey: its setup group,
// a start key's worker key, or nonce; "" means nonce).
type binding struct {
	nonce string
	maker int64
	group string
	// grouped: the key belongs to a setup group of several keys
	// (agenttoken.Claims.Group), so group is that group.
	grouped bool
	// connector: a connector session of the account maker.
	connector bool
	// start: a start key's own start ID; "" for any other key or a
	// connector session. worker: nonce is a worker key's own (the key was
	// used directly). login: the maker's GitHub login ("" when unknown).
	// They say which starts are the binding's own (startIsBinding).
	// No route hands approve or the hand-out a worker key's binding today
	// (the API refuses a worker key there, #2205); worker is kept so
	// startIsBinding decides as startKnown does for agents seen, which
	// worker keys do call (#1841), and startNameRefusal doesn't exempt it.
	start  string
	worker bool
	login  string
}

// self is the key the self-review rule checks b by: a connector session's
// is its account's holder ("account:<id>"), as its claims record it.
func (b binding) self() string {
	if b.connector {
		return lease.AccountHolder(b.maker)
	}
	if b.group != "" {
		return b.group
	}
	return b.nonce
}

// connectorBinding is the binding of a connector session in ctx: the
// signed-in person's account. binding{} when ctx has none (not a connector
// call), or the sign-in has no account ID.
func connectorBinding(ctx context.Context) binding {
	if u := mcpUser(ctx); u != nil && u.ID > 0 {
		return binding{maker: u.ID, connector: true, login: u.Login}
	}
	return binding{}
}

// namedStart is the start an agent name ends with (#2146), read at most
// once (readStart) by the checks of one approval or hand-out, which each
// need it: startNameRefusal and reviewedSince.
type namedStart struct {
	id    string // the name's start ID; "" when it has none
	done  bool
	st    launcher.Start
	found bool
	err   error
}

// newNamedStart is agent's start, not read yet.
func newNamedStart(agent string) *namedStart {
	_, id, _ := launcher.StartIDFromAgent(strings.TrimSpace(agent))
	return &namedStart{id: id}
}

// knownStart is a start already read (as the hand-out's reviewerStart
// reads it), so it isn't read again.
func knownStart(st launcher.Start) *namedStart {
	return &namedStart{id: st.ID, done: true, st: st, found: true}
}

// read reads the start once (readStart), giving the same answer after.
func (n *namedStart) read(ctx context.Context, s *Server, repo string) (launcher.Start, bool, error) {
	if !n.done {
		n.st, n.found, n.err = s.readStart(ctx, repo, n.id)
		n.done = true
	}
	return n.st, n.found, n.err
}

// readStart reads repo's start id as saved now (not remembered, as startOf
// is: whom it was answered to can change when its run calls in), at any
// age, as a call-in reads it (callInStart, #1841): a reviewer run longer
// than findStart's window keeps its start.
//
// It may compare the ID by exact case (store.DB.Start) where the
// hand-out's reviewerStart compares any case (#2205): both get the ID
// from launcher.StartIDFromAgent, which lowers it, and Mergepace makes
// every start ID in lower case (launcher.NewStartID), so they find the
// same start. reviewerStart's any-case match only keeps it from depending
// on that; neither finds a start the other doesn't.
func (s *Server) readStart(ctx context.Context, repo, id string) (launcher.Start, bool, error) {
	return s.callInStart(ctx, repo, id, s.Now())
}

// startIsBinding reports whether start st was made for the run approving
// through b (#2067), as startIsRuns decides it (startKnown decides the
// same for an agent seen). An owner that can't be read doesn't match (fail
// closed), logged at most once a minute per repository.
func (s *Server) startIsBinding(ctx context.Context, repo string, st launcher.Start, b binding) bool {
	c := runCaller{start: b.start, who: usageFrom{login: b.login, id: b.maker}, holder: b.holder()}
	if b.worker {
		c.worker = b.nonce
	}
	ok, err := s.startIsRuns(ctx, st, c)
	if err != nil {
		if s.approveLimits().starts.allow(repo, s.Now()) {
			s.Log.Warn("couldn't read whose start an approval names; counting the base change", "repo", repo, "start", st.ID)
		}
		return false
	}
	return ok
}

// runCaller is who asks about a start (startIsRuns): the start ID of a
// start key, the nonce of a worker key used directly, the caller's
// account (login and ID; none for the server-wide key), and the caller's
// holder as start_info binds a start to it (launcher.Start.BoundTo:
// lease.AccountHolder for a connector session, "token:<nonce>" for a key;
// "" when it has none, #2076).
type runCaller struct {
	start  string
	worker string
	who    usageFrom
	holder string
}

// keyHolder is the holder start_info binds a start to when an access or
// worker key with nonce takes it ("token:<nonce>", as the API's holder
// is); "" without a nonce.
func keyHolder(nonce string) string {
	if nonce == "" {
		return ""
	}
	return "token:" + nonce
}

// holder is b's holder as start_info would bind a start to it
// (runCaller.holder): a connector session's account holder, else its
// key's ("token:<nonce>"). "" for the server-wide access key and a
// binding with neither, so a bound start never matches it (fail closed).
func (b binding) holder() string {
	switch {
	case b.connector:
		if b.maker <= 0 {
			return ""
		}
		return lease.AccountHolder(b.maker)
	case b.nonce == approvals.SharedToken:
		return ""
	}
	return keyHolder(b.nonce)
}

// startIsRuns reports whether start st was made for c's run, the one rule
// approvals (startIsBinding) and agents seen (startKnown) decide by
// (#1841): a start key only for its own start (nothing else of st is
// read, so st may hold only its ID); else a worker key the start was
// answered to (launcher.Start.Holder), or the account that owns the start
// (startOwner: the account its run called in as, else its launcher's
// runs_as), compared as runOwner.is does. A caller with no account matches
// no owner. Once start_info has bound st (launcher.Start.BoundTo, #2076),
// a caller without a start key matches only when, besides that, its own
// holder (runCaller.holder) is the one st is bound to: another key or
// connector session of the same account is another run. A holder or
// BoundTo that can't be compared (either "") doesn't match. err is an
// owner that can't be read; the callers count it as no (fail closed).
func (s *Server) startIsRuns(ctx context.Context, st launcher.Start, c runCaller) (bool, error) {
	if c.start != "" {
		return strings.EqualFold(c.start, st.ID), nil
	}
	if st.BoundTo != "" && (c.holder == "" || c.holder != st.BoundTo) {
		return false, nil
	}
	if c.worker != "" && st.Holder == c.worker {
		return true, nil
	}
	if c.who.login == "" && c.who.id == 0 {
		return false, nil
	}
	owner, err := s.startOwner(ctx, st)
	if err != nil {
		return false, err
	}
	return owner.login != "" && owner.is(c.who), nil
}

// keyMakers reads, in one batch (Registry.GetMany), the access keys of
// list's approvals made before their maker's account ID was stored
// (MakerID 0), so mergepaceApprovalsOn can name their makers without one
// database read per approval. A key that can't be read (the database is
// down, or past agenttoken.MaxGetMany) is missing from the answer: its
// maker is unknown, which fails closed.
func (s *Server) keyMakers(ctx context.Context, list []approvals.Approval) map[string]agenttoken.Issued {
	keys, _ := s.readKeyMakers(ctx, list)
	return keys
}

// readKeyMakers is keyMakers with the read's error
// (agenttoken.ErrKeysUnread), so "not found" and "couldn't read" can be
// told apart (#1704).
func (s *Server) readKeyMakers(ctx context.Context, list []approvals.Approval) (map[string]agenttoken.Issued, error) {
	if s.Issued == nil {
		return nil, nil
	}
	var nonces []string
	for _, a := range list {
		if a.Bound() && a.MakerID == 0 && a.Counts() && !(s.App != nil && a.TokenNonce == approvals.SharedToken) {
			nonces = append(nonces, a.TokenNonce)
		}
	}
	if len(nonces) == 0 {
		return nil, nil
	}
	return s.Issued.ReadMany(ctx, nonces)
}

// throughKey reports whether a was made through an access key the key list
// (agenttoken.Registry) holds: bound, but not through the server-wide
// access key, a CI job's start key or a reviewer's approval key (bound to
// their launcher, "ci:…" or "launcher:…": throughLauncher).
func throughKey(a approvals.Approval) bool {
	return a.Bound() && a.TokenNonce != approvals.SharedToken && throughLauncher(a) == ""
}

// nonceLauncher is the launcher ID in a binding's nonce ("ci:<id>" or
// "launcher:<id>"), "" for any other.
func nonceLauncher(nonce string) string {
	for _, p := range []string{agenttoken.CIParentPrefix, agenttoken.LauncherParentPrefix} {
		if id, ok := strings.CutPrefix(nonce, p); ok {
			return id
		}
	}
	return ""
}

// approvalKeys reads the access keys behind list's approvals (throughKey):
// those made before makers' account IDs were stored (as keyMakers reads
// them) and the rest, agenttoken.MaxGetMany at a time
// (readKeysInChunks), so a commit with approvals through many keys isn't
// left unchecked only because there were many (#2205). A key that can't
// be read is missing from the answer, which fails closed; err
// (agenttoken.ErrKeysUnread) says some couldn't be read, as opposed to
// not found.
func (s *Server) approvalKeys(ctx context.Context, list []approvals.Approval) (map[string]agenttoken.Issued, error) {
	if s.Issued == nil {
		return nil, nil
	}
	var nonces []string
	for _, a := range list {
		switch {
		case !a.Counts() || !a.Bound():
		case a.MakerID == 0 && !(s.App != nil && a.TokenNonce == approvals.SharedToken):
			nonces = append(nonces, a.TokenNonce) // keyMakers' (its maker named by the key)
		case a.MakerID != 0 && throughKey(a):
			nonces = append(nonces, a.TokenNonce)
		}
	}
	if len(nonces) == 0 {
		return nil, nil
	}
	keys, unread := s.readKeysInChunks(ctx, nonces)
	if len(unread) > 0 {
		// Counted, never named: a nonce is a key's secret part.
		return keys, fmt.Errorf("%w (%d)", agenttoken.ErrKeysUnread, len(unread))
	}
	return keys, nil
}

// tokenBinding is the binding of an approval sent with the request's access
// key, after checking the key may approve on repo. The server-wide access key binds
// to approvals.SharedToken, and can't approve at all with the GitHub App
// (sharedOnApp). An access key binds as keyBinding says, its maker's write
// access asked fresh (makerWrites). Refusals are written to w.
func (s *Server) tokenBinding(w http.ResponseWriter, r *http.Request, repo string) (binding, bool) {
	if s.sharedOnApp(r) {
		writeErr(w, http.StatusForbidden, "The server-wide access key (MERGEPACE_API_TOKEN) can't approve pull requests on this server, since it works on every installed repository. Approve with an access key made on the Agents tab of "+repo+".")
		return binding{}, false
	}
	if scope(r) == "" {
		return binding{nonce: approvals.SharedToken}, true
	}
	c, err := s.Tokens.Check(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), s.Now())
	if err != nil {
		writeErr(w, http.StatusUnauthorized, msgKeyInvalid)
		return binding{}, false
	}
	return s.keyBinding(w, r, repo, c, s.makerWrites)
}

// msgKeyInvalid refuses an approval sent with a key that isn't valid.
const msgKeyInvalid = "This access key isn't valid. Make a new one on the repository's Agents tab."

// keyBinding is the binding of an approval sent with the checked access
// key c. An access key binds to its nonce and its maker's account ID, and
// its maker must have write access to repo now (writes: makerWrites asks
// fresh, not from the cache; handOutBinding may remember its answer for a
// few seconds). A key with a maker but no account ID (made before
// approvals were bound), or without a maker while sign-in is on, can't
// approve. A CI job's start key (FromCI) binds to its launcher, and can't
// approve while sign-in is on. Refusals are written to w.
func (s *Server) keyBinding(w http.ResponseWriter, r *http.Request, repo string, c agenttoken.Claims, writes func(http.ResponseWriter, *http.Request, string, agenttoken.Claims) bool) (binding, bool) {
	if c.FromCI() {
		// A CI job's start key: nobody pasted a key, the launcher started
		// the run. Its approvals count as the launcher's (all its starts
		// are one reviewer). With sign-in on, the person who added the
		// launcher would vouch for them; until that is checked, they don't
		// count (fail closed).
		if s.Auth != nil {
			writeErr(w, http.StatusForbidden, "Approvals through a CI start key don't count yet with sign-in on: nobody's write access stands behind them. The CI job can still review and comment; a person, or a reviewer agent with an access key made on the repository's Agents tab, approves.")
			return binding{}, false
		}
		// No sign-in: whoever runs the server added the launcher.
		return binding{nonce: c.Parent, start: keyStart(c)}, true
	}
	if c.FromLauncher() {
		// A reviewer start's approval key (#2375) is bound to a connector
		// account, which a bare key can't show (the API refuses it before
		// this; refused here too, fail closed).
		writeErr(w, http.StatusForbidden, msgApprovalKeyConnectorOnly)
		return binding{}, false
	}
	if c.By == "" {
		if s.Auth != nil {
			writeErr(w, http.StatusForbidden, "This access key was made without sign-in, so nobody vouches for its approvals. Make a new access key on the repository's Agents tab to approve through it.")
			return binding{}, false
		}
		// No sign-in: whoever runs the server made it.
		return binding{nonce: c.Nonce, group: c.SelfKey(), grouped: c.Group != "", start: keyStart(c), worker: c.Kind == agenttoken.KindWorker}, true
	}
	if c.ID == 0 {
		writeErr(w, http.StatusForbidden, "This access key was made before approvals were tied to whoever made it. Make a new access key on the repository's Agents tab to approve through it.")
		return binding{}, false
	}
	if !writes(w, r, repo, c) {
		return binding{}, false
	}
	// A start key approves as its worker key: however many starts it
	// runs, one worker key counts as one reviewer.
	if c.Kind == agenttoken.KindStart {
		return binding{nonce: c.Parent, maker: c.ID, group: c.SelfKey(), grouped: c.Group != "", start: keyStart(c), login: c.By}, true
	}
	return binding{nonce: c.Nonce, maker: c.ID, group: c.SelfKey(), grouped: c.Group != "", worker: c.Kind == agenttoken.KindWorker, login: c.By}, true
}

// msgApprovalKeyConnectorOnly refuses a reviewer start's approval key
// sent to the API (#2375).
const msgApprovalKeyConnectorOnly = "This approval key works only through the Mergepace connector: send it as key to approve_pr and can_merge from the run start_info gave it to."

// launcherKeyBinding is the binding of an approval sent with c, a reviewer
// start's approval key (agenttoken.Claims.FromLauncher, #2375), after
// checking what makes it count as the design's reviewer key
// (docs/design/launch, "Keys and roles"): it is a reviewer key for repo;
// its start is a reviewer start of its launcher whose run hasn't ended,
// made less than StartInfoWindow ago, and no run with that start took a
// task (startClaimed); the launcher still exists and starts reviewers;
// account, the connector account sending it, is the account the key was
// made for (Claims.RunAs) and the account the launcher runs as now (read
// now, so a changed runs_as stops the key), and the start's run, if it
// called in, called in as it. While sign-in or the App is on, it needs a maker (the person who
// added the launcher), whose write access the caller checks. It binds to
// the launcher ("launcher:<id>", as a CI job's start key binds to its CI
// launcher), so all of one launcher's reviewer starts count as one
// reviewer, with the launcher's maker as maker (review.other_person). A
// start or launcher that can't be read refuses (fail closed). Refusals
// never hold the key.
func (s *Server) launcherKeyBinding(ctx context.Context, repo string, c agenttoken.Claims, account int64) (binding, error) {
	retry := &approveError{"Mergepace can't check your start just now, so it can't take the approval. Try again in a minute."}
	ended := &approveError{"This approval key's run has ended, so it can't approve any more. Stop; Mergepace starts another reviewer."}
	switch {
	case !c.FromLauncher() || c.Role != agenttoken.RoleReviewer || c.Start == "":
		return binding{}, &approveError{"This isn't a reviewer's approval key: send only the approval_key start_info gave this run."}
	case !strings.EqualFold(c.Repo, repo):
		return binding{}, &approveError{"This approval key works only on " + c.Repo + "."}
	case (s.Auth != nil || s.App != nil) && (strings.TrimSpace(c.By) == "" || c.ID == 0):
		return binding{}, &approveError{"Nobody's write access stands behind this approval key, so its approvals don't count. Stop; a person approves."}
	case account <= 0 || c.RunAs <= 0 || c.RunAs != account:
		return binding{}, errOtherAccountsKey
	}
	lid := strings.TrimPrefix(c.Parent, agenttoken.LauncherParentPrefix)
	st, found, err := s.readStart(ctx, repo, c.Start)
	switch {
	case err != nil:
		return binding{}, retry
	case !found || st.Role != launcher.RoleReviewer || st.LauncherID != lid:
		return binding{}, ended
	case !st.Ended.IsZero() || !s.Now().Before(st.At.Add(launcher.StartInfoWindow)):
		return binding{}, ended
	case st.MCPID != 0 && st.MCPID != account:
		return binding{}, errOtherAccountsKey
	}
	claimed, err := s.startClaimed(ctx, repo, c.Start)
	if err != nil {
		return binding{}, retry
	}
	if claimed {
		return binding{}, &approveError{fmt.Sprintf("A run with start %s took a task, so it can't approve pull requests. Stop; Mergepace starts a reviewer.", c.Start)}
	}
	l, found, err := s.findLauncher(ctx, repo, lid)
	switch {
	case err != nil:
		return binding{}, retry
	case !found || !slices.Contains(l.Serves(), launcher.RoleReviewer):
		return binding{}, &approveError{"The launcher that started this run was removed, or no longer starts reviewers, so its approval key doesn't work any more. Stop."}
	case strings.TrimSpace(l.RunsAs) == "":
		return binding{}, errOtherAccountsKey
	}
	switch acct := s.launcherAccount(ctx, l); {
	case acct == runsAsUnread:
		return binding{}, retry
	case acct <= 0 || acct != account:
		return binding{}, errOtherAccountsKey
	}
	return binding{nonce: c.Parent, maker: c.ID, group: c.SelfKey(), start: c.Start, login: c.By}, nil
}

// errOtherAccountsKey refuses an approval key sent by another account than
// the one its launcher runs as (#2375).
var errOtherAccountsKey = &approveError{"This approval key belongs to another account's run. Approve only with the key your own start_info gave you."}

// mcpApprovalKey is the binding of an approval or hand-out through the
// connector sent with key, the approval_key start_info gave a reviewer
// run (#2375), and the agent name the approval is stored under: agent
// (the connector's "login/name") must end with the key's start ID, the
// stored name is the launcher's own (agentname.OfLauncher: "reviewer@<launcher
// ID>-s-…", #2879), and it carries the key's maker instead of the connector login,
// as an approval through the API carries its key's maker (approverName),
// so the maker's write access is checked on it. launcherKeyBinding checks
// the rest; the maker's write access is asked fresh. Refusals never hold
// the key.
func (s *Server) mcpApprovalKey(ctx context.Context, repo, agent, key string) (binding, string, error) {
	if s.Tokens == nil || s.Issued == nil {
		return binding{}, "", errNoApprovalKeys
	}
	c, err := s.Issued.CheckContext(ctx, s.Tokens, strings.TrimSpace(key), s.Now())
	if err != nil {
		refusal := approvalKeyRefusal(err)
		// Why, never the key: a refusal that names no reason can't be
		// told apart afterwards (#6027).
		if s.Log != nil {
			s.Log.Info("approval key refused", "repo", repo, "agent", agent, "why", err.Error())
		}
		return binding{}, "", refusal
	}
	_, bare, _ := strings.Cut(strings.TrimSpace(agent), "/")
	if _, id, ok := launcher.StartIDFromAgent(bare); !ok || !strings.EqualFold(id, c.Start) {
		return binding{}, "", &approveError{"With an approval key, your agent name must end with your start's ID (from the message that started you), e.g. reviewer-a-" + c.Start + "."}
	}
	var account int64
	if u := mcpUser(ctx); u != nil {
		account = u.ID
	}
	if account == 0 {
		return binding{}, "", errNoAccount
	}
	b, err := s.launcherKeyBinding(ctx, repo, c, account)
	if err != nil {
		return binding{}, "", err
	}
	// Stored under the launcher's own stable name (#2879): the runs of
	// one launcher keep one name and count as one reviewer, as their
	// binding already does, and a run of another launcher that took the
	// same name is another reviewer.
	lid := strings.TrimPrefix(c.Parent, agenttoken.LauncherParentPrefix)
	login, _, _ := strings.Cut(strings.TrimSpace(agent), "/")
	if c.By != "" {
		login = c.By
	}
	// claimedUnder checks the claims of the name as typed too
	// (agentname.Plain).
	name := login + "/" + agentname.OfLauncher(bare, lid)
	if c.By == "" {
		return b, name, nil
	}
	ok, err := s.hasWrite(ctx, repo, c.By, c.ID)
	if err != nil {
		// The key may well work: a refusal of this run while GitHub
		// doesn't answer holds no launcher (#3144).
		s.noteKeyUnanswered(repo, c.Start)
		return binding{}, "", &approveError{"Couldn't check with GitHub whether " + c.By + ", who added the launcher, still has write access. Try again in a minute."}
	}
	if !ok {
		return binding{}, "", &approveError{fmt.Sprintf("%s added the launcher that started this run and no longer has write access to %s, so its approvals don't count. Stop; a person approves.", c.By, repo)}
	}
	return b, name, nil
}

// errNoApprovalKeys refuses an approval key on a server that keeps no
// keys (no MERGEPACE_TOKEN_KEY, or no list of keys made).
var errNoApprovalKeys = &approveError{"This server doesn't keep approval keys, so it can't take one. Approve without key; if that's refused too, say so on the pull request."}

// approvalKeyRefusal is the refusal of an approval key that
// Registry.CheckContext refused with err: its real reason and what to do
// next (#6027). Every reason refuses (fail closed); only the words differ.
func approvalKeyRefusal(err error) *approveError {
	switch {
	case errors.Is(err, agenttoken.ErrNotRead) || errors.Is(err, agenttoken.ErrUnavailable):
		// Also the repository's ID that can't be read just now (notYet).
		return &approveError{"Mergepace can't check approval keys just now. Try again in a minute, with the same key."}
	case errors.Is(err, agenttoken.ErrMalformed) || errors.Is(err, agenttoken.ErrSignature):
		return &approveError{"This isn't the approval key start_info gave this run: it was changed or cut short on the way. Send it again exactly as start_info gave it, in full."}
	case errors.Is(err, agenttoken.ErrExpired):
		return &approveError{fmt.Sprintf("This approval key's run is over (a reviewer run gets %d hours from its start), so it can't approve any more. Stop; Mergepace starts another reviewer.", int(launcher.StartInfoWindow.Hours()))}
	case errors.Is(err, agenttoken.ErrNotListed):
		// Before ErrCancelled, which it also matches.
		return &approveError{"Mergepace has no record of this approval key, so it can't take it. Say so on the pull request and stop; a person or another reviewer approves."}
	case errors.Is(err, agenttoken.ErrCancelled):
		return &approveError{"This approval key was cancelled (its run was ended, or its launcher removed), so it can't approve any more. Stop; Mergepace starts another reviewer."}
	case errors.Is(err, agenttoken.ErrReplaced), errors.Is(err, agenttoken.ErrOtherRepo):
		return &approveError{"This approval key is for another repository than this one. Send it only on the repository whose start gave it."}
	}
	return &approveError{"Mergepace couldn't take this approval key. Send it again exactly as start_info gave it; if it's refused again, say so on the pull request and stop."}
}

// keyStart is c's own start ID when c is a start key, else "".
func keyStart(c agenttoken.Claims) string {
	if c.Kind == agenttoken.KindStart {
		return c.Start
	}
	return ""
}
