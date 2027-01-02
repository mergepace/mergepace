// Package launcher keeps the ways Mergepace starts agents (launchers) and
// the record of every start.
//
// A launcher belongs to one repository, to an organization whose
// repositories it serves, or is shared by chosen repositories (level.go), and starts one or more roles of
// agent (Roles; one per start). Its
// secret (a fire token or a webhook signing secret) is kept sealed with a
// key derived from MERGEPACE_TOKEN_KEY, and is never printed or logged.
// The kind is a plain name such as "webhook": the checks and the calls for
// each kind live in that kind's adapter, not here.
//
// Design: docs/design/launch/README.md ("Launchers", "No duplicates",
// "Security").
package launcher

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/plaintext"
	"github.com/mergepace/mergepace/internal/wording"
)

// Role is the kind of agent a launcher starts.
type Role string

// Roles.
const (
	RoleBuilder  Role = "builder"  // takes tasks
	RoleReviewer Role = "reviewer" // reviews and merges, never takes tasks
	// RolePlanner answers questions and plans; it never takes tasks,
	// approves or merges (launch design, "The planner role").
	RolePlanner Role = "planner"
	// RoleImprover reads the team report and files issues; it never
	// takes tasks, approves or merges (launch design, "Improver").
	RoleImprover Role = "improver"
	// RoleQA uses the app like a person and files bug issues; it never
	// takes tasks, approves or merges (launch design, "QA tester").
	RoleQA Role = "qa"
	// RoleSecurity reviews for security and sends its findings to
	// Mergepace only; it never takes tasks, approves or merges (launch
	// design, "Security reviewer").
	RoleSecurity Role = "security"
	// RoleTriage sorts outside issues; it never takes tasks, approves,
	// merges or writes on the code host, and runs alone (launch design,
	// "A ready-made team", "Triage"; TriageOnly).
	RoleTriage Role = "triage"
	// RoleRecovery works out why work is stuck and answers once
	// (recovery design, "Your own agent"). It is only ever a start's role,
	// never a launcher's: Valid is false for it, and only the dispatcher
	// starts it, through the connection the organization picked (#171).
	// Equal to agenttoken.RoleRecovery.
	RoleRecovery Role = "recovery"
)

// Valid reports whether r is one of the roles a launcher can serve (all
// above but RoleRecovery).
func (r Role) Valid() bool {
	switch r {
	case RoleBuilder, RoleReviewer, RolePlanner, RoleImprover, RoleQA, RoleSecurity, RoleTriage:
		return true
	}
	return false
}

// StartRole reports whether a start can be recorded or sent in role r: a
// launcher's role (Valid) or RoleRecovery.
func (r Role) StartRole() bool {
	return r.Valid() || r == RoleRecovery
}

// roleChoices is what Validate says a role may be.
const roleChoices = `"builder" or "reviewer" (or "planner", "improver", "qa", "security" or "triage")`

// Result is what happened to a start's request.
type Result string

// Results. A start is recorded as pending before its request is sent, then
// updated once the answer is known.
const (
	ResultSent    Result = "sent"    // the launcher accepted it
	ResultPending Result = "pending" // no answer (yet, or a timeout): it may have started
	ResultLimited Result = "limited" // the launcher answered 429: its limit is reached
	ResultFailed  Result = "failed"  // the launcher refused it
)

// Valid reports whether r is one of the results above.
func (r Result) Valid() bool {
	switch r {
	case ResultSent, ResultPending, ResultLimited, ResultFailed:
		return true
	}
	return false
}

// MaxSecret is the longest secret accepted, in bytes.
const MaxSecret = secret.MaxSecret

// MaxID is the longest launcher ID accepted, in characters.
const MaxID = 64

// Launcher is one way to start an agent for a repository, or for every
// repository of an organization, or the repositories it is shared with,
// that use it (Level).
type Launcher struct {
	ID string
	// Repo is owner/name and follows a rename (RenameRepo); for a
	// launcher at an organization or a shared one (Shared) it is the
	// organization's login instead, and follows the organization's
	// rename.
	Repo string
	// Level is the level the launcher is set at: LevelOrg, LevelShared,
	// or LevelRepo ("" too, as for every launcher saved before levels
	// existed). LevelKey names an organization's or a shared launcher's
	// organization (its code host and owner ID); "" for a repository's,
	// which its Host and RepoID name.
	Level    string
	LevelKey string
	// Host and RepoID name the repository by its code host's stable ID
	// (e.g. "github.com" and "4242"), so a launcher is never used for
	// another repository that later takes the same name (UsableFor). Both
	// are empty on a launcher saved before IDs were kept, until they are
	// filled in from the code host; such a launcher isn't used meanwhile.
	Host   string
	RepoID string
	// Kind is the adapter that starts it, e.g. "webhook". No vendor checks
	// here: each adapter checks its own URLs.
	Kind string
	// Role is the launcher's first role: the only one when Roles is empty.
	Role Role
	// Roles, when set, are every role the launcher serves, Role among them
	// (launch design, "Launchers serve several roles"); empty means Role
	// only, as for every launcher saved before roles existed. Each start
	// through it has one of them (Start.Role), and the dispatcher uses it
	// for each (Serves). A run of a launcher with several roles is held to
	// the role of its start (StartIDFromAgent): it can't approve without a
	// reviewer start's ID, nor take tasks without a builder start's. Worker
	// and start event launchers keep one role (SingleRoleKind).
	Roles []Role
	// Tier is "light", "standard" or "strong" (issue #82); empty means
	// standard. Work is sent to a launcher of its tier or stronger.
	Tier string
	// URL is the address the kind calls; for a start event launcher
	// (KindStartEvent) it is the workflow's file name instead, and a
	// worker launcher has none.
	URL string
	// Secret is the plain secret, only while a launcher is being added or
	// changed. It is never stored: Seal it into Sealed first, then clear it.
	// Don't keep it longer than needed: Format and LogValue hide it when a
	// Launcher is printed, but fmt prints a struct's unexported fields
	// without calling them, so a Launcher kept inside another struct's
	// unexported field would show it.
	Secret string `json:"-"`
	// Sealed is the secret sealed with a Sealer. Only this is stored.
	Sealed []byte `json:"-"`
	Paused bool
	// Broken says why the launcher is skipped (e.g. "3 starts in a row
	// never called in"); empty while it works.
	Broken    string
	Created   time.Time
	CreatedBy string
	// CreatedByID is the account ID of the person who added the launcher
	// (CreatedBy's account then, #1929): "Delete my account" finds their
	// launchers by it, so a renamed login keeps them and whoever takes the
	// old login doesn't get them. 0 when no person added it (the
	// server-wide access key, a waiting worker) and for launchers saved
	// before.
	CreatedByID int64
	// RunsAs is the GitHub login whose connector sessions the launcher's
	// runs use (a Claude routine set up by that person); "" when they
	// don't use the connector. Only that login's connector call-in ties a
	// start to the connector (Start.MCPLogin, #486).
	RunsAs string
	// RunsAsID is RunsAs's account ID, read from the code host when the
	// launcher is added (#796): when set, only that account counts as
	// RunsAs, so a renamed login keeps it and whoever takes the old login
	// doesn't. 0 for launchers saved before, which compare by login.
	RunsAsID int64
}

var (
	repoRe  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	loginRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
)

// Validate says what to fix before the launcher can be saved. The secret
// is checked when it is given in plain; a launcher loaded from storage
// only needs its sealed secret.
func (l Launcher) Validate() error {
	var problems []string
	switch {
	case strings.TrimSpace(l.ID) == "":
		problems = append(problems, "the launcher has no ID; make one with NewID")
	case utf8.RuneCountInString(l.ID) > MaxID:
		problems = append(problems, fmt.Sprintf("the launcher ID is longer than %d characters; make one with NewID", MaxID))
	case !plaintext.Plain(l.ID):
		problems = append(problems, "the launcher ID contains a line break, tab or other invisible or control character; make one with NewID")
	}
	if !l.Shared() {
		if !validRepo(l.Repo) {
			problems = append(problems, "the repository must be written as owner/name, e.g. acme/app")
		}
		if msg := checkRepoID(l.Host, l.RepoID); msg != "" {
			problems = append(problems, msg)
		}
	} else if len(l.Host) > MaxRepoID || !plaintext.Plain(l.Host) || strings.ContainsAny(l.Host, " /") {
		problems = append(problems, fmt.Sprintf("the code host must be at most %d characters, without spaces, slashes or invisible or control characters", MaxRepoID))
	}
	if msg := checkLevel(l); msg != "" {
		problems = append(problems, msg)
	}
	if !integration.ValidName(l.Kind) {
		problems = append(problems, "the kind must be a short lower-case name such as webhook")
	}
	if !l.Role.Valid() {
		problems = append(problems, "the role must be "+roleChoices)
	}
	if msg := checkRoles(l.Role, l.Roles); msg != "" {
		problems = append(problems, msg)
	} else if len(l.Roles) > 1 && SingleRoleKind(l.Kind) {
		problems = append(problems, "a worker or start event launcher starts one role; add one launcher per role")
	}
	if !ValidTier(l.Tier) {
		problems = append(problems, `the tier must be "light", "standard" or "strong"`)
	}
	if l.Kind == KindWorker {
		// Waiting workers: no address (docs/design/launch, "worker"
		// launcher kind).
		if l.URL != "" {
			problems = append(problems, "a worker launcher has no URL")
		}
	} else if l.Kind == KindStartEvent {
		// The start event names a workflow file in the repository, not an
		// address.
		if !ValidTargetFile(l.URL) {
			problems = append(problems, fmt.Sprintf("a start event launcher names its workflow file, e.g. mergepace.yml: letters, digits, '.', '_' and '-', at most %d characters, no folder", MaxTargetFile))
		}
	} else if l.Kind == KindIssueLabel {
		// The label that starts the agent, not an address.
		if !ValidLabel(l.URL) {
			problems = append(problems, fmt.Sprintf("a label launcher names its label, e.g. my-agent: 1 to %d characters, no commas or control characters", MaxLabel))
		}
	} else if !plaintext.Plain(l.URL) {
		problems = append(problems, "the URL contains a line break, tab or other invisible or control character; type it again, e.g. https://example.com/start")
	} else if u, err := url.Parse(l.URL); err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		problems = append(problems, "the URL must be a full https:// address, e.g. https://example.com/start, without a user name or password in it")
	}
	switch {
	case l.Secret == "" && len(l.Sealed) == 0:
		problems = append(problems, "paste the connection's secret (its token or signing secret)")
	case l.Secret == "":
	case len(l.Secret) > MaxSecret:
		problems = append(problems, fmt.Sprintf("the secret is longer than %d bytes; check that only the secret was pasted", MaxSecret))
	case !plaintext.Plain(l.Secret):
		problems = append(problems, "the secret contains a line break, tab or other invisible or control character; copy it again and paste only the secret")
	}
	if l.RunsAs != "" && !loginRe.MatchString(l.RunsAs) {
		problems = append(problems, "runs_as must be a GitHub login (letters, digits and -, at most 39)")
	}
	if l.RunsAs == "" && l.MultiRole() && !SingleRoleKind(l.Kind) {
		// Without it, a run that calls in through its connector with no
		// start ID can't be found as this launcher's, so it couldn't be
		// held to its start's role (launch design, "Each start is held to
		// its role").
		problems = append(problems, NeedsRunsAs)
	}
	if hasControl(l.Broken) || hasControl(l.CreatedBy) {
		problems = append(problems, "the broken reason and the creator's name can't contain control characters")
	}
	if len(problems) > 0 {
		return errors.New("this connection can't be saved: " + strings.Join(problems, "; ") + ".")
	}
	return nil
}

// RepoIDGone is the repository ID recorded on a launcher whose name the
// code host didn't have when its ID was filled in: it is used for no
// repository and never filled in again (the same value as
// settings.RepoIDGone).
const RepoIDGone = "-"

// Errors from UsableFor.
var (
	// ErrReplaced: the repository at the launcher's name now is another one
	// (different ID).
	ErrReplaced = errors.New(wording.RepoReplaced)
	// ErrNoRepoID: the launcher was saved before repository IDs were kept
	// and its ID isn't filled in yet, so it isn't used.
	ErrNoRepoID = errors.New("This connection doesn't record which repository it belongs to yet, so it isn't used. Mergepace fills that in by itself, or add the connection again.")
	// ErrRepoIDUnknown: the repository's current ID isn't known (the code
	// host can't be reached), so no launcher of it is used (fail closed).
	ErrRepoIDUnknown = errors.New("Couldn't read this repository's ID from its host, so its connections aren't used. Mergepace tries again on its next start.")
	// ErrOtherRepo: the launcher belongs to another repository.
	ErrOtherRepo = errors.New("This connection belongs to another repository. Add a connection for this repository on Agents instead.")
)

// UsableFor reports whether l may start agents for repository repo, whose
// current code host and ID are host and id (read from the code host just
// now; empty when they couldn't be read). Only the ID decides: a launcher
// of a renamed or transferred repository (same ID, new name) is usable,
// one saved for an earlier repository of the same name isn't
// (ErrReplaced). Anything unknown refuses (fail closed).
func (l Launcher) UsableFor(repo, host, id string) error {
	switch {
	case host == "" || id == "":
		return ErrRepoIDUnknown
	case l.Host == "" || l.RepoID == "":
		if strings.EqualFold(l.Repo, repo) {
			return ErrNoRepoID
		}
		return ErrOtherRepo
	case l.Host == host && l.RepoID == id:
		return nil
	case strings.EqualFold(l.Repo, repo):
		return ErrReplaced
	}
	return ErrOtherRepo
}

// MaxRepoID is the longest code host name or repository ID accepted.
const MaxRepoID = 100

// checkRepoID says what is wrong with a code host and repository ID pair
// ("" when nothing): both set or both empty, short, no control characters.
func checkRepoID(host, id string) string {
	switch {
	case (host == "") != (id == ""):
		return "the code host and the repository ID go together: set both or neither"
	case len(host) > MaxRepoID || len(id) > MaxRepoID || !plaintext.Plain(host) || !plaintext.Plain(id) || strings.ContainsAny(host+id, " /"):
		return fmt.Sprintf("the code host and the repository ID must be at most %d characters, without spaces, slashes or invisible or control characters", MaxRepoID)
	}
	return ""
}

// validRepo reports whether repo is written as owner/name.
func validRepo(repo string) bool {
	if hostconnect.ValidRepo(repo) {
		return true
	}
	owner, name, _ := strings.Cut(repo, "/")
	return repoRe.MatchString(repo) && owner != "." && owner != ".." && name != "." && name != ".."
}

// hasControl reports control characters only: for text Mergepace writes
// itself (the broken reason, the creator's login), not text people type,
// which plaintext.Plain checks.
func hasControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

// String describes the launcher without its secret.
func (l Launcher) String() string {
	state := "on"
	switch {
	case l.Broken != "":
		state = "broken: " + l.Broken
	case l.Paused:
		state = "paused"
	}
	roles := make([]string, 0, len(l.Serves()))
	for _, r := range l.Serves() {
		roles = append(roles, string(r))
	}
	whose := l.Repo
	if l.Shared() {
		whose = l.Level + " " + l.Repo
	}
	return fmt.Sprintf("launcher %s (%s %s for %s, %s, %s)", l.ID, l.Kind, strings.Join(roles, "+"), whose, l.URL, state)
}

// Format prints String for every verb (%v, %+v, %#v, %s, %d …), so no
// way of printing a launcher shows its secret.
func (l Launcher) Format(f fmt.State, _ rune) { fmt.Fprint(f, l.String()) }

// LogValue keeps the secret out of structured logs.
func (l Launcher) LogValue() slog.Value { return slog.StringValue(l.String()) }

// NewID returns a new launcher ID, e.g. "l-1a2b3c4d5e6f".
func NewID() string { return "l-" + randomHex(6) }

// Start is one start of an agent through a launcher. It is recorded before
// its request is sent.
type Start struct {
	// ID is the short start ID sent to the agent (e.g. "s-7f3c01a9b2"),
	// unique per repository. The agent puts it at the end of its agent name,
	// so its call-in can be matched.
	ID         string
	Repo       string
	LauncherID string
	Role       Role
	// Rule is the dispatcher rule that made the start (e.g. "review");
	// Head and ReviewID say which pull request head or review it was for.
	Rule     string
	Reason   string
	Task     string // optional
	PR       int    // optional
	Head     string // optional
	ReviewID string // optional
	At       time.Time
	// CalledIn is when the started run first called Mergepace with its
	// start ID; zero until then.
	CalledIn time.Time
	// Ended is when the started run sent its final usage report: its run
	// ended, so it no longer counts as running (dispatch.StartRunning).
	// Zero while that isn't known.
	Ended  time.Time
	Result Result
	// MCPLogin is the GitHub login of the connector session whose call was
	// the first call-in; "" when it came through the API, or none yet.
	MCPLogin string
	// MCPID is that session's account ID (#796): the start's usage is
	// compared by it, so a renamed login keeps it and a new owner of the
	// old login doesn't get it. 0 for a start saved before IDs were kept,
	// which compares MCPLogin.
	MCPID int64
	// Offer, Holder, Offers, OfferAt and Tier are a start through a
	// waiting-worker launcher on its way to a worker (offer.go); Offer is
	// "" for every other start.
	Offer   OfferState
	Holder  string    // the worker key (its nonce) it is answered to; "" while offered
	Offers  int       // times it was answered to a worker
	OfferAt time.Time // when Offer last changed
	Tier    string    // the tier of worker it goes to
	// WorkTier is the tier of the work the start was made for (#4089):
	// "light", "standard" or "strong", saved with every start the
	// dispatcher makes, so a builder still waiting for its task counts
	// only against free tasks of its own tier. "" for a start saved before
	// it was kept: that one counts against every tier. Not Tier, which is
	// the worker tier an offered start goes to (the launcher's, which may
	// be stronger than the work's).
	WorkTier string
	// BoundTo is who took the start through start_info, its first asker
	// (lease.AccountHolder for a connector account, else the key's
	// holder); "" until then. Only one asker can hold it.
	BoundTo string
	// HeldBy, HeldFile and HeldMain say why Mergepace refused the claim
	// this start's run asked for (#3481), from Mergepace's own answer,
	// never from anything the run wrote: HeldBy is the open pull request
	// that holds HeldFile, HeldMain that main was broken. All zero when no
	// claim was refused, or once one of its claims was granted (a run
	// that got its claim counts as having tried).
	HeldBy   int
	HeldFile string
	HeldMain bool
	// HeldClaim and HeldPerson are the other two refusals kept (#4393):
	// HeldClaim is the task of another agent's claim that held HeldFile,
	// HeldPerson that the start's own task was held for a person (its
	// Paths line needs a person's allow, or can't be read). Zero like the
	// fields above.
	HeldClaim  string
	HeldPerson bool
	// HeldPace is true when Mergepace told this start's run to wait
	// because the pace target was reached (#816): it claimed nothing
	// through no fault of its own, so it isn't one that "ended without
	// claiming". Cleared like the fields above once a claim is granted.
	HeldPace bool
	// ClaimGranted is true once a claim of this start's run was granted
	// (#3831): the run got to try. A start without it, refused or never
	// asked, ended with no claim and no push, so it doesn't use up the
	// tries for its pull request.
	ClaimGranted bool
	// SilentEnd is when Mergepace found that this start's run, a builder
	// fixing a pull request whose claim was granted, ended without a fix
	// or an answer: no new commit on the pull request and no comment or
	// review on it since the start (#6617). Zero when it didn't, or when
	// that couldn't be read (fail closed: nothing is counted). LastWords is
	// the end of the agent's final message then (LastWords; "" when it
	// said nothing): the agent's own words, outside text, posted on the
	// pull request as quoted data and never acted on.
	SilentEnd time.Time
	LastWords string
	// Refused is why start_info last refused a run asking for this start
	// (#2447), from Mergepace's own answer; "" when it never refused one.
	// A refused start still never counts as called in: Broken only names
	// the refusal in its reason.
	Refused Refusal
	// Kind is the kind of reviewer a reviewer start was made for
	// (docs/design/kinds/README.md, "Data"; the dispatcher's
	// RuleReviewKind), saved with the start itself so it is never sent
	// without it; "" for the general reviewer and every other start.
	// At most MaxKindChars characters.
	Kind string
	// Program is the program the started run's agent runs ("Codex",
	// "Claude Code"), as the waiting worker said when it confirmed the
	// start (#1800), cut by agentname.Program; "" when it said none or for
	// a start saved before it was kept. Outside text, for showing only: no
	// rule, limit or approval reads it.
	Program string
	// Machine is the machine the started run's agent runs on ("build-1"),
	// as the waiting worker said when it confirmed the start (#1800), cut
	// by agentname.Program; "" when it said none. Outside text, for showing
	// only, as Program.
	Machine string
	// RetryAt is when the launcher that answered 429 to this start said it
	// may start again (its Retry-After, #5014), saved so a restart waits
	// only that long; zero when it didn't say. The dispatcher counts a
	// value outside the hour after At as the full hour.
	RetryAt time.Time
}

// Refusal is why start_info refused a run asking for a start (#2447).
type Refusal string

const (
	// RefusedTaken: another caller had already taken the start.
	RefusedTaken Refusal = "taken"
	// RefusedClosed: the start had ended, or was made more than
	// StartInfoWindow before the run asked.
	RefusedClosed Refusal = "closed"
	// RefusedNoAccess: the account the run signed in as has no write
	// access to the start's repository.
	RefusedNoAccess Refusal = "no_access"
	// RefusedNoCode isn't start_info's refusal but the code host's, as the
	// run said itself (runend.NoCode): it called Mergepace and couldn't open
	// the repository's code.
	RefusedNoCode Refusal = "no_code"
)

// Known reports whether r is one of the refusals above.
func (r Refusal) Known() bool {
	return r == RefusedTaken || r == RefusedClosed || r == RefusedNoAccess || r == RefusedNoCode
}

// MaxKindChars is the most characters of a start's Kind
// (reviewkinds.MaxNameLen).
const MaxKindChars = 60

// MaxLastWords is how many characters of an agent's final message
// LastWords keeps (#6617): its end, where it says why it stopped.
const MaxLastWords = 500

// lastWordsHidden replaces what looks like a secret in LastWords.
const lastWordsHidden = "[hidden]"

// secretLike are the shapes of secrets LastWords hides: a private key, a
// key's prefix and what follows it, and a signed token.
var secretLike = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*`),
	regexp.MustCompile(`(?i)\b(?:mpt_|gh[opusr]_|github_pat_|glpat-|xox[abprs]-|sk-|sk_live_|rk_live_|akia)[A-Za-z0-9_\-.]{6,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]*)?`),
}

// longKey is a long run of key-like characters: hidden when it has both
// letters and digits (a key, or a commit ID: hiding one too many is the
// safe side), kept when it is only words (a long test or file name).
var longKey = regexp.MustCompile(`[A-Za-z0-9+/=_\-]{32,}`)

// secretValue is a secret's name followed by its value ("token: abc",
// "password=abc"): the name stays, the value is hidden.
var secretValue = regexp.MustCompile(`(?i)\b((?:access[_-]?)?(?:token|secret|password|passwd|api[_-]?key|private[_-]?key|authorization)\s*[:=]\s*(?:(?:bearer|token|basic)\s+)?)("[^"]*"|'[^']*'|\S+)`)

// bearerValue is a key sent as "Bearer <key>": the key is hidden.
var bearerValue = regexp.MustCompile(`(?i)\b(bearer\s+)\S{8,}`)

// LastWords is what Mergepace keeps and posts of an agent's final message
// (#6617): what looks like a secret and each of hide (the run's own keys)
// replaced by "[hidden]", control and invisible characters and line breaks
// made single spaces, and only its last MaxLastWords characters, after
// "…" when cut. The worker cleans the words before sending them and the
// server cleans them again before saving: they are outside text either
// way.
func LastWords(msg string, hide ...string) string {
	for _, h := range hide {
		if len(h) >= 8 {
			msg = strings.ReplaceAll(msg, h, lastWordsHidden)
		}
	}
	msg = strings.Map(func(r rune) rune {
		switch {
		case r == utf8.RuneError, unicode.IsControl(r), unicode.IsSpace(r):
			return ' '
		case unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, msg)
	for _, re := range secretLike {
		msg = re.ReplaceAllLiteralString(msg, lastWordsHidden)
	}
	msg = longKey.ReplaceAllStringFunc(msg, func(m string) string {
		if strings.ContainsAny(m, "0123456789") && strings.ContainsFunc(m, unicode.IsLetter) {
			return lastWordsHidden
		}
		return m
	})
	msg = secretValue.ReplaceAllString(msg, "${1}"+lastWordsHidden)
	msg = bearerValue.ReplaceAllString(msg, "${1}"+lastWordsHidden)
	msg = strings.Join(strings.Fields(msg), " ")
	if r := []rune(msg); len(r) > MaxLastWords {
		msg = "…" + strings.TrimSpace(string(r[len(r)-MaxLastWords+1:]))
	}
	return msg
}

var startIDRe = regexp.MustCompile(`^s-[0-9a-f]{1,32}$`)

// Validate says what to fix before the start can be recorded.
func (s Start) Validate() error {
	var problems []string
	if !startIDRe.MatchString(s.ID) {
		problems = append(problems, fmt.Sprintf("the start ID %q must be s- and lower-case hex; make one with NewStartID", s.ID))
	}
	if !validRepo(s.Repo) {
		problems = append(problems, "the repository must be written as owner/name, e.g. acme/app")
	}
	if !s.Role.StartRole() {
		problems = append(problems, "the role must be "+roleChoices)
	}
	if s.At.IsZero() {
		problems = append(problems, "the start has no time; set At to when it is made")
	}
	if s.Kind != "" && (s.Role != RoleReviewer || strings.TrimSpace(s.Kind) != s.Kind || utf8.RuneCountInString(s.Kind) > MaxKindChars) {
		problems = append(problems, fmt.Sprintf("a kind is for reviewer starts only, trimmed and at most %d characters", MaxKindChars))
	}
	if len(problems) > 0 {
		return errors.New("this start can't be recorded: " + strings.Join(problems, "; ") + ".")
	}
	return nil
}

// NewStartID returns a new start ID: "s-" and 10 random hex characters
// (40 bits), short enough for an agent name and unlikely to repeat. The
// database refuses a repeat within a repository, so callers try again with
// a new ID if one ever does.
func NewStartID() string { return "s-" + randomHex(5) }

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand doesn't fail on supported systems
	}
	return hex.EncodeToString(b)
}

// ValidTier reports whether t is a launcher tier; empty counts as standard.
func ValidTier(t string) bool {
	switch t {
	case "", "light", "standard", "strong":
		return true
	}
	return false
}

// checkRoles says what is wrong with a launcher's roles, or "".
func checkRoles(role Role, roles []Role) string {
	if len(roles) == 0 {
		return ""
	}
	seen := map[Role]bool{}
	for _, r := range roles {
		if !r.Valid() {
			return "each of the roles must be " + roleChoices
		}
		if seen[r] {
			return "each role may be listed once"
		}
		seen[r] = true
	}
	if !seen[role] {
		return "the role must be one of the roles"
	}
	return ""
}

// Serves is every role l starts: Roles, or Role alone.
func (l Launcher) Serves() []Role {
	if len(l.Roles) == 0 {
		return []Role{l.Role}
	}
	return l.Roles
}

// ServesRole reports whether l starts agents of role r.
func (l Launcher) ServesRole(r Role) bool {
	for _, s := range l.Serves() {
		if s == r {
			return true
		}
	}
	return false
}

// MaxLabel is the longest label a label launcher may name: the code host's
// own limit.
const MaxLabel = 50

// ValidLabel reports whether s can be a label launcher's label: 1 to
// MaxLabel characters, no comma, no control or invisible character, no
// surrounding space.
func ValidLabel(s string) bool {
	if s == "" || utf8.RuneCountInString(s) > MaxLabel || strings.TrimSpace(s) != s || strings.Contains(s, ",") {
		return false
	}
	return plaintext.Plain(s)
}

// SingleRoleKind reports whether a launcher of kind always starts one
// role: a worker launcher (one per repository, role and tier, as its
// workers wait) and a start event launcher (launch design, "Launchers
// serve several roles").
func SingleRoleKind(kind string) bool {
	return kind == KindWorker || kind == KindStartEvent || kind == KindIssueLabel
}

// DefaultRoles are the roles a new launcher of kind serves when the person
// adding it names none: builder and reviewer, so one launcher (one agent
// setup per tier) covers every role; nil for a kind that keeps one role
// (SingleRoleKind), whose role is asked for instead. Launchers saved
// before roles existed keep their one role: this is only for new ones.
// The planner and the improver aren't among them: each joins only while
// the repository's setting for it is on (DefaultRolesFor).
func DefaultRoles(kind string) []Role { return DefaultRolesFor(kind, false, false) }

// DefaultRolesFor is DefaultRoles for a repository whose planner setting
// is on (planner true) and whose improver setting is on (improver true):
// each joins builder and reviewer, in that order, so the one launcher also
// answers builders' questions and looks at how the team works (launch
// design, "Launchers serve several roles": "builder, reviewer, and
// planner and improver when on"). A setting that can't be read counts as
// off, so the caller passes false for it.
func DefaultRolesFor(kind string, planner, improver bool) []Role {
	if SingleRoleKind(kind) {
		return nil
	}
	roles := []Role{RoleBuilder, RoleReviewer}
	if planner {
		roles = append(roles, RolePlanner)
	}
	if improver {
		roles = append(roles, RoleImprover)
	}
	return roles
}

// NeedsRunsAs is what Validate says of a launcher with several roles
// and no RunsAs.
const NeedsRunsAs = "a launcher that starts several roles needs runs_as, the GitHub login whose connector sessions its runs use (e.g. whoever set up its routine), so each run is held to its start's role; or give it one role"

// TriageOnly reports whether l starts the triage role and nothing else:
// triage starts go only to such a launcher, as it reads outside text and
// should run alone with a read-only credential (launch design, "A
// ready-made team", "Triage").
func (l Launcher) TriageOnly() bool {
	s := l.Serves()
	return len(s) == 1 && s[0] == RoleTriage
}

// MultiRole reports whether l starts more than one role.
func (l Launcher) MultiRole() bool { return len(l.Serves()) > 1 }

// StartInfoWindow is how long after a start its run may ask for it
// (start_info): the start key's lifetime too.
const StartInfoWindow = 3 * time.Hour

// Open reports whether s's run may still ask for it at now: the start was
// sent or is pending (not failed or limited), and was made at most
// StartInfoWindow ago.
func (s Start) Open(now time.Time) bool {
	if s.Result != ResultSent && s.Result != ResultPending {
		return false
	}
	age := now.Sub(s.At)
	return age >= -time.Minute && age <= StartInfoWindow
}

// TierOf is l's tier, standard when empty.
func TierOf(l Launcher) string {
	if l.Tier == "" {
		return "standard"
	}
	return l.Tier
}

// MaxStartsRead is the most starts one RecentStarts read answers with, the
// newest ones. A list this long may be cut: count with a StartCounter
// instead of counting the list.
const MaxStartsRead = 1000

// StartCounter counts a repository's starts in the database, past what
// RecentStarts lists (*store.DB has it).
type StartCounter interface {
	// CountStarts counts repo's starts made at or after since that use up
	// the daily budget: all but test starts and the failed starts of the
	// launchers in waiting.
	CountStarts(ctx context.Context, repo string, since time.Time, waiting []string) (int, error)
}
