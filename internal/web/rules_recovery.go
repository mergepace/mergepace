package web

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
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

// recoveryRuleSettings are the rows of the group, in order: the question,
// then the advanced ones.
var recoveryRuleSettings = []levels.Setting{
	levels.RecoveryMode, levels.RecoveryHelper, levels.RecoveryAfter, levels.RecoveryActions, levels.RecoveryChecks,
}

// recoveryNumberSetting reports whether s is one of the three numbers.
func recoveryNumberSetting(s levels.Setting) bool {
	switch s {
	case levels.RecoveryAfter, levels.RecoveryActions, levels.RecoveryChecks:
		return true
	}
	return false
}

// recoveryLooserText is the question the design shows before Fix is
// chosen, word for word.
const recoveryLooserText = "Looser: Mergepace may hand out tasks again, pause a connection, update a branch, run checks again, end a dead claim and start one extra fixer without asking you."

// recoveryModeChoices are the mode's choices in the design's order.
var recoveryModeChoices = []choice{
	{string(recovery.ModeTell), "Tell me"},
	{string(recovery.ModeFix), "Fix what's safe, then tell me"},
	{string(recovery.ModeOff), "Off"},
}

// recoveryModeTexts say what each mode does under its title.
var recoveryModeTexts = map[string]string{
	string(recovery.ModeTell): "Mergepace says what is stuck, why, and the one button. It does nothing for you.",
	string(recovery.ModeFix):  "Mergepace does one safe thing, then tells you what it did and whether it helped.",
	string(recovery.ModeOff):  "Rules only, as before: no extra checks.",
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

// recoveryRowChoices fills the question's own choices; the helper's need
// the connections (recoveryHelperChoices, filled where a context exists).
func recoveryRowChoices(row *levelRow, d levels.Def, value any) {
	if d.Setting != levels.RecoveryMode {
		return
	}
	cur, _ := value.(string)
	if cur == "" || !config.KnownRecoveryMode(cur) {
		cur = string(recovery.ModeTell)
	}
	for _, ch := range recoveryModeChoices {
		row.Choices = append(row.Choices, levelChoice{Value: ch.Value, Title: ch.Title, Text: recoveryModeTexts[ch.Value], On: ch.Value == cur})
	}
}

// recoveryValueFrom reads the value a post sets for a recovery setting,
// or says what is wrong with it. A helper not on the page's choices (a
// model key of another organization, a connection that was removed) is
// refused: only a connection the organization saved counts.
func (s *Server) recoveryValueFrom(ctx context.Context, c *levelCall, d levels.Def, raw string) (any, string) {
	raw = strings.TrimSpace(raw)
	switch d.Setting {
	case levels.RecoveryMode:
		if !config.KnownRecoveryMode(raw) {
			return nil, levelPickText
		}
		return raw, ""
	case levels.RecoveryHelper:
		for _, ch := range s.recoveryHelperChoices(ctx, c, "") {
			if ch.Value == raw {
				return raw, ""
			}
		}
		return nil, "Nothing was saved: that choice isn't available here any more. Pick one of the choices."
	}
	return nil, levelPickText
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

// learnChoiceTexts say what each choice does under its title.
var learnChoiceTexts = map[string]string{
	config.SuggestionsAsk:  "Every suggestion waits for you to apply it.",
	config.SuggestionsAuto: "Mergepace makes the changes that are never looser, and tells you, with Undo.",
	config.SuggestionsTry:  "As above, and Mergepace tries a few numbers for 14 days and keeps one only if it clearly helps.",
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

// learnCurrent is the choice in force for an organization: a saved try
// where the server doesn't offer it counts as auto, and a value that can't
// be read as ask (the strictest).
func learnCurrent(v any, offered bool) string {
	cur := config.CleanSuggestions(fmt.Sprint(v))
	if cur == config.SuggestionsTry && !offered {
		return config.SuggestionsAuto
	}
	return cur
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

// learnRowFill sets the question's choices and value on row; offered is
// whether the server offers "try" to the organization.
func learnRowFill(row *levelRow, v any, offered bool) {
	cur := learnCurrent(v, offered)
	row.Value = learnChoiceTitle(cur)
	for _, ch := range learnChoices {
		if ch.Value == config.SuggestionsTry && !offered {
			continue
		}
		row.Choices = append(row.Choices, levelChoice{Value: ch.Value, Title: ch.Title, Text: learnChoiceTexts[ch.Value], On: ch.Value == cur})
	}
}

// learnValueFrom reads the value a post sets: one of the choices, and
// "try" only where the server offers it (offered).
func learnValueFrom(owner, raw string, offered bool) (any, string) {
	raw = strings.TrimSpace(raw)
	if !slices.ContainsFunc(learnChoices, func(ch choice) bool { return ch.Value == raw }) {
		return nil, levelPickText
	}
	if raw == config.SuggestionsTry && !offered {
		return nil, "Nothing was saved: this server doesn't offer trying changes to " + owner + ". Pick Ask me or Safe ones by itself."
	}
	return raw, ""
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

// learnRangeNames are the words each number goes by on the question.
var learnRangeNames = map[string]string{
	config.TrialReviewParallel:   "Reviewers at once",
	config.TrialAgents:           "Most agents at once",
	config.TrialMaxOpenPerFolder: "Open pull requests per folder",
}

// learnRangeField is the name of a range's box on the question.
func learnRangeField(number, end string) string { return "range_" + number + "_" + end }

// learnRangeBounds are the lowest and highest a number's range may be set
// to: the setting's own limits, or the range a level above locks.
func learnRangeBounds(number string, locked config.TrialRange) (lo, hi int) {
	lo, hi = 1, 0
	switch number {
	case config.TrialReviewParallel:
		hi = config.MaxTrialReviewParallel
	case config.TrialAgents:
		hi = config.MaxTrialAgents
	case config.TrialMaxOpenPerFolder:
		lo, hi = config.MinMaxOpenPerFolder, config.MaxMaxOpenPerFolder
	}
	if locked.Set() {
		lo, hi = max(lo, locked.Fewest), min(hi, locked.Most)
	}
	return lo, hi
}

// learnPostedRanges is base with the ranges the question's boxes sent:
// a number whose boxes weren't sent keeps its range; a box that can't be
// read, or a range upside down or past its limit, gives the problem to
// say, and nothing is saved.
func learnPostedRanges(r *http.Request, base config.TrialRanges) (out config.TrialRanges, sent bool, problem string) {
	out = base
	for _, n := range config.TrialNumbers {
		fewest, most := strings.TrimSpace(r.PostFormValue(learnRangeField(n, "fewest"))), strings.TrimSpace(r.PostFormValue(learnRangeField(n, "most")))
		if fewest == "" && most == "" {
			continue
		}
		sent = true
		lo, err1 := strconv.Atoi(fewest)
		hi, err2 := strconv.Atoi(most)
		got := config.TrialRange{Fewest: lo, Most: hi}
		if err1 != nil || err2 != nil || !config.TrialRangeUsable(n, got) {
			return base, true, "Nothing was saved: " + learnRangeNames[n] + " needs two whole numbers, the fewest no more than the most, inside its limits. Fix them and press Use it."
		}
		switch n {
		case config.TrialReviewParallel:
			out.ReviewParallel = got
		case config.TrialAgents:
			out.Agents = got
		case config.TrialMaxOpenPerFolder:
			out.MaxOpenPerFolder = got
		}
	}
	return out, sent, ""
}

// learnRangeSteppers are the question's boxes, one pair for each number
// that may be tried, filled in with want. A number whose range a level
// above locks gets no boxes (they would refuse every change): it shows as
// text instead (learnLockedRanges).
func learnRangeSteppers(want, locked config.TrialRanges) []stepper {
	var out []stepper
	for _, n := range config.TrialNumbers {
		w, ok := want.Range(n)
		if !ok {
			continue
		}
		if l, _ := locked.Range(n); l.Set() {
			continue
		}
		lo, hi := learnRangeBounds(n, config.TrialRange{})
		out = append(out,
			intStepper(learnRangeField(n, "fewest"), learnRangeNames[n]+": fewest", w.Fewest, lo, hi),
			intStepper(learnRangeField(n, "most"), learnRangeNames[n]+": most", w.Most, lo, hi))
	}
	return out
}

// learnLockedRanges are the lines of the numbers whose range a level above
// locks: the range in force, as words, with nothing to change.
func learnLockedRanges(locked config.TrialRanges) []string {
	var out []string
	for _, n := range config.TrialNumbers {
		if l, _ := locked.Range(n); l.Set() {
			out = append(out, fmt.Sprintf("%s: %d to %d, set by a level above.", learnRangeNames[n], l.Fewest, l.Most))
		}
	}
	return out
}

// learnRangesChange is the change of suggestions.ranges that goes with
// choosing "try" at the call's level: the ranges filled in, or the ones
// the question's boxes sent. Nil when the ranges in force already are what
// it would save, or when the level's checks can't be run (then nothing is
// tried: the strictest). A refusal (a range upside down, past its limit or
// outside a lock above) comes as the problem, and nothing is saved. want
// is what the boxes show. With useBoxes false the boxes are ignored: that
// is the question as first shown, whose lines make the confirm key, so
// changing a box and pressing Use it saves in one press.
func learnRangesChange(ctx context.Context, s learnSaver, r *http.Request, c *levelCall, useBoxes bool) (ck *checkedChange, want config.TrialRanges, locked config.TrialRanges, p *levelProblem) {
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(chainTo(c), server)
	if err != nil {
		return nil, config.TrialRanges{}, config.TrialRanges{}, nil
	}
	cur := eff.Get(levels.SuggestionsRanges)
	have, _ := cur.Value.(config.TrialRanges)
	want = learnDefaultRanges(eff)
	if cur.LockedBy != nil && levelRank(cur.LockedBy.Kind) < levelRank(c.ref.Kind) {
		locked = have.Usable()
		want = locked
	}
	sent, bad := false, ""
	if useBoxes {
		want, sent, bad = learnPostedRanges(r, want)
	}
	if bad != "" {
		return nil, want, locked, &levelProblem{code: http.StatusUnprocessableEntity, detail: strings.TrimPrefix(bad, "Nothing was saved: ")}
	}
	if have.Usable() == want {
		return nil, want, locked, nil
	}
	d, _ := levels.Lookup(levels.SuggestionsRanges)
	ck, p = s.checkLevelChange(ctx, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: want, Version: c.own.Version(d.Setting)})
	if p != nil {
		if !sent {
			return nil, want, locked, nil // the filled-in ranges only: not tried
		}
		return nil, want, locked, p
	}
	return ck, want, locked, nil
}

// learnTryLines are the "Looser:" lines of choosing "try" with ranges saved
// too: one for each number that may then be tried, from the settings as the
// two changes leave them. ok is false when they can't be worked out.
func learnTryLines(s learnSaver, c *levelCall, apply store.Change, ranges *checkedChange) ([]string, bool) {
	after := chainTo(c)
	own := levels.Level{Ref: c.ref, Settings: map[levels.Setting]levels.Entry{}}
	var cur **levels.Level
	switch c.ref.Kind {
	case levels.Org:
		cur = &after.Org
	case levels.Project:
		cur = &after.Project
	default:
		return nil, false
	}
	if *cur != nil {
		own.Ref = (*cur).Ref
		maps.Copy(own.Settings, (*cur).Settings)
	}
	set := func(ch store.Change) {
		e := own.Settings[levels.Setting(ch.Setting)]
		e.Value = ch.Value
		own.Settings[levels.Setting(ch.Setting)] = e
	}
	set(apply)
	if ranges != nil {
		set(ranges.change)
	}
	*cur = &own
	server, _ := s.serverLevel()
	lines, err := levels.SettingLooser(levels.SuggestionsApply, chainTo(c), after, server)
	return lines, err == nil
}

// commitLevelChanges saves ck, with extra (when not nil) in the same save,
// as the person on r.
func commitLevelChanges(ctx context.Context, s learnSaver, r *http.Request, c *levelCall, d levels.Def, ck, extra *checkedChange) (*levelProblem, bool) {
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

// learnSaver is what the Rules question's save needs from the server: kept
// as a small interface so the logic above stays out of Server's methods.
type learnSaver interface {
	serverLevel() (levels.Level, string)
	checkLevelChange(ctx context.Context, c *levelCall, d levels.Def, change store.Change) (*checkedChange, *levelProblem)
	commitLevelChange(ctx context.Context, r *http.Request, c *levelCall, d levels.Def, ck *checkedChange) (*levelProblem, bool)
	saveLevelChangesAs(ctx context.Context, by heldBy, c *levelCall, cks ...*checkedChange) (*levelProblem, bool)
	levelChangeSavedBy(c *levelCall, d levels.Def, ck *checkedChange, by string, also ...settingMove)
	userID(r *http.Request) (string, int64)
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

// errorsActChoices are the question's choices, strictest first.
var errorsActChoices = []choice{
	{config.AppErrorsOff, "Nothing"},
	{config.AppErrorsAsk, "Make tasks, I start them"},
	{config.AppErrorsFix, "Make tasks and let agents fix them"},
}

// errorsActTexts say what each choice does under its title.
var errorsActTexts = map[string]string{
	config.AppErrorsOff: "Errors are counted and no task is made. You can change this any time.",
	config.AppErrorsAsk: "A task is made on Mergepace's own list and waits until you start it.",
	config.AppErrorsFix: "A task is made and agents take it like any other.",
}

// errorsSeesTexts say what each choice of what the helper may see gives it
// (the design's "What it may see").
var errorsSeesTexts = map[string]string{
	config.AppErrorsNames: "The type of error, its file, function and version, and how often. Never its text.",
	config.AppErrorsText:  "Also the error's message, cleaned and cut to 500 characters. A name or a detail can still get through.",
}

// errorsSeesAdminOnly is the fold's line for someone who isn't an
// organization admin, where the text choice would be.
const errorsSeesAdminOnly = "Only an organization admin can let the helper see the text of errors too."

// errorsLooserText is the line shown before Fix is chosen.
const errorsLooserText = "Looser: agents may start work from errors your app hits, without you starting each task."

// errorsResult is what a post left: the Saved line, a question, or a
// problem.
type errorsResult struct {
	Saved     string
	Version   int64
	Setting   levels.Setting
	Ask       []string
	AskValue  string
	AskKey    string
	Problem   string
	Unchanged bool
}

// errorsQuestion is the question's view.
type errorsQuestion struct {
	Repo         string
	Choices      *uiChoices
	Where        *uiChoices
	Version      int64
	WhereVersion int64
	// Sees is what the helper may see, in the fold; the text choice is
	// offered only to an organization admin (SeesNote says so otherwise).
	Sees        *uiChoices
	SeesVersion int64
	SeesNote    string
	Estimate    string
	CanEdit     bool
	// Note says why there is no form: a lock from above, or who may.
	Note string
	// WhereOpen: the fold opens, as the last press was about it.
	WhereOpen bool
	Res       *errorsResult
}

// errorsEstimate is the question's one line about the last 7 days, from
// the saved counts.
func errorsEstimate(s *Server, ctx context.Context, repo string) string {
	rd, ok := s.TaskHooks.(interface {
		AppErrorsSeen(ctx context.Context, repo string, since time.Time) ([]apperrors.Seen, error)
	})
	if !ok {
		return "Errors your tool sends are counted here once it is connected on Team."
	}
	now := s.now()
	seen, err := rd.AppErrorsSeen(ctx, repo, now.UTC().AddDate(0, 0, -(apperrors.WouldMakeDays-1)))
	if err != nil {
		return "The estimate can't be read right now. Reload in a minute."
	}
	return apperrors.WouldMakeText(apperrors.WouldMake(seen, now), len(seen))
}

// errorsQuestionFor builds the question; res is what a press left (nil
// when only shown). ok is false where the server doesn't offer it.
func errorsQuestionFor(s *Server, r *http.Request, repo string, res *errorsResult) (*errorsQuestion, bool) {
	owner, _, _ := strings.Cut(repo, "/")
	if !s.Config.AppErrorsOffered(owner) {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	v := &errorsQuestion{Repo: repo, Res: res, Estimate: errorsEstimate(s, ctx, repo)}
	if v.Res == nil {
		v.Res = &errorsResult{}
	}
	c := s.undoCall(ctx, r, repo)
	if c == nil {
		v.Note = "Settings saved at levels aren't on on this server yet. Whoever runs it sets that up."
		return v, true
	}
	eff, err := s.resolveCall(c)
	if err != nil {
		v.Note = "This setting can't be read right now. Reload in a minute."
		return v, true
	}
	act, tasksIn := eff.Get(levels.AppErrorsAct), eff.Get(levels.AppErrorsTasksIn)
	v.Version, v.WhereVersion = c.own.Version(levels.AppErrorsAct), c.own.Version(levels.AppErrorsTasksIn)
	// A value Mergepace can't read counts as the strictest.
	cur := config.CleanAppErrorsAct(fmt.Sprint(act.Value))
	where := config.CleanAppErrorsTasksIn(fmt.Sprint(tasksIn.Value))
	v.Choices = &uiChoices{Name: "value", Label: "What should happen with errors from your app?"}
	for _, ch := range errorsActChoices {
		v.Choices.Items = append(v.Choices.Items, uiChoice{Value: ch.Value, Title: ch.Title, Line: errorsActTexts[ch.Value], On: ch.Value == cur})
	}
	v.Where = &uiChoices{Name: "value", Label: "Where tasks go", Items: []uiChoice{
		{Value: config.AppErrorsList, Title: "Mergepace's own list", Line: "Nothing is written to your repository.", On: where == config.AppErrorsList},
		{Value: config.AppErrorsIssues, Title: "Issues on your code host", Line: "On a public repository an issue holds only names from the code, never the error's text.", On: where == config.AppErrorsIssues},
	}}
	v.Sees, v.SeesNote = errorsSeesChoices(config.CleanAppErrorsSees(fmt.Sprint(eff.Get(levels.AppErrorsHelperSees).Value)), s.viewerOrgAdmin(ctx, r, repo))
	v.SeesVersion = c.own.Version(levels.AppErrorsHelperSees)
	v.WhereOpen = v.Res.Setting == levels.AppErrorsTasksIn || v.Res.Setting == levels.AppErrorsHelperSees
	ed := s.mayEditLevel(ctx, r, c.target)
	switch {
	case act.LockedBy != nil && levelRank(act.LockedBy.Kind) < levelRank(levels.Repo):
		m := repoMarkerOn(repo, orgTabRules, act.From, act.LockedBy)
		v.Note = m.From + ". " + m.Note
	case !ed.OK && ed.Why != "":
		v.Note = ed.Why
	case !ed.OK:
		v.Note = "Only the repository's admins can change this."
	default:
		v.CanEdit = s.settingsReady()
	}
	return v, true
}

// errorsSeesChoices are the fold's choices of what the helper may see,
// cur chosen: names, and the error's text too only for an organization
// admin (orgAdmin) or while it is chosen, so anyone who may change rules
// can go back to names. note says why text isn't offered ("" when it is).
func errorsSeesChoices(cur string, orgAdmin bool) (*uiChoices, string) {
	c := &uiChoices{Name: "value", Label: "What the helper may see", Items: []uiChoice{
		{Value: config.AppErrorsNames, Title: "Names from the code", Line: errorsSeesTexts[config.AppErrorsNames], On: cur == config.AppErrorsNames},
	}}
	if !orgAdmin && cur != config.AppErrorsText {
		return c, errorsSeesAdminOnly
	}
	c.Items = append(c.Items, uiChoice{Value: config.AppErrorsText, Title: "The error's text too", Line: errorsSeesTexts[config.AppErrorsText], On: cur == config.AppErrorsText})
	if !orgAdmin {
		return c, errorsSeesAdminOnly
	}
	return c, ""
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

// SavedUI is the Saved line, with Undo.
func (v *errorsQuestion) SavedUI() *uiSaved {
	if v.Res == nil || v.Res.Saved == "" {
		return nil
	}
	u := uiPostAction("Undo", "/r/"+v.Repo+"/rules/undo", "setting", string(v.Res.Setting), "v", strconv.FormatInt(v.Res.Version, 10))
	u.Plain = true
	return &uiSaved{What: v.Res.Saved, Undo: u}
}

// NoticeUI says what is wrong, or that nothing changed.
func (v *errorsQuestion) NoticeUI() *uiNotice {
	switch {
	case v.Res == nil:
		return nil
	case v.Res.Problem != "":
		return &uiNotice{Tone: toneBad, Text: v.Res.Problem}
	case v.Res.Unchanged:
		return &uiNotice{Text: levelUnchanged}
	}
	return nil
}

// LooserUI is the "Looser:" question before Fix: Use it saves the same
// value, Keep leaves it as it is.
func (v *errorsQuestion) LooserUI() *uiLooser {
	if v.Res == nil || len(v.Res.Ask) == 0 {
		return nil
	}
	post := "/r/" + v.Repo + "/" + errorsQuestionPost
	return &uiLooser{ID: "errors-looser", Lines: v.Res.Ask,
		Use: &uiAction{Label: "Use it", Post: post, Primary: true, Target: "#errors-question", Swap: "outerHTML", Fields: []uiField{
			{Name: "setting", Value: string(v.Res.Setting)}, {Name: "value", Value: v.Res.AskValue},
			{Name: "v", Value: strconv.FormatInt(v.versionOf(v.Res.Setting), 10)}, {Name: "confirm", Value: v.Res.AskKey}}},
		Keep: &uiAction{Label: "Keep it as it is", Post: "/r/" + v.Repo + "/" + errorsQuestionPost + "?keep=1", Target: "#errors-question", Swap: "outerHTML"}}
}

func (v *errorsQuestion) versionOf(s levels.Setting) int64 {
	switch s {
	case levels.AppErrorsTasksIn:
		return v.WhereVersion
	case levels.AppErrorsHelperSees:
		return v.SeesVersion
	}
	return v.Version
}

// errorsPart is GET /r/{owner}/{name}/rules/errors: the question, loaded
// behind Rules' frame; nothing where the server doesn't offer it.
func errorsPart(s *Server, w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, repoPath(repo)+"/rules", http.StatusSeeOther)
		return
	}
	errorsShow(s, w, r, repo, nil)
}

// errorsShow answers with the question holding res, or with nothing where
// it isn't offered.
func errorsShow(s *Server, w http.ResponseWriter, r *http.Request, repo string, res *errorsResult) {
	v, ok := errorsQuestionFor(s, r, repo, res)
	if !ok {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		return
	}
	s.renderHX(w, r, "rules", "errors-question", v)
}

// saveErrorsQuestion is POST /r/{owner}/{name}/rules/errors: a choice of
// the question or of the fold, and Use it after "Looser:". The admin check
// is made again here, whatever the page showed.
func saveErrorsQuestion(s *Server, w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Error(w, "Nothing was saved: this press needs the page's script. Turn script on and press it on Rules.", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	setting := levels.Setting(r.PostFormValue("setting"))
	fail := func(problem string) {
		errorsShow(s, w, r, repo, &errorsResult{Setting: setting, Problem: problem})
	}
	if r.URL.Query().Get("keep") == "1" {
		errorsShow(s, w, r, repo, nil)
		return
	}
	owner, _, _ := strings.Cut(repo, "/")
	if !s.Config.AppErrorsOffered(owner) {
		s.notFound(w, r)
		return
	}
	var known []string
	switch setting {
	case levels.AppErrorsAct:
		known = config.AppErrorsActs
	case levels.AppErrorsTasksIn:
		known = config.AppErrorsTasksIn
	case levels.AppErrorsHelperSees:
		known = config.AppErrorsSees
	default:
		fail(levelPickText)
		return
	}
	raw := strings.TrimSpace(r.PostFormValue("value"))
	if !slices.Contains(known, raw) {
		fail(levelPickText)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	c := s.undoCall(ctx, r, repo)
	if c == nil {
		fail("Nothing was saved: settings saved at levels aren't on on this server yet. Whoever runs it sets that up.")
		return
	}
	if ed := s.mayEditLevel(ctx, r, c.target); !ed.OK {
		why := ed.Why
		if why == "" {
			why = "Only the repository's admins can change this."
		}
		fail("Nothing was saved: " + why)
		return
	}
	if setting == levels.AppErrorsHelperSees && raw == config.AppErrorsText && !s.viewerOrgAdmin(ctx, r, repo) {
		// Asked again, fresh, when it is saved (saveAt).
		fail("Nothing was saved: " + config.AppErrorsNeedsOrgAdmin)
		return
	}
	d, _ := levels.Lookup(setting)
	version, err := strconv.ParseInt(r.PostFormValue("v"), 10, 64)
	if err != nil || version != c.own.Version(setting) {
		fail(levelStaleText)
		return
	}
	eff, effErr := s.resolveCall(c)
	if effErr == nil && fmt.Sprint(eff.Get(setting).Value) == raw && c.own.Level.Settings[setting].IsSet() {
		errorsShow(s, w, r, repo, &errorsResult{Setting: setting, Unchanged: true})
		return
	}
	ck, p := s.checkLevelChange(ctx, c, d, store.Change{Setting: setting, Op: store.SetValue, Value: raw, Version: version})
	if p != nil {
		fail("Nothing was saved: " + p.detail)
		return
	}
	lines := ck.allLooser()
	if setting == levels.AppErrorsAct && raw == config.AppErrorsFix && !slices.Contains(lines, errorsLooserText) {
		lines = append([]string{errorsLooserText}, lines...)
	}
	if setting == levels.AppErrorsHelperSees && raw == config.AppErrorsText && effErr == nil {
		if l := errorsSeesLooser(s, ctx, repo, eff); !slices.Contains(lines, l) {
			lines = append([]string{l}, lines...)
		}
	}
	// Anything looser is asked about first; Use it sends back a key of the
	// lines it was shown, so a change made above since asks again.
	if key := undoKey(lines); len(lines) > 0 && r.PostFormValue("confirm") != key {
		errorsShow(s, w, r, repo, &errorsResult{Setting: setting, Ask: lines, AskValue: raw, AskKey: key})
		return
	}
	if p, retry := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
		if retry {
			w.Header().Set("Retry-After", "60")
		}
		if p.detail == (&store.ConflictError{}).Error() {
			fail(levelStaleText)
			return
		}
		fail("Nothing was saved: " + p.detail)
		return
	}
	who := s.user(r)
	for _, l := range lines {
		s.Log.Info("settings change", "repo", repo, "by", who, "change", l)
	}
	s.Log.Info("settings saved", "repo", repo, "by", who, "setting", string(setting))
	s.afterSettings(repo)
	what := "errors from your app: " + raw
	switch setting {
	case levels.AppErrorsTasksIn:
		what = "where error tasks go: " + raw
	case levels.AppErrorsHelperSees:
		what = "what the helper may see of errors: " + raw
	}
	saved := &errorsResult{Setting: setting, Saved: what}
	if c2 := s.undoCall(ctx, r, repo); c2 != nil {
		saved.Version = c2.own.Version(setting)
	}
	errorsShow(s, w, r, repo, saved)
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
