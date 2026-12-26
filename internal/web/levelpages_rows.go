package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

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
	case levels.TrainsAtOnce:
		return "Trains at once", "While a train is tested, the next ready pull requests can be tested on top of it when test machines are free. More trains use more test machines; what may merge stays the same."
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
	case levels.TrainsAtOnce:
		for _, ch := range trainsAtOnceChoices {
			if ch.Value == v {
				return ch.Title, nil
			}
		}
		return trainsAtOnceChoices[1].Title, nil // not readable: 1, the strictest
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
