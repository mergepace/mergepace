// Package proposals keeps improvement proposals (#3116; owner,
// 2026-11-20: improvement proposals are applied in Mergepace, not by hand
// in a chat). An improver run proposes one change for a repository, with
// a title and why; an admin applies or skips it.
//
// A proposal holds one change of one kind:
//
//   - setting: a rule setting (a levels.Setting) and its new value;
//   - instructions: a role and the new text of its instruction block;
//   - issue: the title and body of an issue to file;
//   - split (#4972, only from a planner run): a task set aside after too
//     many review rounds, its pull request to close, and 2 to 5 narrower
//     tasks (a title and a body each) to file instead. One open split per
//     task: a newer one replaces it;
//   - kind_files (#1521, docs/design/kinds/README.md, "Which files, in any
//     language"): which files a kind of work reads, as one of the team's
//     agents proposed them: the patterns that match files on the default
//     branch, each with how many, and those that matched nothing (dropped).
//     Applying it never turns a kind on: for a kind that is off it only
//     fills in the files an admin turns it on with; for a kind that is on
//     its files become these, and taking files away is looser.
//
// The rules kept here:
//
//   - a setting change that would loosen the setting is marked looser,
//     with its "Looser:" lines (from internal/levels), and is applied only
//     with a confirmation; when it is applied the check runs again against
//     the value in force then, so a change that became looser since needs
//     the confirmation too;
//   - a skipped proposal's change isn't accepted again for SkipFor (30
//     days);
//   - at most MaxNew (20) new proposals per repository, and apart from
//     them at most MaxSplits (20) new splits: the oldest of each drops, so
//     set-aside tasks never push out waiting improver proposals;
//   - a split nobody answers within AgreeAfter (24 hours) of when it was
//     kept is agreed on its own (Agree, #4973): the time is saved, and
//     Mergepace itself writes nothing to the repository; the next planner
//     start files it. An agreed split isn't replaced by a newer one;
//   - a split is dropped (DropSplit) when its task is handed out again.
//
// Free text in a proposal (title, why, an issue's body, an instruction
// block's text) is outside text: it is checked only for size and for
// characters that can't be kept, stored as given, and never read as rules
// (AGENTS.md, "Safe with secrets and outside text"). This package only
// keeps proposals: nothing here changes a setting, an instruction block or
// files an issue.
package proposals

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/designdraft"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// Limits of proposals.
const (
	// MaxNew is the most new proposals kept per repository: past it the
	// oldest drops.
	MaxNew = 20
	// SkipFor is how long a skipped proposal keeps the same change from
	// being accepted again.
	SkipFor = 30 * 24 * time.Hour
	// KeepDecided is how long an applied or skipped proposal is kept.
	KeepDecided = 90 * 24 * time.Hour
	// TitleMax and WhyMax bound a proposal's title and why, in
	// characters.
	TitleMax = 200
	WhyMax   = 2000
	// IssueTitleMax and IssueBodyMax bound an issue proposal, in
	// characters (the code host's own limits).
	IssueTitleMax = 256
	IssueBodyMax  = 65536
	// SplitMin and SplitMax bound the new tasks of a split.
	SplitMin = 2
	SplitMax = 5
	// MaxSplits is the most new splits kept per repository, apart from
	// MaxNew (the set-aside list a planner start gets is as long).
	MaxSplits = 20
	// AgreeAfter is how long a split waits for an answer before it is
	// agreed on its own, from when it was kept (#4973; planner decision,
	// 2026-11-27: one fixed default, no setting).
	AgreeAfter = 24 * time.Hour
)

// AgreedBy is who agreed a split nobody answered, on its What happened
// line.
const AgreedBy = "Mergepace, after 24 hours"

// Kind is the kind of change a proposal holds.
type Kind string

// The kinds of change.
const (
	KindSetting      Kind = "setting"
	KindInstructions Kind = "instructions"
	KindIssue        Kind = "issue"
	KindSplit        Kind = "split"
	KindFiles        Kind = "kind_files"
)

// KindDesign is in design.go.

// State is where a proposal is.
type State string

// The states.
const (
	StateNew     State = store.ProposalNew
	StateApplied State = store.ProposalApplied
	StateSkipped State = store.ProposalSkipped
)

// Roles are the roles an instruction block can be proposed for.
var Roles = []string{"builder", "reviewer", "planner", "improver"}

// Change is the one change a proposal holds. Only the fields of its Kind
// are set.
type Change struct {
	Kind Kind `json:"kind"`
	// Setting and Value: a KindSetting's setting and its new value, of
	// the setting's Go type (levels.Def.Type).
	Setting levels.Setting `json:"setting,omitempty"`
	Value   any            `json:"value,omitempty"`
	// Role and Text: a KindInstructions's role (one of Roles) and the new
	// text of its instruction block ("" removes it).
	Role string `json:"role,omitempty"`
	Text string `json:"text,omitempty"`
	// IssueTitle and IssueBody: a KindIssue's issue to file.
	IssueTitle string `json:"issue_title,omitempty"`
	IssueBody  string `json:"issue_body,omitempty"`
	// Task, ClosePR and NewTasks: a KindSplit's set-aside task (such as
	// "#40"), the pull request to close, and the narrower tasks to file.
	Task     string    `json:"task,omitempty"`
	ClosePR  int       `json:"close_pr,omitempty"`
	NewTasks []NewTask `json:"new_tasks,omitempty"`
	// KindName, Files and Dropped: a KindFiles's kind of work, the patterns
	// kept with their number of files, and the patterns that matched
	// nothing on the default branch.
	KindName string              `json:"kind_name,omitempty"`
	Files    []reviewkinds.Found `json:"files,omitempty"`
	Dropped  []string            `json:"dropped,omitempty"`
	// Issue, Path, Text, Questions and BranchHead: a KindDesign's issue, the
	// file's path, the whole text (Text), its questions for the person, and
	// the commit of the design's branch the planner read ("" when there was
	// no branch yet). See design.go.
	Issue      int                    `json:"issue,omitempty"`
	Path       string                 `json:"path,omitempty"`
	Questions  []designdraft.Question `json:"questions,omitempty"`
	BranchHead string                 `json:"branch_head,omitempty"`
}

// NewTask is one task a split proposes: an issue's title and body (the
// body holds the task's own Paths: and Done when).
type NewTask struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// hasSplit reports whether any split-only field is set.
func (c Change) hasSplit() bool {
	return c.Task != "" || c.ClosePR != 0 || len(c.NewTasks) > 0
}

// hasFiles reports whether any kind_files-only field is set.
func (c Change) hasFiles() bool {
	return c.KindName != "" || len(c.Files) > 0 || len(c.Dropped) > 0
}

// Input is a proposal as an improver run sends it.
type Input struct {
	Repo   string
	Title  string
	Why    string
	Change Change
	// After is, for a setting change, the setting's value in force once
	// the change is saved (the levels above included), for its "Looser:"
	// lines; nil: Change.Value. It is never kept.
	After any
}

// Proposal is a proposal as kept.
type Proposal struct {
	ID     int64
	Repo   string
	Title  string
	Why    string
	Change Change
	// Looser is true when the change loosens a setting; LooserLines are
	// its "Looser:" lines, as people read them before applying it.
	Looser      bool
	LooserLines []string
	State       State
	Created     time.Time
	DecidedBy   string
	DecidedAt   time.Time // zero while new
	// AgreedAt is when a split was agreed with nobody answering; zero
	// while it isn't.
	AgreedAt time.Time
}

// Agreed reports whether p is a split agreed on its own.
func (p Proposal) Agreed() bool { return p.Change.Kind == KindSplit && !p.AgreedAt.IsZero() }

// Due reports whether p is a new split nobody answered for AgreeAfter at
// now, not agreed yet.
func (p Proposal) Due(now time.Time) bool {
	return p.Change.Kind == KindSplit && p.State == StateNew && p.AgreedAt.IsZero() && !now.Before(p.Created.Add(AgreeAfter))
}

// Store keeps proposals: *store.DB is one.
type Store interface {
	SaveProposal(ctx context.Context, p store.Proposal, opts store.ProposalSave, now time.Time) (store.Proposal, error)
	NewProposals(ctx context.Context, repo string, limit int) ([]store.Proposal, error)
	DecideProposal(ctx context.Context, repo string, id int64, state, by string, confirmedLooser bool, now time.Time) (store.Proposal, error)
}

// Keeper keeps a server's proposals.
type Keeper struct {
	Store Store
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

// Errors, in plain words: what happened and what to do next.
var (
	ErrSkipped  = errors.New("The same change was skipped in the last 30 days, so it isn't proposed again yet. Propose something else.")
	ErrExists   = errors.New("The same change is already proposed and waiting for a decision. Nothing to add.")
	ErrNotFound = errors.New("There's no such proposal waiting in this repository. It may have been decided, or dropped for newer ones: reload the list.")
	ErrDecided  = errors.New("That proposal was already applied or skipped. Reload the list.")
	errNoStore  = errors.New("Proposals aren't available: they need the database (DATABASE_URL).")
)

// LooserError is the refusal to apply a looser proposal without its
// confirmation: Lines are the "Looser:" lines to show and confirm.
type LooserError struct {
	Lines []string
}

func (e *LooserError) Error() string {
	return "This change makes a rule looser. Read what gets looser, then confirm to apply it: " + strings.Join(e.Lines, " ")
}

// Propose checks in and keeps it as a new proposal. current is the value
// in force now of the setting a KindSetting change changes
// (levels.ValueNow), or nil when there is none or it can't be read: then
// a change in the setting's stricter direction counts as looser (fail
// closed). For a KindFiles change it is the kinds of work in force
// ([]reviewkinds.Kind): files it takes away from a kind that is on are
// looser. It is ignored for other kinds. Refused: an input that isn't
// valid (an error saying what to fix), the same change skipped in the
// last SkipFor (ErrSkipped) or already new (ErrExists).
func (k *Keeper) Propose(ctx context.Context, in Input, current any) (Proposal, error) {
	if k.Store == nil {
		return Proposal{}, errNoStore
	}
	if in.Change.Kind == KindDesign {
		return Proposal{}, ErrDesignNotKept
	}
	if err := Check(in); err != nil {
		return Proposal{}, err
	}
	change, err := json.Marshal(in.Change)
	if err != nil {
		return Proposal{}, err
	}
	p := store.Proposal{
		Repo: strings.ToLower(strings.TrimSpace(in.Repo)), Title: in.Title, Why: in.Why,
		Kind: string(in.Change.Kind), Change: change, Key: key(in.Change),
	}
	switch in.Change.Kind {
	case KindSetting:
		after := in.Change.Value
		if in.After != nil {
			after = in.After
		}
		p.LooserLines = LooserLines(in.Change.Setting, current, after)
	case KindFiles:
		p.LooserLines = FilesLooser(current, in.Change)
	}
	p.Looser = len(p.LooserLines) > 0
	// A newer split of a task replaces the one waiting; splits have their
	// own cap (the store caps splits and the other kinds apart).
	split := in.Change.Kind == KindSplit
	opts := store.ProposalSave{MaxNew: MaxNew, SkipFor: SkipFor, KeepDecided: KeepDecided, ReplaceNew: split}
	if split {
		opts.MaxNew = MaxSplits
	}
	kept, err := k.Store.SaveProposal(ctx, p, opts, k.now())
	switch {
	case errors.Is(err, store.ErrProposalSkipped):
		return Proposal{}, ErrSkipped
	case errors.Is(err, store.ErrProposalExists):
		return Proposal{}, ErrExists
	case err != nil:
		return Proposal{}, err
	}
	return fromStore(kept)
}

// newMax is the most new proposals a repository keeps: MaxNew and
// MaxSplits.
const newMax = MaxNew + MaxSplits

// New lists repo's new proposals, oldest first (at most MaxNew and
// MaxSplits).
func (k *Keeper) New(ctx context.Context, repo string) ([]Proposal, error) {
	if k.Store == nil {
		return nil, errNoStore
	}
	rows, err := k.Store.NewProposals(ctx, repo, newMax)
	if err != nil {
		return nil, err
	}
	out := make([]Proposal, 0, len(rows))
	for _, r := range rows {
		p, err := fromStore(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// Apply marks repo's new proposal id applied by by. A looser proposal is
// applied only with confirmLooser; without it the answer is a
// *LooserError with its "Looser:" lines. For a KindSetting change the
// check runs again against current, the setting's value in force now (as
// for Propose), and the change counts as looser when it was looser when
// proposed or is looser now. Marking it applied doesn't make the change:
// the caller makes it once this returns no error.
func (k *Keeper) Apply(ctx context.Context, repo string, id int64, by string, current any, confirmLooser bool) (Proposal, error) {
	return k.ApplyAfter(ctx, repo, id, by, current, nil, confirmLooser)
}

// ApplyAfter is Apply where after, when not nil, is the setting's value in
// force once a KindSetting change is saved (the levels above included), as
// Input.After is for Propose: its "Looser:" lines compare current with
// after rather than with the value the change saves at its own level.
func (k *Keeper) ApplyAfter(ctx context.Context, repo string, id int64, by string, current, after any, confirmLooser bool) (Proposal, error) {
	if k.Store == nil {
		return Proposal{}, errNoStore
	}
	p, err := k.find(ctx, repo, id)
	if err != nil {
		return Proposal{}, err
	}
	lines := slices.Clone(p.LooserLines)
	var again []string
	switch p.Change.Kind {
	case KindSetting:
		if after == nil {
			after = p.Change.Value
		}
		again = LooserLines(p.Change.Setting, current, after)
	case KindFiles:
		again = FilesLooser(current, p.Change)
	}
	for _, l := range again {
		if !slices.Contains(lines, l) {
			lines = append(lines, l)
		}
	}
	looser := p.Looser || len(lines) > 0
	if looser && !confirmLooser {
		if len(lines) == 0 {
			lines = []string{"Looser: this change makes a rule looser."}
		}
		return Proposal{}, &LooserError{Lines: lines}
	}
	return k.decide(ctx, repo, id, StateApplied, by, confirmLooser)
}

// Skip marks repo's new proposal id skipped by by: the same change isn't
// accepted again for SkipFor.
func (k *Keeper) Skip(ctx context.Context, repo string, id int64, by string) (Proposal, error) {
	if k.Store == nil {
		return Proposal{}, errNoStore
	}
	return k.decide(ctx, repo, id, StateSkipped, by, false)
}

func (k *Keeper) decide(ctx context.Context, repo string, id int64, state State, by string, confirmed bool) (Proposal, error) {
	row, err := k.Store.DecideProposal(ctx, repo, id, string(state), by, confirmed, k.now())
	switch {
	case errors.Is(err, store.ErrProposalNotFound):
		return Proposal{}, ErrNotFound
	case errors.Is(err, store.ErrProposalDecided):
		return Proposal{}, ErrDecided
	case errors.Is(err, store.ErrProposalLooser):
		return Proposal{}, &LooserError{Lines: []string{"Looser: this change makes a rule looser."}}
	case err != nil:
		return Proposal{}, err
	}
	return fromStore(row)
}

// Agree marks repo's new split id agreed now, when nobody answered it for
// AgreeAfter (from when it was kept). ok is false when nothing changed:
// not due, decided, gone, or agreed already (by another server copy).
// Marking it agreed writes nothing to the repository: the next planner
// start files it.
func (k *Keeper) Agree(ctx context.Context, repo string, id int64) (Proposal, bool, error) {
	if k.Store == nil {
		return Proposal{}, false, errNoStore
	}
	p, err := k.find(ctx, repo, id)
	if errors.Is(err, ErrNotFound) {
		return Proposal{}, false, nil
	}
	if err != nil || !p.Due(k.now()) {
		return Proposal{}, false, err
	}
	row, err := k.Store.DecideProposal(ctx, repo, id, store.ProposalAgreed, "", false, k.now())
	switch {
	case errors.Is(err, store.ErrProposalDecided), errors.Is(err, store.ErrProposalNotFound):
		return Proposal{}, false, nil
	case err != nil:
		return Proposal{}, false, err
	}
	p, err = fromStore(row)
	return p, err == nil, err
}

// FiledBy is who a split is marked applied by once its task is no longer
// set aside (the planner filed it, or a person closed the task).
const FiledBy = "Mergepace, after the task was split"

// Filed marks repo's new split id applied, because its task is no longer
// set aside, so it stops counting toward MaxSplits. Nothing is written to
// the repository. ok is false when nothing changed (gone, or decided
// meanwhile by a person or another server copy).
func (k *Keeper) Filed(ctx context.Context, repo string, id int64) (Proposal, bool, error) {
	if k.Store == nil {
		return Proposal{}, false, errNoStore
	}
	p, err := k.decide(ctx, repo, id, StateApplied, FiledBy, false)
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrDecided):
		return Proposal{}, false, nil
	case err != nil:
		return Proposal{}, false, err
	}
	return p, true, nil
}

// DropSplit deletes repo's new split of task (agreed or not), as when the
// task is handed out again, and returns what was dropped. A dropped split
// isn't skipped: a later split of the task is accepted.
func (k *Keeper) DropSplit(ctx context.Context, repo, task string) ([]Proposal, error) {
	list, err := k.New(ctx, repo)
	if err != nil {
		return nil, err
	}
	var out []Proposal
	for _, p := range list {
		if p.Change.Kind != KindSplit || p.Change.Task != task {
			continue
		}
		row, err := k.Store.DecideProposal(ctx, repo, p.ID, store.ProposalDropped, "", false, k.now())
		switch {
		case errors.Is(err, store.ErrProposalNotFound), errors.Is(err, store.ErrProposalDecided):
			continue // gone or decided meanwhile
		case err != nil:
			return out, err
		}
		if d, err := fromStore(row); err == nil {
			out = append(out, d)
		}
	}
	return out, nil
}

// find is repo's new proposal id.
func (k *Keeper) find(ctx context.Context, repo string, id int64) (Proposal, error) {
	rows, err := k.Store.NewProposals(ctx, repo, newMax)
	if err != nil {
		return Proposal{}, err
	}
	for _, r := range rows {
		if r.ID == id {
			return fromStore(r)
		}
	}
	return Proposal{}, ErrNotFound
}

// Check says what is wrong with in, in plain words, or nil.
func Check(in Input) error {
	owner, name, ok := strings.Cut(strings.TrimSpace(in.Repo), "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return errors.New("Name the repository as owner/name.")
	}
	if err := text("title", in.Title, TitleMax, true); err != nil {
		return err
	}
	if err := text("why", in.Why, WhyMax, false); err != nil {
		return err
	}
	here := levels.Ref{Kind: levels.Repo, Name: strings.TrimSpace(in.Repo)}
	c := in.Change
	if c.Kind != KindDesign && c.hasDesign() {
		return errors.New("An issue, path, questions or branch_head go only with kind design. Send the design as its own proposal.")
	}
	switch c.Kind {
	case KindDesign:
		return checkDesign(c)
	case KindSetting:
		if c.Role != "" || c.Text != "" || c.IssueTitle != "" || c.IssueBody != "" || c.hasSplit() || c.hasFiles() {
			return errors.New("A setting proposal holds only a setting and its new value. Send the other changes as their own proposals.")
		}
		d, ok := levels.Lookup(c.Setting)
		if !ok {
			return fmt.Errorf("There's no setting %q. Propose one of the settings on the Merging page.", c.Setting)
		}
		if c.Value == nil || reflect.TypeOf(c.Value) != d.Type() {
			return fmt.Errorf("The new value of %s isn't a value it can take. Send a value of its kind.", lowerFirst(d.Name))
		}
		lvl := levels.Level{Ref: here, Settings: map[levels.Setting]levels.Entry{c.Setting: {Value: c.Value}}}
		if err := lvl.Validate(); err != nil {
			return err
		}
	case KindInstructions:
		if c.Setting != "" || c.Value != nil || c.IssueTitle != "" || c.IssueBody != "" || c.hasFiles() {
			return errors.New("An instructions proposal holds only a role and the new text of its instructions. Send the other changes as their own proposals.")
		}
		if !slices.Contains(Roles, c.Role) {
			return fmt.Errorf("Instructions are proposed for one role: %s.", strings.Join(Roles, ", "))
		}
		lvl := levels.Level{Ref: here, Settings: map[levels.Setting]levels.Entry{levels.Instructions: {Value: c.Text}}}
		if err := lvl.Validate(); err != nil {
			return err
		}
	case KindIssue:
		if c.Setting != "" || c.Value != nil || c.Role != "" || c.Text != "" || c.hasSplit() || c.hasFiles() {
			return errors.New("An issue proposal holds only the issue's title and body. Send the other changes as their own proposals.")
		}
		if err := text("issue title", c.IssueTitle, IssueTitleMax, true); err != nil {
			return err
		}
		if err := text("issue body", c.IssueBody, IssueBodyMax, false); err != nil {
			return err
		}
	case KindSplit:
		return checkSplit(c)
	case KindFiles:
		return checkFiles(c)
	default:
		return fmt.Errorf("A proposal changes a %s, the %s of a role, files an %s, names the files of a kind of work (%s) or (from a planner run) splits a task: %s.", KindSetting, KindInstructions, KindIssue, KindFiles, KindSplit)
	}
	return nil
}

// splitTaskRe is a task ref a split names: "#" and an issue number.
var splitTaskRe = regexp.MustCompile(`^#[1-9][0-9]{0,8}$`)

// checkSplit says what is wrong with split change c, or nil.
func checkSplit(c Change) error {
	if c.Setting != "" || c.Value != nil || c.Role != "" || c.Text != "" || c.IssueTitle != "" || c.IssueBody != "" || c.hasFiles() {
		return errors.New("A split holds only the set-aside task, the pull request to close and the new tasks. Send the other changes as their own proposals.")
	}
	if !splitTaskRe.MatchString(c.Task) {
		return errors.New("Name the set-aside task as its issue number, for example #40 (from start_info's set_aside list).")
	}
	if c.ClosePR < 1 {
		return errors.New("Name the pull request to close (its number, from start_info's set_aside list).")
	}
	if n := len(c.NewTasks); n < SplitMin || n > SplitMax {
		return fmt.Errorf("A split has %d to %d new tasks, each with a title and a body. You sent %d.", SplitMin, SplitMax, n)
	}
	for i, t := range c.NewTasks {
		who := fmt.Sprintf("new task %d's", i+1)
		if err := text(who+" title", t.Title, IssueTitleMax, true); err != nil {
			return err
		}
		if err := text(who+" body", t.Body, IssueBodyMax, true); err != nil {
			return err
		}
	}
	return nil
}

// text checks one free-text field: valid UTF-8 with no NUL (the database
// can't keep either), at most `most` characters, and not blank when needed.
// The text itself is kept as given.
func text(name, s string, most int, needed bool) error {
	switch {
	case !utf8.ValidString(s) || strings.ContainsRune(s, 0):
		return fmt.Errorf("The %s has characters Mergepace can't keep (not UTF-8, or a NUL). Remove them and send it again.", name)
	case utf8.RuneCountInString(s) > most:
		return fmt.Errorf("The %s is longer than %d characters. Shorten it and send it again.", name, most)
	case needed && strings.TrimSpace(s) == "":
		return fmt.Errorf("Add a %s.", name)
	}
	return nil
}

// LooserLines are the "Looser:" lines of changing setting s from current
// (its value in force; nil when there is none or it can't be read) to
// value, in the words of internal/levels, or none when nothing gets
// looser. A change levels.LooserThan counts as looser always has a line,
// so nothing gets looser without one (fail closed).
func LooserLines(s levels.Setting, current, value any) []string {
	if s == levels.Kinds {
		// Kinds of work add up: what gets looser is said kind by kind
		// (reviewkinds.Looser), so turning one on asks nothing.
		was, known := current.([]reviewkinds.Kind)
		now, ok := value.([]reviewkinds.Kind)
		if known && ok {
			return reviewkinds.Looser(was, now)
		}
	}
	ref := levels.Ref{Kind: levels.Repo, ID: "proposal", Name: "this repository"}
	level := func(v any) *levels.Level {
		l := &levels.Level{Ref: ref, Settings: map[levels.Setting]levels.Entry{}}
		if v != nil {
			l.Settings[s] = levels.Entry{Value: v}
		}
		return l
	}
	var lines []string
	p, err := levels.MovePreview(levels.Move{Repo: ref.Name, Before: levels.Chain{Repo: level(current)}, After: levels.Chain{Repo: level(value)}},
		levels.Level{Ref: levels.Ref{Kind: levels.Server}})
	if err == nil {
		for _, l := range p.Lines {
			if strings.HasPrefix(l, "Looser:") {
				lines = append(lines, l)
			}
		}
	}
	if len(lines) == 0 && (err != nil || levels.LooserThan(s, current, value)) {
		name := string(s)
		if d, ok := levels.Lookup(s); ok {
			name = lowerFirst(d.Name)
		}
		lines = append(lines, fmt.Sprintf("Looser: %s gets looser.", name))
	}
	return lines
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// key is a hash of c that finds the same change again: its kind and
// setting or role, its value as JSON, and its text with runs of spaces
// made one (an issue's title in lower case).
func key(c Change) string {
	var parts []string
	switch c.Kind {
	case KindSetting:
		v, _ := json.Marshal(c.Value)
		parts = []string{string(c.Kind), string(c.Setting), string(v)}
	case KindInstructions:
		parts = []string{string(c.Kind), c.Role, oneSpace(c.Text)}
	case KindSplit:
		// By task only, so a newer split of the task replaces the waiting
		// one, and a skipped one keeps the task's split out for SkipFor.
		parts = []string{string(c.Kind), c.Task}
	case KindIssue:
		parts = []string{string(c.Kind), strings.ToLower(oneSpace(c.IssueTitle)), oneSpace(c.IssueBody)}
	case KindFiles:
		pats := reviewkinds.FoundPatterns(c.Files)
		slices.Sort(pats)
		parts = append([]string{string(c.Kind), strings.ToLower(oneSpace(c.KindName))}, pats...)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func oneSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// fromStore is a kept row as a Proposal: its change read back with the
// setting's own Go type.
func fromStore(r store.Proposal) (Proposal, error) {
	c, err := decodeChange(r.Change)
	if err != nil {
		return Proposal{}, err
	}
	return Proposal{
		ID: r.ID, Repo: r.Repo, Title: r.Title, Why: r.Why, Change: c,
		Looser: r.Looser, LooserLines: r.LooserLines, State: State(r.State),
		Created: r.Created, DecidedBy: r.DecidedBy, DecidedAt: r.DecidedAt, AgreedAt: r.AgreedAt,
	}, nil
}

// decodeChange reads a change kept as JSON. A setting's value is decoded
// into the setting's Go type; a setting no longer known, or a value that
// no longer decodes, is an error, never a value read some other way.
func decodeChange(b []byte) (Change, error) {
	var raw struct {
		Change
		Value json.RawMessage `json:"value,omitempty"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return Change{}, fmt.Errorf("proposals: a kept change can't be read: %w", err)
	}
	c := raw.Change
	c.Value = nil
	if c.Kind == KindSetting {
		d, ok := levels.Lookup(c.Setting)
		if !ok {
			return Change{}, fmt.Errorf("proposals: a kept change names the setting %q, which Mergepace no longer knows", c.Setting)
		}
		v := reflect.New(d.Type())
		if err := json.Unmarshal(raw.Value, v.Interface()); err != nil {
			return Change{}, fmt.Errorf("proposals: the kept value of %s can't be read: %w", c.Setting, err)
		}
		c.Value = v.Elem().Interface()
	}
	return c, nil
}

// Re-run once before starting a fixer (#30, part B of the flaky main
// re-run): a repository whose main went red and then green with no code
// change FlakyMainMin times in FlakyMainWindow is offered
// ci.rerun_failed_on_main as a proposal. Mergepace makes it from saved
// events only (no read of another service); Skip keeps it away for
// SkipFor, as for any proposal.
const (
	FlakyMainMin    = 2
	FlakyMainWindow = 7 * 24 * time.Hour
)

// FlakyMainReds is how many of main's red episodes eps ended in the
// FlakyMainWindow before now with no merge and no revert in them (they
// passed again on their own).
func FlakyMainReds(eps []stats.RedEpisode, now time.Time) int {
	n := 0
	for _, ep := range eps {
		if !ep.Open && ep.Cause == stats.CauseFlaky && now.Sub(ep.End) <= FlakyMainWindow {
			n++
		}
	}
	return n
}

// FlakyMainInput is the proposal to turn on ci.rerun_failed_on_main in
// repo after n flaky reds, or false when n is below FlakyMainMin.
func FlakyMainInput(repo string, n int) (Input, bool) {
	if n < FlakyMainMin {
		return Input{}, false
	}
	return Input{
		Repo:   repo,
		Title:  fmt.Sprintf("Main failed %d times on tests that passed again. Re-run once before starting a fixer?", n),
		Why:    fmt.Sprintf("In the last 7 days main failed %d times and went green again with no code change. With this on, Mergepace runs main's failed jobs again once before it starts a fixer.", n),
		Change: Change{Kind: KindSetting, Setting: levels.RerunFailedOnMain, Value: true},
	}, true
}
