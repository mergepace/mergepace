package launcher

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/integration"
)

// Kind is one kind of launcher: the adapter that knows how to start an
// agent on one platform. The dispatcher only talks to this interface, so
// adding a platform means adding a Kind, nothing else (design: "Agnostic
// by design").
type Kind interface {
	// Name is the Kind string stored on a launcher, e.g. "webhook".
	Name() string
	// CheckURL applies the kind's own rule to a launcher's URL. Its error
	// says what to fix.
	CheckURL(u string) error
	// PastedSecret is true when the person pastes the secret (a token),
	// and false when Mergepace makes one and shows it once (a webhook
	// signing secret).
	PastedSecret() bool
	// HourlyLimit is how many starts the platform allows per launcher per
	// hour; 0 when there is no known limit.
	HourlyLimit() int
	// Start asks the platform to start one agent. secret is the launcher's
	// plain secret: a kind uses it for this one request and never stores,
	// logs or returns it. The reason goes through CleanReason before it is
	// sent. Outcome.Result says what happened even when err is not nil
	// (a timeout is ResultPending: the agent may have started).
	Start(ctx context.Context, l Launcher, secret string, req Request) (Outcome, error)
}

// KindWorker is the kind of the launchers Mergepace makes for waiting
// workers (`mergepace work`): no URL, one row per repository, role and
// tier, made when a worker serving them first waits.
const KindWorker = "worker"

// KindStartEvent is the kind of the launchers that start a CI workflow
// through the repository's own code host (the start event): the
// launcher's URL holds the workflow's file name, not an address, and
// Mergepace keeps no agent secret for it (docs/design/launch, "Start event
// for CI").
const KindStartEvent = "code_host_event"

// KindIssueLabel is the kind of the launchers that start an agent by adding
// a label to a free task on the code host (some agents start that way): the
// launcher's URL holds the label, not an address, and it keeps no agent
// secret. Mergepace counts the label as taken while the launcher exists
// (agents.labels) and the agent's pull requests as agent work.
const KindIssueLabel = "issue_label"

// LabelKind is implemented by kinds that start agents by adding a label
// (KindIssueLabel). Such a launcher names a label instead of an address,
// and the person pastes no secret.
type LabelKind interface {
	// CheckLabel applies the kind's own rule to the label a launcher
	// names. Its error says what to fix.
	CheckLabel(label string) error
}

// CodeHostKind is implemented by kinds that start agents through the
// repository's own code host (KindStartEvent). Such a launcher names a
// file in the repository instead of an address, the person pastes no
// secret, and CheckTarget is asked before the launcher is added.
type CodeHostKind interface {
	// CheckTarget says whether a launcher naming target (a file name) can
	// be added for repo: the repository turned the kind on and the file
	// exists on its default branch. Its error says what to fix.
	CheckTarget(ctx context.Context, repo, target string) error
}

// AgentKind is implemented by kinds that always start the same coding
// agent: Agent is its name (the agent adapter's, when it has one), which
// whoever runs the server can turn off (internal/agentswitch).
type AgentKind interface{ Agent() string }

// ProviderKind is implemented by kinds whose agent only ever runs one AI
// provider's models: Provider is that provider's short fixed-form name
// (the form usage.ValidProvider checks). Connections of such a kind that
// sign in as one login share that provider's account, so one of them out of
// credits holds them all (docs/design/resume/README.md, section 5; #1736).
// A kind whose agent may run several providers' models doesn't implement
// it: its run says which provider refused, or only its own connection is
// held.
type ProviderKind interface{ Provider() string }

// ProviderOf is the one AI provider k's agent runs (ProviderKind), "" when
// k says none or may run several.
func ProviderOf(k Kind) string {
	if p, ok := k.(ProviderKind); ok {
		return p.Provider()
	}
	return ""
}

// MaxTargetFile is the longest file name a start event launcher may name.
const MaxTargetFile = 100

// ValidTargetFile reports whether name can be a start event launcher's
// file: a plain file name (letters, digits, ".", "_" and "-", at most
// MaxTargetFile bytes), no folder and not "." or "..".
func ValidTargetFile(name string) bool {
	if name == "" || len(name) > MaxTargetFile || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// Availability is implemented by kinds that can only start an agent while
// something is ready to take it (a waiting worker): the dispatcher counts
// such a launcher as usable only when Available says so.
type Availability interface {
	Available(repo string, role Role, tier string) bool
}

// HostHeld is implemented by Availability kinds whose workers can each be
// held for the code host's limits (a waiting worker whose run hit them, or
// whose account came close to the limit on new content). When none is
// Available, HeldUntil says whether one serving repo, role and tier is
// held only that way, and until when the first of them is: the dispatcher
// then holds the work for the code host's limit with that reset, instead
// of saying that no worker waits.
type HostHeld interface {
	HeldUntil(repo string, role Role, tier string) (until time.Time, held bool)
}

// Request is what the dispatcher asks a kind to start.
type Request struct {
	Repo    string // owner/name
	Role    Role
	Reason  string // plain words: what to do and why; no secrets
	StartID string // e.g. "s-7f3c01a9b2"; the agent ends its name with it
	Task    string // optional: the task it is started for, e.g. "#42"
	PR      int    // optional: the pull request it is started for
	// Tier is how strong an agent the work needs: "light", "standard" or
	// "strong" (#82). The launcher's own tier is that or stronger.
	Tier string
	// Estimate is the high end of the work's usage estimate in tokens, 0
	// when none; a hint only (the start text may say "about 120k tokens").
	Estimate int64
}

// Outcome is what came of a Start.
type Outcome struct {
	// Result is sent, pending, limited or failed: the same values as
	// Start.Result.
	Result Result
	// RunID is the run's ID when the platform gives one, else empty.
	RunID string
	// RetryAfter is how long to wait before the next start through this
	// launcher, for ResultLimited; 0 when the platform didn't say.
	RetryAfter time.Duration
	// Detail says what happened in plain words. Never a secret or a
	// response body.
	Detail string
	// Broken, when not empty, is why the launcher can't start agents until
	// someone fixes it (plain words, no secret or response body): the
	// dispatcher marks it broken with this reason.
	Broken string
}

// StillRunner is a Kind that says, in plain words, what still runs once a
// launcher of its kind is paused (UI design, Agents, "Pause by a fixed
// identity"): the Agents page shows it on an agent whose pause paused its
// launcher. A kind with nothing outside Mergepace that keeps running needs
// not implement it.
type StillRunner interface {
	StillRuns() string
}

// Stopper is a Kind whose platform can stop one run it started: "Stop
// this run" on the Agents page (#1020, trust design section 4) calls it
// after Mergepace has already refused the run's calls and given back its
// claims, so a kind without it needs nothing more. secret is the
// launcher's plain secret, for this one request only: never stored,
// logged or returned. runID is the run ID the platform gave when it
// started the run ("" when it gave none); startID the start ID the run
// ends its agent name with. Its error says what happened in plain words,
// never with a secret or a response body.
type Stopper interface {
	Stop(ctx context.Context, l Launcher, secret, startID, runID string) error
}

// HowItRunner is a Kind with a short text for how its agents run, e.g.
// "Claude Code, cloud": the Agents page leads a started run's line with
// it (UI design mockup, Agents). A kind without it shows its Spec title.
type HowItRunner interface {
	HowItRuns() string
}

// Registry holds the kinds by name: the integrations base's registry
// (integration.Registry) for launcher kinds. The zero value is ready to
// use, and it is safe for concurrent use.
type Registry struct {
	integration.Registry[Kind]
}

// Register adds k. It panics when k is nil, its name is empty or not a
// valid launcher kind (a short lower-case name, see Launcher.Validate), or
// a kind with that name is already registered: these are programming
// mistakes caught at start-up.
func (r *Registry) Register(k Kind) { r.Registry.Register(k) }

// KindFor returns the kind registered under name.
func (r *Registry) KindFor(name string) (Kind, bool) { return r.Lookup(name) }

// Kinds returns the registered names, sorted.
func (r *Registry) Kinds() []string { return r.Names() }

// kinds is the registry the adapters add themselves to.
var kinds = new(Registry)

// Register adds k to the package's registry (see Registry.Register).
// Adapters call it from an init function.
func Register(k Kind) { kinds.Register(k) }

// KindFor returns the kind registered under name in the package's
// registry.
func KindFor(name string) (Kind, bool) { return kinds.KindFor(name) }

// Kinds returns the names in the package's registry, sorted.
func Kinds() []string { return kinds.Kinds() }

// MaxReason is the longest reason CleanReason returns, in bytes.
const MaxReason = 300

// CleanReason makes a reason safe to send: one line, no control
// characters (line breaks, tabs and the rest become single spaces), valid
// UTF-8, at most MaxReason bytes, cut on a character boundary. Every kind
// sends its reason through it.
func CleanReason(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= MaxReason {
		return s
	}
	cut := MaxReason
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRightFunc(s[:cut], unicode.IsSpace)
}
