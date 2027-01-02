package web

import (
	"cmp"
	"context"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/newdefaults"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// A What happened line for every saved change of rules and limits (#3128;
// ui design, "Layout (amendment, 2026-11-20)": every saved change records
// who, when and before → after). The pages' saves (updateHeld, heldFrom)
// and the settings API (changeLevel) each add one events.SettingChanged
// after the save succeeded, and only when it changed something. A mode
// change keeps its own events.ModeChanged line.

// settingByMergepace is who a SettingChanged event names for a change
// Mergepace made on its own.
const settingByMergepace = "Mergepace"

// settingMove is one setting a save changed: its name on the line, its
// value before and after in words, and whether the change was looser.
type settingMove struct {
	name, was, now string
	looser         bool
}

// adminBypassName is the admin bypass's line in What happened (the same
// words as adminBypassMove in merge.go).
const adminBypassName = "Admins can merge without Mergepace's check"

// unsavedMoves are the changes a save records that aren't saved settings,
// so Settings › What changed here can't undo them: each leads to the page where
// a person does (#4708). Path is under the repository; "/setup" is its panel
// in Settings (setupAt).
var unsavedMoves = map[string]string{
	adminBypassName:      "/setup#setup-" + setupcheck.KeyAdminBypass,
	testFilesName:        "/merging?open=notests",
	decisionRecordedName: "/knowledge?open=dec",
	decisionStruckName:   "/knowledge?open=dec",
	decisionMovedName:    "/knowledge?open=dec",
	// A waiver covers one head and isn't undone: the principle is
	// one of Knowledge's house rules (#3741).
	letMergeName: "/knowledge#section-house-rules",
	// A dismissed finding is gone: its line leads to the Security page.
	securityDismissedName: "/security",
	// The repository's own rules, documents and list are kept in its row,
	// which has no settings history.
	houseRulesName: "/knowledge#section-house-rules",
	documentsName:  "/knowledge#section-documents-and-skills",
	ownListName:    "/tasks?open=mylist",
}

// The names of the row's changes that What changed here lists (eventChanges).
const (
	houseRulesName = "House rules"
	documentsName  = "Documents and skills"
	ownListName    = "Mergepace's own list"
)

// undoPath is where a change to the setting called name is undone:
// Recent changes (the default), or the page unsavedMoves names.
func undoPath(name string) string {
	return unsavedMoves[name]
}

// undoPathOf is undoPath for a change line ("Name: before → after"), as
// the What happened list holds it.
func undoPathOf(text string) string {
	for name, p := range unsavedMoves {
		if strings.Contains(text, name) {
			return p
		}
	}
	return ""
}

// undoHrefOf is where "Change back" leads for a change line ("Name:
// before → after") that isn't a saved setting, as a link: "" when it is
// one. The admin bypass leads to the code host's rules page, where it is
// taken out: Setup shows its row only while there is no bypass, so a
// link there would land on nothing to undo it with (#4908). The others
// lead to their page under the repository.
func (s *Server) undoHrefOf(repo, text string) string {
	p := undoPathOf(text)
	if p == "" {
		return ""
	}
	if strings.Contains(text, adminBypassName) {
		if l := s.hostUndoLink(repo, adminBypassName); l != "" {
			return l
		}
	}
	if row, ok := strings.CutPrefix(p, "/setup"); ok {
		return setupAt(repo) + row
	}
	return repoPath(repo) + p
}

// hostUndoLink is the code host's page where the change called name is
// undone, as an absolute link: the admin bypass is taken out on the host's
// rules page. "" for any other change, or when the host has no such page.
func (s *Server) hostUndoLink(repo, name string) string {
	if name != adminBypassName {
		return ""
	}
	if l, ok := hostWeb(s.webBase()).PageLink(codehost.PageRules, repo); ok {
		return l.URL
	}
	return ""
}

// settingMoves is what a save changed between before and after, the
// repository's settings over base: each setting levels hold whose value in
// force moved (levels.MovedBetween; Agent starts a day and Reviewers at
// once among them), but the mode and Starting agents paused, then the
// limits only the saved row keeps. Each is looser when levels.LooserThan says so (a
// value Mergepace can't use counts as looser) or, for the row's limits,
// when it allows more. Anything else the row changed (labels, docs, where
// tasks come from) reads as one "other settings" move, not looser: none of
// it allows more merging or starting. Pauses, the merge stop and the mode
// have lines of their own and are left out.
func settingMoves(before, after settings.Settings, base config.Config) []settingMove {
	var out []settingMove
	for _, m := range levels.MovedBetween(before, after, base) {
		d, ok := levels.Lookup(m.Setting)
		if !ok || m.Setting == levels.Mode || m.Setting == levels.StartsPaused {
			continue // the mode and pauses have lines of their own
		}
		out = append(out, settingMove{name: settingName(d), was: settingWords(d, m.Was), now: settingWords(d, m.Now),
			looser: settingLooser(d, m.Was, m.Now)})
	}
	was, now := before.Apply(base), after.Apply(base)
	count := func(name string, w, n int) {
		if w != n {
			out = append(out, settingMove{name: name, was: countWords(w), now: countWords(n), looser: n > w})
		}
	}
	onOff := func(name string, w, n, looserOn bool) {
		if w != n {
			out = append(out, settingMove{name: name, was: onOffWords(w), now: onOffWords(n), looser: n == looserOn})
		}
	}
	count("Planner starts a day", was.PlannerDaily, now.PlannerDaily)
	count("Improver starts a day", was.ImproverDaily, now.ImproverDaily)
	onOff("Mergepace merges the agents' pull requests", was.Merging.Enabled, now.Merging.Enabled, true)
	if w, n := was.Merging.LandLabel, now.Merging.LandLabel; w != n {
		out = append(out, settingMove{name: "The label that lands a pull request with no task", was: cmp.Or(w, "off"), now: cmp.Or(n, "off"), looser: len(settings.LandLooser(was, now)) > 0})
	}
	onOff("Only known agents", before.OnlyKnownAgents, after.OnlyKnownAgents, false)
	// What Mergepace may write to the repository (merging.Switches).
	// A choice of on or off is named as before; turning off what was left
	// to Mergepace's default (on, #1918) is told as "on → off".
	rerunMove := func(name, key string, w, n bool) {
		if w == n {
			w, n = w || was.RerunDefault(key), n || now.RerunDefault(key)
		}
		onOff(name, w, n, true)
	}
	rerunMove(rerunStoppedName, config.RerunStoppedOnPullsKey, was.CI.RerunStoppedOnPulls, now.CI.RerunStoppedOnPulls)
	rerunMove(rerunFlakyName, config.RerunReportedFlakyOnPullsKey, was.CI.RerunReportedFlakyOnPulls, now.CI.RerunReportedFlakyOnPulls)
	onOff("A task for each test that fails at random", was.Flaky.Saved, now.Flaky.Saved, true)
	onOff("Open an agent's pull request for it", was.Handoff.OpenPullRequest, now.Handoff.OpenPullRequest, true)
	// Named, so an "off" is told from "never chosen" by the newest line
	// (newdefaults.TurnedOffIn, #1916); a choice that keeps the value in
	// force says what it is now.
	if w, n := strings.TrimSpace(was.BranchUpdates), strings.TrimSpace(now.BranchUpdates); w != n {
		d, _ := newdefaults.Lookup(newdefaults.BranchUpdates)
		out = append(out, settingMove{name: d.Line, was: onOffWords(was.BranchUpdatesOn()), now: onOffWords(now.BranchUpdatesOn())})
	}
	if !sameSaved(settingsRest(before.Clean()), settingsRest(after.Clean())) {
		out = append(out, settingMove{name: "other settings"})
	}
	// Last, as named changes hold "; " themselves (changesOf). None counts as looser: where tasks come
	// from lets nothing merge, and a rule taken out was asked about.
	if w, n := bool(before.SourcesOn().Builtin), bool(after.SourcesOn().Builtin); w != n {
		out = append(out, settingMove{name: ownListName, was: onOffWords(w), now: onOffWords(n)})
	}
	out = append(out, namedMoves(houseRulesName, before.AgentRules, after.AgentRules)...)
	if !sameSaved(settings.Settings{PrincipleOverrides: before.PrincipleOverrides}, settings.Settings{PrincipleOverrides: after.PrincipleOverrides}) {
		out = append(out, settingMove{name: houseRulesName + ": changed what happens here when a rule from above isn't met"})
	}
	return append(out, namedMoves(documentsName, before.AgentReferences, after.AgentReferences)...)
}

// namedMoves is a change of the house rules, or of the documents and skills,
// as one move that names them; none when nothing changed.
func namedMoves[T any](name string, was, now []T) []settingMove {
	if len(was) == 0 && len(now) == 0 || sameJSON(was, now) {
		return nil
	}
	return []settingMove{{name: name + ": " + cmp.Or(namedChanges(was, now), "changed")}}
}

// settingsRest is st without what a save's line never names (who saved it
// and when; pauses, the merge stop and the mode, which have lines of their
// own) and without what settingMoves names one by one (the settings levels
// hold, the row's limits): what is left is the "other settings".
func settingsRest(st settings.Settings) settings.Settings {
	st.UpdatedBy, st.UpdatedAt = "", time.Time{}
	st.Paused, st.PausedAgents, st.StartsPaused, st.MergeStop, st.Mode = nil, nil, false, nil, ""
	st.Label, st.MinAgents, st.MaxAgents, st.TargetMergeHours, st.ClaimMinutes = "", 0, 0, 0, 0
	st.Instructions, st.Planner, st.Improver, st.Ideas, st.RiskyFoundOff = "", "", "", "", nil
	st.QA, st.QAURL = "", ""
	st.Merge, st.AgentBranchPrefixes, st.AgentAuthors = nil, nil, nil
	st.DailyStarts, st.ReviewParallel, st.PlannerDaily, st.ImproverDaily = 0, 0, 0, 0
	st.MergepaceMerges, st.OnlyKnownAgents, st.LandLabel = nil, false, nil
	st.RerunStopped, st.RerunFlaky, st.FlakyIssues, st.OpenPulls, st.OpenPullsOff = false, false, false, false, false
	st.RerunStoppedOff, st.RerunFlakyOff = false, false
	st.BranchUpdates = ""
	st.AgentRules, st.PrincipleOverrides, st.AgentReferences = nil, nil, nil
	sources := st.SourcesOn()
	sources.Builtin = false
	st.Sources = &sources
	return st
}

// settingLooser reports whether now is looser than was for setting d
// (levels.LooserThan). A side with no value (an empty list that isn't
// kept) is the setting's empty value, which LooserThan can read; a value it
// still can't compare counts as looser (fail closed).
func settingLooser(d levels.Def, was, now any) (looser bool) {
	empty := func(v any) any {
		switch t := d.Type(); {
		case v != nil || t == nil:
			return v
		case t.Kind() == reflect.Slice:
			return reflect.MakeSlice(t, 0, 0).Interface()
		}
		return reflect.Zero(d.Type()).Interface()
	}
	defer func() {
		if recover() != nil {
			looser = true
		}
	}()
	return levels.LooserThan(d.Setting, empty(was), empty(now))
}

// settingName is a setting's name on a What happened line: its one name, as
// its panel, the history and a workspace's page say it.
func settingName(d levels.Def) string { return d.Name }

// settingWords is a setting's value in words for a What happened line:
// counts with their thousands marked ("1,000"), and the units the pages
// show; no value is "none"; anything else as an undo names it
// (undoValueText), never more than a line.
func settingWords(d levels.Def, v any) string {
	switch x := v.(type) {
	case nil:
		return "none"
	case int:
		switch d.Setting {
		case levels.ClaimMinutes, levels.RunMinutes:
			return countWords(x) + " minutes"
		case levels.MaxPerHour:
			return countWords(x) + " an hour"
		}
		return countWords(x)
	case float64:
		if d.Setting == levels.AimHours {
			if x == 1 {
				return "1 hour"
			}
			return strconv.FormatFloat(x, 'f', -1, 64) + " hours"
		}
	case mergerule.Policy:
		if d.Setting == levels.Merge {
			return undoValueText(d, x)
		}
	}
	return undoValueText(d, v)
}

// countWords is n with its thousands marked: 1000 is "1,000".
func countWords(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		return "-" + s
	}
	return s
}

func onOffWords(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// settingChangeText is moves on one line: "Agent starts a day: 200 →
// 1,000; How careful: Only people approve → Careful". A
// move whose words are the same before and after (rules edited within
// "Your own rules") says what it is now; "other settings" just changed.
func settingChangeText(moves []settingMove) string {
	parts := make([]string, 0, len(moves))
	for _, m := range moves {
		switch {
		case m.was == "" && m.now == "":
			parts = append(parts, m.name)
		case m.was == m.now:
			parts = append(parts, m.name+" (now "+m.now+")")
		default:
			parts = append(parts, m.name+": "+m.was+" → "+m.now)
		}
	}
	return strings.Join(parts, "; ")
}

// settingBy is who a SettingChanged event names: Mergepace for its own
// changes, else the signed-in login ("someone on the pages" without
// sign-in).
func settingBy(by heldBy) string {
	if by.server {
		return settingByMergepace
	}
	return pagePauseBy(by.login)
}

// addSettingChanged adds one SettingChanged event for repo's save by who,
// when moves changed anything; looser also when the save showed "Looser:"
// lines for it.
func (s *Server) addSettingChanged(repo, who string, moves []settingMove, looser bool) {
	if len(moves) == 0 || s.Events == nil {
		return
	}
	whole := looser // the save showed "Looser:" lines: every move counts
	for _, m := range moves {
		looser = looser || m.looser
	}
	at := s.now()
	s.Events.Add(events.Event{At: at, Repo: repo, Kind: events.SettingChanged, Agent: who,
		Detail: events.SettingChangedDetail(looser, settingChangeText(moves))})
	if looser {
		var loose []settingMove
		for _, m := range moves {
			if m.looser || whole && (m.was != "" || m.now != "") {
				loose = append(loose, m)
			}
		}
		s.notifyLooser(repo, who, loose, at)
	}
}

// looserDeliverTimeout is how long a save waits to tell the admins.
const looserDeliverTimeout = 5 * time.Second

// looserDeliverFor is how long a save waits to tell the admins: noWait in
// a test of the time limit, which then needs no real timer.
func (s *Server) looserDeliverFor() time.Duration {
	if s.looserWait != 0 {
		return s.looserWait
	}
	return looserDeliverTimeout
}

// notifyLooser tells every admin of repo about each looser move of a save
// by who at at (#3131): one notice for each setting, which stays until each
// admin keeps it or undoes it. It can't be turned off. Stricter changes
// send nothing (the caller passes none).
func (s *Server) notifyLooser(repo, who string, moves []settingMove, at time.Time) {
	if s.Notify == nil {
		return
	}
	links := s.notifyLinks()
	r := notify.Recipients{Access: s.notifyAccess}
	// The save is on this request's path: a slow database must not hang it.
	// On a timeout the save stands and the notice is lost, with a log line.
	ctx, cancel := context.WithTimeout(context.Background(), s.looserDeliverFor())
	defer cancel()
	for _, m := range moves {
		change := settingChangeText([]settingMove{m})
		var d notify.Draft
		var ok bool
		if host := s.hostUndoLink(repo, m.name); host != "" {
			d, ok = notify.SettingsLooserTo(repo, who, m.name, change, host, at, links)
		} else {
			d, ok = notify.SettingsLooserAt(repo, who, m.name, change, undoPath(m.name), at, links)
		}
		if !ok {
			continue
		}
		if _, err := notify.Deliver(ctx, s.Notify, d, r, at); err != nil {
			s.notifyErr("delivering", err)
			return
		}
	}
}

// settingSaved adds the What happened line of a page's save at repo by by,
// from the settings before and after it.
func (s *Server) settingSaved(repo string, by heldBy, before, after settings.Settings) {
	base := s.Config
	if s.Settings != nil {
		base = s.Settings.Base
	}
	s.addSettingChanged(repo, settingBy(by), settingMoves(before, after, base), false)
}

// levelMove is the move of a settings API change at a repository's level:
// the value in force before and after it (wasNow, nowNow), and whether the
// level's own value changed at all (an entry set the same again changes
// nothing). ok is false when nothing changed.
func levelMove(d levels.Def, own *store.StoredLevel, change store.Change, wasNow, nowNow any) (settingMove, bool) {
	var e levels.Entry
	if own != nil {
		e = own.Level.Settings[d.Setting]
	}
	wasSet := e.IsSet()
	nowSet := change.Op == store.SetValue
	if wasSet == nowSet && (!wasSet || sameJSON(e.Value, change.Value)) {
		return settingMove{}, false
	}
	m := settingMove{name: settingName(d), was: settingWords(d, wasNow), now: settingWords(d, nowNow),
		looser: settingLooser(d, wasNow, nowNow)}
	if m.was == m.now {
		if nowSet {
			m.now += ", set for this repository"
		} else {
			m.now += ", from the level above"
		}
	}
	return m, true
}

// bypassStuckMove is the change recorded when GitHub kept an admin bypass
// wider than "pull requests only" and Mergepace couldn't take it out
// (#4723): admins can push to the default branch directly too. It uses the
// admin bypass's own name, so its notice leads to the code host's rules
// page, where the bypass is removed (hostUndoLink), and the line says so in
// plain words.
var bypassStuckMove = settingMove{name: adminBypassName,
	was: "no", now: "yes, and GitHub kept it wider than pull requests: admins can also push to the default branch directly. To stop that, on GitHub open Settings → Rules → Rulesets → \"" + CheckName + "\" and remove the Repository admin bypass",
	looser: true}

// recordBypassStuck records bypassStuckMove as a looser change by who, so
// every admin gets the "Looser:" notice and Recent changes shows it.
func (s *Server) recordBypassStuck(repo, who string) {
	s.addSettingChanged(repo, pagePauseBy(who), []settingMove{bypassStuckMove}, true)
}

// settingChangeLines are repo's saved changes of settings in ev, newest
// first, as their lines say them ("Name: was → now; …").
func settingChangeLines(ev *events.Log, repo string) []string {
	if ev == nil {
		return nil
	}
	var out []string
	for _, e := range ev.KeptLonger(repo) { // newest first
		if e.Kind == events.SettingChanged {
			_, text := events.ParseSettingChanged(e.Detail)
			out = append(out, text)
		}
	}
	return out
}
