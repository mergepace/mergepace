// Package web serves Mergepace's pages: server-rendered HTML with htmx for
// live updates, so the whole app is one Go binary.
package web

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/clienterr"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/groupconnect"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/hostsignin"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/apperrors/tools"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/slowpage"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/admin"
	"github.com/mergepace/mergepace/internal/web/compress"
	"github.com/mergepace/mergepace/internal/web/find"
	"github.com/mergepace/mergepace/internal/web/help"
	"github.com/mergepace/mergepace/internal/web/livepublic"
	"github.com/mergepace/mergepace/internal/web/offsite"
	"github.com/mergepace/mergepace/internal/web/operator"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Server holds the app's state. Replays live in memory in this first version.
type Server struct {
	// runAgains keeps the last "Run again" press per pull request
	// (runagain.go).
	runAgains runAgainGuard

	// Queues is the merge queues the Setup row reads; nil: the server-wide
	// registry (mergequeue.Queues). Tests set their own.
	Queues *mergequeue.Registry
	// background counts the jobs goBackground started and that haven't
	// ended (#3823); tests wait for them (waitBackground).
	background sync.WaitGroup
	// reorderStopLeft, when set (tests), reorders stopLeft's lines, so a
	// test can check that stopUsing drops the label's line by its key and
	// not by its place.
	reorderStopLeft func([]leaveLeft) []leaveLeft
	// labelCache keeps each repository's labels for the Rules page (see
	// labelCaches); pickers its folder tree (pickers.go).
	labelCache labelCaches
	// digests keeps the daily digest's reads and how its sends went
	// (digest.go).
	digests digestState
	// labelsWait, when set (tests), is how long the Rules page waits for
	// the label list instead of labelsWaitDefault.
	labelsWait time.Duration
	looserWait time.Duration // tests: noWait gives the notice to admins no time at all
	pickers    pickerCache
	// pickerHost, when set (tests), is what the pickers read instead of
	// the git host client (pickerSource).
	pickerHost route.Pickers
	// pageClient, when set (tests), is the client the picker lists a
	// connected app's pages through; nil keeps each source's own.
	pageClient *integration.Client
	// customizeWaitTest, when set (tests), replaces customizeWait
	// (customizeWaitFor).
	customizeWaitTest time.Duration
	// foundWaitTest, when set (tests), replaces foundWait (foundWaitFor).
	foundWaitTest time.Duration
	// docsSite is the rendered user guide (/docs); Handler makes it.
	docsSite *docsSite
	// legal are the operator's /privacy and /terms pages (legal.go), by
	// name; a page that isn't set is missing.
	legal map[string]*legalDoc
	// outbound is what the server's file allows beyond public addresses
	// (outbound: private addresses and a proxy), as New applied it to
	// every outside call (safehttp.SetOutbound); Setup shows it to whoever
	// runs the server. The zero value: nothing more than the default.
	outbound safehttp.Outbound
	GitHub   *github.Client
	// RepoFiles reads a repository's own .mergepace.yml on its default
	// branch (only alerts.issue is read from it), and StatusIssues keeps
	// the status issue there (statusissue.go). Either nil: this server
	// keeps no status issues and Setup leaves the row out.
	RepoFiles    route.RepoFiles
	StatusIssues route.StatusIssueWriter
	// MadeTasks keeps the tasks made with the Report's "Make one task"
	// (report_maketask.go, #34); nil: the page says it needs the database.
	MadeTasks MadeTaskStore
	// repoFilesVendor are the vendor instruction files the Add them task
	// points at AGENTS.md (set once at start by SetupRepoFiles).
	repoFilesVendor []string
	// ChangeHost opens the changes Mergepace offers as a pull request
	// (repochange.go); nil: the GitHub client does. Tests set it.
	ChangeHost changeHost
	// ReadDoc reads a repository's document now, as the reader of references
	// does, saving nothing: before one is added (cantReadDoc). nil reads none.
	ReadDoc func(ctx context.Context, r store.StoredReference) agentrules.Read
	// ReadAgain reads the saved document id now and saves what it finds, as
	// its daily read does; read is false when another read of it runs.
	ReadAgain func(ctx context.Context, id int64) (now store.StoredReference, read bool, err error)
	// changeLocks keeps one press of such a change per repository at a
	// time.
	changeLocks changeLocks
	// usageMerged keeps when each repository's usage report pull request
	// merged (setup.go), so its Setup row turns done on the next report.
	usageMerged usageMergedCache
	// usageSeen keeps what each repository's reports of the last 7 days
	// say for the usage row (setup.go, usageSeenCached).
	usageSeen usageSeenCache
	Config    config.Config
	// SettingsFile is the settings file serve read (the Loaded rules page).
	SettingsFile SettingsFile
	Log          *slog.Logger
	Now          func() time.Time
	// Commit is the commit this build came from (set at build time);
	// empty or "unknown" when not known. /healthz and the page footer show it.
	Commit string
	// Router hands out tasks over the API; nil turns the API off.
	Router *route.Router
	// APIToken is a shared secret that works on every repository; optional.
	APIToken string
	// DebugToken (MERGEPACE_DEBUG_TOKEN) opens Go's profiles at
	// /debug/pprof/ and nothing else; empty turns them off (pprof.go).
	// Never logged or shown.
	DebugToken string
	// Tokens signs and checks access keys limited to one repository;
	// nil turns them off. The API is on when either this or APIToken is set.
	Tokens *agenttoken.Signer
	// Issued lists the access keys made and the ones cancelled. New makes
	// it; the persister keeps it in the database.
	Issued *agenttoken.Registry
	// RepoIDs reads repositories' current IDs from the code host, so new
	// tokens and launchers record which repository they are for (#389).
	// nil (tests) records none.
	RepoIDs *github.RepoIDs
	// UIToken, when set, is the password for the web pages, typed on the
	// Sign in page (scripts can send it with HTTP basic auth, any user
	// name). Without it the pages are open, so serve only locally.
	UIToken string
	// PublicURL is where people reach Mergepace (New reads
	// MERGEPACE_PUBLIC_URL). When it is https, the password session's
	// cookie is marked Secure. When set, pages asked for on another
	// address go there (canonicalHost).
	PublicURL string
	// SupportURL is where "Report a problem" leads (New reads
	// MERGEPACE_SUPPORT_URL): an https:// page or a mailto: address. Empty
	// leaves the link out.
	SupportURL string
	// DocsBase is where the docs pages are (New reads MERGEPACE_DOCS_URL);
	// empty links to the project's own docs on GitHub.
	DocsBase string
	// WorkerImage is the worker container image "Add agents" offers (New
	// reads MERGEPACE_WORKER_IMAGE once, at start); empty hides the
	// container choice.
	WorkerImage string
	// ClientIPHeader names the header that carries the visitor's address
	// when Mergepace runs behind a proxy (New reads
	// MERGEPACE_CLIENT_IP_HEADER, e.g. X-Forwarded-For). Wrong-password tries
	// are counted per visitor address. Empty means the connection's own
	// address, so a faked header changes nothing.
	ClientIPHeader string
	// proxyHeader is the name of the proxy header a request carried while
	// ClientIPHeader was empty (noteProxy), for Setup's proxy row. The name
	// only: never a value or an address.
	proxyHeader atomic.Pointer[string]
	// Auth, when set, signs people in with GitHub; each person then sees only
	// the repositories they can open. It replaces the web password.
	Auth *auth.Sessions
	// CompanySignIns finds organizations' own sign-ins (companysignin.go);
	// nil: the Sign in page doesn't offer them.
	CompanySignIns CompanySignInStore
	// MoreSignIns are the ways to sign in besides GitHub's.
	MoreSignIns MoreSignIns
	// DocSignIns connects doc sources by signing in with them ("Connect
	// with Google", internal/docsignin); nil: none is set up, and no
	// button is shown.
	DocSignIns *docsignin.Handler
	// CompanySetup keeps them for their organization's People tab, where
	// its code host owners set them up (companysetup.go); nil: they can't
	// be set up here.
	CompanySetup CompanySetupStore
	// CompanyRequired says which organizations require their own sign-in
	// ("Require this sign-in"): a role given there counts only with a
	// sign-in through it in the session. Nil: none does (no database
	// keeps one).
	CompanyRequired access.Requires
	// company keeps the company sign-ins' providers (companyProvider);
	// companyIdPFor, when set (tests), makes them instead.
	company       companyProviders
	companyIdPFor func(store.CompanySignIn) (companyIdP, error)
	// App is the GitHub App identity, when Mergepace runs as one.
	App *ghapp.App
	// agentTokenMint, when set (tests), makes agents' git tokens instead of
	// App.AgentToken (api_gitaccess.go).
	agentTokenMint func(ctx context.Context, owner, name string) (string, time.Time, error)
	// appLogin, when set (tests), is the App's own account instead of
	// "<App slug>[bot]" (appagent.go).
	appLogin func(context.Context) string
	// RunAskHost, when set (tests), writes a push-only run's question or
	// After: line instead of the GitHub client (release_asks.go).
	RunAskHost runAskHost
	// RevertHost is the code host "Undo this merge" opens its revert on
	// (undomerge.go); nil is GitHub, through the GitHub client.
	RevertHost codehost.Host
	// AutoReverts keeps the merges Mergepace reverted by itself because
	// they broke main (autorevert.go, #5307), so a restart or another
	// server copy never opens a second revert. Nil keeps them in this
	// copy's memory only (a server without a database).
	AutoReverts AutoRevertStore
	// Hosted is the hosted server (MERGEPACE_HOSTED=1): server settings
	// and links to the GitHub App owner's pages show to nobody (admin.go).
	Hosted bool
	// ServerAdmins are the GitHub logins that run this server
	// (MERGEPACE_SERVER_ADMINS); empty: the GitHub App's owner, when a
	// person (admin.go).
	ServerAdmins []string
	// RotationLeft names the setting a finished rotation of a server
	// secret leaves to remove (MERGEPACE_TOKEN_KEY_OLD), from the saved
	// answer of the re-seal (#4547), for server admins' item in Today's
	// Needs you; "" or nil when there is none. Only the setting's name,
	// never its value.
	RotationLeft func() string
	// WebhookSecret checks GitHub webhook deliveries; empty turns them off.
	WebhookSecret string
	// WebhookSecretOld, during a rotation (MERGEPACE_WEBHOOK_SECRET_OLD),
	// is the secret being replaced: deliveries signed with it are accepted
	// too. Empty: only WebhookSecret. It never turns webhooks on alone.
	WebhookSecretOld string
	// Background is MERGEPACE_BACKGROUND (#4895): duework.Always (the
	// zero value counts as it) runs background work on timers;
	// duework.Requests runs it only from requests: POST /internal/tick and
	// a slice of each normal request (tick.go).
	Background duework.Mode
	// Due is the server's one due-work scheduler (#4899), on which every
	// background loop registers its jobs; set by UseDueWork. Nil without a
	// database: the tick answers that it needs one.
	Due *duework.Scheduler
	// TickSecret is MERGEPACE_TICK_SECRET: the bearer token POST
	// /internal/tick needs. Empty turns the tick off (404).
	TickSecret string
	// InFlight, when set, keeps the time this copy has a request in flight,
	// per hour (#4917, inflight.go; *store.DB), so the daily line in the
	// logs reads the share of the last 7 days across copies and restarts.
	// Without it the time is counted but neither saved nor logged.
	InFlight InFlightStore
	// inFlight is this copy's count (inFlightMeter).
	inFlight     *inFlight
	inFlightOnce sync.Once
	// sliceRunning is set while a request runs its slice of due work, so
	// one runs at a time on this copy (dueSlice).
	sliceRunning atomic.Bool
	// lastTick is when this copy last ran a tick (unix nanoseconds, 0 for
	// never): due work that needs more than a request's slice leaves itself
	// to the tick while ticks come (tickRecently).
	lastTick atomic.Int64
	// Approvals are reviewer agents' approvals made through Mergepace.
	Approvals *approvals.Store
	// AgentClaimed, when set, says whether an agent ever claimed a task in
	// repo (the saved event log). Without it, approvals through Mergepace
	// don't count.
	AgentClaimed func(ctx context.Context, repo, agent string) (bool, error)
	// KeyClaimed, when set, says whether the key with nonce (the nonce
	// approvals through it are bound to) ever claimed a task in repo, under
	// any name (the saved event log, #520). It is also asked about a
	// connector account ("account:<id>") and the server-wide access key
	// ("shared"), #1633; their claims saved before they recorded a holder
	// count by maker (claimLegacyMatch). Set with AgentClaimed; without
	// it, approvals through an access key or a start key don't count
	// (keyClaimedIn fails closed), and no review is handed to a run
	// through one (apiHandOut).
	KeyClaimed func(ctx context.Context, repo, nonce string) (bool, error)
	// AllowTask, when set, saves that by allowed task in repo, held for a
	// person, for the Paths line whose route.PathsKey is pathsKey
	// (*store.DB.AllowTask, #2650). Without it, nothing can be allowed and
	// held tasks stay held (fail closed).
	AllowTask func(ctx context.Context, repo, task, pathsKey, by string, at time.Time) error
	// TaskRounds, when set, keeps each task's review rounds (#316;
	// *store.DB): the dispatcher counts them and sets a task aside after
	// "Most review rounds", and "Hand it out again" starts the count over.
	// Without it no rounds are counted and nothing can be handed out again.
	TaskRounds TaskRoundStore
	// PrincipleWaivers, when set, keeps Let it merge's waivers (#3741;
	// *store.DB): a failing Block-merge or Send-back principle an admin
	// let one head merge with (principlewaive.go). Without it nothing can
	// be let merge, and every failing principle keeps blocking.
	PrincipleWaivers PrincipleWaiverStore
	// AgentChecks, when set, keeps the checks agents report on a pull
	// request's head commit (report_checks, POST /api/v1/checks, #154;
	// *store.DB). Without it reports are refused, can_merge shows none,
	// and merge.agent_checks lets nothing merge (fail closed).
	AgentChecks AgentCheckStore
	// Proposals, when set, keeps the improvement proposals improver runs
	// send (propose_change, /api/v1/repos/{owner}/{name}/proposals, #3408;
	// on the database). Without it proposals are refused: nothing is kept.
	Proposals *proposals.Keeper
	// HelperUses keeps the suggestions the helper gives for its other uses,
	// the token report's first (usage_suggest.go, #159; on the database).
	// Without a Store nothing is asked or kept.
	HelperUses helperuse.Keeper
	// SecurityFindings, when set, keeps the findings security reviewer
	// runs send (security_finding, POST /api/v1/security-findings,
	// #5351; *store.DB), sealed with Launch.Sealer. Without it, or
	// without a sealer, findings are refused: nothing is kept. The
	// Security page reads and dismisses them when it is also a
	// SecurityFindingPage (#5352).
	SecurityFindings SecurityFindingStore
	// TriageNotes, when set, keeps the notes triage runs send about the
	// outside issue their start names (triage_note, #5597;
	// *store.DB). Without it notes are refused: nothing is kept.
	TriageNotes TriageNoteStore
	// NeedsHidden, when set, keeps the Needs you items a person hid, such
	// as risky-file patterns answered "Not these" (#5656; *store.DB).
	// Without it nothing can be hidden: the row has no "Not these", and
	// stays until its patterns are added.
	NeedsHidden NeedsHiddenStore
	// MergedFiles, when set, keeps each merge's changed files for
	// suggested files (mergedfiles.go, #6195; *store.DB). Without it no
	// merge is saved and nothing is read for it.
	MergedFiles MergedFileStore
	// TaskClaims, when set, lists the saved claims of tasks in repo, with
	// who made the key behind each (#481). review.other_person needs it:
	// without it, approvals through Mergepace don't count while it's on.
	TaskClaims func(ctx context.Context, repo string, tasks []string) ([]events.Event, error)
	// FirstTaskClaim, when set, reads the saved claim a task of repo was
	// handed out with (its oldest claim_granted, with its paths; found is
	// false when none is saved), so a merge decision knows the task's
	// Paths after it left the list or the server restarted (#4325).
	// Without it, a task off the list has no Paths that can be read, and
	// outside_paths holds (fail closed).
	FirstTaskClaim func(ctx context.Context, repo, task string) (e events.Event, found bool, err error)
	// TaskAddedPaths, when set, reads the files the agents of a task of
	// repo added to their claims (the saved claim_paths_added events,
	// bounded per task), so a merge decision counts them inside the
	// task's Paths after a restart (#4389). An error fails closed
	// (outside_paths holds); without it, no added file is known, so each
	// counts as outside.
	TaskAddedPaths func(ctx context.Context, repo, task string) ([]string, error)
	// RepoClaimed, when set, says whether any agent ever claimed a task
	// in repo (the saved event log), so the first run's last step stays
	// done after a restart (firstrun.go). Without it, only the events
	// kept in memory count.
	RepoClaimed func(ctx context.Context, repo string) (bool, error)
	// RepoHasEvents, when set, says whether the saved event log keeps any
	// event of repo, of any kind and age, so a repository worked in
	// before starts no new default after a restart (startWatching,
	// #1334). An error counts as yes (nothing changes). Without it, only
	// the events kept in memory and RepoClaimed count.
	RepoHasEvents func(ctx context.Context, repo string) (bool, error)
	// Events records what happens to work (claims, pull requests, CI,
	// merge decisions). New makes it; the persister writes it.
	Events *events.Log
	// Connectables are the integrations a repository can connect to
	// (#346, integrations.go); nil is integration.Connectables(), filled
	// in cmd/mergepace/kinds.go.
	Connectables *integration.Registry[integration.Connectable]
	// Plans is the plan provider on a shared server (#91); zero is none.
	Plans Plans
	// OrgCapState reads organizations' standing against the monthly merge
	// cap for All repositories (orgcap_lines.go); nil shows no line.
	OrgCapState OrgCapState
	// planAdmin, when set (tests), answers mayPayFor.
	planAdmin func(r *http.Request, repo string) bool
	// Connections keeps the connections; nil uses the launcher store when
	// it keeps them too, as the server's does. Their secrets are sealed
	// with Launch.Sealer.
	Connections ConnectionStore
	// RepoPublic says whether a repository is public, read fresh from the
	// code host, for a connection's "may serve" (#980): a public
	// repository is never served. nil: it can't be checked, so no
	// repository is served.
	RepoPublic func(ctx context.Context, repo string) (bool, error)
	// SeenAgents keeps the agent names seen per repository (#157;
	// agentsseen.go): in this copy's memory unless a database is set up.
	SeenAgents *agents.Book
	// Computers keeps the computers workers waited from, a day each, so
	// the Agents page lists one that left on every server copy and after
	// a restart (#1860; workhub_workers.go). nil without a database: the
	// page lists this copy's only.
	Computers ComputerBook
	// computerSaves: when each worker key's computer was last saved.
	computerSaves computerSaves
	// Setup gives the Setup page its rows; nil without the GitHub App (the
	// page says what to do).
	Setup SetupSource
	// Settings holds each repository's own settings; nil hides the form.
	Settings *settings.Store
	// Recovery is what recovery needs (recovery_run.go); its zero value
	// turns recovery off.
	Recovery Recovery
	// recoveryMem: recovery's told causes and running checks (recovery_run.go).
	recoveryMem *recoveryMem
	// SettingsKept says saved settings are written to a database.
	SettingsKept bool
	// SettingsReady, when set, reports whether saved settings have been
	// read; until then they can't be changed (nil: always ready).
	SettingsReady func() bool
	// LevelsOn is the switch from each repository's saved settings to
	// settings at levels (#207): while it says yes, routing, agent
	// detection, the instructions and the merge decision read the settings
	// in force at levels (levels.Resolve's Effective) from LevelsDB. nil,
	// or no, reads the saved settings as before. Set both with UseLevels.
	LevelsOn func(ctx context.Context) bool
	// LevelsDB is the database settings at levels are read from: nil when
	// the server has none (repositories then work as before, with the
	// server's floor); a func that gives nil while it isn't connected yet,
	// when nothing is decided on levels until it is.
	LevelsDB func() LevelsStore
	// People keeps the roles given at organizations and projects and the
	// invite links that give them (people.go): nil without a database,
	// when the People API says one is needed.
	People PeopleStore
	// levels is what this copy keeps of settings at levels (settings.go);
	// levelsRepoOf, when set (tests), replaces reading a repository's
	// owner from the code host for them (levelsRepo).
	levels       levelsState
	levelsRepoOf func(ctx context.Context, repo string, rid repoIDRead) (store.Repository, error)
	// DatabaseReady, when set, reports whether the database is on; the
	// sweep of starts for waiting workers runs only then. Unset counts as
	// ready.
	DatabaseReady func() bool
	// DatabasePing, when set, asks the database for an answer now; it is
	// what /healthz/deep checks (health.go). Unset, /healthz/deep uses
	// DatabaseReady.
	DatabasePing func(context.Context) error
	// CheckDelay is how long the merge rules check waits after an event
	// (default 5 s), so a burst of events is one check.
	CheckDelay time.Duration
	// CheckEvery is how often green or waiting checks are made again
	// (default 15 minutes).
	CheckEvery time.Duration
	// RetryBase is the first wait after a failed check (default 30 s).
	RetryBase time.Duration
	// ChangesAskedFor bounds the reads and lookups done only for the stats
	// (Facts.ChangesAsked), within the decision's own deadline (default 5 s).
	ChangesAskedFor time.Duration
	// NoStartupChecks skips checking installed repositories' open pull
	// requests when the check loop starts (tests).
	NoStartupChecks bool
	// MaxRunning and MaxKept bound replay jobs (defaults 2 and 60).
	MaxRunning, MaxKept int
	// ReplayJobs shares each Report read with the other server copies
	// (#3062): one copy reads, every copy shows its progress and numbers,
	// so a page polled across copies sees one read. Nil without a
	// database: each copy reads on its own.
	ReplayJobs ReplayJobStore
	// ReplayLists keeps each repository's kept list of pull requests and
	// their changed files for the Report (#3452), so a new server copy
	// asks the git host only for what changed since. Nil without a
	// database: each copy starts with an empty list.
	ReplayLists ReplayListStore
	// BranchPushes keeps the last push to each branch other than the
	// default one, from the push webhook (#4220), so a task whose
	// suggested branch a run left behind without a pull request gets the
	// next free <branch>-N, without asking the git host. Nil without a
	// database: the branch is suggested as is.
	BranchPushes BranchPushStore
	// MergeHolds keeps the merge holds after a dropped webhook delivery
	// (deliveryHold, #3378) in the database, so every server copy and a
	// restart hold the same repositories; a hold that can't be read holds
	// (fail closed). Nil without a database: each copy remembers its own.
	MergeHolds MergeHoldStore
	// FreshPasses keeps the fresh-base rule's passes, holds and notes
	// (freshbase.go, #3807) in the database, so two server copies never
	// let two pull requests in one folder through together, and a restart
	// keeps them; passes that can't be read hold the merge (fail closed).
	// Nil without a database: each copy remembers its own.
	FreshPasses FreshPassStore
	// UnknownSince keeps since when each open pull request's review state
	// has been unknown (agentplan_unknown.go, #5925), so a restart or
	// another server copy keeps the time. Nil without a database: no pull
	// request is counted for being unknown too long.
	UnknownSince UnknownSinceStore
	// DroppedStatuses keeps the green commit statuses a merge decision's
	// CI read left out only for who posted them (merge_reads.go, #5963),
	// for the Setup row that offers ci.trusted_statuses. Nil without a
	// database: nothing is saved.
	DroppedStatuses DroppedStatusStore
	// TaskHooks keeps each repository's task webhook secret, sealed with
	// Launch.Sealer, and the signed requests already acted on (taskhook.go,
	// #254). Nil without a database: the task webhook answers 503.
	TaskHooks TaskHookStore
	// Launch is what the launcher API needs (launchers.go).
	Launch launchDeps

	// StartSetup, when set, starts one setup run (improver, rule setup) for
	// repo when a person presses Setup's button (dispatch.Runner.StartSetup).
	// nil while the dispatcher is off: Setup then has no button.
	StartSetup func(ctx context.Context, repo string) (dispatch.SetupResult, error)
	// EventOnce is the database's record of events recorded once across
	// server copies and restarts (webhook.go). Nil means in memory only.
	EventOnce EventOnce

	pages   map[string]*template.Template
	pagesMu sync.Mutex
	funcs   template.FuncMap
	mu      sync.Mutex
	jobs    map[string]*job
	// viewed and dirty decide which stored 3- and 7-day Reports the
	// background reads again (#3504): only one someone opened in the last
	// viewedWithin, and only after a merge in its repository (dirty) or a
	// visit that found it over refreshAge old. Capped (maxTracked); lost
	// on a restart, which only skips a background read: the next visit
	// reads an old Report again.
	viewed map[reportKey]time.Time
	dirty  map[reportKey]bool
	// replays keeps each repository's pull requests between Report reads,
	// so a read asks GitHub only for what changed (#3399).
	replays replay.Store
	hooks   chan struct{} // webhook deliveries in progress
	// runReport runs a report job in the background (nil: go s.run); tests
	// replace it so a page visit's report, or a refresh, reads nothing
	// from the host. Called with s.mu held.
	runReport func(*job)
	// health: the last webhook and /healthz/deep's last answer (health.go).
	health health
	// errs: this copy's server errors and panics of the last minutes,
	// for /healthz/deep (errcount.go).
	errs errCount
	// installedAnywhere, when set, replaces asking the GitHub App whether it is
	// installed anywhere (tests).
	installedAnywhere func(context.Context) bool
	// active: repositories with recent webhook activity, for the board.
	active map[string]activeRepo
	// OAuth, when set (with sign-in, the GitHub App and routing), serves the
	// MCP connector at /mcp.
	OAuth       *oauth.Server
	permMu      sync.Mutex
	per         perServer                                                       // state each server keeps for itself (server.go, perServer)
	pauses      pauseState                                                      // expired pauses being ended (pause.go)
	watchSweeps watchState                                                      // Watch only's sweep (mode.go)
	leaders     leaders                                                         // the repositories this copy leads (leader.go)
	perms       *listcache.LRU[string, permEntry]                               // "login|repo" → GitHub permission (under permMu, see permsCache)
	approvers   *listcache.LRU[string, approversEntry]                          // repo → people who can approve (under permMu, see approvers.go)
	approversFn func(ctx context.Context, owner, name string) ([]string, error) // tests
	lastMCP     map[string]string                                               // "account ID/agent" → last repository that agent used through MCP
	// notClaimed and claimsWarned are usedRemoved's own memory (under
	// permMu, see mcp.go): when the saved event log said an account never
	// claimed in a repository ("account ID|repo", lower case), and when it
	// last logged that the saved claims can't be read.
	notClaimed   map[string]time.Time
	claimsWarned time.Time
	merges       map[string]*mergeEntry                                     // "repo#pr" → recent merge decisions (under mu)
	baseReads    map[string]baseEntry                                       // "repo#pr" → the last read of when its base branch changed (under mu, see keepBaseRead)
	checks       *checkQueue                                                // the merge rules check (see check.go)
	requires     *listcache.LRU[string, requireEntry]                       // repo → is the check required (under mu)
	soons        soonSet                                                    // every page's builds behind their frame (levelpages_pages.go)
	rulesFacts   rulesFactsIndex                                            // repo, then pr → the Rules page's last read of its facts (a lock per repository, see rulesprs.go)
	repoLists    map[string]*repoListEntry                                  // person → last list of repositories (under mu, see repos.go)
	frameSetups  map[string]*frameSetup                                     // repo → last Setup numbers for the page frame (under mu, see hoststate.go)
	listReposFn  func(context.Context, *http.Request) ([]string, error)     // tests set it (repos.go)
	frameAfterFn func(time.Duration) <-chan time.Time                       // tests set it (hoststate.go)
	accessSeen   accessSeen                                                 // person and repository → this copy's recent "may open" (access.go)
	canSeeFn     func(context.Context, *http.Request, string) (bool, error) // tests set it (access.go)
	hostSeen     map[string]hostEntry                                       // repo → last reads of the repository itself (under mu, see hoststate.go)
	asked        *listcache.LRU[string, string]                             // "repo#pr|agent" → last can_merge answer recorded (under mu)
	heldNoted    map[string]string                                          // "repo|task|kind blocker" → task_held recorded (under mu, see taskevents.go)
	askNoted     map[string]string                                          // "repo|agent" → last next_task answer recorded (under mu, see taskevents.go)
	firstLabels  labelTried                                                 // the first run's label tries and install cache resets (firstrun.go)
	statusIssue  statusIssueState                                           // each repository's .mergepace.yml alerts and status issue (statusissue.go)
	ciChecks     ciOfferChecks                                              // "Add agents › CI" offers being checked (cioffer.go)
	needLinesMu  sync.Mutex
	needLinesLRU *listcache.LRU[string, needLinesKept] // person|repo → Needs you lines (needscount.go)
	orgLast      orgKept                               // repo → its last row on All repositories (org.go)
	started      time.Time                             // when New made this copy (young, org.go)
	orgReportAt  time.Time                             // when All repositories last started a missing 7-day report (under mu, org.go)
	heldSent     heldSent                              // limit alerts delivered lately (notify.go)
	newSeen      newSeen                               // repositories checked for starting on Small without the app (newrepo.go)
	watchdogMem  watchdogState                         // the watchdog's memory per repository (watchdog.go)

	// undoing: "repo#pr" of the merges being undone right now (under mu),
	// so a second press while the first waits on the code host opens no
	// second revert; taken out when the press is answered (undomerge.go).
	undoing map[string]bool
	// autoReverted: "host:id|commit" of the merges this copy reverted by
	// itself while AutoReverts is nil (under mu; at most autoRevertedMax).
	autoReverted *listcache.LRU[autoRevertMem, bool]
	// mergeTried: "repo#pr@head" → when Mergepace last tried to merge that
	// commit (under mu), so it tries at most once per mergeRetryAfter.
	mergeTried map[string]time.Time
	// branchTried is Mergepace's tries to update each head itself
	// (updateMovedBranch): a refusal is one try, other failures are tried
	// again later, up to a cap; bounded by branchTriedMax, evicting per organization; made on first use (branchTriedCache). s.mu.
	branchTried *listcache.LRU[string, branchTry]
	// ciOffers: repo → whether the Report offers the light first step's
	// button, read behind the page (cifirststep.go).
	firstStepOffers firstStepOfferCache
	// mergeSleep replaces the wait before a quick merge retry (tests only).
	mergeSleep func(time.Duration)
	// The web password's sessions and wrong tries (see password.go).
	pwMu       sync.Mutex
	pwSessions map[string]pwSession
	pwOrder    pwExpiries // pwSessions by when they end, for dropping
	// pwEnded: password sessions signed out on this copy lately, so a
	// database read that started before the sign-out doesn't bring one
	// back.
	pwEnded auth.Ended
	pwTries map[string]*pwTries
	// Access keys just made, each shown once on the Agents tab after the
	// redirect (see keepNewKey).
	newKeyMu sync.Mutex
	newKeys  map[string]newKey
	// keyAgain: the access key each person made for each repository,
	// kind and name within keyAgainWait on this copy, so a second post right after
	// (a double-click) makes no second key (#3179).
	keyAgainMu sync.Mutex
	keyAgain   map[string]*keyAttempt
	// keyLoads are the access keys keyMaker is reading from the database
	// (at most maxKeyLoads at once).
	keyLoadMu sync.Mutex
	keyLoads  map[string]bool

	// SignIns gives the database that keeps what a browser or the CLI may
	// bring back to another server copy (#918): web password sessions and
	// wrong tries, mergepace login, device and setup codes, and keys waiting
	// to be shown once (secrets sealed with Launch.Sealer). Unset, or nil while
	// the database isn't connected: they stay in this copy's memory.
	SignIns func() SignInStore

	// cliCodes are worker keys waiting for their `mergepace login` (#466);
	// devices the device-code sign-ins (#467). In memory only without
	// SignIns.
	cliCodes cliCodes
	devices  deviceFlows
	// setupCodes are the setup codes made on /cli/setup (#1070), in
	// memory only without SignIns (#4127).
	setupCodes setupCodes

	// Usage saves usage reports (#288); nil without a database.
	Usage UsageStore
	// Why reads the saved events behind the "why" pages (why.go); nil
	// without a database.
	Why        WhyStore
	usageLimit usageLimit

	// Notify keeps people's notifications and followed pull requests
	// (#858, notify.go); nil without a database: no bell then.
	Notify notify.Store
	views  views
	// AlertEmail is the server's email (#6495, notify_email.go): it sends
	// main red over an hour, or nothing merged for two hours, to the
	// server's alert address, and what people chose for themselves (#45);
	// nil: no email.
	AlertEmail *AlertEmail

	// Deploys keeps each repository's deploy fact (#860, deploy.go); nil
	// without a database: no deploy fact and no deploy_missing then.
	Deploys deploy.Store
	// deployHost and deployRepos, when set (tests), are what the deploy
	// fact reads instead of the code host, and the repositories it reads
	// instead of the GitHub App's.
	deployHost  deploy.Host
	deployRepos func(context.Context) ([]string, error)

	// removed: the repositories this copy learned the app was removed
	// from (removedRepos, repo.go).
	removed removedRepos
	// live holds each repository's last computed Overview cards (liveCache,
	// overview.go).
	live liveCache

	reportState // the Report's facts and numbers (reportsnap.go)

	// teamFacts is the Agents page's saved git-host facts per repository (teamsnap.go).
	teamFacts snapCache[teamPageFacts]
	// rulesFacts is the Rules page's saved git-host facts per repository (rulessnap.go).
	// readTeamFactsFn replaces the read of those facts (tests).
	readTeamFactsFn func(ctx context.Context, repo string) (teamPageFacts, bool)

	// changes tells the open Overview streams that something changed
	// (changed.go).
	changes changeHub

	// WaitLength is the longest a worker's wait stays open (at most 50 s;
	// set it below the host's request timeout). hub holds the waits.
	WaitLength time.Duration
	hub        workHub

	// plans remembers each repository's last agent plan and how long its
	// gaps have lasted, for the Setup row (agentplan.go).
	plans agentplan.Tracker

	// CIJobs checks CI jobs' identity tokens for POST /api/v1/ci-login
	// (ciLogin.go); CILogins finds their starts and keeps each token to one
	// exchange. When nil, they are made on first use from the code host
	// client and the launchers' database (ciDeps).
	CIJobs   CIJobs
	CILogins CILoginStore
	ciOnce   sync.Once
	ciLimit  ciLimit
	// exportLimit holds the export limits; it goes away with the Server.
	exportLimit exportLimit
	// orgDel runs the batches that delete organizations' data on this
	// server copy (stopusing.go).
	orgDel orgDeleter
	// handOuts remembers the key makers' write access read for reviewer
	// hand-outs (handOutBinding, handout.go). It also holds the server's
	// approval limits (approveLimits, approve.go).
	handOuts bindingMemo
	// mergeLogs keeps the merge brake's and Mergepace's merging's log
	// lines to one a minute per repository (mergeLogLimits); it goes away
	// with the Server.
	mergeLogs mergeLogLimits
	// sameAccount keeps the Setup page's reviewer-hold answers
	// (reviewersHeldRow, launchers.go); it goes away with the Server.
	sameAccount sameAccountMemo

	// Downloads is the folder GET /download serves the CLI's builds from,
	// as mergepace-<os>-<arch> files (install.go); empty means the folder
	// of the server's own program. The server's own program is served for
	// its own machine when that folder has no build for it.
	Downloads string
	// downloadSelf replaces the server's own program in tests.
	downloadSelf string
	downloads    installDownloads
}

// SignInStore keeps sign-ins every server copy shares (#918); store.DB is
// the PostgreSQL one. IDs are hashes (signInHash), secrets sealed.
type SignInStore interface {
	SavePasswordSession(ctx context.Context, id string, pw []byte, expires time.Time, max int) error
	PasswordSession(ctx context.Context, id string, now time.Time) ([]byte, time.Time, bool, error)
	DeletePasswordSession(ctx context.Context, id string) error
	UpdatePasswordTries(ctx context.Context, addr string, maxAddrs int, fn func(t *store.PasswordTries) bool) error
	KeepCLICode(ctx context.Context, c store.CLICode, max int, now time.Time) error
	TakeCLICode(ctx context.Context, id string) (store.CLICode, bool, error)
	StartDevice(ctx context.Context, d store.DeviceCode, max int, now time.Time) (bool, error)
	DeviceByUserCode(ctx context.Context, user string, now time.Time) (store.DeviceCode, bool, error)
	ApproveDevice(ctx context.Context, id string, tokens []byte, now time.Time) (bool, error)
	PollDevice(ctx context.Context, id string, now time.Time, fn func(d *store.DeviceCode) bool) (bool, error)
	AddDeviceCount(ctx context.Context, kind, addr string, limit, maxAddrs int, since, now time.Time) (bool, error)
	DropDeviceCount(ctx context.Context, kind, addr string, at time.Time) error
	AddDeviceNotice(ctx context.Context, owner, note string, max int, now time.Time) error
	TakeDeviceNotices(ctx context.Context, owner string) ([]string, error)
	KeepSetupCode(ctx context.Context, c store.SetupCode, perOwner, max int, now time.Time) (bool, error)
	SetupCodes(ctx context.Context, owner string, now time.Time) ([]store.SetupCode, error)
	UpdateSetupCode(ctx context.Context, id string, now time.Time, fn func(c *store.SetupCode) bool) (bool, error)
	UpdateSetupRequest(ctx context.Context, request string, now time.Time, fn func(c *store.SetupCode) bool) (bool, error)
	KeepNewKey(ctx context.Context, k store.NewKey, max int) error
	GetNewKey(ctx context.Context, id string) (store.NewKey, bool, error)
	DeleteNewKey(ctx context.Context, id string) (bool, error)
	DeleteExpiredSignIns(ctx context.Context, sw store.SignInSweep) ([]store.EndedCode, error)
}

var _ SignInStore = (*store.DB)(nil)

// signInTimeout bounds one SignInStore call made for a request.
const signInTimeout = 5 * time.Second

// signIns is the database that keeps sign-ins, or nil: none set, not
// connected now, or no sealer (no MERGEPACE_TOKEN_KEY) to seal what it
// keeps.
func (s *Server) signIns() SignInStore {
	if s.SignIns == nil || s.Launch.Sealer == nil {
		return nil
	}
	return s.SignIns()
}

// signInHash is how an ID a browser or the CLI holds is kept in the
// database: its SHA-256 hash, so the rows can't be used to sign in.
func signInHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// sealTokens seals access keys for the record id; openTokens opens them.
func (s *Server) sealTokens(id string, toks []string) []byte {
	return s.Launch.Sealer.Seal(id, strings.Join(toks, "\n"))
}

func (s *Server) openTokens(id string, sealed []byte) ([]string, error) {
	plain, err := s.Launch.Sealer.Open(id, sealed)
	if err != nil || plain == "" {
		return nil, err
	}
	return strings.Split(plain, "\n"), nil
}

// SweepSignInsOnce deletes the sign-ins that ended from the database and
// cancels the access keys of codes nobody collected: one pass, for the
// due-work job (#4905, #1184), whose lease keeps it to one copy.
func (s *Server) SweepSignInsOnce(ctx context.Context) { s.sweepSignInsOnce(ctx) }

// SweepSignInsEvery is about how often a sweep of sign-ins is due.
const SweepSignInsEvery = sweepSignInsEvery

// sweepSignInsEvery is about how often a sweep of sign-ins is due.
const sweepSignInsEvery = 5 * time.Minute

func (s *Server) sweepSignInsOnce(ctx context.Context) {
	db := s.signIns()
	if db == nil {
		return
	}
	now := s.Now()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	ended, err := db.DeleteExpiredSignIns(ctx, store.SignInSweep{Now: now, TriesBefore: now.Add(-pwTryWindow),
		CountsBefore: now.Add(-deviceFor), NewKeysBefore: now.Add(-newKeyWait), NoticesBefore: now.Add(-deviceNoticesFor)})
	if err != nil {
		s.Log.Warn("deleting ended sign-ins", "err", err)
		return
	}
	for _, e := range ended {
		id := cliCodeSealID(e.ID)
		switch {
		case e.Device:
			id = deviceSealID(e.ID)
		case e.Setup:
			id = setupKeysSealID(e.ID)
		}
		if toks, err := s.openTokens(id, e.Tokens); err == nil {
			s.cancelAllUnclaimed(toks, now)
		}
	}
}

type job struct {
	ID       string
	Repo     string
	Days     int
	Started  time.Time
	Progress string
	Done     bool
	Err      string
	Report   *replay.Report
	saved    bool // written to the database
	// rid is the ID of the repository the read is of, when it was known
	// (reportRepoID): a new repository with a reused name has another ID,
	// and never shows this read (#104). "" when unknown.
	rid string

	// remote: a read another server copy runs, shown here from the shared
	// row (ReplayJobs); never run, counted or saved here. shared: this
	// copy claimed the shared row and writes it. rev is the shared row's
	// report version this copy has; sharedRep the report last written;
	// wrote when the row was last written; shareMu keeps writes in order.
	// basis is the read a start was decided from (its Started), zero for
	// the job's own Started (ClaimReplayJob).
	// beating: in requests mode, this copy's shared read is between
	// beat and its stop, so beatReads writes its row.
	remote, shared, beating bool
	rev                     int64
	sharedRep               *replay.Report
	wrote                   time.Time
	shareMu                 *sync.Mutex
	basis                   time.Time

	// Ended is when the read finished (Done), with its numbers or Err;
	// zero for a job read back from the database. Reading the changed
	// files after the numbers doesn't move it.
	Ended time.Time

	// files: the numbers are shown (Done) but run is still reading the
	// changed files, the longest part (up to its 10-minute limit). Such a
	// job still counts against MaxRunning (runningJobsLocked) and isn't
	// forgotten (evictLocked) until run returns. Guarded by Server.mu.
	files bool
}

// hostName is how screens name the code host ("Open on [host]"): its
// adapter's title. GitHub is the only code host adapter today (codeHost).
var hostName = githubhost.Host{}.Spec().Title

// hostOrgNoun is the code host's own word for an organization, from its
// adapter: "GitHub organization acme" (docs/design/orgs, "Words on
// screen").
var hostOrgNoun = (&githubhost.Adapter{}).Info().Nouns.Organization

// defaultWebBase is where links go when the code host adapter can't say.
const defaultWebBase = string(githubhost.DefaultWeb)

// webBase is the web address of the code host's pages, without a closing
// slash, from its adapter, so links are right on an Enterprise server too.
func (s *Server) webBase() string {
	if b := codehost.WebBase(s.codeHost()); b != "" {
		return b
	}
	return defaultWebBase
}

// repoURL is repo's own page on the code host, as its adapter links it.
func (s *Server) repoURL(repo string) string {
	return s.hostPage(codehost.PageRepo, repo, s.webBase()+"/"+repo)
}

// hostPage is the link to the code host's page p for repo, from its
// adapter, or fallback when the adapter has no such page.
func (s *Server) hostPage(p codehost.Page, repo, fallback string) string {
	if l, ok := hostWeb(s.webBase()).PageLink(p, repo); ok && l.URL != "" {
		return l.URL
	}
	return fallback
}

// New prepares a server, and applies the server file's outbound rules to
// every outside call (safehttp.SetOutbound). It fails when the built-in
// templates are broken or a value in the server's file can't be used.
func New(gh *github.Client, cfg config.Config, log *slog.Logger) (*Server, error) {
	s := &Server{GitHub: gh, Config: cfg, Log: log, Now: time.Now, PublicURL: os.Getenv("MERGEPACE_PUBLIC_URL"), DocsBase: os.Getenv("MERGEPACE_DOCS_URL"), WorkerImage: os.Getenv(workerImageEnv), ClientIPHeader: os.Getenv("MERGEPACE_CLIENT_IP_HEADER"), Events: &events.Log{}, SeenAgents: &agents.Book{Store: &agents.Memory{}}, Approvals: &approvals.Store{}, Issued: &agenttoken.Registry{}, jobs: map[string]*job{}, pages: map[string]*template.Template{},
		hooks: make(chan struct{}, maxWebhookCalls)}
	s.SupportURL = strings.TrimSpace(os.Getenv(help.SupportEnv))
	if err := help.CheckSupportURL(s.SupportURL); err != nil {
		return nil, err
	}
	var err error
	if s.legal, err = loadLegal(cfg); err != nil {
		return nil, err
	}
	// cfg is the server's own file: only it may allow private addresses
	// or a proxy (trust design, section 9). A value that can't be read
	// stops start, as a bad legal file does; nothing set keeps the default.
	if s.outbound, err = cfg.OutboundRules(); err != nil {
		return nil, err
	}
	safehttp.SetOutbound(s.outbound)
	s.health.lastHook = s.Now() // the clock for "no webhook for" starts now
	s.started = s.Now()         // All repositories' numbers load from here
	s.funcs = s.templateFuncs()
	return s, nil
}

// templateFuncs are the functions the page templates call.
func (s *Server) templateFuncs() template.FuncMap {
	funcs := template.FuncMap{
		"groupedText":    groupedText,
		"hostName":       func() string { return hostName },
		"settingsHref":   settingsHref,
		"repoTabs":       func() []repoTab { return repoTabs },
		"static":         func(name string) string { return embeddedStatic().URL(name) },
		"legalOn":        func(name string) bool { return s.legal[name] != nil },
		"howStrip":       func(repo string) *howData { return s.howStrip(repo) },
		"setupSuggest":   s.setupSuggestCard,
		"when":           when,
		"whenText":       whenText,
		"localTimes":     func(text string) template.HTML { return localTimes(text, s.Now()) },
		"timeScript":     func() template.JS { return template.JS(timeScript) },
		"join":           strings.Join,
		"setupRowsOf":    setupRowsOf,
		"agentRowOf":     agentRowOf,
		"launcherFormOf": launcherFormOf,
		"hasPrefix":      strings.HasPrefix,
		"primaryIf":      primaryIf,
		"setupAt":        setupAt,
		"settingsAt":     settingsAt,
		"dict":           dict,
		"unreadWords":    digest.UnreadWords,
		// repoURL is the repository's page on the code host.
		"repoURL": s.repoURL,
		// pullURL is a pull request's page on the code host.
		"pullURL":   func(repo string, pr int) string { return pullURL(linksOf(s), repo, pr) },
		"hours":     replay.FormatHours,
		"minutes":   replay.FormatMinutes,
		"cancelled": replay.CancelledLine,
		// suggestions are the Report's "You can change" and "Already on", each
		// with its one action (report.go).
		"suggestions":  s.suggestionGroups,
		"notAvailable": func() string { return replay.NotAvailable },
		"barPct":       barPct,
		// replayEmpty, replayNotice and replayHotTable let the replay
		// page's block reach the shared components (report.go, #4148).
		"replayEmpty":    func(text string) *uiEmpty { return uiMsg{}.Empty(text) },
		"replayNotice":   func(text string) *uiNotice { return uiMsg{}.Notice(text) },
		"replayHotTable": replayHotTable,
		// The shared pieces from page data (components.go, #4197).
		"uiPost":   uiPostAction,
		"uiButton": uiFormAction,
		"uiNotice": uiToneNotice,
		"uiSaved":  uiSavedNote,
		"uiLooser": uiLooserAsk,
		"partial":  s.partial,
		"lazyBody": s.lazyBody,
		"rowWith":  rowWith,
		"uiEmpty":  func(text string) *uiEmpty { return uiMsg{}.Empty(text) },
		"uiInfo":   func(text string) *uiNotice { return uiMsg{}.Notice(text) },
		"uiBad":    func(text string) *uiNotice { return uiMsg{}.Bad(text) },
		"duo":      duo,
		// budgetEach and budgetReached are a usage budget form's two choices.
		"budgetEach":    func(week, notify bool) *uiChoices { e, _ := budgetChoices(week, notify); return e },
		"budgetReached": func(week, notify bool) *uiChoices { _, r := budgetChoices(week, notify); return r },
		"plural": func(n int, one, many string) string {
			if n == 1 {
				return "1 " + one
			}
			return fmt.Sprintf("%d %s", n, many)
		},
		"spanPct":   spanPct,
		"menuLimit": func() int { return menuLimit },
		"first":     func(n int, list []string) []string { return list[:min(n, len(list))] },
		"list":      func(v ...int) []int { return v },
		"add":       func(a, b int) int { return a + b },
		"stateWord": stateWord,
		"lines":     func(s []string) string { return strings.Join(s, "\n") },
		// troubleshooting links a message to its Troubleshooting entry.
		"troubleshooting": troubleshootingFor,
		"sentence": func(s string) string {
			if s == "" {
				return ""
			}
			s = strings.ToUpper(s[:1]) + s[1:]
			if !strings.HasSuffix(s, ".") {
				s += "."
			}
			return s
		},
		"pct": func(part, whole int) string {
			if whole == 0 {
				return "0%"
			}
			return fmt.Sprintf("%.0f%%", 100*float64(part)/float64(whole))
		},
	}
	return funcs
}

// pageSources lists the template files of each page. Every page gets the
// report sections and the repository header; the Rules page also gets the
// two forms it shows.
var pageSources = map[string][]string{"org": nil, "repo": nil, "report": nil, "replay": nil, "agents": {"templates/clilogin.html", "templates/worksources.html", "templates/integration_fields.html"}, "setup": {"templates/org.html"}, "signin": nil, "connectgroup": nil, "clilogin": nil, "docs": nil, "support": nil, "help": nil,
	"needs":           nil,
	"find":            nil,
	"account":         nil,
	"removed":         nil,
	"stopusing":       nil,
	"team_modelkey":   nil,
	"knowledge":       {"templates/integration_fields.html"},
	"security":        nil,
	"undomerge":       nil,
	"report_maketask": nil,
	"task":            nil,
	"work":            {"templates/worksources.html", "templates/integration_fields.html"},
	"admin":           nil,
	"operator":        nil,
	"settingspage":    {"templates/digestcard.html", "templates/integration_fields.html"},
	"devparts":        nil,
	"devmessages":     nil,
	"merging":         {"templates/mergingparts.html"},
	"digest":          nil,
	"customize":       nil,
	"invite":          nil,
	"levels":          {"templates/people.html", "templates/integration_fields.html", "templates/knowledge.html"},
	"checking":        nil,
	"livepublic":      nil,
	"soon":            nil}

// pageTemplates returns a page's templates, parsing them the first time the page is
// shown: parsing all of them for every Server cost about a megabyte each,
// which added up over the hundreds of servers the tests make. The
// templates are built in, so a failure here is a bug in them (a test shows
// it), not something a person can fix.
func (s *Server) pageTemplates(page string) *template.Template {
	if page == "home" {
		page = "org" // error pages and the home page render as "home"
	}
	s.pagesMu.Lock()
	defer s.pagesMu.Unlock()
	if t, ok := s.pages[page]; ok {
		return t
	}
	extra, ok := pageSources[page]
	if !ok {
		return nil
	}
	files := append([]string{"templates/layout.html", "templates/parts.html", "templates/report.html", "templates/flow_strip.html", "templates/repohead.html", "templates/usage.html", "templates/usage_suggest.html"}, extra...)
	if page != "report" { // report.html is parsed above
		files = append(files, "templates/"+page+".html")
	}
	t, err := template.New("layout.html").Funcs(s.funcs).ParseFS(templateFS, files...)
	if err != nil {
		panic("the built-in " + page + " page's templates are broken: " + err.Error())
	}
	s.pages[page] = t
	return t
}

// Handler is Routes for tests and the simulator, which set the server up
// themselves: a setup mistake panics there, naming the test that made it.
// The server itself uses Routes, and stops with its error.
func (s *Server) Handler() http.Handler {
	h, err := s.Routes()
	if err != nil {
		panic(err)
	}
	return h
}

// Routes returns the app's routes, or an error when the server is set up
// wrongly (the connector without its sign-in check): the server must not
// start then. Call it once the Router is set: it also lets the claims tell
// who made an access key (keyMaker), reading the keys a take-over needs
// first (keyPrefetch).
func (s *Server) Routes() (http.Handler, error) {
	if s.Router != nil && s.Router.PlannerCanStart == nil {
		s.Router.PlannerCanStart = s.plannerCanStart
	}
	if s.Router != nil && s.Router.QuarantinedFailed == nil {
		s.Router.QuarantinedFailed = s.quarantinedFailed
	}
	if s.Router != nil && s.Router.Kinds == nil {
		// A kind of work that asks for a size raises its tasks' tiers
		// (docs/design/kinds/builders.md, "Which agent"): saved settings
		// only. A read that fails lowers no tier (route.Router.Kinds).
		s.Router.Kinds = func(ctx context.Context, repo string) ([]reviewkinds.Kind, error) {
			return kindReadsOf(ctx, s, repo).kinds(repo)
		}
	}
	if s.Router != nil && s.Router.Leases != nil && s.Router.Leases.KeyMaker == nil {
		s.Router.Leases.KeyMaker = s.keyMaker
		if s.Router.Leases.KeyPrefetch == nil {
			s.Router.Leases.KeyPrefetch = s.keyPrefetch
		}
	}
	s.watchEvents()
	mux := http.NewServeMux()
	// The "nothing here" page lists the person's repositories, so it is
	// always behind sign-in (s.ui), like every other page.
	page := s.ui(s.notFound)
	files := embeddedStatic()
	mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") { // no file lists
			page.ServeHTTP(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
	// The user guide: public, the same for everyone (docs.go).
	if site, err := builtGuide(s.docsOutside()); err != nil {
		s.Log.Error("reading the user guide", "err", err)
	} else {
		s.docsSite = site
	}
	registerPauseAll(s, mux) // Pause all, Resume all (pauseall.go)
	s.siteFileRoutes(mux)    // favicon.ico, robots.txt, security.txt (sitefiles.go)
	mux.HandleFunc("GET /privacy", s.legalPage("privacy"))
	mux.HandleFunc("GET /terms", s.legalPage("terms"))
	registerHelp(s, mux) // /support (helppage.go)
	mux.HandleFunc("GET /docs", s.docs)
	mux.HandleFunc("GET /docs/{page...}", s.docs)
	// The worker's install script and builds: public, for curl (install.go).
	mux.HandleFunc("GET /install", s.install)
	mux.HandleFunc("GET /download/{file}", s.download)
	healthz := func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok", s.commit()) }
	mux.Handle("POST /client-error", s.ui(clienterr.Handler(clienterr.Deps{
		Mux: mux,
		Known: func(name string) bool {
			_, ok := embeddedStatic().hashes[name]
			return ok && strings.HasSuffix(name, ".js")
		},
		Person: func(r *http.Request) string {
			if s.Auth != nil {
				if u := s.Auth.Current(r); u != nil {
					return "u:" + u.Login + ":" + strconv.FormatInt(u.ID, 10)
				}
			}
			return "shared"
		},
		Now: func() time.Time { return s.Now() },
		Log: func() *slog.Logger { return s.Log },
	})))
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /readyz", s.readyz) // 503 until the database is reached (health.go)
	// The same two without the final "z": Google Cloud Run answers public
	// paths ending in "z" itself, so checks from outside use these there.
	mux.HandleFunc("GET /health", healthz)
	mux.HandleFunc("GET /ready", s.readyz)
	mux.HandleFunc("GET /healthz/deep", s.healthzDeep) // for a private alert from outside (health.go)
	mux.HandleFunc("GET /healthz/app", s.healthzApp)   // for a public status page: is the app up?
	// Go's profiles, for the server-wide access key only (pprof.go).
	s.pprofRoutes(mux)
	// Sign in: the page, the password form, and signing out (GitHub
	// sign-in or the web password, decided per request).
	mux.HandleFunc("GET /login", s.loginPage)
	mux.Handle("POST /login", s.sameOrigin(http.HandlerFunc(s.passwordLogin)))
	mux.Handle("POST /logout", s.sameOrigin(http.HandlerFunc(s.logout)))
	mux.HandleFunc("GET /signed-out", s.signedOutPage)
	if s.Auth != nil {
		mux.HandleFunc("GET /login/github", s.Auth.Login)
		mux.HandleFunc("GET /auth/callback", s.Auth.Callback)
		// Sign in with your company (companysignin.go).
		mux.Handle("POST /login/company", s.sameOrigin(http.HandlerFunc(s.companyStart)))
		mux.HandleFunc("GET "+companyCallbackPath, s.companyFinish)
		// Sign in with another code host (internal/hostsignin).
		if h := s.MoreSignIns.Hosts; h != nil {
			h.Problem = func(w http.ResponseWriter, r *http.Request, code int, next, problem string) {
				s.renderSignin(w, r, code, signinData{Next: next, HostProblem: problem})
			}
			mux.HandleFunc("GET "+hostsignin.StartPath, h.Start)
			mux.HandleFunc("GET "+hostsignin.FinishPath, finishHostSignIn(s, h))
		}
		// Connect a doc source by signing in with it (internal/docsignin).
		docsSignInRoutes(s, mux)
		// Connect a group of one (internal/groupconnect).
		if h := s.MoreSignIns.Groups; h != nil {
			h.Wait = pageWait(connectGroupWait)
			h.Show = func(w http.ResponseWriter, _ *http.Request, code int, v groupconnect.View) {
				name := "connectgroup"
				if v.Part {
					name = "connectgroup-part"
				}
				renderPlainAs(s, w, "connectgroup", name, code, struct {
					uiMsg
					groupconnect.View
				}{View: v})
			}
			mux.HandleFunc("GET "+groupconnect.PagePath, h.Page)
			mux.HandleFunc("GET "+groupconnect.PartPath, h.Part)
			mux.Handle("POST "+groupconnect.PagePath, s.sameOrigin(http.HandlerFunc(h.Connect)))
			mux.Handle("POST "+groupconnect.DisconnectPath, s.sameOrigin(http.HandlerFunc(h.Disconnect)))
			mux.HandleFunc("GET "+groupconnect.FinishPath, h.Finish)
		}
	}
	// The live page: no sign-in, only for repositories the server's file
	// lists (internal/web/livepublic, junction.go).
	mux.Handle("GET /live/{owner}/{name}", livePage(s))
	mux.Handle("GET /{$}", s.ui(s.home))
	mux.Handle("GET /home/part", s.ui(s.homePart))
	mux.Handle("GET /open", s.ui(s.open))
	// The first run (firstrun.go): the steps, their checks while waiting,
	// "Write a first task", and where GitHub comes back after installing.
	mux.Handle("GET /start", s.ui(s.startPage))
	mux.Handle("GET /start/part", s.ui(s.startPart))
	mux.Handle("GET /start/task", s.ui(s.startTask))
	mux.Handle("POST /r/{owner}/{name}/start/land", s.settingsUI(s.startLanding))
	mux.Handle("POST /r/{owner}/{name}/start/on", s.settingsUI(startOn(s)))
	mux.Handle("GET /installed", s.ui(s.installed))
	// Opening a repository's page restarts its stopped dispatcher backstop,
	// as agent calls and webhooks do (#3497, #3503).
	mux.Handle("GET /r/{owner}/{name}", s.ui(s.overviewRedirect))
	mux.Handle("GET /r/{owner}/{name}/today", s.ui(s.repoPage))
	// A repository page's frame asks here whether its access check has
	// ended (access.go, #281).
	mux.Handle("GET /r/{owner}/{name}/checking", s.ui(s.accessCheckPart))
	// Needs you's "See the change" on a looser runs_as change (repo.go).
	mux.Handle("POST /r/{owner}/{name}"+runsAsSeenPath, s.ui(s.openRunsAs))
	mux.Handle("GET /r/{owner}/{name}/live", s.ui(s.repoLive))
	mux.Handle("GET /r/{owner}/{name}/changes", s.ui(s.repoChanges))
	mux.Handle("GET /r/{owner}/{name}/junction", s.ui(s.repoJunction))
	mux.Handle("GET /r/{owner}/{name}/report", s.ui(s.reportPage))
	mux.Handle("GET /r/{owner}/{name}/report/part", s.ui(s.reportPart))
	mux.Handle("GET /r/{owner}/{name}/report/activity", s.ui(s.reportActivity))
	mux.Handle("POST /r/{owner}/{name}/report/undo", s.settingsUI(s.undoSuggestion))
	mux.Handle("POST /r/{owner}/{name}/report/learn/stop", s.settingsUI(learnEnd(s, false)))
	mux.Handle("POST /r/{owner}/{name}/report/learn/undo", s.settingsUI(learnEnd(s, true)))
	mux.Handle("GET /r/{owner}/{name}/report/make-task", s.ui(s.reportMakeTask))
	mux.Handle("POST /r/{owner}/{name}/report/make-task", s.settingsUI(s.reportMakeTaskPost))
	mux.Handle("POST /r/{owner}/{name}/report/make-task/undo", s.settingsUI(s.reportMakeTaskUndo))
	mux.Handle("GET /r/{owner}/{name}/report.json", s.ui(s.reportJSON))
	s.levelPagesRoutes(mux) // the organization's page (levelpages.go)
	mergingRoutes(s, mux)   // mergingpage.go
	oldRulesRoutes(s, mux)  // what the old Rules page called (oldrules.go)
	// Customize your rules (customize.go): the lines as sentences, picked.
	mux.Handle("POST /r/{owner}/{name}/rules/customize", s.settingsUI(s.saveCustomize))
	mux.Handle("POST /r/{owner}/{name}/rules/undo", s.settingsUI(s.undoRules))
	// Rules › Principles (rulesprinciples.go): saved at once.
	mux.Handle("POST /r/{owner}/{name}/rules/principles", s.settingsUI(s.savePrinciples))
	// Rules › Rules for agents and references (rulesagents.go).
	mux.Handle("POST /r/{owner}/{name}/rules/agent-rules", s.settingsUI(s.saveAgentRules))
	s.agentCheckNotRunRoutes(mux) // "Mark as not run here" on an agent check (agentcheck_notrun.go)
	mux.Handle("GET /r/{owner}/{name}/rules/pickers/folders", s.ui(s.pickerFolders))
	mux.Handle("GET /r/{owner}/{name}/rules/pickers/labels", s.ui(s.pickerLabelList))
	// The Agents page (was the Agents tab): old /agents links land on the same
	// section of it (teamMoved).
	mux.Handle("GET /r/{owner}/{name}/agents", s.ui(s.agentsPage))
	mux.Handle("POST /r/{owner}/{name}"+lighterDismissPath, s.ui(s.dismissLighter)) // agentspage.go
	mux.Handle("GET /r/{owner}/{name}/team", s.ui(s.teamMoved))
	// Add agents › CI's "Open the file on GitHub": saves the launcher to
	// add once the file lands (cioffer.go).
	mux.Handle("POST /r/{owner}/{name}/agents/ci-file", s.ui(s.ciFileOpen))
	// "Allow" on a task held for a person, in the Overview's "Waiting
	// for you" (needsperson.go).
	mux.Handle("POST /r/{owner}/{name}/tasks/allow", s.ui(s.allowTask))
	// "Hand it out again" on a task set aside after too many review rounds
	// (repo.go, #316): a person only.
	mux.Handle("POST /r/{owner}/{name}/tasks/hand-out-again", s.ui(s.handOutAgain))
	mux.Handle("POST /r/{owner}/{name}"+teamFixPath, s.ui(s.pressTeamFix)) // a fix Mergepace's team suggested (needsperson_recovery.go)
	// "Start a builder on this pull request now" on a stuck agent pull
	// request (startbuilder.go, #5721): an admin only.
	mux.Handle("POST /r/{owner}/{name}"+startBuilderPath, s.ui(s.startBuilder))
	// "Use these" on an Up next task's suggested files (pathsuggest.go).
	mux.Handle("POST /r/{owner}/{name}"+useFilesPath, s.ui(s.useFiles))
	// Mergepace's list: the page, and its add, edit and remove (#257).
	mux.Handle("GET /r/{owner}/{name}/tasks", s.ui(s.taskListPage))
	mux.Handle("GET /r/{owner}/{name}/tasks/board", s.ui(s.workBoardPart)) // the Work board's refresh (work.go)
	mux.Handle("POST /r/{owner}/{name}/tasks/add", s.ui(s.taskListAdd))
	mux.Handle("POST /r/{owner}/{name}/tasks/edit", s.ui(s.taskListEdit))
	mux.Handle("POST /r/{owner}/{name}/tasks/remove", s.ui(s.taskListRemove))
	// Apply and Skip on an improvement proposal in Needs you (proposalsui.go).
	s.proposalsRoutes(mux)
	// Apply and Skip on a token report suggestion (usage_suggest.go).
	s.tokenReportRoutes(mux)
	// Accept and Ignore on new test files in Needs you (principlecheck.go).
	mux.Handle("POST /r/{owner}/{name}"+testFilesAcceptPath, s.ui(s.decideTestFiles))
	mux.Handle("POST /r/{owner}/{name}"+testFilesIgnorePath, s.ui(s.decideTestFiles))
	// Add them and Not these on new risky-file patterns in Needs you
	// (needsperson.go).
	mux.Handle("POST /r/{owner}/{name}"+riskyNewAddPath, s.ui(s.riskyNewAdd))
	mux.Handle("POST /r/{owner}/{name}"+skillReviewPath, s.ui(s.skillReviewDecide))
	mux.Handle("POST /r/{owner}/{name}"+riskyNewHidePath, s.ui(s.riskyNewHide))
	// Let it merge on a failing principle in Needs you (principlewaive.go).
	mux.Handle("POST /r/{owner}/{name}"+letMergePath, s.ui(s.letMerge))
	mux.Handle("GET /r/{owner}/{name}/setup", s.ui(s.setupPage))
	// The Setup page's buttons (setup.go); each comes back to the page.
	mux.Handle("POST /r/{owner}/{name}/setup/{action}", s.ui(s.setupAction))
	// Setup's one button that starts a setup run (setup_suggest.go).
	mux.Handle("POST /r/{owner}/{name}/setup-suggest", s.ui(s.setupSuggestPress))
	mux.Handle("POST /r/{owner}/{name}/settings-change", s.ui(s.settingsChangePress))
	// Notifications and following pull requests (notify.go).
	mux.Handle("GET "+needsPath, s.ui(s.needsPage))
	mux.Handle("GET /notifications", s.ui(notificationsMoved))
	mux.Handle("POST /notifications/read", s.ui(s.markReadPage))
	mux.Handle("POST /notifications/keep", s.ui(s.keepLooserPage))
	emailRoutes(mux, s) // "Email me" on Notifications (notify_email.go)
	// The account page, Delete my account and Sign out or Disconnect on a
	// row are also a company-only account's (accountUI); its sign-in methods (accountlink.go): Link
	// another and its confirmation, and Unlink, each a same-origin form.
	mux.Handle("GET /account", s.accountUI(s.accountPage))
	mux.Handle("POST /account/delete", s.accountUI(s.deleteAccount))
	mux.Handle("POST "+linkGitHubPath, s.linkOrigin(s.linkGitHub))
	mux.Handle("POST "+linkCompanyPath, s.linkOrigin(s.linkCompany))
	mux.Handle("GET "+auth.LinkPath, s.accountUI(s.linkPage))
	mux.Handle("POST "+auth.LinkPath, s.linkOrigin(s.confirmLink))
	mux.Handle("POST "+unlinkPath, s.linkOrigin(s.unlink))
	mux.Handle("POST "+signOutEverywherePath, s.ui(s.signOutEverywhere))
	// Sign out and Disconnect on a row are a company-only account's too
	// (#5800): they only take access away.
	mux.Handle("POST "+signOutBrowserPath, s.accountUI(s.signOutBrowser))
	mux.Handle("GET "+signOutEverywherePath, s.ui(s.finishSignOutEverywhere))
	s.registerAdmin(mux)
	mux.HandleFunc("GET /dev/parts", s.devPartsPage)
	mux.HandleFunc("GET /dev/messages", s.devMessagesPage)
	mux.HandleFunc("GET "+accountDeletedPath, s.accountDeleted)
	mux.Handle("POST /r/{owner}/{name}/follow", s.ui(s.followPage))
	mux.Handle("POST /r/{owner}/{name}/unfollow", s.ui(s.followPage))
	// The forms keep their addresses; after saving they lead back to Rules.
	mux.Handle("POST /r/{owner}/{name}/settings", s.settingsUI(s.saveSettings))
	mux.Handle("POST /r/{owner}/{name}/settings/merge", s.settingsUI(s.saveMerge))
	mux.Handle("POST /r/{owner}/{name}/settings/merge/require", s.settingsUI(s.requireCheck))
	mux.Handle("POST /r/{owner}/{name}/mode", s.settingsUI(s.modePage))
	// Stop using Mergepace (stopusing.go): admins, from the Rules tab.
	mux.Handle("GET /r/{owner}/{name}/decisions", s.ui(decisionsMoved(s)))
	mux.Handle("GET /r/{owner}/{name}/knowledge", s.ui(leanPage(s, drawKnowledge)))
	mux.Handle("GET /r/{owner}/{name}/knowledge/files", s.ui(docFiles(s)))
	mux.Handle("GET /r/{owner}/{name}/knowledge/add", s.ui(knowledgeAdd(s)))
	mux.Handle("POST /r/{owner}/{name}/knowledge/not-now", s.settingsUI(knowledgeNotNow(s)))
	mux.Handle("POST /r/{owner}/{name}/knowledge/move", s.settingsUI(knowledgeMove(s)))
	mux.Handle("POST /r/{owner}/{name}/decisions", s.ui(s.recordDecisionPage))
	mux.Handle("POST /r/{owner}/{name}/decisions/strike", s.ui(s.strikeDecisionPage))
	mux.Handle("POST /r/{owner}/{name}/decisions/move", s.ui(s.moveDecisionPage))
	mux.Handle("POST /r/{owner}/{name}/decisions/confirm", s.ui(s.confirmSuggestionPage))
	mux.Handle("POST /r/{owner}/{name}/decisions/dismiss", s.ui(s.dismissSuggestionPage))
	workspaceDecisionsRoutes(s, mux)
	// The Security page (securitypage.go): admins only, from Rules › More.
	mux.Handle("GET /r/{owner}/{name}/security", s.ui(s.securityPage))
	mux.Handle("POST /r/{owner}/{name}/security/dismiss", s.ui(s.dismissSecurityPage))
	mux.Handle("GET /r/{owner}/{name}/stop", s.ui(s.stopPage))
	mux.Handle("POST /r/{owner}/{name}/stop", s.ui(s.stopUsing))
	mux.Handle("POST /r/{owner}/{name}/usage/{id}/ignore", peopleOnly(s.ui(s.ignoreUsage)))
	mux.Handle("POST /connect/tokens", s.ui(s.makeToken))
	mux.Handle("GET /cli/login", s.ui(s.cliLogin))
	mux.Handle("POST /cli/login", s.ui(s.cliApprove))
	mux.Handle("POST /api/v1/cli/exchange", http.HandlerFunc(s.cliExchange))
	mux.Handle("GET /cli/device", s.ui(s.cliDevice))
	mux.Handle("POST /cli/device", s.ui(s.cliDevicePost))
	mux.Handle("POST /api/v1/cli/device", http.HandlerFunc(s.apiDeviceStart))
	mux.Handle("POST /api/v1/cli/device/token", http.HandlerFunc(s.apiDeviceToken))
	mux.Handle("GET /cli/setup", s.ui(s.cliSetup))
	mux.Handle("GET /cli/setup/part", s.ui(s.cliSetupPart))
	mux.Handle("POST /cli/setup", s.ui(s.cliSetupMake))
	mux.Handle("POST /cli/setup/approve", s.ui(s.cliSetupDecide))
	mux.Handle("POST /api/v1/cli/setup", http.HandlerFunc(s.apiSetupStart))
	mux.Handle("POST /api/v1/cli/setup/token", http.HandlerFunc(s.apiSetupToken))
	// CI jobs sign in with their identity token, no key (ciLogin.go).
	mux.Handle("POST /api/v1/ci-login", http.HandlerFunc(s.apiCILogin))
	mux.Handle("POST /connect/tokens/cancel", s.ui(s.cancelToken))
	mux.Handle("POST /r/{owner}/{name}/agents/keys/cancel-all", s.ui(s.cancelAllTokens))
	mux.Handle("POST /replay", s.ui(s.startReplay))
	mux.Handle("GET /replay/{id}", s.ui(s.showReplay))
	mux.Handle("GET /replay/{id}/status", s.ui(s.replayStatus))
	mux.Handle("GET /replay/{id}/json", s.ui(s.replayJSON))
	// Old addresses lead to the new pages.
	mux.Handle("GET /r/{owner}/{name}/history", s.ui(s.historyMoved))
	mux.Handle("GET /r/{owner}/{name}/settings", s.ui(s.settingsMoved))
	mux.Handle("GET /r/{owner}/{name}/settings/merge", s.ui(s.mergeMoved))
	mux.Handle("GET /connect", s.ui(s.connectMoved))
	mux.Handle("GET /board", s.ui(s.legacy))
	mux.Handle("GET /settings", s.accountUI(s.settingsPage)) // settingspage.go
	mux.Handle("GET /agents", s.ui(s.connectMoved))
	s.apiRoutes(mux)
	// Errors from a team's app, signed by its error tool (#569).
	mux.Handle(apperrors.Route, apperrors.Hook(appErrorsDeps(s)))
	// Previews of a pull request's commit, signed by any deploy tool, for
	// Try the app (previewHookDeps, #1523).
	mux.Handle(deploy.HookRoute, deploy.Hook(previewHookDeps(s)))
	// "Run again" on a check from another app that never finished
	// (runagain.go, #4176).
	mux.Handle("POST /r/{owner}/{name}"+runAgainPath, s.ui(s.runAgain))
	s.peopleRoutes(mux)       // who has which role at a level, grants and invite links (people.go)
	s.companySetupRoutes(mux) // an organization's own sign-in, set up on its People tab (companysetup.go)
	// The daily digest's pages, API and Rules card (digest.go).
	s.digestRoutes(mux)
	s.awayRoutes(mux)      // "Going away?", "I'm back" and the way back (away.go)
	s.undoRoutes(mux)      // "Undo this merge" (undomerge.go)
	makeRuleRoutes(s, mux) // Not now on "Make this a rule?" (suggestion_rows.go)
	s.whyRoutes(mux)       // the "why" pages of a pull request and a task (why.go)
	panelRoutes(s, mux)
	mux.Handle("GET /find", findRoute(s)) // the box in the app bar (findbox.go)
	if err := s.mcpRoutes(mux); err != nil {
		return nil, err
	}
	// Signed by GitHub, so not behind the web password.
	mux.HandleFunc("POST /webhooks/github", s.webhook)
	if g := s.MoreSignIns.Groups; g != nil {
		// Groups', not MoreSignIns.Hooks: that one is only set with the
		// database, after the routes are made.
		if k, ok := g.Hooks.(*hosthooks.Keeper); ok {
			k.Blocked, k.Refuse = s.hookBlocked, s.hookFailed
			mux.HandleFunc("POST "+hosthooks.ReceivePath, k.Receive)
		}
	}
	companySyncRoutes(s, mux) // each call with a company's own key (companysetup.go)
	mux.HandleFunc("POST /hooks/plans/{kind}", s.plansHook)
	mux.Handle("GET /plans/upgrade", s.ui(s.planUpgrade))
	// Called by the host's scheduler with MERGEPACE_TICK_SECRET, so not
	// behind sign-in either (tick.go).
	mux.HandleFunc("POST "+TickPath, s.tick)
	// Anything else: JSON for the API (answered before sign-in, since it
	// reveals nothing and API clients carry no session), or a page with a
	// way back.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.notFound(w, r)
			return
		}
		page.ServeHTTP(w, r)
	})
	// Server errors and panics are counted for /healthz/deep, and a
	// panic is answered 500 in plain words (errcount.go). Pages asked for
	// on another address than MERGEPACE_PUBLIC_URL go there
	// (canonicalhost.go). In requests mode each request runs a slice of
	// due work before it returns (tick.go). Pages, styles and scripts go
	// out gzipped when the browser asks, answers that can show a secret
	// never (internal/web/compress). A press that leads to another site
	// opens it (internal/web/offsite).
	return s.countInFlight(compress.Handler(s.securityHeaders(offsite.Handler(s.countErrors(s.noteProxy(s.canonicalHost(s.dueSlice(slowpage.Handler(s.Launch.Presses.Handler(panelAnswers(s, taskPanelAnswers(s, mux))), s.Now, s.Log))))))))), nil
}

// msgSessionUnconfirmed is the answer to a form whose session can't be
// confirmed because the database, where sessions are kept, doesn't answer.
const msgSessionUnconfirmed = "Mergepace can't reach its database right now. Try again in a minute."

// ui protects a page: with GitHub sign-in when it is on, otherwise with the
// web password when one is set (see passwordGate).
func (s *Server) ui(h http.HandlerFunc) http.Handler {
	h = finishPress(s.soon(h))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Auth != nil {
			if r.Method == http.MethodGet && r.Header.Get("HX-Request") == "" {
				if s.Auth.Current(r) == nil {
					if isJSONRoute(r) {
						writeErr(w, http.StatusUnauthorized, msgSignInAgain)
						return
					}
					http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
					return
				}
			} else if u, why := s.Auth.Check(r); u == nil {
				// Refused either way (fail closed). While the database
				// can't confirm the session, signing in again would fail
				// too: say to try again instead (#2102).
				if why == auth.RefusedOutage {
					w.Header().Set("Retry-After", "60")
					http.Error(w, msgSessionUnconfirmed, http.StatusServiceUnavailable)
					return
				}
				switch {
				case isJSONRoute(r):
					writeErr(w, http.StatusUnauthorized, msgSignInAgain)
				case isHX(r):
					// Nothing swaps a whole page into a card: htmx goes to
					// the sign-in page itself.
					w.Header().Set("HX-Redirect", "/login?next="+url.QueryEscape(hxBackTo(r)))
					w.WriteHeader(http.StatusUnauthorized)
				default:
					http.Error(w, "Your session has ended. Reload the page to sign in again.", http.StatusUnauthorized)
				}
				return
			}
			s.sameOrigin(h).ServeHTTP(w, r)
			return
		}
		if s.UIToken != "" {
			if !s.passwordGate(w, r) {
				return
			}
		} else if !localHost(r.Host) {
			// Open pages are for this computer only; a foreign Host header
			// means another site may be reaching us through DNS rebinding.
			http.Error(w, "Without a password, Mergepace only answers at localhost or 127.0.0.1. Open it there, or set MERGEPACE_UI_TOKEN to serve it elsewhere.", http.StatusForbidden)
			return
		}
		s.sameOrigin(h).ServeHTTP(w, r)
	})
}

// pressLimit is the longest a press (a POST on a page) goes on after its
// connection ends, so a person who leaves the page doesn't lose it (#968).
const pressLimit = 30 * time.Second

// finishPress makes a press (POST) outlive its connection, up to pressLimit.
// It sits inside the sign-in, same-site and password checks, which run first
// on the request's own context. Reads (GET) keep the request's context and
// stop when the connection ends.
func finishPress(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			h(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), pressLimit)
		defer cancel()
		h(w, r.WithContext(ctx))
	}
}

// msgSignInAgain is the JSON answer to a signed-out call: it may be someone
// who never signed in, so it does not say a session ended.
const msgSignInAgain = "Sign in to Mergepace, then try again."

// msgNoRepoJSON is the JSON answer to an address, or a repository you can't
// open, on a JSON route.
const msgNoRepoJSON = "There's nothing at this address that you can open. Check the repository's name, and that you can open it on GitHub and the Mergepace app is installed on it."

// isJSONRoute reports whether r asks for a JSON page of the site (the
// report's .json, a replay's /json): it gets a JSON error, never the HTML
// page.
func isJSONRoute(r *http.Request) bool {
	p := r.URL.Path
	return strings.HasSuffix(p, ".json") || strings.HasSuffix(p, "/json")
}

// isPartRoute reports whether r asks for a part of a page (…/part), which
// htmx swaps into a card: a whole error page must never go there.
func isPartRoute(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/part") }

// hxBackTo is the page an htmx request came from (its HX-Current-URL, if
// it is this site's own), as a path for the sign-in page's next; "/" else.
func hxBackTo(r *http.Request) string {
	if u, err := url.Parse(r.Header.Get("HX-Current-URL")); err == nil && u.Host == r.Host && strings.HasPrefix(u.Path, "/") && !strings.HasPrefix(u.Path, "//") {
		return u.RequestURI()
	}
	return "/"
}

// localHost reports whether a Host header names this computer: localhost,
// 127.0.0.1 or [::1], with any port.
func localHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// sameOrigin refuses form posts sent from other sites.
func (s *Server) sameOrigin(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			origin := r.Header.Get("Origin")
			if (origin != "" && !s.ownOrigin(r, origin)) || (origin == "" && r.Header.Get("Sec-Fetch-Site") == "cross-site") {
				http.Error(w, "This form was sent from another site.", http.StatusForbidden)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// ownOrigin reports whether origin is this site: the public URL with
// sign-in, otherwise the host the request was sent to.
func (s *Server) ownOrigin(r *http.Request, origin string) bool {
	if s.Auth != nil {
		return origin == s.Auth.PublicURL()
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// canSee reports whether the person on r may see repo. Without sign-in,
// everyone who got past the web password may.
func (s *Server) canSee(r *http.Request, repo string) bool {
	return s.visible(r, []string{repo})[strings.ToLower(repo)]
}

// visible is visibleOr with every repository that couldn't be checked
// hidden (fail closed) and the failure only logged.
func (s *Server) visible(r *http.Request, repos []string) map[string]bool {
	out, err := s.visibleOr(r, repos)
	if err != nil {
		s.Log.Warn("access check", "err", err)
	}
	return out
}

// visibleOr checks several repositories at once, within a few seconds
// overall, and returns the answers by lower-case name. A repository counts
// only if the person can open it on GitHub and the app is installed on it
// (public repositories are readable by anyone, so the person's token alone
// isn't enough). err says which couldn't be checked (an error, or out of
// time), so a page can say so; those count as hidden in out (fail closed).
func (s *Server) visibleOr(r *http.Request, repos []string) (map[string]bool, error) {
	return s.access(r, repos, true)
}

// access is visibleOr; withApp also asks that the app be installed.
func (s *Server) access(r *http.Request, repos []string, withApp bool) (map[string]bool, error) {
	if s.Auth == nil {
		out := map[string]bool{}
		for _, repo := range repos {
			out[strings.ToLower(repo)] = true
		}
		return out, nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	asked := s.Now()
	out, err := checkAll(ctx, repos, func(ctx context.Context, repo string) (bool, error) {
		return s.hostCheck(ctx, r, repo, withApp) // access.go
	})
	s.noteAccess(r, out, withApp, asked) // a yes may draw a page's first paint (access.go)
	return out, err
}

// checkAll asks check about each distinct repository in repos (by
// lower-case name), at most 8 at once to stay under the code host's
// limits, until ctx ends. out has every repository, false for one that
// couldn't be checked; err joins why each couldn't (an error, or out of
// time), nil when all were.
func checkAll(ctx context.Context, repos []string, check func(context.Context, string) (bool, error)) (map[string]bool, error) {
	out := map[string]bool{}
	var errs []error
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	seen := map[string]bool{}
	for _, repo := range repos {
		key := strings.ToLower(repo)
		if seen[key] {
			continue
		}
		seen[key] = true
		wg.Add(1)
		safe.Go("check all", func() {
			defer wg.Done()
			var ok bool
			var err error
			select {
			case slots <- struct{}{}:
				// The slot is given back even when the check panics,
				// and a check that panicked counts as refused.
				if safe.Do("check all", func() { ok, err = check(ctx, repo) }) {
					err = errCheckPanicked
				}
				<-slots
				if err == nil {
					err = ctx.Err() // an answer after the time ran out isn't trusted
				}
			case <-ctx.Done():
				err = ctx.Err()
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", repo, err))
				ok = false
			}
			out[key] = ok
		})
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

// errCheckPanicked is a checkAll check that panicked: refused, as for an
// error.
var errCheckPanicked = errors.New("the check panicked")

// user is the signed-in person's GitHub login, or "". It is for display:
// compare people by userID.
func (s *Server) user(r *http.Request) string {
	login, _ := s.userID(r)
	return login
}

// userID is the signed-in person's GitHub login (for display) and account
// ID (to compare: logins can be renamed and taken by someone else), or ""
// and 0.
func (s *Server) userID(r *http.Request) (string, int64) {
	if s.Auth == nil {
		return "", 0
	}
	if u := s.Auth.Current(r); u != nil {
		return u.Login, u.ID
	}
	return "", 0
}

// Times on pages are sent in UTC inside <time datetime="…">; timeScript
// (run by every page, see layout.html) shows them in the viewer's own time
// zone. Without script they read "Mon Jan 2, 15:04 UTC".
//
// A <time data-time-only> (a "15:04 UTC" alone, see localTimes) shows the
// time alone when it falls on the viewer's own today, and the day and time
// otherwise (00:30 UTC is the evening before in America).
const timeScript = `(function(){function f(r){if(!r||!r.querySelectorAll)return;r.querySelectorAll("time[datetime]").forEach(function(e){var d=new Date(e.getAttribute("datetime"));if(!isNaN(d))e.textContent=e.hasAttribute("data-time-only")&&d.toDateString()===new Date().toDateString()?d.toLocaleTimeString(undefined,{hour:"2-digit",minute:"2-digit"}):d.toLocaleString(undefined,{weekday:"short",month:"short",day:"numeric",hour:"2-digit",minute:"2-digit"})})}f(document);document.addEventListener("htmx:load",function(e){f(e.detail.elt)});try{var z=Intl.DateTimeFormat().resolvedOptions().timeZone;document.querySelectorAll("form[data-browser-zone] select[name='option:time_zone']").forEach(function(s){for(var i=0;i<s.options.length;i++)if(s.options[i].value===z)s.selectedIndex=i})}catch(e){}})();`

// timeScriptHash lets the page run timeScript inline under the
// Content-Security-Policy, and nothing else inline.
var timeScriptHash = func() string {
	sum := sha256.Sum256([]byte(timeScript))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}()

// whenText is a time as plain text in UTC: "Mon Jan 2, 15:04 UTC". Use it
// where markup can't go (attributes, notices); pages use when.
func whenText(t time.Time) string { return t.UTC().Format("Mon Jan 2, 15:04") + " UTC" }

// utcTimes finds the UTC times Mergepace writes into its own messages:
// "Mon Jan 2, 15:04 UTC" (whenText), "2 Jan 15:04 UTC" and "15:04 UTC".
// Submatches: 1–4 the first form (weekday, month, day, clock), 5–7 the
// second (day, month, clock), 8 the third (clock).
var utcTimes = regexp.MustCompile(`\b(?:(Mon|Tue|Wed|Thu|Fri|Sat|Sun) (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) (\d{1,2}), (\d{2}:\d{2})|(\d{1,2}) (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) (\d{2}:\d{2})|(\d{2}:\d{2})) UTC\b`)

// localTimes is a message for a page with each UTC time in it (utcTimes)
// put in a <time datetime="…">, so timeScript shows it in the viewer's
// time zone; a time alone ("15:04 UTC") gets data-time-only and shows as
// a time alone. The rest is escaped. Without script, the text reads as
// before, in UTC. Messages that leave the browser (check runs, comments,
// CLI, MCP and API answers) keep their UTC text: only templates call this.
//
// These texts carry no year (and a time alone no day): the one nearest to
// now is taken, as the times Mergepace says are within days of now; after
// "since" or "are from" (pastBefore) the time is past, so the latest one
// not after now is taken. A text that names no day within half a year of
// now (or a weekday that doesn't fit) stays plain text, and so does a
// clock that follows a date in another form ("Nov 1, 14:02 UTC",
// "2026-11-01 15:04 UTC"; dateBefore): its date isn't today's.
func localTimes(text string, now time.Time) template.HTML {
	var b strings.Builder
	last := 0
	for _, m := range agoMarks.FindAllStringSubmatchIndex(text, -1) {
		t, err := time.Parse(time.RFC3339, text[m[2]:m[3]])
		if err != nil {
			continue
		}
		b.WriteString(string(localTimesPlain(text[last:m[0]], now)))
		b.WriteString(`<time datetime="` + t.UTC().Format(time.RFC3339) + `" data-ago>` + template.HTMLEscapeString(text[m[4]:m[5]]) + "</time>")
		last = m[1]
	}
	b.WriteString(string(localTimesPlain(text[last:], now)))
	return template.HTML(b.String())
}

// agoMarks matches what agoMark writes. The marks use private-use
// characters, so ordinary text never holds one; a forged one only shows
// its (escaped) words as a time that app.js keeps current.
var agoMarks = regexp.MustCompile("\uE000([0-9TZ:+-]{20,25})\uE001([^\uE000-\uE002]{1,40})\uE002")

// agoMark is "33 minutes ago" for then, marked so localTimes draws it as
// <time data-ago> and app.js keeps it current while the page stays open
// (a page's own text is only right when it was written).
func agoMark(then, now time.Time) string {
	return "\uE000" + then.UTC().Format(time.RFC3339) + "\uE001" + agoText(now.Sub(then)) + "\uE002"
}

func localTimesPlain(text string, now time.Time) template.HTML {
	now = now.UTC()
	var b strings.Builder
	last := 0
	for _, m := range utcTimes.FindAllStringSubmatchIndex(text, -1) {
		sub := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return text[m[2*i]:m[2*i+1]]
		}
		before := text[max(0, m[0]-pastBeforeLen):m[0]]
		if sub(8) != "" && dateBefore.MatchString(before) {
			continue
		}
		t, timeOnly, ok := resolveUTC(sub, now, pastBefore.MatchString(before))
		if !ok {
			continue
		}
		b.WriteString(template.HTMLEscapeString(text[last:m[0]]))
		b.WriteString(`<time datetime="` + t.Format(time.RFC3339) + `"`)
		if timeOnly {
			b.WriteString(" data-time-only")
		}
		b.WriteString(">" + template.HTMLEscapeString(text[m[0]:m[1]]) + "</time>")
		last = m[1]
	}
	b.WriteString(template.HTMLEscapeString(text[last:]))
	return template.HTML(b.String())
}

// dateBefore matches the end of a text that a clock follows as part of
// something utcTimes doesn't read: a date ("Nov 1, ", "Nov 1 ",
// "2026-11-01 "), or a longer clock ("14:02:05 UTC" holds "02:05 UTC"
// after "14:"). A number alone ("#1 14:02 UTC") isn't a date.
var dateBefore = regexp.MustCompile(`(?:\d{4}-\d{2}-\d{2} |\b(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d{1,2},? |\d:)$`)

// pastBefore matches the end of a text after which Mergepace writes a past
// time: "since 14:02 UTC" (every sinceText is written after "since"),
// "Numbers are from 14:02 UTC", and the Agents page's "given back at",
// "approved #27 at", "cancelled at", "ended at" and "last asked at"
// (pastClock). A new place that writes a past time alone after other words
// adds them here.
var pastBefore = regexp.MustCompile(`(?:\b(?:[Ss]ince|are from)|\b(?:given back|cancelled|ended|last asked) at|\bapproved #\d+ at) $`)

// pastBeforeLen is how much text before a time localTimes reads for
// pastBefore and dateBefore: enough for "approved #123456 at ".
const pastBeforeLen = 24

// pastGrace is how far after now a past time may still be: a time written
// a moment after the page's now was read, or by another server copy whose
// clock runs ahead. It can be generous: every past time alone is written
// by sinceText ("since …", "Numbers are from …") or pastClock, which write
// one only for the same UTC day, so a time alone after those words is
// never a day old.
const pastGrace = 15 * time.Minute

// resolveUTC is the time one utcTimes match (sub gives its submatches)
// names, nearest to now, or when past the latest not after now (with
// pastGrace); timeOnly when it names a time alone.
func resolveUTC(sub func(int) string, now time.Time, past bool) (t time.Time, timeOnly, ok bool) {
	nearest := func(cands []time.Time) (time.Time, bool) {
		var best time.Time
		for _, c := range cands {
			switch {
			case past && c.After(now.Add(pastGrace)):
			case past:
				if best.IsZero() || c.After(best) {
					best = c
				}
			case best.IsZero() || c.Sub(now).Abs() < best.Sub(now).Abs():
				best = c
			}
		}
		return best, !best.IsZero()
	}
	var cands []time.Time
	switch {
	case sub(8) != "":
		clock, err := time.Parse("15:04", sub(8))
		if err != nil {
			return time.Time{}, false, false
		}
		for d := -1; d <= 1; d++ {
			day := now.AddDate(0, 0, d)
			cands = append(cands, time.Date(day.Year(), day.Month(), day.Day(), clock.Hour(), clock.Minute(), 0, 0, time.UTC))
		}
		t, ok = nearest(cands)
		return t, true, ok
	case sub(4) != "":
		for y := now.Year() - 1; y <= now.Year()+1; y++ {
			c, err := time.Parse("2006 Jan 2 15:04", fmt.Sprintf("%d %s %s %s", y, sub(2), sub(3), sub(4)))
			if err == nil && c.Weekday().String()[:3] == sub(1) {
				cands = append(cands, c)
			}
		}
	default:
		for y := now.Year() - 1; y <= now.Year()+1; y++ {
			if c, err := time.Parse("2006 Jan 2 15:04", fmt.Sprintf("%d %s %s %s", y, sub(6), sub(5), sub(7))); err == nil {
				cands = append(cands, c)
			}
		}
	}
	t, ok = nearest(cands)
	// Too far from now to be sure of the year: left as text.
	return t, false, ok && t.Sub(now).Abs() <= 183*24*time.Hour
}

// when is a time on a page: <time datetime="2026-10-31T23:45:00Z">Sat Oct
// 31, 23:45 UTC</time>, which timeScript shows in the viewer's time zone.
func when(t time.Time) template.HTML {
	return template.HTML(`<time datetime="` + t.UTC().Format(time.RFC3339) + `">` + whenText(t) + `</time>`)
}

// hstsHeader tells browsers to use only https for this host for a year
// (#1884). Subdomains aren't included: Mergepace can't know they all serve
// https.
const hstsHeader = "max-age=31536000"

// securityHeaders sets the headers every response has, and
// Strict-Transport-Security on responses that went out over https
// (requestHTTPS): never on plain http, such as a local server.
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.requestHTTPS(r) {
			w.Header().Set("Strict-Transport-Security", hstsHeader)
		}
		csp := "default-src 'self'; script-src 'self' " + timeScriptHash + "; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'"
		if !formRedirectsAway(r.URL.Path) {
			csp += "; form-action 'self'"
		}
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("Permissions-Policy", permissionsPolicy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

type pageData struct {
	Title string
	// PauseAll is the page Pause all (pauseall.go).
	PauseAll *pauseAllView
	// Checking is, on a repository page's frame while its access check
	// runs, where the frame asks again (access.go); "" otherwise.
	Checking string
	// CheckingSoon: Checking is the page's own address, which the frame asks
	// for at once (access.go); else it is where the frame asks every second.
	CheckingSoon bool
	// ModelKey is the Add a model key page's (team_modelkey.go).
	ModelKey *modelKeyView
	// TeamUpdated says how old the Agents page's "Needs you" is, when it is
	// drawn from saved facts (teamsnap.go).
	TeamUpdated string
	// AgentsPage is the Agents page's, and its panels' (agentspage.go).
	AgentsPage *agentsPageView
	// How is the "How it works" strip on All repositories (howitworks.go);
	// nil once an agent pull request has merged.
	How *howData
	// Digest is the daily digest page's (digest.go).
	Digest *digestView
	// Tab is the repository tab shown as current under the repository
	// header (overview, rules, agents; report has none). Empty: no header.
	Tab string
	// Unreadable: the git host refuses or doesn't know the repository, so
	// render shows the one "can't read" page instead (no tabs, no live panel).
	Unreadable bool
	// HostSlow is the banner for a repository that was readable but isn't
	// answering now ("GitHub isn't answering. Numbers are from …").
	HostSlow string
	// HostLimit is the banner for a repository whose git host API limit
	// is used up ("GitHub's API limit for this installation is used up
	// until …"); HostSlow is empty then.
	HostLimit string
	// NoApp: Mergepace reads GitHub with a token, not the GitHub App.
	NoApp  bool
	Nav    string
	Job    *job
	Error  string
	Config string
	Repo   string
	Days   int
	APIOn  bool
	User   string
	// Admin: the person runs this server, so the page may name server
	// settings, API paths and tool names (serverAdmin).
	Admin bool
	// All repositories (for pick lists).
	Repos []string
	// LeftOut: organizations whose repositories GitHub left out of Repos
	// until the person authorizes their single sign-on (#378).
	LeftOut []auth.LeftOut
	// SSO: Error is a refusal because the repository's organization wants
	// its single sign-on first; SSOURL is where to authorize ("" when GitHub
	// sent no link Mergepace trusts).
	SSO    bool
	SSOURL string
	// ErrorLink is what to do about Error, after it; zero for nothing.
	ErrorLink hostsignin.Button
	// Access keys: whether they can be made, and a new one to show once.
	TokensOn     bool
	NewToken     string
	TokenExpires time.Time
	// KeyGone: the key just made in this browser can't be shown any more.
	KeyGone bool
	// HXProblem and HXNotice are what a press answered over htmx (isHX)
	// says at the top of the block it swaps in ("keys", "cicard"): the page
	// itself says Error and Notice above everything instead.
	HXProblem, HXNotice string
	// TokenList is the working access keys of repositories the person can
	// see; Notice says what just happened to one.
	TokenList []tokenRow
	// AgentRows is the Agents page's "Your agents" list (AgentsErr says it
	// couldn't be read); CanWrite whether this person may pause agents and
	// make keys, CanAdmin whether they are an admin (repository-owned keys).
	AgentRows []agentRow
	// AgentGroups is AgentRows under a heading per machine or launcher, and
	// one for the agents that came in through the connector.
	AgentGroups []agentGroup
	// AgentsStarting is the runs Mergepace started that haven't called in
	// yet: they count on the Overview but have no row until they do.
	AgentsStarting int
	// Add is the Agents screen's plan and "Add agents" (agentsadd.go).
	Add       addAgentsData
	AgentsErr string
	// AgentsTesting: a launcher's test is still running, so the page
	// reloads its list on its own.
	AgentsTesting bool
	// AgentsIdleShow: the stats are ready, so the Agents page says how many
	// runs did nothing in the last AgentsIdleDays days (AgentsIdle), the
	// same count as the Report's "Runs that did nothing".
	AgentsIdleShow bool
	// AgentsIdleLink is where the idle-runs suggestion says to change what
	// causes them ("" when it shows none).
	AgentsIdleLink string
	AgentsIdle     int
	AgentsIdleDays int
	CanWrite       bool
	CanAdmin       bool
	// KeyDefault is the name the "What is it for?" box starts with.
	KeyDefault string
	// KeyOnce tells this page's Make the key form apart, so the same form
	// posted twice gets the one key it made (#3179).
	KeyOnce string
	// Workers: the workers waiting for Repo, one line each.
	Workers []workerLine
	Notice  string
	// Leave is the Stop using Mergepace page (stopusing.go).
	Leave *leaveView
	// Knowledge is the Knowledge page (knowledgepage.go).
	Knowledge *knowledgeView
	// Merging is the Merging page (mergingpage.go).
	Merging *mergingView
	// Security is the Security page (securitypage.go).
	Security *securityView
	// Undo is the Undo this merge page (undomerge.go).
	Undo *undoView
	// MakeTask is the Report's "Make one task" confirm page (report_maketask.go).
	MakeTask *makeTaskView
	// Why is a "why" page (why.go).
	Why *whyView
	// KeyNotices: worker keys made by device code for this person, shown
	// once on their next page (#467).
	KeyNotices []string
	// NamesMoved says once that Rules and Team have new names (namesMoved).
	NamesMoved bool
	// Form is one repository's settings on the Settings page.
	Form *settingsForm
	// RepoPage is the repository page; ConnectorURL the MCP address.
	RepoPage     *repoData
	ConnectorURL string
	// Merge is the merge rules form on the Merging page.
	Merge *mergeForm
	// Customize is the Customize your rules page (customize.go).
	Customize *customizeView
	// ChangeMerge is Rules › Change who may merge (changemerge.go).
	ChangeMerge *changeMergeView
	// Org is All repositories, with today's numbers (nil: first run).
	Org *orgData
	// First is the first run's steps (firstrun.go); nil: not shown.
	First *firstRun
	// FirstNext is the first run's next step, on Overview and Agents
	// while it isn't done; nil: done.
	FirstNext *firstNext
	// Usage is "How much can agents use?" on the Agents and Setup tabs.
	Usage *usageView
	// Lighter is Agents › Builders' "Small tasks could run on a lighter
	// model" (agentspage.go, #21); nil when there is none.
	Lighter *uiRow
	// ReportPage is the repository's Report page.
	ReportPage *reportData
	// SetupPage is what the repository's Setup panel holds; SetupTodo how many
	// steps are left, and SetupPutOff true when one is put off.
	SetupPage   *setupData
	SetupTodo   int
	SetupPutOff bool
	// Pause is "Pause everything" on the repository's pages: the banner
	// while paused (every tab), the form on the Overview (pause.go). nil:
	// nothing to show.
	Pause *pauseBanner
	// Away is away mode's block under the header (away.go): the notice
	// while it is on, the "Going away?" sheet for admins. nil: nothing.
	Away *awayBlock
	// SettingsView is the Settings page (settingspage.go).
	SettingsView *settingsView
	// Head is the shared header's data, filled in by page().
	Head header
	// Help is the header's Help link: the screen's guide page (helpFor,
	// filled in by render when empty).
	Help string
	// Doc is a page of the guide at /docs.
	Doc *docView
	// HelpPage is a /support page's (helppage.go).
	HelpPage *help.View
	// Find is the answer to what was typed in the app bar's box.
	Find *find.View
	// Notes is the Notifications page.
	Notes *notesPage
	// Account is the person's own page (account.go).
	Account *accountView
	// AdminPage is the server admin page (adminpage.go).
	AdminPage *admin.View
	// Parts is the parts gallery (devparts.go).
	Parts *devParts
	// MessagesGallery is the messages gallery (devmessages.go).
	MessagesGallery *devMessages
	// Level is an organization's page (levelpages.go).
	Level *levelPage
	// Invite is the page an invite link opens (peoplepage.go).
	Invite *inviteView
	// TaskList is the page for Mergepace's list (tasklist.go).
	TaskList *taskListView
	// OperatorPage is a page of the operator's cases (operatorpage.go);
	// OperatorOpen is how many cases are open, for the bar's link and
	// the tabs: set for server admins only.
	OperatorPage *operator.View
	OperatorOpen int
}

func (s *Server) page(r *http.Request, d pageData) pageData {
	d.User = s.user(r)
	d.Admin = s.serverAdmin(r)
	_, person := s.userID(r)
	d.OperatorOpen = operatorOpen(r.Context(), s.Launch.Store, d.Admin, person)
	d.KeyNotices = s.takeKeyNotices(r)
	d.NamesMoved = namesMoved(r)
	d.NoApp = s.App == nil
	if d.Repos == nil {
		d.Repos = s.myRepos(r)
	}
	if s.Auth != nil {
		d.LeftOut = s.Auth.LeftOut(r)
		if d.Error != "" {
			if repo := pageRepo(r, d); repo != "" {
				if need, link := s.Auth.NeedsSSO(r, repo); need {
					d.Error, d.SSO, d.SSOURL = ssoRefusal, true, link
				}
			}
		}
	}
	d.Head = s.headerFor(r)
	// On a repository's page, "app settings" opens this repository's
	// installation (the organization's page for an organization's
	// repository), from the install read and cached for Setup. A refused
	// page reads nothing from the code host (#1569).
	if repo := pageRepo(r, d); s.App != nil && repo != "" && d.Error == "" {
		if l := s.installPage(r.Context(), repo); l.URL != "" {
			d.Head.SettingsURL = l.URL
		}
	}
	d.Head.Labels = s.menuLabels(d.Repos, menuNeeds(s, r, d))
	d.Head.Report = s.reportURL(r)
	d.Head.Panel = addressedPanel(s, r, d)
	d.Head.TaskPanels = tasksOpenOn(r.URL.Path)
	s.headerPlaces(r, d, &d.Head)
	if d.Tab != "" && validRepo(d.Repo) {
		st, _ := s.frameSetupState(r.Context(), d.Repo)
		d.SetupTodo, d.SetupPutOff = st.Todo, st.PutOff
		// The repository's read is made with the person's own token when
		// they have one for it, so pages keep loading on their own limit.
		d.Unreadable, d.HostSlow, d.HostLimit = s.hostNotice(s.asPerson(integration.WithCaller(r.Context(), "page"), r, d.Repo), d.Repo)
		if d.Unreadable {
			d.Tab, d.Error = "", ""
		} else {
			d.Pause = s.pauseBannerFor(r, d.Repo, d.Tab == tabToday)
			d.Away = s.awayBlockFor(r, d.Repo)
			if d.Away != nil {
				d.Away.NoLink = d.Tab != tabToday
			}
			s.noteView(r, d.Repo) // alerts reach people who look here
		}
	}
	return d
}

// ssoRefusal replaces "you can't open this repository" when GitHub refused
// it only until the person authorizes their organization's single sign-on.
const ssoRefusal = "Your organization requires single sign-on. Authorize on GitHub, then reload."

// pageRepo is the repository a page is about: the one it names, else the
// one in its /r/{owner}/{name}/… address.
func pageRepo(r *http.Request, d pageData) string {
	if validRepo(d.Repo) {
		return d.Repo
	}
	if repo := r.PathValue("owner") + "/" + r.PathValue("name"); validRepo(repo) {
		return repo
	}
	return ""
}

// notFound answers an address with nothing behind it: JSON under /api/
// (405 with Allow when the address exists but takes another method),
// otherwise the home page with a note and a way on. That page lists the
// person's repositories, so outside /api/ it must only be reached through
// s.ui (sign-in or the web password first), never called directly.
func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	if isJSONRoute(r) {
		writeErr(w, http.StatusNotFound, msgNoRepoJSON)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		// 405 only for the address itself taking another method: an
		// escaped path (/api%2Fv1%2Fnext) isn't that address.
		if method, ok := apiMethods[r.URL.Path]; ok && r.URL.RawPath == "" && r.Method != method {
			allow := []string{method}
			if r.URL.Path == "/api/v1/tasks" {
				allow = append(allow, taskWriteMethods...)
			}
			w.Header().Set("Allow", strings.Join(allow, ", "))
			writeErr(w, http.StatusMethodNotAllowed, "Use "+strings.Join(allow, ", ")+" for this address.")
			return
		}
		writeErr(w, http.StatusNotFound, "There's nothing at this address. Check the address: the API's addresses start with /api/v1/.")
		return
	}
	w.WriteHeader(http.StatusNotFound)
	repos := s.myRepos(r) // once: each read may cost a git host call
	s.render(w, "home", "layout.html", s.page(r, pageData{Title: "Not found", Repos: repos,
		Error: notFoundMessage(repos)}))
}

// notFoundMessage says where to go from an unknown address: with one
// repository, its Today (there is no list to pick from, #4128); else All
// repositories.
func notFoundMessage(repos []string) string {
	if len(repos) == 1 {
		return "There's no page at this address. Open your repository's Today, or open one by name."
	}
	return "There's no page at this address. Pick one from All repositories, or open one by name."
}

func (s *Server) render(w http.ResponseWriter, page, tmpl string, data any) {
	t := s.pageTemplates(page)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if d, ok := data.(pageData); ok {
		if d.Help == "" {
			d.Help = helpFor(page, d.Tab)
		}
		if d.NamesMoved = d.NamesMoved && d.Tab != "" && !d.Unreadable; d.NamesMoved {
			namesSeen(w, s.Auth != nil && s.Auth.Secure())
		}
		if d.Unreadable {
			t = s.pageTemplates("repo")
			w.WriteHeader(http.StatusNotFound)
		}
		data = d
	}
	if err := t.ExecuteTemplate(w, tmpl, data); err != nil {
		s.Log.Error("render", "page", page, "err", err)
	}
}

// makeToken creates an access key for one repository the person can see.
// On success it sends the browser on (303) to the repository's Agents tab,
// which shows the key once (keepNewKey), so reloading that page neither
// shows the key again nor makes another one.
func (s *Server) makeToken(w http.ResponseWriter, r *http.Request) {
	if s.Tokens == nil || s.Router == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	repo := strings.TrimSpace(r.FormValue("repo"))
	w.Header().Set("Cache-Control", "no-store")
	compress.Off(w) // the new key can be in this answer
	d := pageData{Repo: repo}
	status := http.StatusUnprocessableEntity
	keyName, nameErr := agenttoken.CleanName(r.FormValue("name"))
	if validRepo(repo) && s.canSee(r, repo) {
		d.Tab = tabAgents
	}
	switch {
	case !validRepo(repo):
		d.Error = "Type the repository as owner/name, for example acme/app."
	case nameErr != nil:
		d.Error = keyNameMsg
	case !s.canSee(r, repo):
		d.Error = "You can't open this repository on GitHub, or the Mergepace app isn't installed on it."
	default:
		login, id, msg := s.tokenMaker(r, repo)
		if msg != "" {
			d.Error = msg
			if msg == noWriteKeyMsg(repo) {
				status = http.StatusForbidden // a reader: not allowed, not a bad form
			}
			break
		}
		owned := r.FormValue("owned") == "1"
		if owned {
			// Repository-owned keys need an admin, asked fresh (#388).
			if ok, problem := s.mayEdit(r.Context(), r, repo); !ok || s.Auth == nil {
				d.Error = "Only an admin of " + repo + " can make a repository-owned key."
				if problem != "" {
					d.Error = problem
				}
				break
			}
		}
		s.rememberRepo(w, r, repo)
		d.Tab = tabAgents
		ref, ok := s.repoRef(r.Context(), repo)
		if !ok {
			d.Error = errRepoIDNow
			break
		}
		once := r.FormValue("once")
		if len(once) > 64 {
			once = ""
		}
		a, mine, msg := s.startKey(r.Context(), keyAgainKey(repo, login, id, owned, keyName), once)
		if msg != "" {
			d.Error = msg
			break
		}
		if !mine {
			// A key was just made: no second one. The same form posted
			// again (a double-click) is sent to the key it made, shown once.
			// A key an htmx press made was shown in its answer already.
			if once != "" && a.once == once && a.wait != "" && a.wait != keyShownHX {
				s.setNewKeyCookie(w, r, repo, a.wait)
				http.Redirect(w, r, agentsPath(repo), http.StatusSeeOther)
				return
			}
			d.Error = keyAgainMsg
			break
		}
		wait := ""
		defer func() { s.endKey(a, wait) }()
		tok, c, err := s.Tokens.MakeFor(ref, login, id, owned, s.Now())
		if err != nil {
			s.Log.Error("making an access key", "err", err)
			d.Error = "Couldn't make an access key. Try again."
			break
		}
		if err := s.Issued.AddNamed(c, keyName, s.Now()); err != nil {
			// Not kept means it couldn't be cancelled: don't hand it out.
			var orgFull *orglimits.FullError
			if errors.As(err, &orgFull) {
				d.Error = orgFull.Error() // the organization's cap (#1539)
			} else if errors.Is(err, agenttoken.ErrRepoFull) {
				d.Error = fmt.Sprintf("%d access keys were made for %s in the last 90 days (cancelled ones count too), the most one repository can have. Give agents one of its working access keys, or make one when older keys expire.", agenttoken.MaxPerRepo, repo)
			} else if errors.Is(err, agenttoken.ErrUnavailable) {
				// Before ErrNotRead, which it also matches.
				d.Error = "Mergepace can't reach its database right now. Try again in a minute."
			} else if errors.Is(err, agenttoken.ErrNotRead) {
				d.Error = "Mergepace is still reading its saved access keys. Try again in a minute."
			} else {
				d.Error = "This server holds as many access keys as it can. Try again later, or ask whoever runs it."
			}
			break
		}
		s.Log.Info("access key made", "repo", repo, "by", c.By, "name", keyName)
		s.addAudit(repo, events.WorkerKeyMade, pagePauseBy(c.By), strings.TrimSpace(c.Role+" access key for "+repo))
		if isHX(r) {
			// An htmx press: the key goes in this answer only (no-store),
			// so nothing waits to show it again.
			wait = keyShownHX
			d.NewToken, d.TokenExpires = tok, time.Unix(c.Expires, 0)
			s.keysHX(w, r, d)
			return
		}
		wait = s.keepNewKey(w, r, newKey{Token: tok, Expires: time.Unix(c.Expires, 0), Repo: repo, User: login, UserID: id})
		http.Redirect(w, r, agentsPath(repo), http.StatusSeeOther)
		return
	}
	if s.keysHX(w, r, d) {
		return
	}
	w.WriteHeader(status)
	s.drawKeys(w, r, d)
}

// appErrorsDeps is what the error tools' webhook needs from s: the
// repository's connection to the tool and its secret, the task webhook's
// store (which also keeps errors, apperrors.Store) and the webhooks' limit
// of bad signatures per address.
func appErrorsDeps(s *Server) apperrors.Deps {
	errorsStore := func() apperrors.Store {
		st, _ := s.TaskHooks.(apperrors.Store)
		return st
	}
	return apperrors.Deps{
		Tools: tools.Tools(),
		Connection: func(ctx context.Context, repo, tool string) (apperrors.Connected, bool, error) {
			id, secret, found, err := repoSecret(ctx, s, repo, tool, apperrors.SecretKey)
			return apperrors.Connected{ID: id, Secret: secret}, found, err
		},
		CantOpen: func(err error) bool { return errors.Is(err, secret.ErrCantOpen) },
		Store:    errorsStore,
		Blocked: func(r *http.Request) (bool, time.Duration) {
			return s.limits().hookFails.blocked(s.clientAddr(r), s.now())
		},
		Failed: func(r *http.Request) (bool, time.Duration) {
			return s.limits().hookFails.allow(s.clientAddr(r), s.now())
		},
		Ready: func() (string, bool) {
			switch {
			case s.Launch.Sealer == nil:
				return "This server can't check signed errors: whoever runs Mergepace must set MERGEPACE_TOKEN_KEY and restart it.", false
			case s.connectionStore() == nil:
				return "Errors are kept in the database. Whoever runs Mergepace must set DATABASE_URL and restart it.", false
			}
			return "", true
		},
		Now:        s.now,
		Log:        func() *slog.Logger { return s.Log },
		ValidRepo:  validRepo,
		WriteErr:   writeErr,
		WriteJSON:  writeJSON,
		RetryAfter: retryAfter,
	}
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func validRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	return ok && repoRe.MatchString(repo) && github.ValidRepo(owner, name) || hostconnect.ValidRepo(repo)
}

// barPct scales v against the largest value in a list, for bar widths.
func barPct(v, max float64) string {
	if max <= 0 {
		return "0%"
	}
	p := 100 * v / max
	if p < 2 {
		p = 2
	}
	return fmt.Sprintf("%.1f%%", p)
}

// spanPct places a time window on a timeline from 'from' to 'to', returning
// the left offset and width as CSS percentages.
func spanPct(from, to, a, b time.Time) map[string]string {
	total := to.Sub(from).Seconds()
	if total <= 0 {
		return map[string]string{"left": "0%", "width": "0%"}
	}
	left := a.Sub(from).Seconds() / total * 100
	width := b.Sub(a).Seconds() / total * 100
	if left < 0 {
		width += left
		left = 0
	}
	if width < 0.5 {
		width = 0.5
	}
	return map[string]string{"left": fmt.Sprintf("%.2f%%", left), "width": fmt.Sprintf("%.2f%%", width)}
}

// MergeHoldStore keeps the merge holds after a dropped delivery
// (Server.MergeHolds, #3378): *store.DB once the database is up.
type MergeHoldStore interface {
	// NoteMergeHold saves a hold on repo from at; holds from before
	// expired may be deleted.
	NoteMergeHold(ctx context.Context, repo string, at, expired time.Time) error
	// MergeHold is when the newest hold on repo began after expired, the
	// zero time if none did.
	MergeHold(ctx context.Context, repo string, expired time.Time) (time.Time, error)
}

// FreshPassStore keeps the fresh-base rule's passes, holds and notes
// (Server.FreshPasses, #3807): *store.DB once the database is up.
type FreshPassStore interface {
	// TakeFreshPass lets p.PR in repo through unless blocks says another
	// saved pass blocks it (store.DB.TakeFreshPass).
	TakeFreshPass(ctx context.Context, repo string, p store.FreshPass, expired, kept time.Time, gone []int, blocks func(store.FreshPass) bool) (store.FreshPass, bool, error)
	// NoteFreshHold saves a pull request's hold or note, and returns
	// since when it is held.
	NoteFreshHold(ctx context.Context, repo string, h store.FreshHold, now, kept time.Time) (time.Time, error)
	// FreshHold is the hold or note saved for pr in repo, if one is.
	FreshHold(ctx context.Context, repo string, pr int) (store.FreshHold, bool, error)
}

// AgentCheckStore keeps the checks agents report on a pull request's head
// commit (Server.AgentChecks, #154): *store.DB once the database is up.
type AgentCheckStore interface {
	ReportAgentChecks(ctx context.Context, repo string, pr int, head, agent string, checks []store.AgentCheck, at time.Time) error
	AgentChecks(ctx context.Context, repo string, pr int, head string) ([]store.AgentCheck, error)
}

// proxyHeaders are the headers a proxy fills with the caller's address.
var proxyHeaders = []string{"X-Forwarded-For", "Forwarded", "Fly-Client-IP"}

// noteProxy remembers the name of the first proxy header a request carries
// while MERGEPACE_CLIENT_IP_HEADER is empty, so Setup can say callers can't
// be told apart. It keeps the header's name only, never its value.
func (s *Server) noteProxy(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.ClientIPHeader == "" && s.proxyHeader.Load() == nil {
			for _, h := range proxyHeaders {
				if len(r.Header.Values(h)) > 0 {
					name := h
					s.proxyHeader.Store(&name)
					break
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// proxySeen is the proxy header's name noted by noteProxy, or "" when none
// was seen or ClientIPHeader is set.
func (s *Server) proxySeen() string {
	if s.ClientIPHeader != "" {
		return ""
	}
	if p := s.proxyHeader.Load(); p != nil {
		return *p
	}
	return ""
}

// goBackground runs fn on safe.Go and counts it until it ends, so a test can
// wait for every job a page started (waitBackground) before it changes what
// the job reads or ends (#3823). Production only pays for the counter.
func (s *Server) goBackground(name string, fn func()) {
	if s == nil { // a test's bare setupParts
		safe.Go(name, fn)
		return
	}
	s.background.Add(1)
	safe.Go(name, func() {
		defer s.background.Done()
		fn()
	})
}

// waitBackground returns once every job goBackground started has ended.
// Tests call it; nothing in production does.
func (s *Server) waitBackground() { s.background.Wait() }

// dict builds named parameters for a shared template partial:
// {{template "copyline" (dict "ID" "x" "Text" .)}}. Keys are strings;
// an odd or non-string argument is a mistake in the template, caught by
// the page tests.
func dict(kv ...any) (map[string]any, error) {
	if len(kv)%2 != 0 {
		return nil, fmt.Errorf("dict: odd number of arguments")
	}
	m := make(map[string]any, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict: key %v is not a string", kv[i])
		}
		m[k] = kv[i+1]
	}
	return m, nil
}

// lazy is one piece of a server's state, made the first time it is asked
// for. The zero value is empty, so a Server made as &Server{} works.
type lazy[T any] struct{ p atomic.Pointer[T] }

// get is the value, made by mk when there is none yet. Callers that race
// each get the same one.
func (l *lazy[T]) get(mk func() *T) *T {
	if v := l.p.Load(); v != nil {
		return v
	}
	l.p.CompareAndSwap(nil, mk())
	return l.p.Load()
}

// peek is the value, or nil when none was made.
func (l *lazy[T]) peek() *T { return l.p.Load() }

// set replaces the value.
func (l *lazy[T]) set(v *T) { l.p.Store(v) }

// clear drops the value; the next get makes a new one.
func (l *lazy[T]) clear() { l.p.Store(nil) }

// perServer is the state each Server keeps for itself, one field each. They
// were package variables keyed by the server; a field goes when its Server
// does, and two servers never share one.
type perServer struct {
	roleMemo       lazy[roleMemo]
	deployPacer    lazy[deployPacer]
	flow           lazy[flowState]
	handoffLooks   lazy[listcache.LRU[handoffLook, time.Time]]
	hostPerms      lazy[permCache]
	issueTemplates lazy[issueTemplateState]
	adderIDs       lazy[adderIDMemo]
	runsAs         lazy[runsAsMemo]
	train          lazy[trainState]
	limits         lazy[serverLimits]
	livePage       lazy[livepublic.Page]
	agentsPlans    lazy[agentsPlans]
	setupParts     lazy[setupParts]
	stopped        lazy[stoppedMemo]
	hookSeen       seenHooks // deliveries claimed or handled (webhook_seen.go)
	hookDone       doneMarks // deliveries whose handled mark is being saved (webhook_seen.go)
	mainHeads      lazy[recentHeads]
	mainFollowing  lazy[sync.WaitGroup]
	webhookWork    lazy[workQueue]
	hookSetup      lazy[hookSetup]
	planner        lazy[plannerLists] // read through questionsOf (dispatch_roles.go)
}

// previewStore is where previews are kept: the deploy facts' store when it
// keeps them too (the database), else nil.
func previewStore(s *Server) deploy.PreviewStore {
	st, _ := s.Deploys.(deploy.PreviewStore)
	return st
}

// repoSecret opens repo's connection to integration name and its secret
// key: the connection's ID, the secret, and found false when there is no
// connection, or it has no such secret (revoked).
func repoSecret(ctx context.Context, s *Server, repo, name, key string) (id, secret string, found bool, err error) {
	ref, ok := s.repoRef(ctx, repo)
	db := s.connectionStore()
	if !ok || db == nil {
		return "", "", false, nil
	}
	conn, found, err := db.LevelConnection(ctx, string(levels.Repo), repoLevelID(ref.Name, ref.Host, ref.ID), name)
	if err != nil || !found || conn.SealedSecret == nil {
		return "", "", false, err
	}
	secrets, err := openSecrets(ctx, s.Launch.Sealer, conn)
	if err != nil {
		return "", "", false, err
	}
	return conn.ID, secrets[key], secrets[key] != "", nil
}

// previewHookDeps is what the signed preview webhook needs from s: the
// repository's connection to it, the preview store, and the webhooks' limit
// of bad signatures per address.
func previewHookDeps(s *Server) deploy.HookDeps {
	return deploy.HookDeps{
		Secret: func(ctx context.Context, repo string) (string, bool, error) {
			if s.Launch.Sealer == nil {
				return "", false, nil
			}
			_, key, found, err := repoSecret(ctx, s, repo, deploy.WebhookName, deploy.WebhookSecret)
			if errors.Is(err, secret.ErrCantOpen) {
				// Made under another server key: it signs nothing now, and
				// a new secret on the connection fixes it.
				s.Log.Warn("previews: the webhook's signing secret can't be opened with this server's key", "repo", repo)
				return "", false, nil
			}
			return key, found, err
		},
		Store: func() deploy.PreviewStore { return previewStore(s) },
		Blocked: func(r *http.Request) bool {
			blocked, _ := s.limits().hookFails.blocked(s.clientAddr(r), s.now())
			return blocked
		},
		Failed: func(r *http.Request) bool {
			ok, _ := s.limits().hookFails.allow(s.clientAddr(r), s.now())
			return ok
		},
		Saved:     s.Launch.kickIfLaunchers,
		ValidRepo: validRepo,
		Now:       func() time.Time { return s.now() },
		Log:       func() *slog.Logger { return s.Log },
		WriteErr:  writeErr,
		WriteJSON: writeJSON,
	}
}
