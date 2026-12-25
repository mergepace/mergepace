package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/stats"
)

// Instruction trials (docs/design/learning/README.md, "Instructions";
// #557): half the builder starts get a block of text added after the
// admins' text and half don't, picked from the start ID (learn.StartSide)
// and saved with the start. A trial only adds a block: it never changes or
// removes text an admin wrote. Builders only: the reviewer's, the security
// reviewer's and recovery's texts decide what gets approved or done, so
// they are refused at every step (MayTryText), whatever a saved trial says.

// RoleBuilder is the one role whose text a trial may add to (builders
// first; planners follow once Mergepace saves which planner run wrote each
// task).
const RoleBuilder = "builder"

// TextFor is how long an instruction trial may take to reach enough tasks
// on each side: after it, the trial ends and says so.
const TextFor = 60 * day

// TextEvery is how often an instruction trial is looked at: its tasks are
// Mergepace's own saved runs and tasks, never the code host. The stops a
// person makes (Pause everything, a changed text, try turned off) also
// hold at once where the text is laid (AddedText's facts), so this is only
// how soon the trial's row says so.
const TextEvery = 6 * time.Hour

// The goals of an instruction trial: fewer tasks given back without a pull
// request, or fewer pull requests with changes asked.
const (
	GoalGivenBack    = "given_back"
	GoalChangesAsked = "changes_asked"
)

// Where an instruction trial's text comes from. The helper reads only
// Mergepace's own facts, the role texts and the admins' rules, so
// Mergepace starts its trial itself; an agent's proposal (propose_change)
// is outside text, so only an admin's Try it starts one.
const (
	SourceHelper   = "helper"
	SourceProposal = "proposal"
)

// Why codes of an instruction trial ended without a verdict.
const (
	// EndNotEnoughTasks: TextFor passed without enough tasks on a side.
	EndNotEnoughTasks = "not_enough_tasks"
	// EndRoleRefused: the trial names a role whose text is never tried.
	EndRoleRefused = "role_refused"
	// EndTextChanged: an admin changed the rules for agents since the
	// trial started.
	EndTextChanged = "text_changed"
)

// MaxAddedText is the longest block a trial adds, in bytes.
const MaxAddedText = 4000

// Why no instruction trial was started (NewTextTrial, and the caller that
// saves it).
var (
	ErrRoleRefused = errors.New("only the text for builders can be tried")
	ErrNotAdded    = errors.New("the change doesn't only add text, so it waits for a person to apply it")
	ErrNotTry      = errors.New("Apply suggestions isn't set to try changes and keep what helps")
	ErrTrialOpen   = errors.New("another trial is running in this repository")
	ErrTriedLately = errors.New("the same text was tried in the last 90 days")

	errNoTextSource = errors.New("learning trials: the runner has no saved runs and tasks to count an instruction trial on")
)

// MayTryText reports whether role's text may be tried: builders only.
func MayTryText(role string) bool { return role == RoleBuilder }

// IsText reports whether t is an instruction trial.
func IsText(t learn.Trial) bool { return t.Setting == "" && t.Role != "" }

// Added is the block now adds to was, and whether now only adds text: it
// keeps was whole, at its start, and adds something after it. A change
// that edits or removes any of was isn't one.
func Added(was, now string) (string, bool) {
	was, now = strings.TrimSpace(was), strings.TrimSpace(now)
	if !strings.HasPrefix(now, was) {
		return "", false
	}
	add := strings.TrimSpace(now[len(was):])
	if add == "" || len(add) > MaxAddedText {
		return "", false
	}
	if was != "" && !strings.HasPrefix(now[len(was):], "\n") {
		// "Run tests" to "Run tests twice" changes a sentence an admin
		// wrote: only a new paragraph or line counts as added.
		return "", false
	}
	return add, true
}

// TextKey names the trial of adding text to role's instructions, so the
// same text isn't tried again for NotAgainFor.
func TextKey(role, added string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(added)))
	return "text:" + role + ":" + hex.EncodeToString(sum[:8])
}

// TextFacts are what an instruction trial reads about a repository, all
// saved.
type TextFacts struct {
	Apply       string // suggestions.apply in force
	Offered     bool   // the server offers try to the organization
	LockedAbove bool   // a level above locks the rules for agents
	Paused      bool
	// ByHand is when a person last changed the rules for agents (zero:
	// never); Mergepace's own changes don't count.
	ByHand time.Time
	// Was is the role's own instructions text now ("" for none).
	Was string
}

// AllowsText reports whether f lets an instruction trial start or go on.
func AllowsText(f TextFacts) bool {
	return f.Apply == config.SuggestionsTry && f.Offered && !f.LockedAbove && !f.Paused
}

// textEndCode is why t must end at once given f, "" when it may go on.
func textEndCode(t learn.Trial, f TextFacts) string {
	switch {
	case !MayTryText(t.Role):
		return EndRoleRefused
	case f.Apply != config.SuggestionsTry:
		return EndNotTry
	case !f.Offered:
		return EndNotOffered
	case f.LockedAbove:
		return EndLockedAbove
	case f.Paused:
		return EndPaused
	case f.ByHand.After(t.Started):
		return EndTextChanged
	}
	return ""
}

// AddedText is the block a start of role gets added after the admins'
// text, on side, from t at now: t's text when t is a trying instruction
// trial of role, role may be tried, side is new, now is inside its 60 days
// and f still allows it; "" otherwise (the saved text alone is in force).
func AddedText(t learn.Trial, role string, side learn.Side, f TextFacts, now time.Time) string {
	if !IsText(t) || t.State != stateTrying || t.Role != role || !MayTryText(role) || !MayTryText(t.Role) {
		return ""
	}
	if side != learn.SideNew || now.Before(t.Started) || !now.Before(t.Ends) || textEndCode(t, f) != "" {
		return ""
	}
	return textOf(t.New)
}

// TrialSide is the side of a start of role in t: StartSide by its ID, or
// opener (the side saved for the start that opened the pull request a fix
// start works on) when set. ok is false when t isn't an instruction trial
// of role that may be tried.
func TrialSide(t learn.Trial, role, startID string, opener learn.Side) (learn.Side, bool) {
	if !IsText(t) || t.State != stateTrying || t.Role != role || !MayTryText(role) {
		return "", false
	}
	if opener == learn.SideNew || opener == learn.SideOld {
		return opener, true
	}
	return learn.StartSide(t.Seed, startID), true
}

// textOf is a saved text value.
func textOf(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// TrialTask is one task a start of an instruction trial took, as saved.
type TrialTask struct {
	Task  string
	Start string     // the start ID
	Side  learn.Side // the side saved with the start
	// Taken is when this start took it, FirstTaken when anyone first did
	// (an earlier round by a run outside the trial: not counted).
	Taken, FirstTaken time.Time
	// Ended is when its round ended (zero while open).
	Ended time.Time
	// GivenBack: given back without a pull request. ChangesAsked: its pull
	// request had changes asked. Undone: its merge was undone within 7
	// days.
	GivenBack, ChangesAsked, Undone bool
	// BrokeMain: its merge broke main's tests.
	BrokeMain bool
	// Tokens is the usage its start reported, when TokensKnown.
	Tokens      float64
	TokensKnown bool
}

// TextSource reads what an instruction trial is decided on and saves a
// kept block. Nothing it reads is the code host.
type TextSource interface {
	TextFacts(ctx context.Context, repo, role string, now time.Time) (TextFacts, error)
	// TrialTasks are the tasks the starts saved with t took, only starts
	// Mergepace made.
	TrialTasks(ctx context.Context, repo string, t learn.Trial, now time.Time) ([]TrialTask, error)
	// SaveKeptText adds added to role's own instructions block at the
	// repository's level, by Mergepace, as an ordinary change with its
	// history and Undo; because says why, in words.
	SaveKeptText(ctx context.Context, repo, role, added, because string) error
}

// countText is t's shares and guards from tasks at now. Each task counts
// once, for the start that took it first, and only when that start was
// the first to take it at all, on a side, and its round ended WatchFor
// ago (so an undone merge is known).
func countText(t learn.Trial, tasks []TrialTask, now time.Time) (learn.Shares, learn.Guards) {
	first := map[string]TrialTask{}
	for _, x := range tasks {
		if x.Side != learn.SideNew && x.Side != learn.SideOld {
			continue
		}
		if was, ok := first[x.Task]; !ok || x.Taken.Before(was.Taken) || (x.Taken.Equal(was.Taken) && x.Start < was.Start) {
			first[x.Task] = x
		}
	}
	var sh learn.Shares
	var asked, undone, tokens [2]float64
	var broke [2]int
	var known, n [2]int
	for _, x := range first {
		if x.Taken.Before(t.Started) || x.FirstTaken.Before(x.Taken) || x.Ended.IsZero() || now.Before(x.Ended.Add(WatchFor)) {
			continue
		}
		i := 1
		if x.Side == learn.SideNew {
			i = 0
		}
		hit := x.GivenBack
		if t.Goal == GoalChangesAsked {
			hit = x.ChangesAsked
		}
		n[i]++
		if hit {
			if i == 0 {
				sh.NewHits++
			} else {
				sh.OldHits++
			}
		}
		if x.ChangesAsked {
			asked[i]++
		}
		if x.Undone {
			undone[i]++
		}
		if x.BrokeMain {
			broke[i]++
		}
		if x.TokensKnown {
			known[i]++
			tokens[i] += x.Tokens
		}
	}
	sh.NewTasks, sh.OldTasks = n[0], n[1]
	g := learn.Guards{NewUndone: int(undone[0]), OldUndone: int(undone[1]), NewBreaks: broke[0], OldBreaks: broke[1],
		NewAsked: per(asked[0], n[0]), OldAsked: per(asked[1], n[1])}
	if all := n[0] + n[1]; all > 0 && (known[0]+known[1])*100 >= stats.TokensKnownPct*all && known[0] > 0 && known[1] > 0 {
		g.TokensKnown = true
		g.NewTokens, g.OldTokens = tokens[0]/float64(known[0]), tokens[1]/float64(known[1])
	}
	return sh, g
}

// text looks at an instruction trial: it ends at once on textEndCode, is
// decided by the fixed arithmetic (learn.DecideShares) once both sides
// have enough tasks, and ends with EndNotEnoughTasks when its 60 days and
// the watch after them pass first. A kept block is saved first, then the
// trial finished, so a save that fails is tried again on the next run.
func (r *Runner) text(ctx context.Context, repo string, t learn.Trial, now time.Time) (time.Time, error) {
	if t.State != stateTrying {
		return now.Add(IdleEvery), nil
	}
	if !MayTryText(t.Role) {
		return r.finish(ctx, t, stateStopped, learn.Why{Code: EndRoleRefused}, now)
	}
	src, ok := r.Source.(TextSource)
	if !ok {
		return time.Time{}, errNoTextSource
	}
	f, err := src.TextFacts(ctx, repo, t.Role, now)
	if err != nil {
		return time.Time{}, err
	}
	if code := textEndCode(t, f); code != "" {
		return r.finish(ctx, t, stateStopped, learn.Why{Code: code}, now)
	}
	tasks, err := src.TrialTasks(ctx, repo, t, now)
	if err != nil {
		return time.Time{}, err
	}
	sh, g := countText(t, tasks, now)
	v, why := learn.DecideShares(sh, g)
	switch v {
	case learn.Waiting:
		if now.Before(t.Ends.Add(WatchFor)) {
			return now.Add(TextEvery), nil
		}
		why.Code = EndNotEnoughTasks
		return r.finish(ctx, t, stateDropped, why, now)
	case learn.Stopped:
		return r.finish(ctx, t, stateStopped, why, now)
	case learn.Dropped:
		return r.finish(ctx, t, stateDropped, why, now)
	}
	if err := src.SaveKeptText(ctx, repo, t.Role, textOf(t.New), TextKeptBecause(why)); err != nil {
		return time.Time{}, err
	}
	return r.finish(ctx, t, stateKept, why, now)
}

// TextIdea is a block of text to try for a role: what it adds, where it
// came from (SourceHelper or SourceProposal, with its ID) and its goal.
type TextIdea struct {
	Role, Added, Source, Goal string
}

// AddedIdea is the trial idea for a suggested new text of role, from
// source (SourceHelper or SourceProposal) with its ID, when role may be
// tried and text only adds to was (the role's own text now); ok false for
// anything else. Helper suggestions and agents' proposals both go through
// it, so they are tried by the same rule.
func AddedIdea(role, was, text, source string, id int64) (TextIdea, bool) {
	if !MayTryText(role) {
		return TextIdea{}, false
	}
	added, ok := Added(was, text)
	if !ok {
		return TextIdea{}, false
	}
	return TextIdea{Role: role, Added: added, Source: source + ":" + strconv.FormatInt(id, 10), Goal: GoalGivenBack}, true
}

// NewTextTrial is the trial of idea in repo at now, to be saved, when f
// allows it: builders only, text that only adds (the caller checks it with
// Added against the text now), and try in force and offered with nothing
// paused or locked above. The caller saves it only while the repository
// has no open trial and the same text (its ChangeKey) wasn't dropped,
// stopped or undone in the last NotAgainFor (ErrTrialOpen,
// ErrTriedLately). It never decides where idea came from: the caller
// starts a proposal's trial only on an admin's press.
func NewTextTrial(repo string, idea TextIdea, f TextFacts, seed uint64, now time.Time) (learn.Trial, error) {
	if !MayTryText(idea.Role) {
		return learn.Trial{}, ErrRoleRefused
	}
	added := strings.TrimSpace(idea.Added)
	if added == "" || len(added) > MaxAddedText {
		return learn.Trial{}, ErrNotAdded
	}
	if !AllowsText(f) {
		return learn.Trial{}, ErrNotTry
	}
	goal := idea.Goal
	if goal != GoalChangesAsked {
		goal = GoalGivenBack
	}
	was, _ := json.Marshal(strings.TrimSpace(f.Was))
	nv, _ := json.Marshal(added)
	now = now.UTC()
	return learn.Trial{Repo: repo, ChangeKey: TextKey(idea.Role, added), Role: idea.Role, Source: idea.Source, Goal: goal,
		Old: was, New: nv, Seed: seed, State: stateTrying, Started: now, Ends: now.Add(TextFor)}, nil
}

// TextKeptBecause is why a kept block was saved, in words, for the rules'
// history.
func TextKeptBecause(why learn.Why) string {
	return fmt.Sprintf("kept after a trial: tasks with the added text %s, without it %s, of %d and %d tasks.",
		pctOf(why.NewValue), pctOf(why.OldValue), why.NewTasks, why.OldTasks)
}

func pctOf(share float64) string { return fmt.Sprintf("%d%%", int(share*100+0.5)) }
