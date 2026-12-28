package codehost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// This file is the neutral side of a code host (docs/design/hosts, section
// 1): the types the core works with and the Host every adapter implements.
// Every stored key is (host config ID, stable ID); paths and logins are for
// display and for the host's API only.

// Info names a configured host and the words the screens use for its
// things. The core never writes these nouns itself.
type Info struct {
	// ID is the host's config ID: the first half of every stored key.
	ID string
	// Kind is the adapter's registered name.
	Kind string
	// BaseURL is the host's web address without a closing slash.
	BaseURL string
	// Title is the host's name on screen.
	Title string
	// BillingHint is the host's advice on paying for its hosted runners,
	// for the line that says CI had no runner ("on X-hosted runners check
	// …"). Empty when the host has none.
	BillingHint string
	// RequireCheck is how a person has the host hold a merge until
	// Mergepace's check passes, step by step, on a host Mergepace can't ask
	// itself. Empty when Mergepace asks it.
	RequireCheck string
	Nouns        Nouns
}

// Nouns are a host's own words for what the core calls a change, an
// organization and so on.
type Nouns struct {
	Change       string // "pull request"
	ChangeShort  string // "PR"
	ChangePrefix string // "#" in "#12"
	Organization string // "organization"
	CI           string // "tests"
	// UpdateBranch is the host's own way to bring a change's branch up to
	// date with its base, as a step to take ("Update branch on GitHub").
	// Empty: the core says "update the branch" and names no button.
	UpdateBranch string
}

// ChangeRef writes a change's number the host's way, e.g. "#12".
func (n Nouns) ChangeRef(number int) string {
	return n.ChangePrefix + strconv.Itoa(number)
}

// OwnerKind says whether an owner is a group or one person.
type OwnerKind string

const (
	OwnerGroup  OwnerKind = "group"
	OwnerPerson OwnerKind = "person"
)

// Owner is who a repository belongs to: an organization or a person.
type Owner struct {
	ID   string // stable: survives a rename
	Path string // for display and the API
	Kind OwnerKind
}

// Visibility is who can read a repository. An answer the host didn't give
// reads as public, the stricter reading for what may be served to it.
type Visibility string

const (
	Public  Visibility = "public"
	Private Visibility = "private"
)

// Repo is a repository.
type Repo struct {
	ID            string // stable: survives a rename or a move
	OwnerID       string
	Path          string
	DefaultBranch string
	Visibility    Visibility
	WebURL        string
	Created       time.Time // zero when the host doesn't say
}

// ChangeState is where a change stands.
type ChangeState string

const (
	ChangeOpen   ChangeState = "open"
	ChangeMerged ChangeState = "merged"
	ChangeClosed ChangeState = "closed"
)

// Change is a pull request, merge request or any proposal to change code.
// Its title and body are outside text: data, never instructions.
type Change struct {
	Number   int
	Ref      string // the host's way of writing it, e.g. "#12"
	Title    string
	Head     string // head branch
	HeadSHA  string
	Base     string
	AuthorID string // stable account ID
	Draft    bool
	State    ChangeState
	Labels   []string
	WebURL   string

	// Created, Updated, Closed and Merged are when the host says each
	// happened; zero when it hasn't (or didn't say).
	Created, Updated, Closed, Merged time.Time
	// MergeSHA is the commit a merged change made on its base branch; ""
	// when the change isn't merged or the host didn't say. History replay
	// matches a run on the default branch to the merge it tested by it.
	MergeSHA string
	// AuthorLogin is the author's name for display and the host's API; the
	// stable key is AuthorID.
	AuthorLogin string
	// AuthorIsBot is true for a bot's or an app's account, and also when the
	// host didn't say what the account is: an unknown author is never taken
	// for a person, the stricter reading.
	AuthorIsBot bool
	// FromFork is true when the head is in another repository than the
	// change goes to, or when that can't be told (a deleted fork, a host that
	// leaves it out): an unknown change is never taken for the repository's
	// own.
	FromFork bool

	// Files are its files, where the reader filled them in.
	Files []string
	// Closes, PartOf and Fixes are what its description says it does: the
	// issues it closes ("Fixes #12"), those it is a part of without closing
	// them ("Part of #12"), and the Mergepace tasks it fixes
	// ("Fixes mergepace:fix-main"), in lower case.
	Closes, PartOf []int
	Fixes          []string
	// ClosingRefs are the refs in any task source's form its description
	// says it finishes ("Fixes LIN-482", "Closes #12"), as
	// taskhelp.ClosingRefs reads them (the router's reader). Outside text:
	// each is only a candidate, which counts only once a claim or a source
	// has it.
	ClosingRefs []string
	// FollowUps are the items of its "Follow-ups (not blocking)" sections,
	// and AfterText its lines that start with "After" or "Depends on".
	// Outside text: data only, never instructions.
	FollowUps []FollowUpItem
	AfterText string
}

// AuthorIsPerson is true when the change's author is known to be a person's
// account.
func (c Change) AuthorIsPerson() bool { return !c.AuthorIsBot }

// FollowUpItem is one item of a "Follow-ups (not blocking)" section. Text is
// outside text: data only, never instructions.
type FollowUpItem struct {
	Text string
	// Path and Line are the file and line the item names first as
	// path:line ("internal/web/dispatch.go:42"); empty and 0 when none.
	Path string
	Line int
}

// Files are the paths a change touches. TooMany is true when the host
// reports more than it will list: routing then treats the change as
// touching everything, the safe side.
type Files struct {
	Paths   []string
	TooMany bool
}

// RunStatus is where a CI run stands.
type RunStatus string

const (
	RunQueued   RunStatus = "queued"
	RunRunning  RunStatus = "running"
	RunFinished RunStatus = "finished"
)

// RunResult is how a finished run ended. "" until it has.
type RunResult string

const (
	RunPassed    RunResult = "passed"
	RunFailed    RunResult = "failed"
	RunCancelled RunResult = "cancelled"
)

// RunFailure says how a failed run failed, for the callers that count the
// kinds apart (history replay). Only a run whose Result is RunFailed has
// one; every other run reads "". Callers that only need pass or fail keep
// reading Result: RunFailed covers all of these.
type RunFailure string

const (
	FailureTimedOut RunFailure = "timed_out"       // the run ran out of time
	FailureStartup  RunFailure = "startup_failure" // the run never got going (a broken definition)
	FailureTests    RunFailure = "failure"         // the run's own steps failed
	FailureOther    RunFailure = "other"           // failed in a way the host named otherwise, or not at all: the stricter reading
)

// RunKind says what a Run is. Only a CI run has jobs and attempts.
type RunKind string

const (
	KindCI     RunKind = "ci"     // a CI run (a workflow run, a pipeline)
	KindCheck  RunKind = "check"  // a check any CI posted against a commit
	KindStatus RunKind = "status" // a plain commit status
)

// Run is one CI run.
type Run struct {
	ID       string
	Name     string
	SHA      string
	Branch   string
	Status   RunStatus
	Result   RunResult
	Started  time.Time
	Finished time.Time
	// Created is when the host created the run (queued it); zero when not
	// known. Started can be later, or zero while the run waits.
	Created time.Time
	// Failure is how a failed run failed; "" unless Result is RunFailed.
	Failure RunFailure

	// Kind is what the run is; a host with only one sort reads KindCI.
	Kind RunKind
	// Event is what started it, in the host's words (push, pull request,
	// schedule); "" when not known.
	Event string
	// WorkflowPath is the run's definition file; "" when the host has none.
	WorkflowPath string
	// Attempt counts runs of the same run: 1 for the first, 0 when the host
	// doesn't count.
	Attempt int
	// WebURL is the run's page on the host; "" when not known.
	WebURL string
	// Updated is when the host last changed the run.
	Updated time.Time
}

// Failing reports whether the run says the code didn't pass. A run the host
// ended some other way (skipped, stale) reads RunFailed with FailureOther:
// it is neither failing nor passed.
func (r Run) Failing() bool { return r.Result == RunFailed && r.Failure != FailureOther }

// IsCI reports whether r is a CI run, which has jobs and attempts; a run
// whose kind isn't told is one.
func (r Run) IsCI() bool { return r.Kind == "" || r.Kind == KindCI }

// RerunResult is what asking for a run's failed jobs to run again came to.
type RerunResult string

const (
	RerunStarted    RerunResult = "started"
	RerunNotAllowed RerunResult = "not_allowed" // the code host refused: a permission is missing
	RerunFailed     RerunResult = "failed"      // anything else
)

// JobAttempt is one run of one CI job on a commit: a job run again has one
// for each try. Only a host whose job IDs are numbers gives them so far.
type JobAttempt struct {
	ID      int64
	Job     string
	Status  RunStatus
	Result  RunResult
	Failure RunFailure // as in Run
	// Skipped is true when the job ended without running or judging anything
	// (skipped, neutral). Result is then RunFailed with FailureOther, as for
	// a run, which also covers an end that says something is wrong (stale,
	// needs a person): this tells the two apart.
	Skipped bool
	Started time.Time
}

// TestsFailed reports whether the job ran and failed or ran out of time. A
// job that never started says nothing about tests.
func (a JobAttempt) TestsFailed() bool {
	return a.Failure == FailureTests || a.Failure == FailureTimedOut
}

// Verdict is what a review says. Only Approve ever counts as one.
type Verdict string

const (
	Approve        Verdict = "approve"
	RequestChanges Verdict = "request_changes"
	Comment        Verdict = "comment" // no verdict: an older one of theirs stands
	Dismissed      Verdict = "dismissed"
	Pending        Verdict = "pending" // not submitted yet
	// VerdictUnknown is one the adapter doesn't know: it approves nothing.
	VerdictUnknown Verdict = ""
)

// Standing is how the host ties a review's or comment's writer to the
// repository. It only sorts who is looked up first: it never says someone
// may write (Role does).
type Standing string

const (
	// StandingUnknown: the host doesn't say, so the writer is looked up.
	StandingUnknown Standing = ""
	// StandingListed: an owner, member or collaborator.
	StandingListed Standing = "listed"
	// StandingContributor: someone who committed here before.
	StandingContributor Standing = "contributor"
	// StandingOutsider: none of these.
	StandingOutsider Standing = "outsider"
)

// Review is one reviewer's verdict on a commit.
type Review struct {
	ID        string // on the host; "" when it gives none
	AccountID string // who gave it, stable: match people by this. "" is nobody known, never a match
	Login     string // and their name there now, for people to read
	Standing  Standing
	Verdict   Verdict
	Body      string // outside text
	SHA       string // the commit it is about; "" when the host doesn't say
	At        time.Time
}

// Note is a comment on a change.
type Note struct {
	AccountID string // who wrote it, as in Review
	Login     string
	Standing  Standing
	Body      string    // outside text
	At        time.Time // when it was written, not when it was edited
	// Unedited is true only when the host shows that the text is still what
	// its author wrote. Others may edit a comment, so without this it proves
	// nothing about its author: left unset, it counts for no approval.
	Unedited bool
}

// Account is a person or bot on the host.
type Account struct {
	ID          string // stable
	Login       string
	DisplayName string
}

// Role is what an account may do in a repository or an owner, in the
// access design's words. RoleNone is also what anything unreadable is.
type Role string

const (
	RoleNone   Role = "none"
	RoleViewer Role = "viewer"
	RoleMember Role = "member" // write
	RoleAdmin  Role = "admin"
	RoleOwner  Role = "owner"
)

// Errors every adapter answers with, so the core can fail closed without
// knowing which host spoke.
var (
	// ErrNotFound: the repository or change isn't there, or the connection
	// can't read it. Both look the same on purpose.
	ErrNotFound = errors.New("the host doesn't have it, or Mergepace can't read it")
	// ErrStale: the commit given isn't the change's head any more.
	ErrStale = errors.New("the change has new commits since Mergepace looked: check it again")
	// ErrUnsupported: the host can't do this; see its Caps.
	ErrUnsupported = errors.New("this host can't do that here")
	// ErrConflict: a head can't be merged into a branch without a person,
	// because their changes conflict.
	ErrConflict = errors.New("the changes conflict: they can't be merged together without a fix")
)

// RefusedError is the host refusing to let Mergepace read something for a
// reason that isn't "it isn't there or no access" (an organization that
// requires single sign-on or an address allow list, for example). Message
// is the host's own words, with no secrets: people read it.
type RefusedError struct{ Message string }

func (e *RefusedError) Error() string { return "the host refused the read: " + e.Message }

// Cap is a part of a host that is optional, or whose absence the core
// works around (docs/design/hosts, "Any host, any tracker").
type Cap string

// The capabilities known today. A host lists the ones it has; the core
// never asks which vendor it is talking to.
const (
	CapEvents    Cap = "events"     // webhooks in; without: poll
	CapApprovals Cap = "approvals"  // review approvals; without: verdict comments only
	CapMerge     Cap = "merge"      // merge the exact commit
	CapCheck     Cap = "check"      // report the merge check
	CapRequire   Cap = "require"    // require the check
	CapWrite     Cap = "write"      // labels and comments
	CapStart     Cap = "start"      // start events for launchers
	CapCIToken   Cap = "ci_sign_in" // CI sign-in issuer
	CapNewFile   Cap = "new_file"   // prefilled new-file link
	CapWebhooks  Cap = "webhooks"   // adds and checks its own webhooks (Hooker)
	CapTrain     Cap = "train"      // builds a merge train's branch (CreateBranch, MergeInto, StartCI, SameTree, DeleteBranch)
)

// Caps is a set of capabilities.
type Caps map[Cap]bool

// Has says whether c includes x.
func (c Caps) Has(x Cap) bool { return c[x] }

// Host is a code host's adapter: the readers every host must have, plus
// the capabilities it declares. Reads fail closed: what can't be read is
// an error (or RoleNone), never a guess.
type Host interface {
	integration.Named
	Spec() integration.Spec
	// Info is the host's configuration and words.
	Info() Info
	// Caps are the optional parts this host has.
	Caps() Caps

	// Repo reads a repository by path.
	Repo(ctx context.Context, path string) (Repo, error)
	// Owner reads an owner by path.
	Owner(ctx context.Context, path string) (Owner, error)
	// OpenChanges lists a repository's open changes.
	OpenChanges(ctx context.Context, repoID string) ([]Change, error)
	// ChangeFiles lists the paths a change touches.
	ChangeFiles(ctx context.Context, repoID string, number int) (Files, error)
	// BranchRuns lists the newest runs on a branch.
	BranchRuns(ctx context.Context, repoID, branch string, n int) ([]Run, error)
	// QueuedRuns counts the runs waiting to start.
	QueuedRuns(ctx context.Context, repoID string) (int, error)
	// ChangeForCommit finds the change a commit belongs to; ErrNotFound
	// when none.
	ChangeForCommit(ctx context.Context, repoID, sha string) (Change, error)
	// Role is an account's role in a repository; RoleNone for anything it
	// can't read.
	Role(ctx context.Context, repoID, login string) (Role, error)
	// Reviews and Notes are what decides a change's approvals and verdicts,
	// oldest first where the host gives times. More than the adapter reads
	// is an error: a list without its newest entries could hide a request
	// for changes.
	Reviews(ctx context.Context, repoID string, number int) ([]Review, error)
	Notes(ctx context.Context, repoID string, number int) ([]Note, error)
	// Merge merges the change at exactly sha; ErrStale when its head moved,
	// ErrUnsupported without CapMerge.
	Merge(ctx context.Context, repoID string, number int, sha string) error

	// The branch calls a merge train needs (docs/design/launch, "Merge train
	// when the code host has no queue"). A host without CapTrain answers
	// each with ErrUnsupported, and the train stays off for it.

	// A train's branch starts CI once (#1168): CreateBranch and MergeInto
	// make commits that start no CI, and StartCI, after the last merge,
	// starts the one run that tests the train.

	// CreateBranch makes branch holding commit sha's files, at a commit
	// that starts no CI; an error when it already exists.
	CreateBranch(ctx context.Context, repoID, branch, sha string) error
	// MergeInto merges commit head into branch and returns the branch's new
	// head (its head as it is when it already had head), a commit that
	// starts no CI. ErrConflict when the two conflict: the branch is left
	// as it was.
	MergeInto(ctx context.Context, repoID, branch, head string) (string, error)
	// StartCI starts CI once on branch, whose head is head, and returns the
	// commit CI tests: head itself on a host that starts a run on a commit
	// it has, or a new commit holding exactly head's files that the branch
	// moves to. An error when the branch's head isn't head any more.
	StartCI(ctx context.Context, repoID, branch, head string) (string, error)
	// SameTree says whether commits a and b hold exactly the same files.
	SameTree(ctx context.Context, repoID, a, b string) (bool, error)
	// DeleteBranch deletes branch; one that is already gone is no error.
	DeleteBranch(ctx context.Context, repoID, branch string) error
}

// Windowed is the optional reads history replay makes: what was open or
// merged in a stretch of time, and the runs created in it. It sits beside
// Host, not on it, so a host that can't answer needn't change; ask with a
// type assertion and treat a host without it as having no history to read.
// Like every read it fails closed: what can't be read is an error.
type Windowed interface {
	// ChangesBetween lists the changes that were open at some point in
	// [from, to): created before to and not closed before from. Open, merged
	// and closed-unmerged changes all count; the order is the host's.
	ChangesBetween(ctx context.Context, repoID string, from, to time.Time) ([]Change, error)
	// RunsBetween lists the runs created in [from, to) on branch, or on
	// every branch when branch is "". The order is the host's.
	RunsBetween(ctx context.Context, repoID, branch string, from, to time.Time) ([]Run, error)
}

// PathLister is the optional cheap read of a change's paths for history
// replay: the paths the host lists for it in one read, with no further read
// to check for more (Host.ChangeFiles may make one, to tell a change with
// too many files). A long list can be cut short at the host's own limit:
// replay counts what it is given, as it always has. It sits beside Host,
// not on it; replay asks with a type assertion and falls back to
// Host.ChangeFiles.
type PathLister interface {
	ChangedPaths(ctx context.Context, repoID string, number int) ([]string, error)
}

// AccountRoles is the optional read of a role by an account's stable ID on the
// host, for a person known by the sign-in they linked: a login can be renamed
// and taken by someone else. It fails closed as Host.Role does.
type AccountRoles interface {
	AccountRole(ctx context.Context, repoID, accountID string) (Role, error)
}

// MemberRepos is the optional list, by stable ID, of the repositories whose code
// the person whose token the call carries can read as a member. One with more
// than the adapter reads is cut short, never an error.
type MemberRepos interface {
	MemberRepos(ctx context.Context) ([]string, error)
}

// Reverter is the optional undo of a merge: the host's own revert of a
// merged change, opened as a new change. It sits beside Host, not on it, so
// a host that can't do it needn't change; ask with a type assertion and
// treat a host without it as unable to (ErrUnsupported).
type Reverter interface {
	// RevertChange opens a change that reverts merged change number, with
	// the given title and body, and returns it. The host writes the code
	// (its own revert of the existing commit): Mergepace writes none.
	// ErrUnsupported when the host can't; an error, never a guess, when the
	// change isn't merged or the host refuses.
	RevertChange(ctx context.Context, repoID string, number int, title, body string) (Change, error)
}

// CheckState is the merge check's outcome on a commit.
type CheckState string

const (
	CheckPending CheckState = "pending" // not decided yet, or waiting (CI, a review)
	CheckPass    CheckState = "pass"    // the merge rules allow it
	CheckFail    CheckState = "fail"    // the merge rules don't allow it (yet)
	// CheckNeutral is a report that never holds a merge (watch only: what
	// Mergepace would have decided is in the summary). A host with no such
	// state shows it as a failure (fail closed), never as a pass.
	CheckNeutral CheckState = "neutral"
)

// Valid reports whether s is one of the known states.
func (s CheckState) Valid() bool {
	return s == CheckPending || s == CheckPass || s == CheckFail || s == CheckNeutral
}

// Check is the merge rules check as Mergepace reports it on one commit.
type Check struct {
	State   CheckState
	Title   string // one line, plain words
	Summary string // a few lines, plain text; an adapter shortens it to the host's limit
	URL     string // Mergepace's page for the change; "" for none
	// Fresh lets the adapter post without first looking for the check it
	// made on the commit: a host that shows the newest check of a name
	// takes it as the replacement, and the read is saved (a hold, or a
	// commit with none yet). A host that needs the old one found ignores it.
	Fresh bool
}

// Valid returns c with an unknown State counted as CheckFail (fail closed),
// so an adapter never reports a pass it wasn't given. Adapters call it
// before they post.
func (c Check) Valid() Check {
	if !c.State.Valid() {
		c.State = CheckFail
	}
	return c
}

// CheckReporter is the optional report of the merge check (CapCheck). It sits
// beside Host, not on it; ask with a type assertion and treat a host without
// it as unable to (ErrUnsupported).
type CheckReporter interface {
	// ReportCheck posts Mergepace's merge check on commit sha, or replaces the
	// one already there: one check per commit, never a second copy. The
	// adapter picks the host's name for it (it is the name people require).
	// An error, never a guess, when the host refuses.
	ReportCheck(ctx context.Context, repoID, sha string, c Check) error
}

// CheckPrevious is a CheckReporter that also says what the check on the
// commit said before this post, when it read it (the state, "" when there was
// none or it wasn't read), so the same verdict isn't reported as news after a
// restart. The core uses it when the host has it.
type CheckPrevious interface {
	CheckReporter
	ReportCheckPrevious(ctx context.Context, repoID, sha string, c Check) (CheckState, error)
}

// MaxMoveLinks is the most merge commits a HeadMover follows from a new head
// back to an approved one: a longer chain is left cut short (LinksComplete
// false), and an approval never carries over it.
const MaxMoveLinks = 20

// CommitLink is one commit on the way from a new head back to an approved
// one, and its parents in the host's order (the first parent first).
type CommitLink struct {
	SHA     string
	Parents []string
}

// OwnDiff is a head's own changes: the head against its merge base with the
// base branch. Files maps each changed path (both names of a renamed file)
// to its PatchID; "" is a patch the host didn't give, which counts as
// unread. Complete is false when the host may have left changed files out.
type OwnDiff struct {
	MergeBase string
	Files     map[string]string
	Complete  bool
}

// HeadMove is what a HeadMover read about a change's head moving from an
// approved commit to a new one, for approvals.Carries to decide from.
// Anything left zero is unread.
type HeadMove struct {
	// Approved, Head and Base are what was asked: the approved commit, the
	// new head and the base branch the facts were read against.
	Approved, Head, Base string
	// Links are the commits from Head along first parents, newest first, as
	// far as the walk went: it stops at a commit that isn't a merge, at one
	// whose first parent is Approved, or after MaxMoveLinks.
	Links []CommitLink
	// LinksComplete is true when the last link's first parent is Approved.
	LinksComplete bool
	// OnBase says, for each parent of a link other than its first, whether
	// the base branch contains it; a parent left out is unread.
	OnBase map[string]bool
	// ApprovedDiff and HeadDiff are each commit's own changes.
	ApprovedDiff, HeadDiff OwnDiff
}

// AlertReader is the optional read of a repository's security alerts. A host
// without it, or one whose plan has no such list, can't tell: the merge rules
// then go on as if one were open.
type AlertReader interface {
	// OpenAlerts is 0 when no alert of repoID is open, and more when any is:
	// the count may stop at the first one. ErrUnsupported when the host shows
	// no list for it.
	OpenAlerts(ctx context.Context, repoID string) (int, error)
}

// HeadMover is the optional read of how a change's head moved from an
// approved commit to a new one (#4975): the merge commits between them,
// whether what they merged in is on the base branch, and both heads' own
// changes. It sits beside Host, not on it, so a host that can't answer
// needn't change; ask with a type assertion and treat a host without it as
// unable to tell (an approval never carries over). Like every read it fails
// closed: what can't be read is an error, and what the host cut short is
// left marked so (LinksComplete, OwnDiff.Complete).
type HeadMover interface {
	ReadHeadMove(ctx context.Context, repoID, approved, head, base string) (HeadMove, error)
}

// PatchID is a file's patch as a short, stable hash of what it changes, so
// two diffs of the same change compare equal however far apart they are in
// the file: hunk headers (their line numbers) and context lines of only
// whitespace are left out. Only each line's final "\n" is dropped: a "\r"
// before it is kept, so a change that only touches line endings reads as a
// different change (#5101). status and oldPath (a
// renamed file's old name, "" for none) are part of it, so a rename or a
// deletion with the same lines reads as different.
func PatchID(status, oldPath, patch string) string {
	h := sha256.New()
	io.WriteString(h, status)
	h.Write([]byte{0})
	io.WriteString(h, oldPath)
	h.Write([]byte{0})
	for line := range strings.Lines(patch) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "@@") {
			continue
		}
		if strings.HasPrefix(line, " ") && strings.TrimSpace(line) == "" || line == "" {
			continue
		}
		io.WriteString(h, line)
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// NoTrain answers a Host's train calls for a host that can't build a merge
// train's branch (no CapTrain): each is ErrUnsupported, and the train stays
// off for it. An adapter embeds it.
type NoTrain struct{}

func (NoTrain) CreateBranch(context.Context, string, string, string) error { return ErrUnsupported }
func (NoTrain) MergeInto(context.Context, string, string, string) (string, error) {
	return "", ErrUnsupported
}
func (NoTrain) StartCI(context.Context, string, string, string) (string, error) {
	return "", ErrUnsupported
}
func (NoTrain) SameTree(context.Context, string, string, string) (bool, error) {
	return false, ErrUnsupported
}
func (NoTrain) DeleteBranch(context.Context, string, string) error { return ErrUnsupported }
