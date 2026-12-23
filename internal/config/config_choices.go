package config

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/mergepace/mergepace/internal/repofiles"
)

// allowing what the one before allows and more.
const (
	PlannerOff               = "off"                 // no planner starts
	PlannerQuestions         = "questions"           // answers builders' questions
	PlannerQuestionsAndPlans = "questions_and_plans" // and turns issues with the plan label into tasks
	PlannerAll               = "all"                 // and files review follow-ups
)

// Limits on planner_skip_limit: the skips in 24 hours after which the
// planner pulls a task's label. 0 turns the rule off.
const (
	DefaultPlannerSkipLimit = 5
	MinPlannerSkipLimit     = 0
	MaxPlannerSkipLimit     = 50
)

// PlannerLevels lists the planner setting's values, strictest first.
var PlannerLevels = []string{PlannerOff, PlannerQuestions, PlannerQuestionsAndPlans, PlannerAll}

// Limits on planner_daily.
const (
	DefaultPlannerDaily = 20
	MinPlannerDaily     = 1
	MaxPlannerDaily     = 50
)

// The repo_files values, strictest first: required is the strictest, off the
// loosest.
const (
	RepoFileRequired    = "required"
	RepoFileRecommended = "recommended"
	RepoFileOff         = "off"
)

// RepoFilesLevels lists the repo_files values, strictest first.
var RepoFilesLevels = []string{RepoFileRequired, RepoFileRecommended, RepoFileOff}

// KnownRepoFileKind reports whether name is a kind in the repository files
// registry.
func KnownRepoFileKind(name string) bool {
	for _, k := range repofiles.Default().Kinds() {
		if k.Name == name {
			return true
		}
	}
	return false
}

// CleanRepoFile is v as one of RepoFilesLevels, ignoring case and spaces
// around it: RepoFileRequired for anything else (fail closed).
func CleanRepoFile(v string) string { return cleanChoice(RepoFilesLevels, v) }

// KnownRepoFile reports whether v is one of RepoFilesLevels, ignoring case
// and spaces around it.
func KnownRepoFile(v string) bool { return knownChoice(RepoFilesLevels, v) }

// RepoFilesError says in plain words what is wrong with a repo_files map: a
// kind Mergepace doesn't know or a value that isn't required, recommended or
// off. Nil when it is fine.
func RepoFilesError(m map[string]string) error {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !KnownRepoFileKind(k) {
			var known []string
			for _, x := range repofiles.Default().Kinds() {
				known = append(known, x.Name)
			}
			return fmt.Errorf("%q isn't a kind of file Mergepace knows. The kinds are %s", k, strings.Join(known, ", "))
		}
		if !KnownRepoFile(m[k]) {
			return fmt.Errorf("%s must be one of %s, not %q", k, strings.Join(RepoFilesLevels, ", "), m[k])
		}
	}
	return nil
}

// RepoFilesInForce is the repo_files setting of this file with the default
// under it: every kind recommended (off for a kind that is off by default),
// none required. A value Mergepace can't
// read, or a kind it doesn't know, counts as required (fail closed). The
// map is new; the caller may change it.
func (c Config) RepoFilesInForce() map[string]string {
	out := map[string]string{}
	for _, k := range repofiles.Default().Kinds() {
		out[k.Name] = RepoFileRecommended
		if k.DefaultOff {
			out[k.Name] = RepoFileOff
		}
	}
	for k, v := range c.RepoFiles {
		out[k] = CleanRepoFile(v)
		if !KnownRepoFileKind(k) {
			out[k] = RepoFileRequired
		}
	}
	return out
}

// CleanPlanner is v as one of PlannerLevels, ignoring case and spaces
// around it: PlannerOff for anything else (fail closed).
func CleanPlanner(v string) string { return cleanChoice(PlannerLevels, v) }

// KnownPlanner reports whether v is one of PlannerLevels, ignoring case
// and spaces around it.
func KnownPlanner(v string) bool { return knownChoice(PlannerLevels, v) }

// PlannerRank is v's place in PlannerLevels: 0 for off and for anything
// Mergepace can't read, higher allows more.
func PlannerRank(v string) int {
	return slices.Index(PlannerLevels, CleanPlanner(v))
}

// PlannerLevel is the planner setting in force: c.Planner, or PlannerOff
// when it can't be read.
func (c Config) PlannerLevel() string { return CleanPlanner(c.Planner) }

// The mode's values (trust design, section 1), the same as a repository's
// saved mode (settings.Modes).
const (
	ModeWatchOnly   = "watch_only"    // reads and decides everything, acts on nothing
	ModeHandOutWork = "hand_out_work" // hands out work and starts agents; people merge
	ModeFull        = "full"          // everything, as before modes existed
)

// ModeLevels lists the mode's values, stricter first.
var ModeLevels = []string{ModeWatchOnly, ModeHandOutWork, ModeFull}

// KnownMode reports whether v is one of ModeLevels, or empty (not set),
// ignoring case and spaces around it.
func KnownMode(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	return v == "" || slices.Contains(ModeLevels, v)
}

// ServerMode is the server's mode in force: ModeFull when the file sets
// none, ModeWatchOnly for a value Mergepace can't read (fail closed; the
// file's own is refused at start, see Validate).
func (c Config) ServerMode() string {
	v := strings.ToLower(strings.TrimSpace(c.Mode))
	switch {
	case v == "":
		return ModeFull
	case slices.Contains(ModeLevels, v):
		return v
	}
	return ModeWatchOnly
}

// The ideas setting's values (launch design, "A ready-made team" part 4).
const (
	IdeasAsk    = "ask"    // idea issues wait for a person
	IdeasDecide = "decide" // agents may accept idea issues
)

// IdeasLevels lists the ideas setting's values, strictest first.
var IdeasLevels = []string{IdeasAsk, IdeasDecide}

// CleanIdeas is v as one of IdeasLevels, ignoring case and spaces around
// it: IdeasAsk for anything else (fail closed).
func CleanIdeas(v string) string { return cleanChoice(IdeasLevels, v) }

// KnownIdeas reports whether v is one of IdeasLevels, ignoring case and
// spaces around it.
func KnownIdeas(v string) bool { return knownChoice(IdeasLevels, v) }

// IdeasLevel is the ideas setting in force: c.Ideas, or IdeasAsk when it
// can't be read. It is the one place the router and the dispatcher read
// it from.
func (c Config) IdeasLevel() string { return CleanIdeas(c.Ideas) }

// The suggestions.apply values (stats design, "Suggestions that act";
// learning design, "Settings"), strictest first.
const (
	SuggestionsAsk  = "ask"  // a person decides every suggestion
	SuggestionsAuto = "auto" // Mergepace applies the suggestions that are never looser
	SuggestionsTry  = "try"  // and tries changes inside the ranges an admin confirmed, keeping what helps
)

// SuggestionsLevels lists the suggestions.apply values, strictest first:
// ask, then auto, then try. ask is also what a value Mergepace can't read
// counts as.
var SuggestionsLevels = []string{SuggestionsAsk, SuggestionsAuto, SuggestionsTry}

// CleanSuggestions is v as one of SuggestionsLevels, ignoring case and
// spaces around it: SuggestionsAsk for anything else (fail closed).
func CleanSuggestions(v string) string { return cleanChoice(SuggestionsLevels, v) }

// KnownSuggestions reports whether v is one of SuggestionsLevels, ignoring
// case and spaces around it.
func KnownSuggestions(v string) bool { return knownChoice(SuggestionsLevels, v) }

// SuggestionsApply is suggestions.apply in the file: c.Suggestions.Apply,
// or SuggestionsAsk when it can't be read.
func (c Config) SuggestionsApply() string { return CleanSuggestions(c.Suggestions.Apply) }

// SuggestionsAct reports whether suggestions.apply v lets Mergepace make
// the changes that are never looser by itself: auto, and try, which does
// everything auto does. Anything Mergepace can't read counts as ask: no.
func SuggestionsAct(v string) bool { return CleanSuggestions(v) != SuggestionsAsk }

// The improver setting's values (launch design, "Improver").
const (
	ImproverOff         = "off"      // no improver starts
	ImproverOnceADay    = "daily"    // at most one start a day
	ImproverEvery6Hours = "every_6h" // at most one start every 6 hours
)

// ImproverLevels lists the improver setting's values, strictest first.
var ImproverLevels = []string{ImproverOff, ImproverOnceADay, ImproverEvery6Hours}

// Limits on improver_daily.
const (
	DefaultImproverDaily = 4
	MinImproverDaily     = 1
	MaxImproverDaily     = 50
)

// CleanImprover is v as one of ImproverLevels, ignoring case and spaces
// around it: ImproverOff for anything else (fail closed).
func CleanImprover(v string) string { return cleanChoice(ImproverLevels, v) }

// KnownImprover reports whether v is one of ImproverLevels, ignoring
// case and spaces around it.
func KnownImprover(v string) bool { return knownChoice(ImproverLevels, v) }

// ImproverLevel is the improver setting in force: c.Improver, or
// ImproverOff when it can't be read.
func (c Config) ImproverLevel() string { return CleanImprover(c.Improver) }

// ImproverDailyStarts is the most improver starts a day in force:
// c.ImproverDaily, or DefaultImproverDaily when it is outside
// MinImproverDaily to MaxImproverDaily.
func (c Config) ImproverDailyStarts() int {
	if c.ImproverDaily < MinImproverDaily || c.ImproverDaily > MaxImproverDaily {
		return DefaultImproverDaily
	}
	return c.ImproverDaily
}

// cleanChoice is v as one of levels (strictest first), ignoring case and
// spaces around it: levels[0], the strictest, for anything else (fail
// closed).
func cleanChoice(levels []string, v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if slices.Contains(levels, v) {
		return v
	}
	return levels[0]
}

// knownChoice reports whether v is one of levels, ignoring case and
// spaces around it.
func knownChoice(levels []string, v string) bool {
	return slices.Contains(levels, strings.ToLower(strings.TrimSpace(v)))
}

// The QA tester setting's values (launch design, "QA tester").
const (
	QAOff         = "off"          // no QA tester starts
	QAAfterDeploy = "after_deploy" // after a successful deploy of the default branch
	QADaily       = "daily"        // once a day
)

// QALevels lists the qa setting's values, strictest first.
var QALevels = []string{QAOff, QAAfterDeploy, QADaily}

// CleanQA is v as one of QALevels: QAOff for anything else (fail closed).
func CleanQA(v string) string { return cleanChoice(QALevels, v) }

// KnownQA reports whether v is one of QALevels.
func KnownQA(v string) bool { return knownChoice(QALevels, v) }

// QALevel is the qa setting in force: c.QA, or QAOff when it can't be
// read.
func (c Config) QALevel() string { return CleanQA(c.QA) }

// MaxQAURL bounds qa_url's length.
const MaxQAURL = 2000

// QAURLError says in plain words what is wrong with a qa_url: it must be
// empty (the deploy fact's address) or an https:// address on one line,
// with a host and no user name or password, at most MaxQAURL characters.
// Nil when it is fine. The error never repeats the address. Mergepace
// never opens qa_url itself (only the QA tester's own browser does), so
// unlike the addresses Mergepace calls (integration.CheckPublicURL) a
// private address, such as a staging app on the team's network, is fine.
func QAURLError(v string) error {
	if v == "" {
		return nil
	}
	const fix = "Give the app's https:// address, such as https://staging.example.com/, or leave qa_url out to use the address of your deploys."
	if len(v) > MaxQAURL {
		return fmt.Errorf("qa_url is longer than %d characters. %s", MaxQAURL, fix)
	}
	if strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) {
		return fmt.Errorf("qa_url has a space, line break or other invisible character in it. %s", fix)
	}
	u, err := url.Parse(v)
	switch {
	case err != nil || u.Scheme != "https" || u.Opaque != "" || u.Hostname() == "":
		return fmt.Errorf("qa_url must be a full https:// address. %s", fix)
	case u.User != nil:
		return fmt.Errorf("qa_url can't hold a user name or password: give the QA tester its test account in its own settings. %s", fix)
	}
	return nil
}

// QAAddress is qa_url in force: c.QAURL, or "" (the deploy fact's
// address) when it isn't one QAURLError allows.
func (c Config) QAAddress() string {
	if QAURLError(c.QAURL) != nil {
		return ""
	}
	return c.QAURL
}

// The security reviewer setting's values (launch design, "Security
// reviewer").
const (
	SecurityOff         = "off"          // no security reviewer starts
	SecurityWeekly      = "weekly"       // once a week if anything merged
	SecurityRiskyMerges = "risky_merges" // after a merge that touched the risky files
)

// SecurityLevels lists the security setting's values, strictest first.
var SecurityLevels = []string{SecurityOff, SecurityWeekly, SecurityRiskyMerges}

// CleanSecurity is v as one of SecurityLevels: SecurityOff for anything
// else (fail closed).
func CleanSecurity(v string) string { return cleanChoice(SecurityLevels, v) }

// KnownSecurity reports whether v is one of SecurityLevels.
func KnownSecurity(v string) bool { return knownChoice(SecurityLevels, v) }

// SecurityLevel is the security setting in force: c.Security, or
// SecurityOff when it can't be read.
func (c Config) SecurityLevel() string { return CleanSecurity(c.Security) }

// The triage setting's values (launch design, "Triage").
const (
	TriageOff = "off" // no triage starts
	TriageOn  = "on"  // a start when someone without write access opens an issue
)

// TriageLevels lists the triage setting's values, strictest first.
var TriageLevels = []string{TriageOff, TriageOn}

// CleanTriage is v as one of TriageLevels: TriageOff for anything else
// (fail closed).
func CleanTriage(v string) string { return cleanChoice(TriageLevels, v) }

// KnownTriage reports whether v is one of TriageLevels.
func KnownTriage(v string) bool { return knownChoice(TriageLevels, v) }

// TriageLevel is the triage setting in force: c.Triage, or TriageOff
// when it can't be read.
func (c Config) TriageLevel() string { return CleanTriage(c.Triage) }

// Limits on triage_daily.
const (
	DefaultTriageDaily = 4
	MinTriageDaily     = 1
	MaxTriageDaily     = 50
)

// TriageDailyStarts is the most triage starts a day in force:
// c.TriageDaily, or DefaultTriageDaily when it is outside MinTriageDaily
// to MaxTriageDaily.
func (c Config) TriageDailyStarts() int {
	if c.TriageDaily < MinTriageDaily || c.TriageDaily > MaxTriageDaily {
		return DefaultTriageDaily
	}
	return c.TriageDaily
}

// PlannerDailyStarts is the most planner starts a day in force:
// c.PlannerDaily, or DefaultPlannerDaily when it is outside
// MinPlannerDaily to MaxPlannerDaily.
func (c Config) PlannerDailyStarts() int {
	if c.PlannerDaily < MinPlannerDaily || c.PlannerDaily > MaxPlannerDaily {
		return DefaultPlannerDaily
	}
	return c.PlannerDaily
}

// PlannerSkipLimitValue is the planner skip limit in force: c.PlannerSkipLimit,
// or DefaultPlannerSkipLimit when it is outside MinPlannerSkipLimit to
// MaxPlannerSkipLimit. 0 is the rule turned off.
func (c Config) PlannerSkipLimitValue() int {
	if c.PlannerSkipLimit < MinPlannerSkipLimit || c.PlannerSkipLimit > MaxPlannerSkipLimit {
		return DefaultPlannerSkipLimit
	}
	return c.PlannerSkipLimit
}

// DefaultReleaseNotesPath is where release notes go when no file is set.
const DefaultReleaseNotesPath = "CHANGELOG.md"
