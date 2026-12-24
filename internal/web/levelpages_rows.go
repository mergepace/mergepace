package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// fillLevelRules fills the Rules tab: its groups, the Always line and
// Recent changes here. orgPlace names the organization ("organization
// acme", "your account octo") on a project's page.
func (s *Server) fillLevelRules(ctx context.Context, r *http.Request, v *levelPage, c *levelCall, repos []string, open, orgPlace string) {
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(chainTo(c), server)
	if err != nil {
		v.State = &levelState{Text: "The settings above " + levelThis(c.ref.Kind) + " can't be used just now, so they can't be shown. Try again in a minute."}
		return
	}
	always := &levelRow{ID: "row-always", Title: "Nothing merges while tests fail"}
	if floor, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge); ok && testsGuard(floor) {
		always.Value = "Always"
		always.Marker = levelMarker{From: levelLockedServer, Note: levelServerNote, Locked: true, Below: belowLocked, BelowNote: "by this server"}
	} else {
		always.Value = "Off on this server"
		always.Marker = levelMarker{From: levelFromServer, Below: belowAnything}
	}
	v.Always = always
	groups := []levelGroup{
		{ID: "tests-pass", Title: "When tests pass"},
		{ID: "safety", Title: "Merge safety"},
		{ID: "risky", Title: "Risky files", Hint: "Files whose changes need more than other changes, as the merge rules say."},
		{ID: "ci", Title: "CI", Hint: "Runs on main that Mergepace may start again."},
		{ID: "train", Title: "Merge train", Hint: "Where the code host has no merge queue, Mergepace tests ready pull requests together and merges them one run later."},
		{ID: "stuck", Title: "When work gets stuck", Hint: "What Mergepace does when work stops moving and the rules alone didn't help."},
		{ID: "learn", Title: "Suggestions"},
		{ID: "errors", Title: "Errors from your app", Hint: "Tasks from the errors your error tool sends. Connect the tool on Team."},
	}
	for _, x := range orgRuleSettings {
		if x.group == "errors" && !s.Config.AppErrorsOffered(c.target.Owner) {
			continue // the server file says who is offered the choice
		}
		d, _ := levels.Lookup(x.setting)
		row := s.levelRow(c, eff, d, v.CanEdit, open == string(d.Setting), orgPlace)
		if d.Setting == levels.AppErrorsAct {
			row.Hint += " " + appErrorsWould(ctx, c.db, c.target.Owner, repos, s.Now())
		}
		row.saysBelowOnlyWhenDifferent()
		if d.Setting == levels.RecoveryHelper && row.Open {
			cur, _ := eff.Get(d.Setting).Value.(string)
			if cur == "" {
				cur = string(recovery.HelperRules)
			}
			row.Choices = s.recoveryHelperChoices(ctx, c, cur)
			row.ActionLink, row.ActionText = modelKeyPage(c.target.Owner), "Add a model key"
		}
		if d.Setting == levels.RecoveryHelper {
			// Who a check would ask, not only the value set: a plan with
			// no hosted checks uses the own key, or rules only.
			row.Value = s.recoveryHelperInUse(ctx, c, eff.Get(d.Setting).Value)
		}
		for i := range groups {
			if groups[i].ID == x.group {
				groups[i].Rows = append(groups[i].Rows, row)
			}
		}
	}
	for i := range groups {
		for j := range groups[i].Rows {
			groups[i].Rows[j].Post, groups[i].Rows[j].Page, groups[i].Rows[j].Card = v.Post, v.Page, levelCardID(v.Tab)
		}
	}
	v.Groups = groups
	v.Recent = s.orgRecentChanges(ctx, r, c, repos, v.CanEdit)
}

// levelRow is setting d at the call's level (an organization or a
// project), with its marker and, for an admin with open, its Change.
// orgPlace names the organization on a project's page.
func (s *Server) levelRow(c *levelCall, eff levels.Effective, d levels.Def, canEdit, open bool, orgPlace string) levelRow {
	res := eff.Get(d.Setting)
	own := c.own.Level.Settings[d.Setting]
	row := levelRow{Setting: string(d.Setting), ID: "row-" + strings.ReplaceAll(string(d.Setting), ".", "-"), Version: c.own.Version(d.Setting)}
	row.Title, row.Hint = orgRowTitle(d.Setting)
	row.Value, row.Lines = levelValueText(d.Setting, res.Value)
	if d.Setting == levels.Mode {
		row.Hint = modeHint(res.Value)
	}
	if p, ok := res.Value.(mergerule.Policy); ok && d.Setting == levels.Merge && s.builtInMerge(res) {
		if _, solo := riskyByReviewerAgent(p); solo {
			row.Hint += " " + levelMergeSoloHint
		}
	}
	project := c.ref.Kind == levels.Project
	orgLink := orgPageOf(c.chain.Slug, c.target.Owner) + "/rules#" + row.ID
	// A lock from a level above this one: the value is text, never a
	// control. A kind the page doesn't know ranks highest (levelRank), so
	// it reads as the server's.
	above := res.LockedBy != nil && levelRank(res.LockedBy.Kind) < levelRank(c.ref.Kind)
	byServer := above && levelRank(res.LockedBy.Kind) < levelRank(levels.Org)
	byOrg := above && !byServer
	switch {
	case byServer:
		row.Marker.From, row.Marker.Note = levelLockedServer, levelServerNote
		row.Marker.Locked = true
	case byOrg:
		row.Marker.From, row.Marker.Note = "Locked by "+orgPlace, heldUnlocker(*res.LockedBy)
		row.Marker.Link, row.Marker.Locked = orgLink, true
	case own.IsSet():
		row.Marker.From = levelSetHere
	case project && res.Set && res.From.Kind == levels.Org:
		row.Marker.From, row.Marker.Link = "From "+orgPlace, orgLink
	default:
		row.Marker.From = levelFromServer
	}
	switch lock := ownLock(c, d.Setting); {
	case byServer:
		row.Marker.Below, row.Marker.BelowNote = belowLocked, "by this server"
	case byOrg:
		row.Marker.Below, row.Marker.BelowNote = belowLocked, "by "+orgPlace
	case lock == levels.Locked:
		row.Marker.Below = belowLocked
	case lock == levels.Stricter:
		row.Marker.Below = belowStricter
	default:
		row.Marker.Below = belowAnything
	}
	if !above {
		for _, f := range res.Floors {
			switch {
			case f.Level.Kind == levels.Server:
				row.Marker.Note = "This server lets repositories only make it stricter."
			case project && f.Level.Kind == levels.Org:
				row.Marker.Note = "Projects and repositories in " + c.target.Owner + " may only make it stricter (from " + orgPlace + ")."
			}
		}
	}
	// An Admin by grant changes only the settings a grant may make
	// stricter, and is never offered a looser lock.
	byGrant := !canEdit && c.grant && grantSetting(d)
	if !(canEdit || byGrant) || above {
		return row
	}
	row.Change = "?change=" + string(d.Setting) + "#" + row.ID
	if !open {
		return row
	}
	row.Open = true
	row.UseParent = own.IsSet() && ownLock(c, d.Setting) == levels.Open
	row.UseParentText = "Use this server's value"
	row.LockQ = "Below this level: can repositories in " + c.target.Owner + " change this?"
	if project {
		row.UseParentText = "Use the workspace value"
		if strings.HasPrefix(orgPlace, "your account") {
			row.UseParentText = "Use your account's value"
		}
		row.LockQ = "Can repositories in " + c.project.Name + " change this?"
	}
	switch d.Setting {
	case levels.Merge:
		on := ""
		if p, ok := res.Value.(mergerule.Policy); ok {
			on, _ = answerOf(p)
		}
		for _, n := range answerNames {
			row.Choices = append(row.Choices, levelChoice{Value: n, Title: answerTitles[n], Text: answerText(n, true, false, false), On: n == on})
		}
	case levels.Mode:
		cur, _ := res.Value.(string)
		for _, ch := range modeChoices {
			row.Choices = append(row.Choices, levelChoice{Value: ch.Value, Title: ch.Title, On: ch.Value == cur})
		}
	case levels.StopAfterBreak:
		cur, _ := res.Value.(string)
		for _, ch := range stopChoices {
			row.Choices = append(row.Choices, levelChoice{Value: ch.Value, Title: ch.Title, On: ch.Value == cur})
		}
	case levels.FreshBase, levels.ApprovalCarriesOver, levels.AutoRevert, levels.RerunFailedOnMain:
		cur, ok := res.Value.(bool)
		if d.Setting == levels.FreshBase {
			cur = cur || !ok // not set is on (mergerule.Policy.FreshBaseOn)
		} // not set, or unreadable, carry-over and auto-revert are off (mergerule.Policy.CarryOn, AutoRevertOn)
		for _, ch := range freshBaseChoices {
			row.Choices = append(row.Choices, levelChoice{Value: ch.Value, Title: ch.Title, On: (ch.Value == freshBaseOn) == cur})
		}
	case levels.Reviewers, levels.RiskyFiles:
		row.List = true
		list, _ := res.Value.([]string)
		row.Text = strings.Join(list, "\n")
	case levels.Train:
		cur, _ := res.Value.(string)
		for _, ch := range trainChoices {
			row.Choices = append(row.Choices, levelChoice{Value: ch.Value, Title: ch.Title, On: ch.Value == cur})
		}
	case levels.SuggestionsApply:
		learnRowFill(&row, res.Value, s.Config.TryOffered(c.target.Owner))
	case levels.RecoveryMode:
		recoveryRowChoices(&row, d, res.Value)
	case levels.AppErrorsAct, levels.AppErrorsTasksIn:
		appErrorsRowFill(&row, d, res.Value)
	case levels.RecoveryHelper:
		// Its choices need the saved model keys: fillLevelRules fills them.
		row.Choices = []levelChoice{{Value: string(recovery.HelperRules), Title: "Rules only"}}
	case levels.RecoveryAfter, levels.RecoveryActions, levels.RecoveryChecks, levels.TrainSize:
		howMuchNumberRow(&row, res, d, func(more ...stepperField) []stepperField {
			return append([]stepperField{{"setting", row.Setting}, {"act", orgActSet}, {"v", strconv.FormatInt(row.Version, 10)}}, more...)
		})
	}
	row.Locks = lockChoices(d, ownLock(c, d.Setting), byGrant)
	return row
}

// The merge rules row's hint (#5635): the rules this level shows aren't
// always the ones a repository below uses, and the page says so, in the
// words of the repository's Rules page.
const (
	levelMergeOwnHint  = "A repository that saves its own rules uses those instead: its Rules page shows the rules it uses and where they come from."
	levelMergeSoloHint = "With these built-in rules, a repository where nobody else can approve gives risky files and open security alerts 1 reviewer agent instead of 1 person."
)

// builtInMerge reports whether res, the merge rules at a level, are the
// server's built-in ones: no level above sets them and the server's file
// writes none (as serverDefaultRules decides for one repository, whose own
// saved rules the level's page can't know).
func (s *Server) builtInMerge(res levels.Resolved) bool {
	if res.Set && res.From.Kind != levels.Server || res.LockedBy != nil || len(res.Floors) > 0 || len(res.Kept) > 0 || s.Config.MergeWritten {
		return false
	}
	return s.Settings == nil || !s.Settings.Base.MergeWritten
}

// lockChoices are the lock question's answers for d when its level's lock
// is lock: what repositories below may do. byGrant (an Admin by role)
// keeps only the answers that don't loosen the lock.
func lockChoices(d levels.Def, lock levels.Lock, byGrant bool) []levelChoice {
	locks := []levelChoice{{Value: string(levels.Open), Title: belowAnything, On: lock == levels.Open}}
	if d.CanBeStricter() {
		locks = append(locks, levelChoice{Value: string(levels.Stricter), Title: belowStricter, Text: "Recommended: a repository can make it stricter, never looser.", On: lock == levels.Stricter})
	}
	locks = append(locks, levelChoice{Value: string(levels.Locked), Title: belowLocked, Text: "Repositories can't change it.", On: lock == levels.Locked})
	var out []levelChoice
	for _, l := range locks {
		if !byGrant || grantLockRank(levels.Lock(l.Value)) >= grantLockRank(lock) {
			out = append(out, l)
		}
	}
	return out
}

// orgRowTitle is a row's title and its hint.
func orgRowTitle(s levels.Setting) (title, hint string) {
	if t, h, ok := recoveryRowTitle(s); ok {
		return t, h
	}
	if t, h, ok := learnRowTitle(s); ok {
		return t, h
	}
	if t, h, ok := appErrorsRowTitle(s); ok {
		return t, h
	}
	if t, h, ok := howMuchTitle(s); ok {
		return t, h
	}
	switch s {
	case levels.Merge:
		return "Who may merge once tests pass", levelMergeOwnHint
	case levels.Mode:
		return "Agents take tasks", ""
	case levels.StopAfterBreak:
		return "When a merge breaks main", ""
	case levels.FreshBase:
		return "Wait for a fresh base before merging", "When main has changed the same folders since a pull request's tests ran, it waits for tests on the updated branch first."
	case levels.ApprovalCarriesOver:
		return "An approval counts after main is merged in", "When the only new commit on an approved pull request merges main in, and its own changes are the same, the approval still counts. Tests still have to pass."
	case levels.AutoRevert:
		return "Undo the merge by itself", "On: when main's tests fail on a merge Mergepace made, Mergepace opens a pull request that reverts it, within a minute. Off by default: it writes to the repository."
	case levels.Train:
		return "Merge train", "Automatic: while the code host has no merge queue and two or more pull requests are ready, they are tested together. Off: each merges on its own."
	case levels.RerunFailedOnMain:
		return "Run main's failed jobs again once", "On: when a run on main fails, Mergepace runs its failed jobs again once before it calls main broken. Off by default: it starts runs in the repository's tests and needs the GitHub App's Actions: Read and write permission."
	case levels.TrainSize:
		return "Most pull requests in a train", "A bigger train saves more CI runs, and a red one takes longer to sort out."
	case levels.Reviewers:
		return "Trusted reviewer accounts", "Accounts whose approvals count as a reviewer agent's."
	case levels.RiskyFiles:
		return "Which files are risky", ""
	}
	d, _ := levels.Lookup(s)
	return d.Name, ""
}

// modeHint is the sentence under "Agents take tasks".
func modeHint(v any) string {
	switch m, _ := v.(string); m {
	case settings.ModeFull:
		return "Agents take tasks and merge what the merge rules allow."
	case settings.ModeHandOut:
		return "Agents take tasks; people merge."
	}
	return "Mergepace only watches: it hands out no tasks and starts no agents."
}

// levelValueText is a value of setting s in words, and its lines when it
// is a list of them (the merge rules).
func levelValueText(s levels.Setting, v any) (string, []string) {
	switch s {
	case levels.Merge:
		p, ok := v.(mergerule.Policy)
		if !ok {
			return "Not set", nil
		}
		var lines []string
		for _, l := range ruleSentences(p, false) {
			if !l.Before {
				lines = append(lines, l.Text)
			}
		}
		if name, _ := answerOf(p); name != "" {
			return answerTitles[name], lines
		}
		return "Own rules", lines
	case levels.Mode:
		if m, _ := v.(string); m == settings.ModeFull || m == settings.ModeHandOut {
			return "On", nil
		}
		return "Watch only", nil
	case levels.RecoveryMode:
		return recoveryModeTitle(v), nil
	case levels.SuggestionsApply:
		return learnChoiceTitle(v), nil
	case levels.AppErrorsAct:
		return appErrorsChoiceTitle(v), nil
	case levels.AppErrorsTasksIn:
		return appErrorsTasksInChoices[0].Title, nil
	case levels.RecoveryHelper:
		return askwho.HelperWords(v), nil
	case levels.StopAfterBreak:
		cur, _ := v.(string)
		for _, ch := range stopChoices {
			if ch.Value == cur {
				return ch.Title, nil
			}
		}
		return stopChoices[1].Title, nil // the default
	case levels.Train:
		for _, ch := range trainChoices {
			if ch.Value == v {
				return ch.Title, nil
			}
		}
		return "Off", nil // not readable: the strictest
	case levels.FreshBase:
		if on, ok := v.(bool); ok && !on {
			return "Off", nil
		}
		return "On", nil // not set is on
	case levels.ApprovalCarriesOver, levels.AutoRevert, levels.RerunFailedOnMain:
		if on, ok := v.(bool); ok && on {
			return "On", nil
		}
		return "Off", nil // not set is off
	case levels.Reviewers, levels.RiskyFiles:
		list, _ := v.([]string)
		if len(list) == 0 && s == levels.RiskyFiles {
			// The merge rules then use the built-in list
			// (mergerule.Policy.WithRiskyFiles).
			return fmt.Sprintf("Mergepace's built-in list (%d patterns, such as %s)", len(mergerule.Sensitive), strings.Join(mergerule.Sensitive[:2], ", ")), nil
		}
		if len(list) == 0 {
			return "None", nil
		}
		const shown = 5
		if len(list) > shown {
			return strings.Join(list[:shown], ", ") + fmt.Sprintf(" and %d more", len(list)-shown), nil
		}
		return strings.Join(list, ", "), nil
	}
	if t, ok := howMuchValueText(s, v); ok {
		return t, nil
	}
	if t, ok := recentValueText(v); ok {
		return t, nil
	}
	return "Set", nil
}

// levelChangeText is a value's words in Recent changes here: "not set"
// when the level didn't set it.
func levelChangeText(s levels.Setting, v any) string {
	if v == nil {
		return "not set"
	}
	return levelChoiceText(s, v)
}

// levelChoiceText is a choice's words for "Saved: X → Y".
func levelChoiceText(s levels.Setting, v any) string {
	if v == nil {
		if t, ok := howMuchValueText(s, nil); ok {
			return t // a limit no level sets: its default
		}
		return "this server's value"
	}
	switch s {
	case levels.Mode:
		m, _ := v.(string)
		for _, ch := range modeChoices {
			if ch.Value == m {
				return ch.Title
			}
		}
	case levels.Merge:
		t, _ := levelValueText(s, v)
		return t
	}
	t, _ := levelValueText(s, v)
	return t
}

// orgRecentChanges is Recent changes here: the last changes at the
// organization, with Restore on the newest change of each setting for an
// admin, when the level's checks would let it be saved.
func (s *Server) orgRecentChanges(ctx context.Context, r *http.Request, c *levelCall, repos []string, canEdit bool) *recentChanges {
	db := c.db
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	rc, ok := db.(recentChangesStore)
	if !ok {
		return nil
	}
	out := &recentChanges{None: recentNone}
	ctx, cancel := context.WithTimeout(ctx, recentChangesWait)
	defer cancel()
	list, err := rc.RecentChanges(ctx, c.ref, recentChangesShown)
	if err != nil {
		s.Log.Warn("level page: couldn't read recent changes", "owner", c.target.Owner, "err", err)
		out.Problem = recentUnreadable
		return out
	}
	usageShown := func() bool { return canEdit || s.levelUsageShown(r, c, repos) }
	for _, ch := range list {
		d, _ := levels.Lookup(ch.Setting)
		line := recentChange{Who: recentWho(ch.By), What: d.Name, Change: recentChangeText(ch), At: ch.At}
		if ch.Setting == levels.UsageBudgets && !usageShown() {
			// "Who sees usage": a budget's amounts are usage.
			line.What, line.Change = "Usage budget", budgetHiddenText
			out.List = append(out.List, line)
			continue
		}
		if orgRuleSetting(ch.Setting) || orgHowMuchSetting(ch.Setting) {
			// In the page's words, never the stored names.
			line.What = orgRowName(ch.Setting)
			line.Change = levelChangeText(ch.Setting, ch.Before) + " → " + levelChangeText(ch.Setting, ch.After)
		}
		if (canEdit || c.grant) && s.orgRestorable(ctx, c, d, ch) {
			line.Setting, line.Version, line.Restore = string(ch.Setting), ch.Version, recentRestoreWords(ch.Setting)
		}
		out.List = append(out.List, line)
	}
	return out
}

// orgRestorable reports whether Restore can put back the value from before
// change ch: only the change that made the setting's version now, and only
// one planRestore allows and the level's checks would let be saved.
func (s *Server) orgRestorable(ctx context.Context, c *levelCall, d levels.Def, ch store.RecentChange) bool {
	if d.Setting == "" || ch.Version != c.own.Version(ch.Setting) {
		return false
	}
	change, p := s.planRestore(ctx, c, d, ch.Version)
	var ck *checkedChange
	if p == nil {
		ck, p = s.checkLevelChange(ctx, c, d, change)
	}
	if p == nil && c.grant {
		// An Admin by grant restores only what is stricter.
		p = s.grantValueCheck(c, d, ck)
	}
	return p == nil
}
