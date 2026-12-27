package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/store"
)

// "When work gets stuck" on Rules (docs/design/recovery/README.md, "Modes";
// #141): one question (Tell me, Fix what's safe then tell me, Off) with the
// helper and three numbers folded under it as Change on their own rows.
// They are level settings (levels.RecoveryMode and the rest), so they are
// saved, locked, undone and asked "Looser:" first by the same code as every
// other row on the organization's and a project's Rules tab. Nothing here
// reads another service: the helper's choices come from saved connections.

// recoveryLooserText is the question the design shows before Fix is
// chosen, word for word.
const recoveryLooserText = "Looser: Mergepace may hand out tasks again, pause a connection, update a branch, run checks again, end a dead claim and start one extra fixer without asking you."

// recoveryModeChoices are the mode's choices in the design's order.
var recoveryModeChoices = []choice{
	{string(recovery.ModeTell), "Tell me"},
	{string(recovery.ModeFix), "Fix what's safe, then tell me"},
	{string(recovery.ModeOff), "Off"},
}

// recoveryModeTitle is a mode's title; an unknown value reads as Tell me,
// as config.Config.RecoveryMode reads it.
func recoveryModeTitle(v any) string {
	m, _ := v.(string)
	for _, ch := range recoveryModeChoices {
		if ch.Value == m {
			return ch.Title
		}
	}
	return recoveryModeChoices[0].Title
}

// modelKeyEndOption is the connection option that keeps the last four
// characters of a key, for "Key ending …abcd". Never more than four.
const modelKeyEndOption = "key_end"

// modelKeyEnding is how a saved model key is shown: only its last four
// characters.
func modelKeyEnding(conn store.Connection) string {
	if e := conn.Options[modelKeyEndOption]; e != "" {
		return "Key ending …" + e
	}
	return "Key saved"
}

// orgModelKeys are the organization's model connections, saved, for the
// helper's choices. A project's call reads its organization's. Without a
// database, or when they can't be read, none (the question then offers
// rules only: fail closed).
func (s *Server) orgModelKeys(ctx context.Context, c *levelCall) []store.Connection {
	return s.modelKeysAt(ctx, c.orgHost, c.orgOwnerID)
}

// recoveryHelperChoices are "Who works it out" choices for the call's
// level: Rules only always, the hosted model only where the server has one
// and the plan has checks, and each model key the organization saved where
// the server can ask one (Recovery.Models). cur
// is the value in force.
func (s *Server) recoveryHelperChoices(ctx context.Context, c *levelCall, cur string) []levelChoice {
	owner := c.target.Owner
	var out []levelChoice
	add := func(value, title, text string) {
		out = append(out, levelChoice{Value: value, Title: title, Text: text, On: value == cur})
	}
	add(string(recovery.HelperRules), "Rules only", "No model: the message is Mergepace's own words for what is stuck.")
	if s.Recovery.Hosted != nil {
		if n, _ := s.hostedChecksAMonth(ctx, owner+"/-", askwho.ChecksAMonth(s.Recovery.Hosted)); n > 0 {
			add(string(recovery.HelperHosted), "The hosted model", fmt.Sprintf("Up to %d checks a month on your plan.", n))
		}
	}
	if s.Recovery.Models == nil {
		return out // this server can't ask a model key: none is offered
	}
	for _, conn := range s.orgModelKeys(ctx, c) {
		add(levels.HelperValue(string(recovery.HelperModel), conn.ID), "Your own model key: "+conn.Options["model"], modelKeyEnding(conn)+".")
	}
	return out
}

// modelKeyPage is where an organization adds a model key.
func modelKeyPage(owner string) string { return "/w/" + owner + "/model-key" }

// recoveryNumberUnit is a number's words.
func recoveryNumberUnit(s levels.Setting) func(int) string {
	switch s {
	case levels.RecoveryAfter:
		return func(n int) string {
			if n%60 == 0 {
				return plural(n/60, "hour", "hours")
			}
			return strconv.Itoa(n) + " minutes"
		}
	case levels.RecoveryActions:
		return func(n int) string { return strconv.Itoa(n) + " a day" }
	}
	return func(n int) string { return strconv.Itoa(n) + " a month" }
}

// recoveryNumber is a recovery number's range and default, for
// howMuchNumberOf.
func recoveryNumber(s levels.Setting) (howMuchNumber, bool) {
	switch s {
	case levels.RecoveryAfter:
		return howMuchNumber{min: config.MinRecoveryAfter, max: config.MaxRecoveryAfter, def: config.DefaultRecoveryAfter, unit: recoveryNumberUnit(s)}, true
	case levels.RecoveryActions:
		return howMuchNumber{min: recovery.MinActionsADay, max: recovery.MaxActionsADay, def: recovery.DefaultActionsADay, unit: recoveryNumberUnit(s)}, true
	case levels.RecoveryChecks:
		return howMuchNumber{min: 1, max: config.MaxRecoveryChecksAMonth, def: config.DefaultRecoveryChecksAMonth, unit: recoveryNumberUnit(s)}, true
	}
	return howMuchNumber{}, false
}

// recoveryRowTitle is a row's title and hint.
func recoveryRowTitle(s levels.Setting) (title, hint string, ok bool) {
	switch s {
	case levels.RecoveryMode:
		return "When work gets stuck", "What Mergepace does when work stops moving and rules alone didn't help.", true
	case levels.RecoveryHelper:
		return "Who works it out", "Advanced. Only Mergepace's own facts go to a model, never titles, comments or code.", true
	case levels.RecoveryAfter:
		return "Recover after", "Advanced. How long something stays stuck before Mergepace looks into it.", true
	case levels.RecoveryActions:
		return "Most actions a day", "Advanced. For each repository.", true
	case levels.RecoveryChecks:
		return "Most checks a month", "Advanced. For each model key. When it is reached, rules only are used.", true
	}
	return "", "", false
}

// "Apply suggestions" on Rules (docs/design/learning/README.md, "What a
// person sees"; #554): one question, with three choices, in the same
// level rows as every other. Choosing "Try changes and keep what helps"
// also fills in how far each number may move (suggestions.ranges), saved
// with it in one save and asked "Looser:" first.

// learnChoices are the question's choices, strictest first. The last is
// offered only where the server offers it (config.Config.TryOffered).
var learnChoices = []choice{
	{config.SuggestionsAsk, "Ask me"},
	{config.SuggestionsAuto, "Safe ones by itself"},
	{config.SuggestionsTry, "Try changes and keep what helps"},
}

// learnNeverText is what a trial never touches, in one sentence.
const learnNeverText = "Mergepace never tries merge rules, approvals, required checks, permissions, budgets or the reviewers' text."

// learnRowTitle is the question's title and hint.
func learnRowTitle(s levels.Setting) (title, hint string, ok bool) {
	if s != levels.SuggestionsApply {
		return "", "", false
	}
	return "Apply suggestions", "What Mergepace does with the changes it suggests. " + learnNeverText, true
}

// learnChoiceTitle is a choice's title, "Ask me" for one it doesn't know.
func learnChoiceTitle(v any) string {
	cur, _ := v.(string)
	for _, ch := range learnChoices {
		if ch.Value == config.CleanSuggestions(cur) {
			return ch.Title
		}
	}
	return learnChoices[0].Title
}

// learnDefaultRanges are the ranges "try" starts with: the ranges in force
// where they can be used, and for each other number half to double the
// value in force (1 to 4 for open pull requests per folder), inside the
// setting's limit. A number whose value can't be read stays out: it
// isn't tried.
func learnDefaultRanges(eff levels.Effective) config.TrialRanges {
	have, _ := eff.Get(levels.SuggestionsRanges).Value.(config.TrialRanges)
	out := have.Usable()
	around := func(v, limit int) config.TrialRange {
		return config.TrialRange{Fewest: max(1, (v+1)/2), Most: min(limit, 2*v)}
	}
	if _, ok := out.Range(config.TrialReviewParallel); !ok {
		if v, ok := eff.Get(levels.ReviewParallel).Value.(int); ok && v >= 1 {
			if r := around(v, config.MaxTrialReviewParallel); config.TrialRangeUsable(config.TrialReviewParallel, r) {
				out.ReviewParallel = r
			}
		}
	}
	if _, ok := out.Range(config.TrialAgents); !ok {
		if v, ok := eff.Get(levels.Agents).Value.(levels.AgentRange); ok && v.Most >= 1 {
			if r := around(v.Most, config.MaxTrialAgents); config.TrialRangeUsable(config.TrialAgents, r) {
				out.Agents = r
			}
		}
	}
	if _, ok := out.Range(config.TrialMaxOpenPerFolder); !ok {
		out.MaxOpenPerFolder = config.TrialRange{Fewest: 1, Most: 4}
	}
	return out
}

// learnRangesChange is the change of suggestions.ranges that goes with
// choosing "try" at the call's level, with the ranges filled in; how far a
// number may move is changed in a panel of its own. Nil when the ranges in
// force already are what it would save, or when the level's checks don't let
// them be saved (then nothing is tried: the strictest).
func learnRangesChange(ctx context.Context, s *Server, c *levelCall) *checkedChange {
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(chainTo(c), server)
	if err != nil {
		return nil
	}
	cur := eff.Get(levels.SuggestionsRanges)
	have, _ := cur.Value.(config.TrialRanges)
	want := learnDefaultRanges(eff)
	if cur.LockedBy != nil && levelRank(cur.LockedBy.Kind) < levelRank(c.ref.Kind) {
		want = have.Usable()
	}
	if have.Usable() == want {
		return nil
	}
	d, _ := levels.Lookup(levels.SuggestionsRanges)
	ck, p := s.checkLevelChange(ctx, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: want, Version: c.own.Version(d.Setting)})
	if p != nil {
		return nil
	}
	return ck
}

// commitLevelChanges saves ck, with extra (when not nil) in the same save,
// as the person on r.
func commitLevelChanges(ctx context.Context, s *Server, r *http.Request, c *levelCall, d levels.Def, ck, extra *checkedChange) (*levelProblem, bool) {
	if extra == nil {
		return s.commitLevelChange(ctx, r, c, d, ck)
	}
	login, id := s.userID(r)
	if p, retry := s.saveLevelChangesAs(ctx, heldBy{login: login, id: id}, c, ck, extra); p != nil {
		return p, retry
	}
	s.levelChangeSavedBy(c, d, ck, pagePauseBy(login))
	return nil, false
}

// "What should happen with errors from your app?" on Rules
// (docs/design/errors/README.md, "What a person sees"; #574): one question
// with three choices, Nothing first, and where tasks go and what the
// helper may see folded under it (#577). Each is a level setting
// (levels.AppErrorsAct, levels.AppErrorsTasksIn, levels.AppErrorsHelperSees), so
// a save goes through the same checks as the settings API
// (checkLevelChange, then commitLevelChange): an admin asked fresh, locks
// from above, the version read, and "Looser:" first when it lets agents
// start work from your app's errors. Drawn from saved data only: the
// estimate is worked out from the saved counts (apperrors.WouldMake), and
// opening the page reads no error tool and no code host. The question
// loads behind the page's frame, and shows only where the server's file
// offers the choice to the organization (config.AppErrorsOffered).

// errorsQuestionPost is POST /r/{owner}/{name}/rules/errors.
const errorsQuestionPost = "rules/errors"

// errorsSeesAdminOnly is the fold's line for someone who isn't an
// organization admin, where the text choice would be.
const errorsSeesAdminOnly = "Only a workspace admin can let the helper see the text of errors too."

// errorsLooserText is the line shown before Fix is chosen.
const errorsLooserText = "Looser: agents may start work from errors your app hits, without you starting each task."

// errorsEstimate is the question's one line about the last 7 days, from
// the saved counts.
func errorsEstimate(s *Server, ctx context.Context, repo string) string {
	rd, ok := s.TaskHooks.(interface {
		AppErrorsSeen(ctx context.Context, repo string, since time.Time) ([]apperrors.Seen, error)
	})
	if !ok {
		return "Errors your tool sends are counted here once it is connected."
	}
	now := s.now()
	seen, err := rd.AppErrorsSeen(ctx, repo, now.UTC().AddDate(0, 0, -(apperrors.WouldMakeDays-1)))
	if err != nil {
		return "The estimate can't be read right now. Reload in a minute."
	}
	return apperrors.WouldMakeText(apperrors.WouldMake(seen, now), len(seen))
}

// errorsSeesLooser is the "Looser:" line before the helper may see the
// text of errors, naming the helper that gets it: repository's in force
// (recovery.helper), or "the helper" when it can't be named.
func errorsSeesLooser(s *Server, ctx context.Context, repo string, eff levels.Effective) string {
	name := "the helper"
	if v, ok := eff.Get(levels.RecoveryHelper).Value.(string); ok {
		if h, conn := levels.SplitHelper(v); h != "" && h != string(recovery.HelperRules) {
			name = s.recoveryHelperName(ctx, repo, h, conn)
		}
	}
	lines := config.AppErrorsLooser(config.Config{}, config.Config{AppErrors: config.AppErrors{HelperSees: config.AppErrorsText}}, name)
	return lines[0]
}

// undoCompanion is the change that takes back the ranges saved in the same
// save as an "Apply suggestions" choice (version is that save's), so Undo
// after "Try changes" doesn't leave them behind (#960). Nil for any other
// setting, when the ranges weren't part of that save (their own version
// differs), when they can't be put back, or when putting them back would
// make anything looser: then they stay, and the question's own lines stay
// the ones the person confirms (fail closed).
func undoCompanion(ctx context.Context, s *Server, c *levelCall, setting levels.Setting, version int64) *checkedChange {
	if setting != levels.SuggestionsApply || version == 0 || c.own.Version(levels.SuggestionsRanges) != version {
		return nil
	}
	d, ok := levels.Lookup(levels.SuggestionsRanges)
	if !ok {
		return nil
	}
	change, p := s.planRestore(ctx, c, d, version)
	if p != nil {
		return nil
	}
	ck, p := s.checkLevelChange(ctx, c, d, change)
	if p != nil || len(ck.allLooser()) > 0 {
		return nil
	}
	cur, errCur := s.valueWith(c, d, c.own.Level.Settings[d.Setting].Value)
	to, errTo := s.valueWith(c, d, change.Value)
	if len(undoFailClosed(d, nil, cur, to, errCur != nil || errTo != nil)) > 0 {
		return nil
	}
	return ck
}
