package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agentswitch"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot/presses"
	"github.com/mergepace/mergepace/internal/wording"
)

// The launcher API: add, list, pause, resume and remove the ways Mergepace
// starts agents, before the Agents screen exists (dogfooding).
//
// Design: docs/design/launch/README.md ("Security", "Screens": "Until the
// UI screens are built, launchers can be added through the API", build
// order 1). Docs: docs/launchers/README.md.

// LauncherStore keeps launchers and their starts. *store.DB is one.
type LauncherStore interface {
	SaveLauncher(ctx context.Context, l launcher.Launcher) error
	DeleteLauncher(ctx context.Context, repo, id string) (bool, error)
	// RepoLaunchers returns one repository's launchers (any case of its
	// name), at most maxRepoLaunchers.
	RepoLaunchers(ctx context.Context, repo string) ([]launcher.Launcher, error)
	// SetLauncherBroken and SetLauncherPaused change only that field, so
	// two server copies can't undo each other's changes; ok is false when
	// repo has no launcher id (removed meanwhile). SetLauncherBroken's ok is
	// also false when the launcher already had that reason, so only one
	// server copy records the change.
	SetLauncherBroken(ctx context.Context, repo, id, reason string) (bool, error)
	SetLauncherPaused(ctx context.Context, repo, id string, paused bool) (bool, error)
	// SetLauncherTier changes only the launcher's tier.
	SetLauncherTier(ctx context.Context, repo, id, tier string) (bool, error)
	// SetLauncherRoles changes only the launcher's roles, and only while
	// it still serves from: ok is false when the launcher was removed or
	// its roles changed meanwhile, so "Your team" never saves the whole
	// launcher and undoes a pause or removal.
	SetLauncherRoles(ctx context.Context, repo, id string, from, to []launcher.Role) (bool, error)
	RecentStarts(ctx context.Context, repo string, since time.Time) ([]launcher.Start, error)
	// AddStart records a start before its request is sent; an ID the
	// repository already used gives store.ErrStartIDTaken.
	AddStart(ctx context.Context, s launcher.Start) error
	// SetStartOutcome records what a start's request answered.
	SetStartOutcome(ctx context.Context, repo, startID string, result launcher.Result, runID, detail string) (bool, error)
	// MarkCalledInBy records a start's first call-in; ok is false when
	// repo has no such start or it was already marked. login and id are
	// the connector session's login and account ID for a call through the
	// connector, "" and 0 through the API (Start.MCPLogin, #486, and
	// Start.MCPID, #796): the ID is kept so the start's usage follows the
	// account, not its login.
	MarkCalledInBy(ctx context.Context, repo, startID string, at time.Time, login string, id int64) (bool, error)
	// MarkStartEnded records that a start's run ended (it sent its final
	// usage report, #1939), so it stops counting as running; ok is false
	// when repo has no such start (any case of its ID) or it already ended.
	MarkStartEnded(ctx context.Context, repo, startID string, at time.Time) (bool, error)
	// StartTier is the tier of the launcher that made a start; ok is
	// false when the start or its launcher is gone.
	StartTier(ctx context.Context, repo, startID string) (tier string, ok bool, err error)
}

// RepoLaunchersByIDReader is a LauncherStore that also finds, by a
// repository's code host and ID, its launchers not paused, whatever name
// they are kept under (store.DB.RepoLaunchersByID): a page at a time, so
// a transfer pauses those it gives and reads again until it gives none,
// before anything moves. Launchers already paused are never in the list.
// An unknown host or ID gives launcher.ErrRepoIDUnknown. A store without it has a transfer look for
// them under the delivery's old and new names.
type RepoLaunchersByIDReader interface {
	RepoLaunchersByID(ctx context.Context, host, id string) ([]launcher.Launcher, error)
}

// LauncherAdder is a LauncherStore that adds a launcher without ever
// replacing one: an ID already used gives store.ErrLauncherIDTaken, and a
// repository already at maxRepoLaunchers gives store.ErrRepoLaunchersFull
// (checked with the insert, so two adds at once can't pass the cap).
// *store.DB is one. With a store that isn't, a new launcher is saved with
// SaveLauncher.
type LauncherAdder interface {
	AddLauncher(ctx context.Context, l launcher.Launcher) error
}

// setUpAgainRaced is the refusal when the launcher Set up again was to
// replace is already gone: another admin set it up again, or removed it.
const setUpAgainRaced = "Someone else set this connection up again since you opened this page. Reload to see it as it is."

// launcherDuplicate is the refusal when a launcher of the same kind and
// address was added meanwhile.
const launcherDuplicate = "A connection of this kind at this address was added since you opened this page. Reload to see it as it is."

// LauncherChecker is a LauncherAdder that also makes the checks of
// store.DB.AddLauncherChecked in the add's own transaction: no second
// launcher of the same kind and address (store.ErrLauncherDuplicate), and
// the launcher it replaces removed with it (store.ErrLauncherGone when
// already gone). *store.DB is one.
type LauncherChecker interface {
	AddLauncherChecked(ctx context.Context, l launcher.Launcher, replaces string) error
}

// LastStartsReader is a LauncherStore that reads each launcher's newest
// starts that count for its health (store.DB.LastStarts): launcherID ""
// reads every launcher of repo. *store.DB is one. With a store that isn't,
// the health check reads healthWindow of RecentStarts.
type LastStartsReader interface {
	LastStarts(ctx context.Context, repo, launcherID string, n int) ([]launcher.Start, error)
}

// StartRefusalNoter is a LauncherStore that keeps why start_info refused
// a start's run (store.DB.NoteStartRefused, #2447), so a launcher whose
// runs are all refused says why instead of "never called Mergepace".
// *store.DB is one. Without it, refusals aren't kept.
type StartRefusalNoter interface {
	NoteStartRefused(ctx context.Context, repo, startID string, why launcher.Refusal) (bool, error)
}

// maxRepoLaunchers is how many launchers one repository may have: the most
// RepoLaunchers returns (store's maxRepoLaunchers), so each one can be
// found to pause, remove or test.
const maxRepoLaunchers = 100

// ErrNoDatabase is what a LauncherStore returns while its database can't
// be reached: the routes answer 503.
var ErrNoDatabase = errors.New("the database can't be reached")

// launchDeps is what the launcher API needs (Server.Launch). Later launch
// steps add their fields here, not to Server.
type launchDeps struct {
	// Presses counts the forms that were refused and the pages that were
	// slow, for weak spots; nil where nothing is counted.
	Presses *presses.Counter
	// Store keeps the launchers; nil (no DATABASE_URL) turns the routes off.
	Store LauncherStore
	// Sealer seals the secrets; nil (no MERGEPACE_TOKEN_KEY) turns the
	// routes off.
	Sealer *secret.Sealer
	// Kinds are the launcher kinds that can be added; nil means the
	// package's registry (launcher.Register).
	Kinds *launcher.Registry

	// Agents is which agents whoever runs the server turned off for everyone
	// (#1721); nil (no database): none.
	Agents *agentswitch.Switches

	// Kick, when set, asks the dispatcher to run repo soon: called when a
	// launcher is added, resumed or tested, so new launchers are used at
	// once (repo has launchers now). nil while the dispatcher is off.
	Kick func(repo string)

	// KickIfLaunchers, when set, asks the dispatcher to run repo soon if it
	// has launchers: called on the webhook deliveries that change what the
	// dispatcher sees. A repository without launchers costs nothing. nil
	// while the dispatcher is off.
	KickIfLaunchers func(repo string)

	// Delivered, when set, notes that a webhook delivery about repo
	// arrived, whatever its kind, so the dispatcher's backstop knows
	// webhooks arrive for it (dispatch.Runner.Delivered). It runs nothing.
	// nil while the dispatcher is off.
	Delivered func(repo string)

	// Visited, when set, notes that a person opened repo's pages
	// (dispatch.Runner.Visited): a repository whose backstop stopped runs
	// once and starts again; any other reads and runs nothing.
	Visited func(repo string)

	// Held, when set, says why the dispatcher held work back in repo's
	// last run (dispatch.Runner.Held), for repo_status. nil while the
	// dispatcher is off.
	Held func(repo string) []dispatch.HeldReason
	// StartKindFiles, when set, starts one improver run (rule kind_files)
	// for repo that proposes which files the kind of work called kind reads,
	// when an admin picks "Ask one of your agents which files" on adding it
	// (dispatch.Runner.StartKindFiles). nil while the dispatcher is off: the
	// choice isn't offered then.
	StartKindFiles func(ctx context.Context, repo, kind string) (dispatch.SetupResult, error)

	// callIns matches agent calls to the starts that made them (callin.go).
	callIns callIns

	// agentLaunchers remembers the starts whose launcher is already noted
	// on their agent (noteAgentLauncher, agents.go).
	agentLaunchers noted
	// startLaunchers keeps each start's launcher, for holding the runs of
	// a launcher a pause holds (startLauncher, agents.go).
	startLaunchers startLaunchers

	// testNow runs a new launcher's test start before the add answers
	// (tests); off, it runs in the background.
	testNow bool

	// kicks counts the Kick calls that haven't returned; WaitBackground
	// waits for them (#6138).
	kicks sync.WaitGroup

	// running caches each repository's recent starts for the running-agents
	// list (repo.go).
	running runningCache
}

// kick asks the dispatcher to run repo, if it is on. WaitBackground waits
// for the call to return (#6138).
func (d *launchDeps) kick(repo string) {
	if d.Kick != nil {
		d.kicks.Add(1)
		defer d.kicks.Done()
		d.Kick(repo)
	}
}

// kickIfLaunchers asks the dispatcher to run repo when it is on and repo
// has launchers.
func (d *launchDeps) kickIfLaunchers(repo string) {
	if d.KickIfLaunchers != nil {
		d.kicks.Add(1)
		defer d.kicks.Done()
		d.KickIfLaunchers(repo)
	}
}

// delivered notes that a webhook delivery about repo arrived.
func (d *launchDeps) delivered(repo string) {
	if d.Delivered != nil {
		d.Delivered(repo)
	}
}

// visited notes that a person opened repo's pages.
func (d *launchDeps) visited(repo string) {
	if d.Visited != nil {
		d.Visited(repo)
	}
}

// StartAdded drops repo's cached running starts (repo.go) after a start
// was recorded (AddStart), so a start this server copy just made shows on
// the board at once, still pending, not after runningCacheTTL. Whatever
// records a start the board shows calls it after AddStart: the
// dispatcher's store (not wired yet, #823). Launcher test starts don't
// need it: the board never shows them.
func (s *Server) StartAdded(repo string) {
	s.Launch.running.reset(repo)
}

// CheckLaunchers checks repo's launchers after the dispatcher saved a
// start's result ("A start counts as working"): a launcher whose last
// starts never called in is saved as broken. Without the launcher store,
// or while its database can't be reached, it does nothing. It also drops
// repo's cached running starts (repo.go), so the start this server copy
// just made shows on the board at once, not after runningCacheTTL.
func (s *Server) CheckLaunchers(ctx context.Context, repo string) error {
	s.Launch.running.reset(repo)
	if s.Launch.Store == nil {
		return nil
	}
	if err := s.launcherHealth(ctx, repo, ""); err != nil && !errors.Is(err, ErrNoDatabase) {
		return err
	}
	return nil
}

func (d *launchDeps) kindFor(name string) (launcher.Kind, bool) {
	if d.Kinds != nil {
		return d.Kinds.KindFor(name)
	}
	return launcher.KindFor(name)
}

func (d *launchDeps) kinds() []string {
	if d.Kinds != nil {
		return d.Kinds.Kinds()
	}
	return launcher.Kinds()
}

// Messages.
const (
	launchersNoDB       = "Launchers are kept in the database. Set DATABASE_URL and restart Mergepace."
	launchersNoDBNow    = "Couldn't reach the database, where connections are kept. Nothing changed. Try again in 1 minute."
	launchersNoKey      = "Launcher secrets are sealed with MERGEPACE_TOKEN_KEY. Set it and restart Mergepace."
	launchersDeleting   = "This account's data is being deleted, so no connection can be added for it now. Add it again once that has finished."
	launchersOtherKey   = "Launchers can't be added for this workspace now: this server's MERGEPACE_TOKEN_KEY isn't the one its secrets' key was made with. Whoever runs the server: put the previous MERGEPACE_TOKEN_KEY back until the organization keys are re-wrapped with the new one."
	launchersAdminOnly  = "The launcher API takes only the server-wide access key. Repository admins add, test, pause and resume connections on Agents."
	launchersBadRepo    = `Send "repo" as owner/name, for example acme/app.`
	launcherBodyLimit   = 16 << 10
	launcherSecretBytes = 32
	// lastStartWindow is how far back the list looks for each launcher's
	// last start: start records are kept 30 days.
	lastStartWindow = 30 * 24 * time.Hour
	// launcherBy is who made a change, in the event log: the only one who
	// may for now.
	launcherBy = "server-wide access key"
)

// launcherRoutes registers the launcher API (called by apiRoutes).
func (s *Server) launcherRoutes(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/launchers", s.auth(s.launcherAPI(s.addLauncher)))
	mux.Handle("GET /api/v1/launchers", s.auth(s.launcherAPI(s.listLaunchers)))
	mux.Handle("DELETE /api/v1/launchers/{id}", s.auth(s.launcherAPI(s.removeLauncher)))
	mux.Handle("POST /api/v1/launchers/{id}/pause", s.auth(s.launcherAPI(s.pauseLauncher(true))))
	mux.Handle("POST /api/v1/launchers/{id}/resume", s.auth(s.launcherAPI(s.pauseLauncher(false))))
	mux.Handle("POST /api/v1/launchers/{id}/tier", s.auth(s.launcherAPI(s.setLauncherTier)))
	mux.Handle("POST /api/v1/launchers/{id}/test", s.auth(s.launcherAPI(s.testLauncher)))
	mux.Handle("POST /api/v1/launchers/{id}/set-up-again", s.auth(s.launcherAPI(s.setUpAgainAPI)))
	mux.Handle("POST /api/v1/launchers/settings", s.auth(s.launcherAPI(s.setStartBudget)))
	mux.Handle("POST /api/v1/launchers/pause-all", s.auth(s.launcherAPI(s.pauseAllStarts(true))))
	mux.Handle("POST /api/v1/launchers/resume-all", s.auth(s.launcherAPI(s.pauseAllStarts(false))))
	// "Resume starts" on the Merging page (pause.go): a page address, kept
	// here beside the API call it matches.
	mux.Handle("POST /r/{owner}/{name}/resume-starts", s.ui(s.resumeStartsPage))
	// "Use my account for the reviewer connections" on the Setup page
	// (#2908): more specific than the Setup page's other buttons
	// (/setup/{action}), so it wins.
	mux.Handle("POST /r/{owner}/{name}/setup/"+setupRunsAsMe, s.ui(s.reviewersRunAsMe))
	// Any other method on these addresses: 405 with Allow, like the other
	// API routes (the routes above are more specific, so they win).
	mux.HandleFunc("/api/v1/launchers", s.launcherMethods)
	mux.HandleFunc("/api/v1/launchers/", s.launcherMethods)
}

// launcherPostOnly are the launcher addresses below /api/v1/launchers/
// that take POST: {id} is one more segment before them.
var launcherPostOnly = map[string]bool{"pause": true, "resume": true, "tier": true, "test": true, "set-up-again": true}

// launcherNames are the one-segment addresses that take POST (besides
// DELETE, as a launcher ID).
var launcherNames = map[string]bool{"settings": true, "pause-all": true, "resume-all": true}

// launcherMethods answers a launcher address asked with a method it doesn't
// take: 405 with Allow. An address that isn't one is the API's 404.
func (s *Server) launcherMethods(w http.ResponseWriter, r *http.Request) {
	allow := ""
	if r.URL.RawPath == "" {
		rest, sub := strings.CutPrefix(r.URL.Path, "/api/v1/launchers/")
		parts := strings.Split(rest, "/")
		switch {
		case !sub && r.URL.Path == "/api/v1/launchers":
			allow = "GET, POST"
		case !sub:
		case len(parts) == 1 && parts[0] != "" && launcherNames[parts[0]]:
			allow = "DELETE, POST"
		case len(parts) == 1 && parts[0] != "":
			allow = "DELETE"
		case len(parts) == 2 && parts[0] != "" && launcherPostOnly[parts[1]]:
			allow = "POST"
		}
	}
	if allow == "" {
		s.notFound(w, r)
		return
	}
	w.Header().Set("Allow", allow)
	writeErr(w, http.StatusMethodNotAllowed, "Use "+strings.ReplaceAll(allow, ", ", " or ")+" for this address.")
}

// launcherAPI answers 503 until the database and the sealing key are set.
func (s *Server) launcherAPI(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case s.Launch.Store == nil:
			writeErr(w, http.StatusServiceUnavailable, launchersNoDB)
		case s.Launch.Sealer == nil:
			writeErr(w, http.StatusServiceUnavailable, launchersNoKey)
		default:
			h(w, r)
		}
	}
}

// launcherAdmin refuses anything but the server-wide access key: an
// access key is held by an agent, not by a repository admin.
func launcherAdmin(w http.ResponseWriter, r *http.Request) bool {
	if scope(r) != "" {
		writeErr(w, http.StatusForbidden, launchersAdminOnly)
		return false
	}
	return true
}

// storeErr answers a failed read or save.
func (s *Server) storeErr(w http.ResponseWriter, err error, what, msg string) {
	f := s.storeFail(err, what, msg)
	if f.retry {
		w.Header().Set("Retry-After", "60")
	}
	writeErr(w, f.status, f.msg)
}

// launcherFail is why a launcher change was refused: the HTTP status and
// the message, the same on the API and on the Agents page. retry: try
// again in a minute (Retry-After: 60).
type launcherFail struct {
	status int
	msg    string
	retry  bool
}

// storeFail is the answer to a failed read or save (storeErr), logged
// when the operator must act or it is unexpected.
func (s *Server) storeFail(err error, what, msg string) *launcherFail {
	if errors.Is(err, secret.ErrOrgDeleting) {
		// Checked first: it matches ErrNoOrgKey too, but the database is
		// fine and trying again in a minute doesn't help (#2610).
		return &launcherFail{status: http.StatusConflict, msg: launchersDeleting}
	}
	if errors.Is(err, ErrNoDatabase) || errors.Is(err, secret.ErrNoOrgKey) {
		// No organization key to seal with is the database not answering
		// too (#983): nothing is sealed with another key instead.
		return &launcherFail{status: http.StatusServiceUnavailable, msg: launchersNoDBNow, retry: true}
	}
	if errors.Is(err, secret.ErrOrgKeyOtherServerKey) {
		// Trying again doesn't help: the operator must act (#983).
		s.Log.Error("launchers: "+what, "err", err)
		return &launcherFail{status: http.StatusInternalServerError, msg: launchersOtherKey}
	}
	s.Log.Error("launchers: "+what, "err", err)
	return &launcherFail{status: http.StatusInternalServerError, msg: msg}
}

// launcherView is a launcher as the API shows it: never its secret, and
// only its URL's host (a Claude Code fire URL carries the task's trigger
// ID).
type launcherView struct {
	ID   string `json:"id"`
	Repo string `json:"repo"`
	Kind string `json:"kind"`
	// Roles is every role the launcher starts; Role is the first, kept for
	// clients that read one role.
	Roles     []string  `json:"roles"`
	Role      string    `json:"role"`
	Tier      string    `json:"tier"`
	Host      string    `json:"host"`
	Paused    bool      `json:"paused"`
	Broken    string    `json:"broken,omitempty"`
	Created   time.Time `json:"created"`
	CreatedBy string    `json:"created_by,omitempty"`
	RunsAs    string    `json:"runs_as,omitempty"`
	// Workflow is a start event launcher's workflow file name.
	Workflow  string     `json:"workflow,omitempty"`
	LastStart *startView `json:"last_start,omitempty"`
	// SecretShownOnce is the secret Mergepace made, in the answer to the
	// add that made it, and never again.
	SecretShownOnce string `json:"secret_shown_once,omitempty"`
}

type startView struct {
	At     time.Time `json:"at"`
	Result string    `json:"result"`
}

func viewOf(l launcher.Launcher) launcherView {
	v := launcherView{ID: l.ID, Repo: l.Repo, Kind: l.Kind, Roles: roleNames(l), Role: string(l.Role), Tier: launcher.TierOf(l), Host: urlHost(l.URL),
		Paused: l.Paused, Broken: l.Broken, Created: l.Created, CreatedBy: l.CreatedBy, RunsAs: l.RunsAs}
	if l.Kind == launcher.KindStartEvent {
		// Its URL is the workflow's file name (no address, no secret in it).
		v.Host, v.Workflow = "", l.URL
	}
	return v
}

func urlHost(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Hostname()
}

// roleNames is every role l starts, as the API names them.
func roleNames(l launcher.Launcher) []string {
	var out []string
	for _, r := range l.Serves() {
		out = append(out, string(r))
	}
	return out
}

// describe is a launcher in an event: never its secret or its full URL.
func describe(l launcher.Launcher) string {
	return fmt.Sprintf("%s (%s %s, %s)", l.ID, l.Kind, strings.Join(roleNames(l), "+"), urlHost(l.URL))
}

// startAccount is the connector account start st's own run signs in as,
// as ReviewersCantApprove holds and clears its launcher by: the account it
// called in as (launcher.Start.MCPID, kept only when that is its
// launcher's runs_as), else, when bound is true (a launcher that runs as
// no one, #2948), the account that took it through start_info
// (launcher.Start.BoundTo): start_info answers only its first asker, who
// needs write access, so a made-up name carrying the start's public ID is
// another account and counts for nothing (#2015). 0 when neither is known.
func startAccount(st launcher.Start, bound bool) int64 {
	if st.MCPID != 0 || !bound {
		return st.MCPID
	}
	rest, ok := strings.CutPrefix(st.BoundTo, "account:")
	if !ok {
		return 0
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id <= 0 || lease.AccountHolder(id) != st.BoundTo {
		return 0
	}
	return id
}

// runsAsNoOne reports whether reviewer launcher l runs as no one: its
// starts keep no account (launcher.Start.MCPID), so ReviewersCantApprove
// ties their runs to the account that took them through start_info
// (startAccount) and holds it only after two refused runs in a row (#2948).
func runsAsNoOne(l launcher.Launcher) bool { return strings.TrimSpace(l.RunsAs) == "" }

// StartKeyStore is the part of the launcher store that records which
// reviewer starts' runs got their approval key (#2383), and which asked
// for it again after it was given (#3202), for reviewerApprovalKey and
// ReviewersCantApprove. Without it every start reads as unknown: no
// refusal is passed over (fail closed).
type StartKeyStore interface {
	MarkStartKeyGiven(ctx context.Context, repo, startID string) (bool, error)
	MarkStartKeyAskedAgain(ctx context.Context, repo, startID string) (bool, error)
	StartKeyStates(ctx context.Context, repo string, ids []string) (map[string]store.StartKeyState, error)
}

// startsWithoutKey is which of starts (reviewer starts of launchers, by
// launcher ID) had no way to make their approvals count but the next start
// of their launcher has (#2383): the run took its start through start_info
// (bound), got no approval key there, and its launcher now gives its
// reviewer starts one (givesApprovalKey). By lower-case start ID. A run
// that got a key, or never asked start_info (a hand-written prompt), isn't
// named; nor is any start when the record can't be read (fail closed).
// askedAgain is which of them got a key but asked start_info for it again
// and got none that time (#3202): not passed over (it had a key), but
// counted as a run without one when ReviewersCantApprove says why it holds
// a launcher.
func (s *Server) startsWithoutKey(ctx context.Context, repo string, starts []launcher.Start, launchers map[string]launcher.Launcher) (noKey, askedAgain map[string]bool) {
	ks, ok := s.Launch.Store.(StartKeyStore)
	if !ok {
		return nil, nil
	}
	var ids []string
	for _, st := range starts {
		if l, ok := launchers[st.LauncherID]; ok && s.givesApprovalKey(l) {
			ids = append(ids, st.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	states, err := ks.StartKeyStates(ctx, repo, ids)
	if err != nil {
		if !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("reviewer hold: reading which starts got an approval key", "repo", repo, "err", err)
		}
		return nil, nil
	}
	for _, id := range ids {
		st, ok := states[id]
		switch {
		case !ok || !st.Bound:
		case !st.KeyGiven:
			if noKey == nil {
				noKey = map[string]bool{}
			}
			noKey[strings.ToLower(id)] = true
		case st.AskedAgain:
			if askedAgain == nil {
				askedAgain = map[string]bool{}
			}
			askedAgain[strings.ToLower(id)] = true
		}
	}
	return noKey, askedAgain
}

// startOwnKey is the self-review key (ownKey) of the worker key start st
// was answered to, as clearsHold compares it; "" when it went to none.
func (s *Server) startOwnKey(st launcher.Start) string {
	if strings.TrimSpace(st.Holder) == "" {
		return ""
	}
	return s.ownKey(st.Holder, s.Issued.Get)
}

// andList joins names as "a", "a and b" or "a, b and c".
var andList = wording.AndList

// Errors made from internal/message's shared sentences.
var (
	launchersCantRead = message.CouldntRead("the connections").Text()
	launchersCantSave = message.CouldntSave("the connection").Text()
)
