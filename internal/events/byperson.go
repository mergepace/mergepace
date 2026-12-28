package events

import "slices"

// byPerson are the kinds of events whose Agent is a person's login (#2592):
// the person who pressed a button on a page (or whose access key paused, as
// "<login> (access key)"), or who merged on the code host. "Delete my
// account" puts store.DeletedAccount in place of that login in these
// events, and only these: other kinds name agents, and an agent's name may
// be bare and equal someone's login, so they are left alone.
//
// This is the one place to say a kind names a person. The store saves the
// fact on each row (by_person) and finds a person's rows by it, so a new
// kind here needs no migration. internal/web's TestPageEventsByPerson fails
// when a page handler writes the signed-in login under a kind left out.
//
// The integration kinds are written by internal/web (its eventIntegration*
// constants), so they are spelled out here.
var byPerson = map[string]bool{
	LauncherAdded:          true,
	LauncherRemoved:        true,
	LauncherPaused:         true,
	LauncherResumed:        true,
	LauncherTested:         true,
	LauncherTierChanged:    true,
	LauncherRolesChanged:   true,
	LauncherRunsAsChanged:  true,
	LauncherRunsAsSeen:     true,
	LauncherSecretReplaced: true,
	LauncherAddressChanged: true,
	LauncherRebound:        true,
	LaunchBudgetChanged:    true,
	LaunchPaused:           true,
	LaunchResumed:          true,
	WorkerKeyMade:          true,
	WorkerKeyTwice:         true,
	PausedEverything:       true,
	ResumedEverything:      true,
	PauseUntilChanged:      true,
	AgentPaused:            true,
	AgentAccepted:          true,
	AwayStarted:            true,
	AwayEnded:              true,
	AgentForgotten:         true,
	MergeResumed:           true,
	CheckRequired:          true,
	AgentResumed:           true,
	RunStopped:             true,
	ModeChanged:            true,
	AgentMergedInHandOut:   true,
	TokenCancelledAll:      true,
	TokenCancelled:         true,
	UsageReportIgnored:     true,
	CIFixed:                true,
	BuilderAsked:           true,
	SettingChanged:         true,
	MergeRecorded:          true,
	MergeUndone:            true,
	TaskAccepted:           true,
	ProposalApplied:        true,
	ProposalSkipped:        true,
	ProposalDropped:        true,
	ReferenceMoved:         true,
	PRLandLabel:            true,
	OperatorFixed:          true, // a workspace admin who applied a suggestion, or operator.Team

	"integration_added":          true,
	"integration_changed":        true,
	"integration_removed":        true,
	"integration_secret_set":     true,
	"integration_secret_removed": true,
	"integration_tested":         true,
}

// ByPerson reports whether events of kind name a person's login in Agent.
func ByPerson(kind string) bool { return byPerson[kind] }

// ByPersonKinds returns the kinds ByPerson is true for, sorted: a copy the
// caller may change.
func ByPersonKinds() []string {
	out := make([]string, 0, len(byPerson))
	for k := range byPerson {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
