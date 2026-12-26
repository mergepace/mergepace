package levels

// The one-time copy of today's settings into levels
// (docs/design/projects/README.md, "Moving today's settings across"): each
// repository's saved settings (settings.Settings over the server's
// .mergepace.yml) become settings at its repository level. Pure, like the
// rest of the package: the copy that writes them, and the switch that reads
// them, live with the database (cmd/mergepace, internal/store).

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
)

// CopySummary is the one line history and the audit log show for a setting
// the copy wrote.
const CopySummary = "Moved from this repository's saved settings."

// Copy is repo's saved settings st as its repository level, over the
// server's settings base: the level that, resolved under a server level
// with base's values and nothing in between, gives every setting the value
// st.Apply(base) gives today.
//
//   - A setting is copied only where its value differs from the server's,
//     so equal values follow a project or organization once one sets them.
//   - Merge rules saved on purpose (st.Merge not nil) are always copied, even
//     when equal to the server's: someone chose them. Not those Mergepace
//     started a new repository with (settings.Settings.FollowsMerge, #1359):
//     only their approval carrying over is the repository's own, so the
//     rest follows the level above.
//   - Agent detection is copied as the repository's own additions only
//     (settings.Settings.AgentBranchPrefixes and AgentAuthors less the
//     server's lists), so the repository keeps following later changes to
//     the server's lists: whoever reads levels adds the server's lists to
//     the value in force (Detection.Add).
//   - The trusted reviewer accounts and the brake (merges per hour, stop
//     after a bad merge) are split out of the merge rules into their own
//     settings.
//   - A risky-files list is split out when the rules read back as the three
//     questions with a list of their own: the "Risky files" line then
//     touches the marker (mergerule.RiskyMarker) and the list becomes the
//     risky_files setting. Only when that reads back as exactly the same
//     lines; otherwise the rules are copied as they are.
//
// It refuses (an error, no level) when a value can't be used at a level
// (Resolve would drop it for the server's, which could be looser), or when
// the server sets a setting the repository's settings can't say "not set"
// over: the copy then keeps the saved row as it is, never a looser guess.
// The start budget, Reviewers at once and Starting agents paused are
// copied like the rest: the repository's own value where it differs from
// the server's (a pause only when it is on). Settings levels don't hold yet
// (labels other than the task label, pausing everything, sources and the
// rest) aren't part of the level: they stay where they are.
func Copy(repo Ref, st settings.Settings, base config.Config) (Level, error) {
	if repo.Kind != Repo || repo.ID == "" {
		return Level{}, fmt.Errorf("The copy is for a repository level with its key, not %s %q.", repo.Kind, repo.ID)
	}
	server := values(base, nil)
	own := values(st.Apply(base), &st)
	if det := (Detection{BranchPrefixes: st.AgentBranchPrefixes, Authors: st.AgentAuthors}).Without(Detection{BranchPrefixes: base.Agents.BranchPrefixes, Authors: base.Agents.Authors}); len(det.BranchPrefixes)+len(det.Authors) > 0 {
		own[AgentDetection] = det
	}
	lvl := Level{Ref: repo, Settings: map[Setting]Entry{}}
	for _, d := range defs {
		if d.Setting == RepoFiles {
			continue // a repository's saved settings don't hold it: nothing to move
		}
		v, ok := own[d.Setting]
		sv, sok := server[d.Setting]
		// A repository's own re-run choice is kept even when it equals the
		// server's: an organization above may turn it on, and the
		// repository's own off must then hold.
		always := d.Setting == Merge && st.Merge != nil && !st.FollowsMerge() || d.Setting == RerunFailedOnMain && st.RerunFailedOnMain != nil
		if !always && sameValue(v, ok, sv, sok) {
			continue
		}
		if (d.Setting == AgentDetection || d.Setting == Kinds) && (!ok || emptyList(v)) {
			continue // no additions of its own: the server's lists alone
		}
		if d.Setting == Mode && !ok {
			continue // never saved one: the server's mode, at the server's level
		}
		if !ok {
			if emptyList(sv) {
				continue // the server's is empty: the same as not set
			}
			return Level{}, fmt.Errorf("%s of %s can't be moved: the server sets it and the repository's settings don't. Save the repository's settings again, then restart.", d.Setting, repo.Name)
		}
		if !d.valid(v) {
			return Level{}, fmt.Errorf("The saved value of %s of %s can't be used at a level, so it isn't moved. Save the repository's settings again, then restart.", d.Setting, repo.Name)
		}
		lvl.Settings[d.Setting] = Entry{Value: v}
	}
	return lvl, nil
}

// Later are the settings that joined levels after the one-time copy had
// already run on servers that were using levels (#3687): Agent starts a
// day and Reviewers at once (#3687), the merge train and its size
// (#5892), the trains at once (#1170), the trusted CI statuses (#5914), and the most open tasks and
// waiting workers (#6042), and the kinds of work (#1232). Starting agents paused isn't one: the saved row stays the
// repository's own switch (Overlay).
var Later = []Setting{StartBudget, ReviewParallel, Train, TrainSize, TrainsAtOnce, TrustedStatuses, MaxOpenTasks, MaxWaiting, MaxOpenPerFolder, FoldersFirst, RerunFailedOnMain, SkillsOnly, Kinds}

// CopyLater is Copy for the settings in Later alone, for a repository whose
// saved settings were moved to levels before those settings joined them
// (#3700): its own value of each, where it differs from the server's, as
// Copy would have written it. never reports whether the repository's level
// has never had the setting (no row at all: never set there, and no "use
// the level above's" since): a setting it had once is left to the level,
// so this copies each one once, and never over a change made at levels. A
// saved value that can't be used at a level counts as the strictest it
// allows (Def's fix), never as not set. Nothing (an empty level) when
// there is nothing to copy.
func CopyLater(repo Ref, st settings.Settings, base config.Config, never func(Setting) bool) Level {
	lvl := Level{Ref: repo, Settings: map[Setting]Entry{}}
	server := values(base, nil)
	own := values(st.Apply(base), &st)
	for _, s := range Later {
		if !never(s) {
			continue
		}
		v, ok := own[s]
		sv, sok := server[s]
		if !ok || sameValue(v, ok, sv, sok) {
			continue // the server's: nothing of the repository's own
		}
		d, _ := Lookup(s)
		u, ok := d.usable(v)
		if !ok {
			continue // not the setting's type: values never gives one
		}
		lvl.Settings[s] = Entry{Value: u}
	}
	return lvl
}

// values is each setting's value in force in c, the server's settings with a
// repository's (st) applied, or the server's alone when st is nil. A setting
// c leaves unset (no instructions of the repository's own, no found files
// turned off, no reviewers, no agent detection) is left out.
func values(c config.Config, st *settings.Settings) map[Setting]any {
	merge := c.Merge
	merge.Reviewers, merge.MaxPerHour, merge.StopAfterBreak, merge.FreshBase, merge.Found = nil, 0, "", nil, nil
	merge.ApprovalCarriesOver, merge.AutoRevert = nil, nil
	merge.Rules = slices.Clone(merge.Rules)
	v := map[Setting]any{
		Label:               c.Tasks.Label,
		Agents:              AgentRange{Fewest: c.Pace.MinAgents, Most: c.Pace.MaxAgents},
		AimHours:            c.Pace.TargetMergeHours,
		ClaimMinutes:        c.Leases.TTLMinutes,
		MaxPerHour:          c.Merge.MergesPerHour(),
		StopAfterBreak:      c.Merge.StopAfter(),
		FreshBase:           c.Merge.FreshBaseOn(),
		ApprovalCarriesOver: c.Merge.CarryOn(),
		AutoRevert:          c.Merge.AutoRevertOn(),
		Planner:             c.PlannerLevel(),
		PlannerSkipLimit:    c.PlannerSkipLimitValue(),
		PRChecklist:         c.PRChecklist.Clean(),
		Improver:            c.ImproverLevel(),
		QA:                  c.QALevel(),
		Ideas:               c.IdeasLevel(),
		ReviewParallel:      settings.DefaultReviewParallel,
		MaxOpenTasks:        settings.DefaultMaxOpenTasks,
		MaxWaiting:          settings.DefaultMaxWaiting,
		MaxOpenPerFolder:    c.OpenPerFolder(),
		FoldersFirst:        c.FoldersFirstOn(),
		SkillsOnly:          c.SkillsOnly,
		RerunFailedOnMain:   c.CI.RerunFailedOnMain,
		StartsPaused:        false,
	}
	v[Train], v[TrainSize] = TrainInForce(c)
	v[TrainsAtOnce] = TrainsAtOnceInForce(c)
	v[TrustedStatuses] = TrustedStatusesInForce(c)
	if n := c.Pace.DailyStarts; n > 0 {
		// 0 is "not set" (the dispatcher's default then): left out.
		v[StartBudget] = n
	}
	if st == nil {
		// Every kind recommended, none required, unless the server's file
		// says otherwise; a repository sets its own at its level.
		v[RepoFiles] = c.RepoFilesInForce()
	}
	if st != nil {
		// As the dispatcher reads them: Reviewers at once out of range is
		// the default (settings.Settings.Reviewers).
		v[ReviewParallel] = st.Reviewers()
		v[MaxOpenTasks], v[MaxWaiting] = st.OpenTasksMax(), st.WaitingMax()
		if st.MaxOpenPerFolder != 0 {
			v[MaxOpenPerFolder] = st.OpenPerFolderMax()
		}
		if st.FoldersFirst != nil {
			v[FoldersFirst] = *st.FoldersFirst
		}
		if st.RerunFailedOnMain != nil {
			v[RerunFailedOnMain] = *st.RerunFailedOnMain
		}
		if st.SkillsOnly != nil {
			v[SkillsOnly] = *st.SkillsOnly
		}
		v[StartsPaused] = st.StartsPaused
		if len(st.Kinds) > 0 {
			// The repository's own kinds: they add up with the server's.
			v[Kinds] = slices.Clone(st.Kinds)
		}
	} else if len(c.Kinds) > 0 {
		v[Kinds] = slices.Clone(c.Kinds)
	}
	if a := c.QAAddress(); a != "" {
		v[QAURL] = a // empty: the deploy fact's address, not a value
	}
	if c.Agents.BranchName != "" {
		v[BranchName] = c.Agents.BranchName
	}
	if len(c.Agents.BranchTypes) > 0 {
		v[BranchTypes] = maps.Clone(c.Agents.BranchTypes)
	}
	switch {
	case st == nil:
		v[Mode] = c.ServerMode() // the server file's mode: (Full when unset)
	case st.Mode != "":
		// Only a mode the repository saved: one it never set follows the
		// server's, so Full never covers a stricter server mode (#1160).
		v[Mode] = st.ModeNow()
	}
	if len(c.Merge.Reviewers) > 0 {
		v[Reviewers] = slices.Clone(c.Merge.Reviewers)
	}
	if st != nil {
		// The repository's own additions only (Copy works them out over
		// the server's lists): those are added to them wherever they are
		// read (Detection.Add).
	} else if det := (Detection{BranchPrefixes: slices.Clone(c.Agents.BranchPrefixes), Authors: slices.Clone(c.Agents.Authors)}); len(det.BranchPrefixes)+len(det.Authors) > 0 {
		v[AgentDetection] = det
	}
	if st != nil {
		if st.Instructions != "" {
			v[Instructions] = st.Instructions
		}
		if len(st.RiskyFoundOff) > 0 {
			v[RiskyFoundOff] = slices.Clone(st.RiskyFoundOff)
		}
		if st.Merge != nil {
			// The repository's rules replace the server's whole, reviewers
			// included: none of its own trusts none, not the server's.
			v[Reviewers] = append([]string{}, c.Merge.Reviewers...)
			if p, risky, ok := splitRisky(merge); ok {
				merge = p
				v[RiskyFiles] = risky
			}
		}
	}
	v[Merge] = merge
	return v
}

// TrainInForce is merge.train and merge.train_size in force in c, as levels
// hold them: the mode is auto or off, off for anything config.Config.TrainOn
// doesn't count as on (fail closed). A size config can't use turns the train
// off, so it stands for the default here, never a number a level refuses.
func TrainInForce(c config.Config) (mode string, size int) {
	mode, size = config.TrainOff, config.DefaultTrainSize
	if c.TrainOn() {
		mode = config.TrainAuto
	}
	if config.TrainSizeError(c.Train.Size) == nil {
		size = c.TrainSize()
	}
	return mode, size
}

// TrainsAtOnceInForce is merge.trains_at_once in force in c, as levels hold
// it: auto when not set, and "1" for a value Mergepace can't read, as
// config.Config.TrainsAtOnce counts it (fail closed).
func TrainsAtOnceInForce(c config.Config) string {
	v := strings.ToLower(strings.TrimSpace(c.Train.AtOnce))
	if v == "" {
		return config.TrainsAtOnceAuto
	}
	return cleanTrainsAtOnce(v)
}

// TrustedStatusesInForce is ci.trusted_statuses in force in c, as levels
// hold it: never nil, so trusting no status is a value of its own, and
// empty for a list Mergepace can't read (fail closed).
func TrustedStatusesInForce(c config.Config) []config.TrustedStatus {
	if l := config.TrustedStatusesIn(c.CI.TrustedStatuses); l != nil {
		return l
	}
	return []config.TrustedStatus{}
}

// splitRisky is p with its risky-files list split out, when p's lines read
// back as the three questions with a list of their own (not the marker): the
// "Risky files" line touching the marker, and the list. ok is false when
// they don't, or when the marker filled with the list wouldn't give exactly
// p's lines back.
func splitRisky(p mergerule.Policy) (mergerule.Policy, []string, bool) {
	a, _, ok := mergerule.ReadBack(p)
	if !ok || len(a.RiskyFiles) == 0 || slices.Contains(a.RiskyFiles, mergerule.RiskyMarker) {
		return p, nil, false
	}
	out := p
	out.Rules = slices.Clone(p.Rules)
	out.Rules[1].When.Touches = []string{mergerule.RiskyMarker}
	if !reflect.DeepEqual(out.WithRiskyFiles(a.RiskyFiles).Rules, p.Rules) {
		return p, nil, false
	}
	return out, slices.Clone(a.RiskyFiles), true
}

// sameValue reports whether two values of one setting are the same, with
// "not set" and an empty list (or an empty agent detection) the same: both
// leave the list empty.
func sameValue(a any, aok bool, b any, bok bool) bool {
	if !aok || !bok {
		return (!aok || emptyList(a)) && (!bok || emptyList(b))
	}
	if emptyList(a) && emptyList(b) {
		return true
	}
	return reflect.DeepEqual(a, b)
}

// Add is d with more's branch prefixes and agent accounts added (prefixes
// match case and all, accounts ignore case), with no repeats: more pull
// requests count as agents' work, never fewer.
func (d Detection) Add(more Detection) Detection { return addDetection(d, more) }

// Without is d less base's entries (prefixes compared case and all,
// accounts ignoring case and spaces): what d adds to base. Empty entries and
// repeats are left out.
func (d Detection) Without(base Detection) Detection {
	var out Detection
	for _, p := range addExact(nil, d.BranchPrefixes) {
		if !slices.Contains(base.BranchPrefixes, p) {
			out.BranchPrefixes = append(out.BranchPrefixes, p)
		}
	}
	for _, a := range addFolded(nil, d.Authors) {
		if !hasFolded(base.Authors, a) {
			out.Authors = append(out.Authors, a)
		}
	}
	return out
}

// emptyList reports whether v is an empty list or an empty agent detection.
func emptyList(v any) bool {
	switch x := v.(type) {
	case []string:
		return len(x) == 0
	case []config.TrustedStatus:
		return len(x) == 0
	case Detection:
		return len(x.BranchPrefixes)+len(x.Authors) == 0
	case []reviewkinds.Kind:
		return len(x) == 0
	}
	return false
}

// Overlay is st, a repository's saved settings, with every setting levels
// hold taken from lvl, its repository level, instead: Copy's way back. A
// setting lvl sets gets its value; one lvl leaves unset gets the server's
// (base), as when the repository follows the level above. Settings levels
// don't hold (pauses, launchers and the rest) stay as st has them, and so
// does Starting agents paused: the saved row stays the repository's own
// switch (pausing is never blocked), and the pause in force is the row's or
// any level's. Once the switch to levels is on, the saved row's copies of the
// held settings are no longer kept up to date (they stay as they were at the
// copy, for a rollback), so the pages show, and a save starts from, this.
//
// Copy(lvl.Ref, Overlay(st, lvl, base), base) gives lvl's settings back,
// apart from values equal to the server's (Copy leaves those out, so they
// follow the level above) and the merge rules, which come back whenever
// lvl sets them or one of their parts (risky files, reviewers, the brake).
func Overlay(st settings.Settings, lvl Level, base config.Config) settings.Settings {
	val := func(s Setting) (any, bool) {
		e, ok := lvl.Settings[s]
		if !ok || !e.IsSet() {
			return nil, false
		}
		return e.Value, true
	}
	str := func(s Setting) string {
		v, _ := val(s)
		out, _ := v.(string)
		return out
	}
	st.Label = base.Tasks.Label
	if v, ok := val2[string](val(Label)); ok {
		st.Label = v
	}
	st.MinAgents, st.MaxAgents = base.Pace.MinAgents, base.Pace.MaxAgents
	if v, ok := val2[AgentRange](val(Agents)); ok {
		st.MinAgents, st.MaxAgents = v.Fewest, v.Most
	}
	st.TargetMergeHours = base.Pace.TargetMergeHours
	if v, ok := val2[float64](val(AimHours)); ok {
		st.TargetMergeHours = v
	}
	st.ClaimMinutes = base.Leases.TTLMinutes
	if v, ok := val2[int](val(ClaimMinutes)); ok {
		st.ClaimMinutes = v
	}
	st.DailyStarts = 0 // the server's
	if v, ok := val2[int](val(StartBudget)); ok {
		st.DailyStarts = v
	}
	st.ReviewParallel = 0 // the default
	if v, ok := val2[int](val(ReviewParallel)); ok {
		st.ReviewParallel = v
	}
	st.MaxOpenTasks, st.MaxWaiting = 0, 0 // the defaults
	if v, ok := val2[int](val(MaxOpenTasks)); ok {
		st.MaxOpenTasks = v
	}
	if v, ok := val2[int](val(MaxWaiting)); ok {
		st.MaxWaiting = v
	}
	st.MaxOpenPerFolder = 0 // the server's
	if v, ok := val2[int](val(MaxOpenPerFolder)); ok {
		st.MaxOpenPerFolder = v
	}
	st.FoldersFirst = nil // the server's
	if v, ok := val2[bool](val(FoldersFirst)); ok {
		st.FoldersFirst = &v
	}
	st.RerunFailedOnMain = nil // the server's
	if v, ok := val2[bool](val(RerunFailedOnMain)); ok {
		st.RerunFailedOnMain = &v
	}
	st.SkillsOnly = nil // the server's
	if v, ok := val2[bool](val(SkillsOnly)); ok {
		st.SkillsOnly = &v
	}
	st.Instructions = str(Instructions)
	st.Kinds = nil // none of its own
	if v, ok := val2[[]reviewkinds.Kind](val(Kinds)); ok && len(v) > 0 {
		st.Kinds = slices.Clone(v)
	}
	st.AgentBranchName, st.AgentBranchTypes = str(BranchName), nil
	if v, ok := val2[map[string]string](val(BranchTypes)); ok {
		st.AgentBranchTypes = maps.Clone(v)
	}
	st.Mode = str(Mode)
	st.Planner, st.Improver, st.Ideas = str(Planner), str(Improver), str(Ideas)
	st.PlannerSkipLimit = nil // the server's
	if v, ok := val2[int](val(PlannerSkipLimit)); ok {
		st.PlannerSkipLimit = &v
	}
	st.PRChecklist = nil // the server's
	if v, ok := val2[prchecks.Settings](val(PRChecklist)); ok && !v.IsZero() {
		c := v.Clone()
		st.PRChecklist = &c
	}
	st.QA, st.QAURL = str(QA), str(QAURL)
	st.Train, st.TrainSize = str(Train), 0 // "" and 0: the server's
	st.TrainsAtOnce = str(TrainsAtOnce)
	if v, ok := val2[int](val(TrainSize)); ok {
		st.TrainSize = v
	}
	st.TrustedStatuses = nil // the server's
	if v, ok := val2[[]config.TrustedStatus](val(TrustedStatuses)); ok {
		l := slices.Clone(v)
		if l == nil {
			l = []config.TrustedStatus{}
		}
		st.TrustedStatuses = &l
	}
	st.RiskyFoundOff = nil
	if v, ok := val2[[]string](val(RiskyFoundOff)); ok {
		st.RiskyFoundOff = slices.Clone(v)
	}
	st.AgentBranchPrefixes, st.AgentAuthors = nil, nil
	if v, ok := val2[Detection](val(AgentDetection)); ok {
		st.AgentBranchPrefixes, st.AgentAuthors = slices.Clone(v.BranchPrefixes), slices.Clone(v.Authors)
	}
	st.Merge, st.MergeFollows = nil, nil
	p, hasMerge := val2[mergerule.Policy](val(Merge))
	risky, hasRisky := val2[[]string](val(RiskyFiles))
	reviewers, hasReviewers := val2[[]string](val(Reviewers))
	perHour, hasPerHour := val2[int](val(MaxPerHour))
	stop, hasStop := val2[string](val(StopAfterBreak))
	fresh, hasFresh := val2[bool](val(FreshBase))
	carry, hasCarry := val2[bool](val(ApprovalCarriesOver))
	revert, hasRevert := val2[bool](val(AutoRevert))
	if !hasMerge && !hasRisky && !hasReviewers && !hasPerHour && !hasStop && !hasFresh && !hasCarry && !hasRevert {
		return st
	}
	if !hasMerge {
		p = base.Merge
	}
	p.Rules = slices.Clone(p.Rules)
	if hasRisky {
		p = p.WithRiskyFiles(risky)
	}
	p.Reviewers = slices.Clone(base.Merge.Reviewers)
	if hasReviewers {
		p.Reviewers = slices.Clone(reviewers)
	}
	p.MaxPerHour, p.StopAfterBreak, p.FreshBase, p.Found = 0, "", nil, nil
	if hasFresh {
		p.FreshBase = &fresh
	}
	p.ApprovalCarriesOver = nil
	if hasCarry {
		p.ApprovalCarriesOver = &carry
	}
	p.AutoRevert = nil
	if hasRevert {
		p.AutoRevert = &revert
	}
	if hasPerHour {
		p.MaxPerHour = perHour
	}
	if hasStop {
		p.StopAfterBreak = stop
	}
	// The merge rules in force, worked out here from lvl: never replaced
	// with the server's again (settings.Settings.FollowBase).
	no := false
	st.Merge, st.MergeFollows = &p, &no
	return st
}

// val2 is v as a T, when it is one.
func val2[T any](v any, ok bool) (T, bool) {
	out, is := v.(T)
	return out, ok && is
}

// KeepHeld is edited with every setting levels hold put back as in kept:
// once the switch to levels is on, a save writes those at the repository's
// level and leaves the saved row's copies as they were (for a rollback), and
// only the settings levels don't hold change in the row. Starting agents
// paused isn't put back: the row stays the repository's own switch
// (Overlay).
func KeepHeld(edited, kept settings.Settings) settings.Settings {
	edited.Label = kept.Label
	edited.MinAgents, edited.MaxAgents = kept.MinAgents, kept.MaxAgents
	edited.TargetMergeHours = kept.TargetMergeHours
	edited.ClaimMinutes = kept.ClaimMinutes
	edited.DailyStarts, edited.ReviewParallel = kept.DailyStarts, kept.ReviewParallel
	edited.MaxOpenTasks, edited.MaxWaiting = kept.MaxOpenTasks, kept.MaxWaiting
	edited.MaxOpenPerFolder = kept.MaxOpenPerFolder
	edited.FoldersFirst = kept.FoldersFirst
	edited.RerunFailedOnMain = kept.RerunFailedOnMain
	edited.SkillsOnly = kept.SkillsOnly
	edited.Instructions = kept.Instructions
	edited.Kinds = kept.Kinds
	edited.AgentBranchName, edited.AgentBranchTypes = kept.AgentBranchName, kept.AgentBranchTypes
	edited.Mode = kept.Mode
	edited.Planner, edited.Improver, edited.Ideas = kept.Planner, kept.Improver, kept.Ideas
	edited.PlannerSkipLimit = kept.PlannerSkipLimit
	edited.PRChecklist = kept.PRChecklist
	edited.QA, edited.QAURL = kept.QA, kept.QAURL
	edited.Train, edited.TrainSize, edited.TrainsAtOnce = kept.Train, kept.TrainSize, kept.TrainsAtOnce
	edited.TrustedStatuses = kept.TrustedStatuses
	edited.RiskyFoundOff = kept.RiskyFoundOff
	edited.AgentBranchPrefixes, edited.AgentAuthors = kept.AgentBranchPrefixes, kept.AgentAuthors
	edited.Merge, edited.MergeFollows = kept.Merge, kept.MergeFollows
	return edited
}
