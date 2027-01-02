package panels

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/landing"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// Choices kept with a repository that are no setting of internal/levels:
// their text in a form, read from the repository's settings st over the
// server's base, and put back into st. An empty label, path, list or number
// follows the server's, as today's forms save it.

// KeyText is key's value in force; ok is false for a key that isn't one of
// these.
func KeyText(key string, st settings.Settings, base config.Config) (text string, ok bool) {
	c := st.Apply(base)
	switch key {
	case "urgent_label":
		return c.Tasks.UrgentLabel, true
	case "strong_label":
		return c.Tasks.StrongLabel, true
	case "light_label":
		return c.Tasks.LightLabel, true
	case "question_label":
		return c.Tasks.QuestionLabel, true
	case "plan_label":
		return c.Tasks.PlanLabel, true
	case "focus":
		return strings.Join(c.Tasks.Focus, "\n"), true
	case "only_known_agents":
		return yes(st.OnlyKnownAgents), true
	case "planner_daily":
		return strconv.Itoa(c.PlannerDailyStarts()), true
	case "improver_daily":
		return strconv.Itoa(c.ImproverDailyStarts()), true
	case "planner_follow_up_tasks":
		return yes(c.PlannerFollowUpTasks), true
	case "docs_tasks":
		return yes(c.DocsTasksOn()), true
	case "docs.watch":
		return strings.Join(c.Docs.Watch, "\n"), true
	case "docs.paths":
		return strings.Join(c.Docs.Paths, "\n"), true
	case "release_notes":
		weekly, every, isOn := c.ReleaseNotesEvery()
		switch {
		case !isOn:
			return off, true
		case weekly:
			return "weekly", true
		}
		return strconv.Itoa(every), true
	case "release_notes_path":
		return c.ReleaseNotesPath, true
	case "conflicts":
		return yes(c.ConflictsOn()), true
	case "branch_updates":
		return yes(c.BranchUpdatesOn()), true
	case "mergepace_merges":
		return yes(c.Merging.Enabled), true
	case "merging.land":
		return yes(c.Merging.LandLabel != ""), true
	case "merging.standalone_folders":
		return strings.Join(c.Merging.StandaloneFolders, "\n"), true
	case "merging.linked_folders":
		return strings.Join(c.Merging.LinkedFolders, "\n"), true
	case "ci.rerun_stopped_on_pulls":
		return yes(c.CI.RerunStoppedOnPulls), true
	case "ci.rerun_reported_flaky_on_pulls":
		return yes(c.CI.RerunReportedFlakyOnPulls), true
	case "flaky.issues":
		return yes(c.Flaky.Saved), true
	case "handoff.open_pull_request":
		return yes(c.Handoff.OpenPullRequest), true
	case "first":
		out := make([]string, len(st.First))
		for i, f := range st.First {
			out[i] = f.Ref
		}
		return strings.Join(out, "\n"), true
	}
	return "", false
}

// On reports whether text is a yes.
func On(text string) bool { return text == on }

// SetKey puts text as key's value on st, or says what is wrong with it. What
// the value may be beyond its shape is checked when the settings are saved
// (settings.Settings.Validate).
func SetKey(st *settings.Settings, base config.Config, key, text string) (problem string) {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	// like the server: nothing of the repository's own is kept.
	word := func(serverOn bool) (string, string) {
		switch {
		case text != on && text != off:
			return "", pickOne
		case (text == on) == serverOn:
			return "", ""
		}
		return text, ""
	}
	label := func(server string) string {
		if text == server {
			return ""
		}
		return text
	}
	number := func(into *int, least, most, server int) string {
		v, problem := wholeNumber(text)
		if problem != "" {
			return problem
		}
		n := v.(int)
		if n < least || n > most {
			return fmt.Sprintf("Type a number from %d to %d.", least, most)
		}
		if *into = n; n == server {
			*into = 0
		}
		return ""
	}
	switch key {
	case "urgent_label":
		st.UrgentLabel = label(base.Tasks.UrgentLabel)
	case "strong_label":
		st.StrongLabel = label(base.Tasks.StrongLabel)
	case "light_label":
		st.LightLabel = label(base.Tasks.LightLabel)
	case "question_label":
		st.QuestionLabel = label(base.Tasks.QuestionLabel)
	case "plan_label":
		st.PlanLabel = label(base.Tasks.PlanLabel)
	case "focus":
		list := Entries(text)
		st.Focus, st.NoFocus = list, len(list) == 0 && len(base.Tasks.Focus) > 0
		if slices.Equal(list, base.Tasks.Focus) {
			st.Focus = nil
		}
	case "planner_daily":
		return number(&st.PlannerDaily, config.MinPlannerDaily, config.MaxPlannerDaily, base.PlannerDailyStarts())
	case "improver_daily":
		return number(&st.ImproverDaily, config.MinImproverDaily, config.MaxImproverDaily, base.ImproverDailyStarts())
	case "planner_follow_up_tasks":
		if text != on && text != off {
			return pickOne
		}
		st.PlannerFollowUpTasks = settings.OnlyTrue(text == on)
	case "docs_tasks":
		st.DocsTasks, problem = word(base.DocsTasksOn())
	case "docs.watch":
		if st.DocsWatch = Entries(text); slices.Equal(st.DocsWatch, base.Docs.Watch) {
			st.DocsWatch = nil
		}
	case "docs.paths":
		if st.DocsPaths = Entries(text); slices.Equal(st.DocsPaths, base.Docs.Paths) {
			st.DocsPaths = nil
		}
	case "release_notes":
		next := text
		if n, err := strconv.Atoi(text); err == nil {
			next = "every_" + strconv.Itoa(n) + "_merges"
		} else if text != off && text != "weekly" {
			return pickOne
		}
		if st.ReleaseNotes = next; strings.EqualFold(strings.TrimSpace(base.ReleaseNotes), next) || next == off && strings.TrimSpace(base.ReleaseNotes) == "" {
			st.ReleaseNotes = ""
		}
	case "release_notes_path":
		st.ReleaseNotesPath = label(base.ReleaseNotesPath)
	case "conflicts":
		st.Conflicts, problem = word(base.ConflictsOn())
	case "branch_updates":
		// Saved as picked, also where it equals the server's: an "off" saved
		// as nothing would turn on with the default (#1916), and an "on"
		// picked here needs no notice.
		if text != on && text != off {
			return pickOne
		}
		st.BranchUpdates = text
	case "mergepace_merges":
		switch text {
		case on:
			st.MergepaceMerges = nil
		case off:
			no := false
			st.MergepaceMerges = &no
		default:
			return pickOne
		}
	case "merging.land":
		label := base.Merging.LandLabel
		switch {
		case text != on && text != off:
			return pickOne
		case text == on && label == "":
			label = landing.Label
		case text == off && label != "":
			label = ""
		default: // like the server
			st.LandLabel = nil
			return ""
		}
		st.LandLabel = &label
	case "merging.standalone_folders":
		list := mergerule.CleanStandaloneFolders(Entries(text))
		if err := mergerule.StandaloneFoldersError(list); err != nil {
			return err.Error() + "."
		}
		st.StandaloneFolders = &list
	case "merging.linked_folders":
		list := mergerule.CleanLinkedFolders(Entries(text))
		if err := mergerule.LinkedFoldersError(list); err != nil {
			return err.Error() + "."
		}
		st.LinkedFolders = &list
	case "ci.rerun_stopped_on_pulls":
		return onlyTrueOrOff(&st.RerunStopped, &st.RerunStoppedOff, text)
	case "ci.rerun_reported_flaky_on_pulls":
		return onlyTrueOrOff(&st.RerunFlaky, &st.RerunFlakyOff, text)
	case "flaky.issues":
		return onlyTrue(&st.FlakyIssues, text)
	case "handoff.open_pull_request":
		return onlyTrueOrOff(&st.OpenPulls, &st.OpenPullsOff, text)
	default:
		return pickOne
	}
	return problem
}

// onlyTrue saves a yes or no whose no is nothing saved.
func onlyTrue(into *settings.OnlyTrue, text string) string {
	if text != on && text != off {
		return pickOne
	}
	*into = settings.OnlyTrue(text == on)
	return ""
}

// onlyTrueOrOff is onlyTrue for a setting that is on by default somewhere,
// whose "off" is saved too (off), so Mergepace's default never turns it on
// again (defaults design, section 2).
func onlyTrueOrOff(into, off *settings.OnlyTrue, text string) string {
	problem := onlyTrue(into, text)
	if problem == "" {
		*off = !*into
	}
	return problem
}

// AnyRepo is a repository's level for working with its values alone, where
// which repository it is doesn't matter.
var AnyRepo = levels.Ref{Kind: levels.Repo, ID: "any", Name: "this repository"}

// Unfinished says what a repository's saved choices still need before they do
// anything, for a save of key; "" when nothing.
func Unfinished(key string, st settings.Settings, base config.Config) string {
	if c := st.Apply(base); key == "docs_tasks" && strings.EqualFold(strings.TrimSpace(c.DocsTasks), on) && !c.DocsTasksOn() {
		return "Say which folders the docs are about first: when one of them changes, the docs are updated."
	}
	return ""
}

// SetSetting is st, a repository's settings over base, with setting s set to
// v (nil or Unset{} for the server's), and every other setting as it was. ok
// is false when a repository's settings can't hold the value: some settings
// are kept at levels only.
func SetSetting(st settings.Settings, base config.Config, s levels.Setting, v any) (out settings.Settings, ok bool) {
	lvl, err := levels.Copy(AnyRepo, st, base)
	if err != nil {
		return st, false
	}
	if _, gone := v.(Unset); gone || v == nil {
		delete(lvl.Settings, s)
	} else {
		if lvl.Settings == nil {
			lvl.Settings = map[levels.Setting]levels.Entry{}
		}
		lvl.Settings[s] = levels.Entry{Value: v}
	}
	out = levels.Overlay(st, lvl, base)
	for _, m := range levels.MovedBetween(st, out, base) {
		if m.Setting != s {
			return st, false
		}
	}
	now, held := levels.ValueNow(out, base, s)
	if _, gone := v.(Unset); gone || v == nil {
		return out, held
	}
	return out, held && same(now, v) || !held && emptyValue(v)
}

// emptyValue reports whether v is an empty list, which isn't kept.
func emptyValue(v any) bool {
	r := reflect.ValueOf(v)
	return (r.Kind() == reflect.Slice || r.Kind() == reflect.Map) && r.Len() == 0
}
