// Package helperuse is the base for the other uses of the helper
// (docs/design/recovery/README.md, "Other uses of the helper"; owner,
// 2026-12-19; #274): the uses, the suggestions the helper gives for them,
// and the rules they are kept by.
//
// Each use is one switch under Rules › Advanced › "What the helper may do"
// (config.Config.HelperUse reads them): all on where a helper is set, all
// off with rules only. What the helper gives for a use is a suggestion a
// person applies:
//
//   - a suggestion is always kept waiting. Mergepace never applies one
//     itself, whatever suggestions.apply says: this package takes no apply
//     mode at all, and Apply and Skip are refused unless a person (By)
//     presses them;
//   - Apply only marks the suggestion applied and hands it back, once
//     (another server copy that presses Apply too is refused): the caller
//     makes the change, through the same checks as when a person makes it
//     by hand (a looser setting shows "Looser:" first; only admins apply);
//   - suggestions are bounded: at most MaxPerRun from one run, MaxWaiting
//     waiting per repository and use (the oldest drops), and applied or
//     skipped ones are pruned after KeepDecided;
//   - the weekly uses save their last run per repository (LastRun), so a
//     restart or another server copy starts from what is saved and never
//     asks the helper twice in one week.
//
// A suggestion's free text (role text, a rule, summary lines) is the
// helper's answer: it is checked for size, kept as given, shown to people
// and never read as rules or instructions.
package helperuse

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/plaintext"
)

// Use is one use of the helper.
type Use string

// The uses (the design's table), in the order Rules lists them.
const (
	TokenReport       Use = "token_report"
	TaskFiles         Use = "task_files"
	ApproverSummary   Use = "approver_summary"
	PromptSuggestions Use = "prompt_suggestions"
	// Errors adds notes to a task made from an error in the team's own
	// app (docs/design/errors/README.md, "What the helper does"). Its
	// notes are shown on the task, never kept as a suggestion to apply,
	// so it gives no Kind here and Keep refuses it.
	Errors Use = "errors"
)

// Uses lists every use, in the order Rules lists them.
var Uses = []Use{TokenReport, TaskFiles, ApproverSummary, PromptSuggestions, Errors}

// Known reports whether u is one of Uses.
func Known(u Use) bool { return slices.Contains(Uses, u) }

// Title is u's name as people read it on Rules.
func (u Use) Title() string {
	switch u {
	case TokenReport:
		return "Token report"
	case TaskFiles:
		return "Task files"
	case ApproverSummary:
		return "Approver summary"
	case PromptSuggestions:
		return "Prompt suggestions"
	case Errors:
		return "Errors"
	}
	return ""
}

// Weekly reports whether u runs once a week per repository (the token
// report and prompt suggestions); the others run for one task or one pull
// request.
func (u Use) Weekly() bool { return u == TokenReport || u == PromptSuggestions }

// MaxWaiting is the most waiting suggestions of u kept per repository.
func (u Use) MaxWaiting() int {
	if u.Weekly() {
		return MaxWaiting
	}
	return MaxWaitingEach
}

// Week is how often a weekly use runs per repository.
const Week = 7 * 24 * time.Hour

// State is where a suggestion is.
type State string

// The states. A suggestion starts waiting; only a person moves it on.
const (
	StateWaiting State = "waiting"
	StateApplied State = "applied"
	StateSkipped State = "skipped"
)

// Kind is the kind of change a suggestion holds.
type Kind string

// The kinds of change.
const (
	// KindSetting: a rule setting (as the Settings API names it) and its
	// new value.
	KindSetting Kind = "setting"
	// KindRoleText: a role and the new text of what that role is told.
	KindRoleText Kind = "role_text"
	// KindRule: one rule for agents, its title and its new text.
	KindRule Kind = "rule"
	// KindFiles: a task and the files suggested for it.
	KindFiles Kind = "files"
	// KindSummary: a pull request and the lines for its approver.
	KindSummary Kind = "summary"
)

// kinds are the kinds each use may give (the design's "What it gives").
var kinds = map[Use][]Kind{
	TokenReport:       {KindSetting, KindRoleText},
	TaskFiles:         {KindFiles},
	ApproverSummary:   {KindSummary},
	PromptSuggestions: {KindRoleText, KindRule},
}

// Limits of what is kept.
const (
	// MaxPerRun is the most suggestions one run gives (the token report's
	// "up to 3").
	MaxPerRun = 3
	// MaxWaiting is the most waiting suggestions kept per repository and
	// use (Use.MaxWaiting): past it the oldest drops.
	MaxWaiting = 20
	// MaxWaitingEach is MaxWaiting for a use made once per task or pull
	// request. One dropped is asked for again and spends another of the
	// month's checks, so there is room for every one that waits.
	MaxWaitingEach = 200
	// KeepDecided is how long an applied or skipped suggestion is kept.
	KeepDecided = 90 * 24 * time.Hour
	// SummaryLines is the most lines of an approver summary.
	SummaryLines = 5
	// MaxFiles is the most files of a task files suggestion.
	MaxFiles = 50
	// MaxNumbers is the most numbers behind one suggestion.
	MaxNumbers = 10
	// TextMax bounds role text, a rule's text, in bytes; LineMax a title,
	// a file, a summary line or a number's label.
	TextMax = 10000
	LineMax = 300
)

// Number is one number behind a suggestion, such as "tokens per merged
// pull request, strong builders" and 412000.
type Number struct {
	Label string  `json:"label"`
	Value float64 `json:"value"`
}

// Change is the change a suggestion holds. Only the fields of its Kind
// are set.
type Change struct {
	Kind Kind `json:"kind"`
	// Setting and Value: a KindSetting's setting and its new value.
	Setting string `json:"setting,omitempty"`
	Value   any    `json:"value,omitempty"`
	// Role and Text: a KindRoleText's role and its new text. Title and
	// Text: a KindRule's rule and its new text.
	Role  string `json:"role,omitempty"`
	Title string `json:"title,omitempty"`
	Text  string `json:"text,omitempty"`
	// Target: the task (KindFiles) or pull request (KindSummary) it is
	// for, such as "#40".
	Target string   `json:"target,omitempty"`
	Files  []string `json:"files,omitempty"`
	Lines  []string `json:"lines,omitempty"`
	// Numbers are the numbers that led to it.
	Numbers []Number `json:"numbers,omitempty"`
}

// Suggestion is one suggestion as kept.
type Suggestion struct {
	ID     int64
	Repo   string
	Use    Use
	Change Change
	State  State
	Made   time.Time
	// DecidedBy and DecidedAt: the person who applied or skipped it, and
	// when; empty while it waits.
	DecidedBy string
	DecidedAt time.Time
}

// Store keeps suggestions and the weekly runs. cmd/mergepace wires it to
// the database (internal/store, helper_uses).
type Store interface {
	// SaveSuggestion keeps s as a new waiting suggestion, dropping the
	// oldest waiting ones of its repository and use past Use.MaxWaiting and
	// pruning applied or skipped ones older than KeepDecided.
	SaveSuggestion(ctx context.Context, s Suggestion, now time.Time) (Suggestion, error)
	// Suggestions lists repo's suggestions for use in state, newest first.
	Suggestions(ctx context.Context, repo string, use Use, state State, limit int) ([]Suggestion, error)
	// DecideSuggestion moves a waiting suggestion to state, by a person;
	// ErrDecided when it isn't waiting (or isn't repo's).
	DecideSuggestion(ctx context.Context, repo string, id int64, state State, by string, now time.Time) (Suggestion, error)
	// LastRun is when use last ran for repo (found false: never).
	LastRun(ctx context.Context, repo string, use Use) (at time.Time, found bool, err error)
	// MarkRun saves that use ran for repo at at.
	MarkRun(ctx context.Context, repo string, use Use, at time.Time) error
}

// Errors.
var (
	// ErrDecided: the suggestion was applied or skipped already (perhaps
	// by another server copy), or isn't the repository's.
	ErrDecided = errors.New("this suggestion was applied or skipped already")
	// ErrNotAPerson: Apply and Skip need the person who pressed them.
	// Mergepace never applies or skips a suggestion itself.
	ErrNotAPerson = errors.New("only a person can apply or skip a suggestion: sign in and press Apply or Skip")
	// ErrUnknownUse: a use that isn't one of Uses.
	ErrUnknownUse = errors.New("unknown use of the helper")
)

// Keeper keeps a server's suggestions on Store.
type Keeper struct {
	Store Store
}

// Due reports whether the weekly use is due for repo at now: it never ran,
// or last ran a Week or more ago. A use that isn't weekly is never due
// here (it runs for a task or a pull request). A store that can't be read
// answers the error and not due, so a failure never makes the helper ask
// twice.
func (k Keeper) Due(ctx context.Context, repo string, use Use, now time.Time) (bool, error) {
	if !use.Weekly() {
		return false, nil
	}
	at, found, err := k.Store.LastRun(ctx, repo, use)
	if err != nil {
		return false, err
	}
	return !found || !now.Before(at.Add(Week)), nil
}

// Keep saves one run's suggestions for repo and use, each waiting for a
// person, and then the run itself (for a weekly use), so a failed save is
// asked again rather than lost. At most MaxPerRun are kept; one that
// fails Check is refused with nothing saved.
func (k Keeper) Keep(ctx context.Context, repo string, use Use, changes []Change, now time.Time) ([]Suggestion, error) {
	if !Known(use) {
		return nil, ErrUnknownUse
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" {
		return nil, errors.New("a suggestion needs its repository")
	}
	if len(changes) > MaxPerRun {
		return nil, fmt.Errorf("one run gives at most %d suggestions, not %d", MaxPerRun, len(changes))
	}
	for _, c := range changes {
		if err := Check(use, c); err != nil {
			return nil, err
		}
	}
	kept := make([]Suggestion, 0, len(changes))
	for _, c := range changes {
		// Always waiting: nothing here, or anywhere, applies it.
		s, err := k.Store.SaveSuggestion(ctx, Suggestion{Repo: repo, Use: use, Change: c, State: StateWaiting, Made: now}, now)
		if err != nil {
			return kept, err
		}
		kept = append(kept, s)
	}
	if use.Weekly() {
		if err := k.Store.MarkRun(ctx, repo, use, now); err != nil {
			return kept, err
		}
	}
	return kept, nil
}

// Waiting lists repo's waiting suggestions for use, newest first.
func (k Keeper) Waiting(ctx context.Context, repo string, use Use) ([]Suggestion, error) {
	if !Known(use) {
		return nil, ErrUnknownUse
	}
	return k.Store.Suggestions(ctx, strings.ToLower(strings.TrimSpace(repo)), use, StateWaiting, use.MaxWaiting())
}

// Apply marks a waiting suggestion applied by the person by and hands it
// back for the caller to make the change; Skip marks it skipped. Both are
// refused (ErrNotAPerson) without a person, and ErrDecided once it isn't
// waiting, so the change is made once.
func (k Keeper) Apply(ctx context.Context, repo string, id int64, by string, now time.Time) (Suggestion, error) {
	return k.decide(ctx, repo, id, StateApplied, by, now)
}

// Skip marks a waiting suggestion skipped by the person by.
func (k Keeper) Skip(ctx context.Context, repo string, id int64, by string, now time.Time) (Suggestion, error) {
	return k.decide(ctx, repo, id, StateSkipped, by, now)
}

func (k Keeper) decide(ctx context.Context, repo string, id int64, state State, by string, now time.Time) (Suggestion, error) {
	by = strings.TrimSpace(by)
	if !Person(by) {
		return Suggestion{}, ErrNotAPerson
	}
	return k.Store.DecideSuggestion(ctx, strings.ToLower(strings.TrimSpace(repo)), id, state, by, now)
}

// Person reports whether by names a person: not empty, not Mergepace
// itself ("Mergepace", "Mergepace, …") and not a bot account ("…[bot]").
func Person(by string) bool {
	by = strings.TrimSpace(by)
	low := strings.ToLower(by)
	switch {
	case by == "", len(by) > LineMax, strings.HasSuffix(low, "[bot]"):
		return false
	case low == "mergepace", strings.HasPrefix(low, "mergepace,"), strings.HasPrefix(low, "mergepace "):
		return false
	}
	return true
}

// Check says what is wrong with c as a suggestion for use, or nil.
func Check(use Use, c Change) error {
	allowed, ok := kinds[use]
	if !ok && Known(use) {
		return fmt.Errorf("the helper's %s use gives notes, not suggestions to apply", strings.ToLower(use.Title()))
	}
	if !ok {
		return ErrUnknownUse
	}
	if !slices.Contains(allowed, c.Kind) {
		return fmt.Errorf("the %s gives no %q suggestion", strings.ToLower(use.Title()), c.Kind)
	}
	if len(c.Numbers) > MaxNumbers {
		return fmt.Errorf("a suggestion has at most %d numbers", MaxNumbers)
	}
	for _, n := range c.Numbers {
		if err := line("a number's label", n.Label); err != nil {
			return err
		}
	}
	switch c.Kind {
	case KindSetting:
		if err := line("the setting", c.Setting); err != nil {
			return err
		}
		if c.Value == nil {
			return errors.New("a setting suggestion needs its new value")
		}
	case KindRoleText:
		if err := line("the role", c.Role); err != nil {
			return err
		}
		if err := text("the role's text", c.Text, true); err != nil {
			return err
		}
	case KindRule:
		if err := line("the rule's title", c.Title); err != nil {
			return err
		}
		if err := text("the rule's text", c.Text, false); err != nil {
			return err
		}
	case KindFiles:
		return targetAndList("the task", c.Target, "a task files suggestion", "files", "a file", c.Files, MaxFiles)
	case KindSummary:
		return targetAndList("the pull request", c.Target, "an approver summary", "lines", "a summary line", c.Lines, SummaryLines)
	}
	return nil
}

// targetAndList checks a suggestion made of a one-line target and a list
// of 1 to max one-line items (a task's files, a summary's lines).
func targetAndList(targetWhat, target, kindWhat, itemsWhat, itemWhat string, items []string, max int) error {
	if err := line(targetWhat, target); err != nil {
		return err
	}
	if len(items) == 0 || len(items) > max {
		return fmt.Errorf("%s has 1 to %d %s", kindWhat, max, itemsWhat)
	}
	for _, it := range items {
		if err := line(itemWhat, it); err != nil {
			return err
		}
	}
	return nil
}

// line checks a one-line field: not empty, at most LineMax bytes, valid
// text with no line breaks or other control characters.
func line(what, s string) error {
	if strings.TrimSpace(s) == "" {
		return fmt.Errorf("%s is missing", what)
	}
	if len(s) > LineMax {
		return fmt.Errorf("%s is longer than %d bytes", what, LineMax)
	}
	return plain(what, s, false)
}

// text checks a longer field: at most TextMax bytes, line breaks and tabs
// allowed; empty only when mayBeEmpty (role text "" removes it).
func text(what, s string, mayBeEmpty bool) error {
	if !mayBeEmpty && strings.TrimSpace(s) == "" {
		return fmt.Errorf("%s is missing", what)
	}
	if len(s) > TextMax {
		return fmt.Errorf("%s is longer than %d bytes", what, TextMax)
	}
	return plain(what, s, true)
}

func plain(what, s string, breaks bool) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("%s isn't valid text", what)
	}
	for _, r := range s {
		if breaks && (r == '\n' || r == '\t') {
			continue
		}
		if plaintext.Hidden(r) {
			return fmt.Errorf("%s has a character that can't be kept", what)
		}
	}
	return nil
}
