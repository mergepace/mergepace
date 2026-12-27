package web

import (
	"container/list"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/settings"
)

// settingsForm is what the Settings page shows for one repository.
type settingsForm struct {
	settings.Settings
	Custom  bool // saved settings, not the defaults
	CanEdit bool
	Saved   bool
	Cleared bool
	Kept    bool // written to a database, so they survive a restart
	Loading bool // saved settings haven't been read yet
	// Moving: the repository's saved settings are still being moved to
	// levels (levelsMoving), so a save would be refused: the page says so
	// and draws the forms read-only until it's done.
	Moving bool
	// GivenUp: Mergepace gave up moving the repository's saved settings
	// (levelsGivenUp). They stay in force and a save is refused, so the
	// page draws read-only as for Moving (Moving is true too) and says so.
	GivenUp bool
	Default string
	// Base is what this server gives a repository with no settings of its
	// own, so each field can say its default.
	Base    settings.Settings
	Limits  settingsLimits
	Problem string // why the last save failed, shown on this form
	// APIUse is how much of the git host's API budget is used this hour
	// (admins only; empty otherwise).
	APIUse string
	// Looser are the "Looser:" lines of a save that wasn't made yet: the
	// page shows them first, with "Use it" (which sends Confirm back) and
	// "Cancel" (launch design, "The question label").
	Looser  []string
	Confirm string
	// ConfirmAction is the action "Use it" sends: "save" or "reset".
	ConfirmAction string
	// FocusSlots are the focus order's pickers, one for each label picked
	// and one more to add the next (at most config.MaxFocus).
	FocusSlots []focusSlot
	// FocusNote is shown when the repository's labels can't be read.
	FocusNote string
	// RepoLabels are the repository's labels for the label pickers;
	// LabelsOK is false when they weren't read (not an admin, no code
	// host, or the read failed): the fields are typed boxes then.
	RepoLabels []string
	LabelsOK   bool
	// The docs and release-notes settings in force, which the page's one Save
	// sends back as they are: they are changed on Agents.
	TeamDocsOn        bool
	TeamBranchUpdates bool     // "Merge main into an agent's pull request when only main moved"
	TeamConflicts     bool     // "Fix merge conflicts in agents' pull requests"
	TeamWatch         []string // docs.watch
	TeamDocsPaths     string   // the docs, comma separated
	TeamNotes         string   // release_notes
	TeamNotesPath     string
	// Version is the version of the hand-out settings the page was shown
	// with (handoutVersion), sent with the Rules page's Save: a save from
	// a page that is out of date saves nothing. Kept as sent while the
	// page shows changes not saved yet.
	Version string
	// Open shows "How work is handed out" unfolded (it has changes not
	// saved yet, or a problem).
	Open bool
	// The Rules page's Save/Discard bar (one for the whole page): why the
	// last Save saved nothing, or that it saved (BarUnchanged: nothing
	// changed).
	BarProblem             string
	BarSaved, BarUnchanged bool
	// Undo is the Saved line after a save (or the question of an undo),
	// shown at the top of the Rules page; nil when there is none.
	Undo *undoLine
	// Agents is "Which pull requests come from agents" (rules.go); nil
	// until renderRules fills it.
	Agents *agentsView
	// CIStatuses is Rules › Trusted CI statuses (rules_ci.go); nil until
	// renderRules fills it.
	CIStatuses *ciStatusesView
	// RerunNotAllowed is true while the code host last refused to re-run
	// main's failed jobs and the setting is on: the row says the setting
	// waits, with RerunGrantURL, where the permission is granted (#29).
	RerunNotAllowed bool
	// RerunSource is the value in force and where it comes from (#29).
	RerunSource   rerunSource
	RerunGrantURL string
	// OneAtATime is "One pull request at a time" (routing.one_at_a_time).
	OneAtATime *oneAtATimeView
	// TrainPause is why merge trains are paused, for Rules' merge train
	// part (trainPauseShown); "" when they aren't.
	TrainPause string
	// First is "Handed out first" (routing.first).
	First *firstView
}

// splitList reads a comma or line separated list.
func splitList(v string) []string {
	var out []string
	for _, e := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}

// focusSlot is one picker of the focus order: the label picked (or "") and
// the labels it can pick from.
type focusSlot struct {
	N       int
	Picked  string // the value picked
	Options []focusOption
}

// focusOption is one choice of a focus picker: the value sent on Save and the
// words shown.
type focusOption struct{ Value, Text string }

// labelField is one label field of the Rules page: a choice from the
// repository's labels when they could be read, else the typed box.
type labelField struct {
	Name, Label, Value string
	Required           bool
	Max                int
	Picker             bool
	Options            []labelOption
	Missing            bool   // Value isn't on the repository yet
	Empty              string // words for the empty choice (not Required)
	Disabled           bool
}

// labelOption is one label to pick; Selected when it is the saved one.
type labelOption struct {
	Name     string
	Selected bool
}

// LabelField builds the field name (the form name and id) for value. Not
// required, an empty value means the server's label, which empty says in
// words.
func (f settingsForm) LabelField(name, label, value string, required bool, empty string) labelField {
	lf := labelField{Name: name, Label: label, Value: value, Required: required, Max: f.Limits.MaxLabel, Empty: empty}
	if !f.LabelsOK {
		return lf
	}
	lf.Picker = true
	// Label names on a code host don't differ by case alone.
	lf.Missing = strings.TrimSpace(value) != ""
	for _, l := range f.RepoLabels {
		sel := strings.EqualFold(l, value)
		lf.Missing = lf.Missing && !sel
		lf.Options = append(lf.Options, labelOption{l, sel})
	}
	return lf
}

// Label cache: the Rules page lists a repository's labels for the focus
// and label pickers; they are read at most once per labelsTTL per
// repository (ui design, Pickers: "cached for 10 minutes"), and a failed
// read is retried after labelsFailTTL, so reloading soon tries again.
const (
	labelsTTL     = 10 * time.Minute
	labelsFailTTL = 5 * time.Second
	// maxLabelCaches caps the repositories with cached labels, in all;
	// past it the one used longest ago is dropped.
	maxLabelCaches = 1000
)

// labelCaches holds one listcache.Cache per repository, at most
// maxLabelCaches, dropping the one used longest ago, in constant time.
type labelCaches struct {
	mu    sync.Mutex
	byKey map[string]*list.Element // of *labelEntry
	order list.List                // used last in front
}

type labelEntry struct {
	key string // repository, lower case
	lc  *listcache.Cache
}

// get is the label cache for repo on s, made on first use with s's clock.
func (c *labelCaches) get(s *Server, repo string) *listcache.Cache {
	k := strings.ToLower(repo)
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.byKey[k]; el != nil {
		c.order.MoveToFront(el)
		return el.Value.(*labelEntry).lc
	}
	if c.byKey == nil {
		c.byKey = map[string]*list.Element{}
	}
	if len(c.byKey) >= maxLabelCaches {
		if el := c.order.Back(); el != nil {
			c.order.Remove(el)
			delete(c.byKey, el.Value.(*labelEntry).key)
		}
	}
	e := &labelEntry{key: k, lc: &listcache.Cache{TTL: labelsTTL, FailTTL: labelsFailTTL, Timeout: 10 * time.Second, Now: s.Now}}
	c.byKey[k] = c.order.PushFront(e)
	return e.lc
}

// RerunFailedOnMainOn is the box "Run main's failed jobs again once": off
// unless the settings in force say on (#29).
func (f *settingsForm) RerunFailedOnMainOn() bool {
	return f.Settings.RerunFailedOnMain != nil && *f.Settings.RerunFailedOnMain
}

// SkillsOnlyOn is the box "Only these skills": off unless the settings in
// force say on (#965).
func (f *settingsForm) SkillsOnlyOn() bool {
	return f.Settings.SkillsOnly != nil && *f.Settings.SkillsOnly
}

// FoldersFirstOn is the box "Hand out tasks in folders with nothing open
// first": on unless the settings in force say off (#6680).
func (f *settingsForm) FoldersFirstOn() bool {
	return f.Settings.FoldersFirst == nil || *f.Settings.FoldersFirst
}
