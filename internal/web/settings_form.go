package web

import (
	"container/list"
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/config"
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
	// own, so each field can say its default; BaseImproverDaily likewise.
	Base              settings.Settings
	BaseImproverDaily int
	// QAAddr is the app address the QA tester is told (qa_url, else the
	// deploy fact's); empty when there is none.
	QAAddr  string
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
	// The docs and release-notes settings in force ("More roles"): shown
	// from the saved settings over the server's.
	TeamDocsOn        bool
	TeamBranchUpdates bool           // "Merge main into an agent's pull request when only main moved"
	TeamConflicts     bool           // "Fix merge conflicts in agents' pull requests"
	TeamFolders       []folderChoice // the repository's top folders, to pick docs.watch from
	TeamFolderErr     string         // shown when the folders can't be read
	TeamDocsPaths     string         // the docs, comma separated
	TeamNotes         []teamChoice   // the release-notes picker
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
	// Digest is the "Daily digest" card (digest.go); nil when this server
	// has no digest webhook.
	Digest *digestSettings
	// Undo is the Saved line after a save (or the question of an undo),
	// shown at the top of the Rules page; nil when there is none.
	Undo *undoLine
	// Agents is "Which pull requests come from agents" (rules.go); nil
	// until renderRules fills it.
	Agents *agentsView
	// CIStatuses is Rules › Trusted CI statuses (rules_ci.go); nil until
	// renderRules fills it.
	CIStatuses *ciStatusesView
	// Principles is Rules › Principles (rulesprinciples.go); nil until
	// renderRules fills it.
	Principles *principlesView
	// AgentRules is Rules › Rules for agents (rulesagents.go); nil until
	// renderRules fills it.
	AgentRules *agentRulesView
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

// ShowPlanLabel says whether the Rules page shows "Issue label for plans":
// when the planner chosen makes plans, or when the last save was refused
// over the plan label (so the field to fix is never hidden).
func (f settingsForm) ShowPlanLabel() bool {
	return f.Planner == config.PlannerQuestionsAndPlans || f.Planner == config.PlannerAll ||
		settings.AboutPlanLabel(f.Problem) || settings.AboutPlanLabel(f.BarProblem)
}

// KeepPlanLabel says whether "Issue label for plans" stays shown whatever
// planner choice is picked: when the last save was refused over the plan
// label, so the field to fix is never hidden (app.css shows the planner's
// fields live for the choice picked).
func (f settingsForm) KeepPlanLabel() bool {
	return settings.AboutPlanLabel(f.Problem) || settings.AboutPlanLabel(f.BarProblem)
}

// folderChoice is one folder docs.watch may watch.
type folderChoice struct {
	Name, Value string
	Checked     bool
}

// teamChoice is one option of a picker.
type teamChoice struct {
	Value, Name string
	Picked      bool
}

// maxFolders caps the folders offered for docs.watch.
const maxFolders = 50

// topFolders are the first-level folders of folders, without dot-folders,
// sorted, at most maxFolders.
func topFolders(folders []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range folders {
		dir, _, _ := strings.Cut(p, "/")
		if dir == "" || strings.HasPrefix(dir, ".") || seen[dir] {
			continue
		}
		seen[dir] = true
		out = append(out, dir)
	}
	slices.Sort(out)
	if len(out) > maxFolders {
		out = out[:maxFolders]
	}
	return out
}

// fillTeam fills the "More roles" values from f's settings over the
// server's. Folders are read from the git host for admins only (through a
// cache), so docs.watch is picked, never typed; a saved entry that is no
// longer a folder stays listed, so a save doesn't drop it silently.
func (s *Server) fillTeam(ctx context.Context, repo string, f *settingsForm) {
	eff := f.Settings.Apply(s.Settings.Base)
	f.TeamConflicts = eff.ConflictsOn()
	f.TeamBranchUpdates = eff.BranchUpdatesOn()
	f.QAAddr, _, _ = s.qaAddressOf(ctx, repo, eff)
	f.TeamDocsOn = strings.EqualFold(strings.TrimSpace(eff.DocsTasks), "on")
	f.TeamDocsPaths = strings.Join(eff.Docs.Paths, ", ")
	f.TeamNotesPath = eff.ReleaseNotesPath
	cur := strings.ToLower(strings.TrimSpace(eff.ReleaseNotes))
	vals := slices.Clone(settings.ReleaseNotesChoices)
	if !slices.Contains(vals, cur) && cur != "" {
		vals = append(vals, cur) // a value set in the file stays listed
	}
	for _, v := range vals {
		f.TeamNotes = append(f.TeamNotes, teamChoice{Value: v, Name: settings.ReleaseNotesLabel(v), Picked: v == cur || (cur == "" && v == "off")})
	}
	var folders []string
	if f.CanEdit && !keptHost(ctx) && s.pickerSource(repo) != nil {
		// The same tree as the Rules pickers: read once per head.
		if t, ok := s.pickerTree(ctx, repo); ok {
			folders = topFolders(t.Folders)
		} else {
			f.TeamFolderErr = "Mergepace couldn't read this repository's folders just now. Reload the page to try again."
		}
	}
	picked := map[string]bool{}
	for _, w := range eff.Docs.Watch {
		picked[w] = true
	}
	for _, d := range folders {
		v := d + "/**"
		f.TeamFolders = append(f.TeamFolders, folderChoice{Name: d, Value: v, Checked: picked[v]})
		delete(picked, v)
	}
	for _, w := range eff.Docs.Watch {
		if picked[w] {
			f.TeamFolders = append(f.TeamFolders, folderChoice{Name: w, Value: w, Checked: true})
		}
	}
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

// teamFromForm reads the "More roles" fields into st, saving only what
// differs from the server's, so a later change on the server still reaches
// the repository; "off" is saved only where the server has it on. The
// server's docs folders are kept when none is picked (turn docs tasks off
// to stop them).
func (s *Server) teamFromForm(r *http.Request, st *settings.Settings) {
	base := s.Settings.Base
	// Conflict fixes: a box that matches the server's saves nothing.
	switch on := r.PostFormValue("conflicts") == "on"; {
	case on == base.ConflictsOn():
		st.Conflicts = ""
	case on:
		st.Conflicts = "on"
	default:
		st.Conflicts = "off"
	}
	switch on := r.PostFormValue("branch_updates") == "on"; {
	case on == base.BranchUpdatesOn():
		st.BranchUpdates = ""
	case on:
		st.BranchUpdates = "on"
	default:
		st.BranchUpdates = "off"
	}
	baseOn := strings.EqualFold(strings.TrimSpace(base.DocsTasks), "on")
	switch on := r.PostFormValue("docs_tasks") == "on"; {
	case on == baseOn:
		st.DocsTasks = ""
	case on:
		st.DocsTasks = "on"
	default:
		st.DocsTasks = "off"
	}
	if w := r.PostForm["docs_watch"]; !slices.Equal(w, base.Docs.Watch) {
		st.DocsWatch = w
	}
	if p := splitList(r.PostFormValue("docs_paths")); !slices.Equal(p, base.Docs.Paths) {
		st.DocsPaths = p
	}
	if n := strings.ToLower(strings.TrimSpace(r.PostFormValue("release_notes"))); n != strings.ToLower(strings.TrimSpace(base.ReleaseNotes)) && n != "" {
		st.ReleaseNotes = n
	}
	if p := strings.TrimSpace(r.PostFormValue("release_notes_path")); p != base.ReleaseNotesPath {
		st.ReleaseNotesPath = p
	}
}

// teamLooser is the "Looser:" lines for saving st's docs and release-notes
// settings over what the repository has now (none when st won't save
// anyway: Validate says why then).
func (s *Server) teamLooser(cur, st settings.Settings) []string {
	was := cur.Apply(s.Settings.Base)
	cur.DocsTasks, cur.DocsWatch, cur.DocsPaths = st.DocsTasks, st.DocsWatch, st.DocsPaths
	cur.ReleaseNotes, cur.ReleaseNotesPath = st.ReleaseNotes, st.ReleaseNotesPath
	cur = cur.Clean()
	if cur.Validate() != nil {
		return nil
	}
	return settings.TeamLooser(was, cur.Apply(s.Settings.Base))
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

// noFocusChoice is the first focus picker's choice that turns the focus
// order off even when the server sets one (Settings.NoFocus). It has a
// comma, which a focus label can't have, so it is never a real label.
const noFocusChoice = ",no-focus"

// noFocusText is what the no-focus choice says on the page.
const noFocusText = "No focus (ignore the default)"

// focusSlots builds the pickers for picked from the repository's labels. A
// picked label that no longer exists stays listed, so a save doesn't drop it
// silently. When serverFocus, the server sets a focus order: the first
// picker also offers noFocusChoice, and when noFocus it is the only picker,
// with that choice picked.
func focusSlots(picked, labels []string, serverFocus, noFocus bool) []focusSlot {
	if noFocus {
		picked = []string{noFocusChoice}
	}
	n := min(len(picked)+1, config.MaxFocus)
	if noFocus {
		n = 1
	}
	out := make([]focusSlot, n)
	for i := range out {
		out[i] = focusSlot{N: i + 1}
		if i < len(picked) {
			out[i].Picked = picked[i]
		}
		var opts []focusOption
		if i == 0 && (serverFocus || noFocus) {
			opts = append(opts, focusOption{noFocusChoice, noFocusText})
		}
		for _, l := range labels {
			opts = append(opts, focusOption{l, l})
		}
		if p := out[i].Picked; p != "" && p != noFocusChoice && !slices.Contains(labels, p) {
			opts = append(opts, focusOption{p, p})
		}
		out[i].Options = opts
	}
	return out
}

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

// labelFormValue reads a label field. The choice and "Type another name"
// send the same field name (the choice first), so the name typed, when
// there is one, is the last non-empty value and wins.
func labelFormValue(r *http.Request, name string) string {
	_ = r.ParseForm()
	vals := r.PostForm[name]
	if len(vals) == 0 {
		return ""
	}
	for i := len(vals) - 1; i >= 0; i-- {
		if strings.TrimSpace(vals[i]) != "" {
			return vals[i]
		}
	}
	return vals[0]
}

// focusFromForm reads the focus pickers: the labels picked, or noFocus when
// noFocusChoice was picked (the other pickers are then ignored).
func focusFromForm(values []string) (focus []string, noFocus bool) {
	if slices.Contains(values, noFocusChoice) {
		return nil, true
	}
	return values, false
}

// loadFocus fills the focus pickers, reading the repository's labels from
// the git host (admins only, where the pickers can be used) through
// s's label cache.
func (s *Server) loadFocus(ctx context.Context, repo string, f *settingsForm) {
	var labels []string
	if f.CanEdit && !keptHost(ctx) && s.pickerSource(repo) != nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		got, ok := s.pickerLabels(ctx, repo)
		if !ok {
			f.FocusNote = "Mergepace couldn't read this repository's labels just now. Reload the page to try again."
		}
		labels = got
		f.RepoLabels, f.LabelsOK = got, ok
	}
	f.FocusSlots = focusSlots(f.Focus, labels, len(s.Settings.Base.Tasks.Focus) > 0, f.NoFocus)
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
