package config

import (
	"errors"
	"fmt"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/plaintext"
)

// Limits on the docs and release-notes settings.
const (
	MinReleaseEvery = 5   // fewest merges between release notes
	MaxReleaseEvery = 200 // most merges between release notes
	MaxDocsPaths    = 20  // entries in docs.paths, and in docs.watch
	maxDocsPath     = 200 // longest entry
)

// Limits on design.paths as the planner's text names it.
const (
	MaxDesignPaths = 10  // entries named
	maxDesignPath  = 200 // longest entry
)

// DefaultDesignPaths is design.paths when none is set.
var DefaultDesignPaths = []string{"docs/design/**"}

// DesignPaths is design.paths for the planner's text: the entries that are
// valid globs relative to the repository's root (each at most 200
// characters), the first 10, or DefaultDesignPaths when none is left.
func (c Config) DesignPaths() []string {
	var out []string
	for _, p := range c.Design.Paths {
		p = strings.TrimSpace(p)
		if p == "" || len(p) > maxDesignPath || !utf8.ValidString(p) || strings.IndexFunc(p, unicode.IsControl) >= 0 ||
			strings.ContainsAny(p, ",") || strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
			continue
		}
		if _, err := path.Match(p, ""); err != nil {
			continue
		}
		if out = append(out, p); len(out) == MaxDesignPaths {
			break
		}
	}
	if len(out) == 0 {
		return slices.Clone(DefaultDesignPaths)
	}
	return out
}

// ConflictsOn reports whether a builder is started for an agent's pull
// request that conflicts with the default branch: conflicts is "on" or not
// set. Anything else Mergepace can't read counts as off (fail closed).
func (c Config) ConflictsOn() bool {
	v := strings.ToLower(strings.TrimSpace(c.Conflicts))
	return v == "" || v == "on"
}

// BranchUpdatesOn reports whether Mergepace may merge the default branch
// into an agent's pull request itself: branch_updates is "on" or not set,
// the default (owner, 2027-01-01). Anything else, or a value it can't
// read, counts as off (fail closed).
func (c Config) BranchUpdatesOn() bool {
	v := strings.ToLower(strings.TrimSpace(c.BranchUpdates))
	return v == "" || v == "on"
}

// BranchUpdatesDefault reports whether branch_updates is on only because
// nobody set it: it then waits until the repository was told
// (internal/newdefaults).
func (c Config) BranchUpdatesDefault() bool {
	return strings.TrimSpace(c.BranchUpdates) == ""
}

// Train is merge.train, merge.train_size and merge.trains_at_once.
type Train struct {
	// Mode is TrainAuto (the default; "" is not set, the same) or
	// TrainOff.
	Mode string
	// Size is the most pull requests in one train: MinTrainSize to
	// MaxTrainSize; 0 is not set, DefaultTrainSize.
	Size int
	// AtOnce is merge.trains_at_once, how many trains may run at once,
	// each built on the one under it (#1170): TrainsAtOnceAuto ("" is not
	// set, the same) or "1" to "4" (MaxTrainsAtOnce).
	AtOnce string
}

// merge.train's values and merge.train_size's range.
const (
	TrainAuto        = "auto"
	TrainOff         = "off"
	DefaultTrainSize = 6
	MinTrainSize     = 2
	MaxTrainSize     = 20
	// TrainsAtOnceAuto is merge.trains_at_once's default: at most
	// AutoTrainsAtOnce trains at once.
	TrainsAtOnceAuto = "auto"
	AutoTrainsAtOnce = 2
	MaxTrainsAtOnce  = 4
)

// TrainKeys are the settings readTrain reads from the file: not fields the
// YAML decoder sees (Config.Train is yaml:"-"), so anything that lists the
// file's settings (the settings page check) adds them by name.
var TrainKeys = []string{"merge.train", "merge.train_size", "merge.trains_at_once"}

// TrainOn reports whether merge.train lets Mergepace build trains (while
// the code host's queue is off): it is auto, or not set, and
// merge.train_size can be read. Anything else counts as off (fail closed).
func (c Config) TrainOn() bool {
	m := strings.ToLower(strings.TrimSpace(c.Train.Mode))
	return (m == "" || m == TrainAuto) && TrainSizeError(c.Train.Size) == nil
}

// TrainSize is merge.train_size in force: DefaultTrainSize when not set.
// Only meaningful while TrainOn.
func (c Config) TrainSize() int {
	if c.Train.Size == 0 {
		return DefaultTrainSize
	}
	return c.Train.Size
}

// TrainSizeError says what to do with a merge.train_size outside
// MinTrainSize to MaxTrainSize; nil for one in range or 0 (not set).
func TrainSizeError(n int) error {
	if n == 0 || n >= MinTrainSize && n <= MaxTrainSize {
		return nil
	}
	return fmt.Errorf("merge.train_size must be from %d to %d, not %d: write a number in that range, or leave it out for %d", MinTrainSize, MaxTrainSize, n, DefaultTrainSize)
}

// TrainsAtOnce is merge.trains_at_once in force: AutoTrainsAtOnce when
// auto or not set, else its number. A value that can't be read counts as 1
// (one train at a time, as before #1170): more trains only use more test
// machines, so the fewest is the safe reading.
func (c Config) TrainsAtOnce() int {
	return TrainsAtOnceOf(c.Train.AtOnce)
}

// TrainsAtOnceOf is merge.trains_at_once value v as a number of trains, as
// Config.TrainsAtOnce reads it.
func TrainsAtOnceOf(v string) int {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || v == TrainsAtOnceAuto {
		return AutoTrainsAtOnce
	}
	if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= MaxTrainsAtOnce {
		return n
	}
	return 1
}

// TrainsAtOnceValues are merge.trains_at_once's values, fewest trains
// first: auto stands for AutoTrainsAtOnce, and sits before that number.
var TrainsAtOnceValues = []string{"1", TrainsAtOnceAuto, "2", "3", "4"}

// TrainsAtOnceError says what to do with a merge.trains_at_once that isn't
// one of TrainsAtOnceValues; nil for one of them or "" (not set).
func TrainsAtOnceError(v string) error {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || slices.Contains(TrainsAtOnceValues, v) {
		return nil
	}
	return fmt.Errorf("merge.trains_at_once must be auto or a whole number from 1 to %d, not %q: write one of those, or leave it out for auto", MaxTrainsAtOnce, v)
}

// trainKeys are merge.train and merge.train_size as the file writes them,
// and the "not found" errors the strict decode gives for them (they aren't
// fields of mergerule.Policy), so those, and only those, are dropped.
type trainKeys struct {
	mode, size, atOnce *yaml.Node
	known              map[string]bool
}

// readTrain finds merge.train and merge.train_size in b. A file it can't
// read gives none: the strict decode says what is wrong.
func readTrain(b []byte) trainKeys {
	t := trainKeys{known: map[string]bool{}}
	var doc yaml.Node
	if yaml.Unmarshal(b, &doc) != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return t
	}
	top := doc.Content[0].Content
	policy := reflect.TypeOf(mergerule.Policy{}).String()
	for i := 0; i+1 < len(top); i += 2 {
		if top[i].Value != "merge" || top[i+1].Kind != yaml.MappingNode {
			continue
		}
		m := top[i+1].Content
		for j := 0; j+1 < len(m); j += 2 {
			switch k := m[j]; k.Value {
			case "train":
				t.mode = m[j+1]
			case "train_size":
				t.size = m[j+1]
			case "trains_at_once":
				t.atOnce = m[j+1]
			default:
				continue
			}
			t.known[fmt.Sprintf("line %d: field %s not found in type %s", m[j].Line, m[j].Value, policy)] = true
		}
	}
	return t
}

// apply puts the keys read over c, refusing values that aren't the right
// kind with what to write instead.
func (t trainKeys) apply(c *Config) error {
	if t.mode != nil {
		if t.mode.Kind != yaml.ScalarNode {
			return fmt.Errorf("line %d: merge.train must be auto or off", t.mode.Line)
		}
		c.Train.Mode = strings.ToLower(strings.TrimSpace(t.mode.Value))
	}
	if t.size != nil {
		var n int
		if t.size.Decode(&n) != nil {
			return fmt.Errorf("line %d: merge.train_size must be a whole number from %d to %d", t.size.Line, MinTrainSize, MaxTrainSize)
		}
		c.Train.Size = n
	}
	if t.atOnce != nil {
		if t.atOnce.Kind != yaml.ScalarNode {
			return fmt.Errorf("line %d: merge.trains_at_once must be auto or a whole number from 1 to %d", t.atOnce.Line, MaxTrainsAtOnce)
		}
		c.Train.AtOnce = strings.ToLower(strings.TrimSpace(t.atOnce.Value))
	}
	return nil
}

// drop is err without the strict decode's errors for the train keys; nil
// when nothing else is left.
func (t trainKeys) drop(err error) error {
	var te *yaml.TypeError
	if len(t.known) == 0 || !errors.As(err, &te) {
		return err
	}
	var rest []string
	for _, e := range te.Errors {
		if !t.known[e] {
			rest = append(rest, e)
		}
	}
	if len(rest) == 0 {
		return nil
	}
	return &yaml.TypeError{Errors: rest}
}

// DocsTasksOn reports whether docs tasks are made: docs_tasks is "on" and
// docs.watch and docs.paths are set and readable. Anything else is off.
func (c Config) DocsTasksOn() bool {
	return strings.EqualFold(strings.TrimSpace(c.DocsTasks), "on") && len(c.Docs.Watch) > 0 && len(c.Docs.Paths) > 0 &&
		badDocsPaths(c.Docs.Watch) == "" && badDocsPaths(c.Docs.Paths) == ""
}

// releaseEvery reads "every_N_merges".
var releaseEvery = regexp.MustCompile(`^every_([0-9]{1,3})_merges$`)

// ReleaseNotesEvery reads release_notes: weekly, or every merges (N), or
// off (on false) for "off" and any value Mergepace can't read.
func (c Config) ReleaseNotesEvery() (weekly bool, every int, on bool) {
	v := strings.ToLower(strings.TrimSpace(c.ReleaseNotes))
	if v == "weekly" {
		return true, 0, c.releaseNotesPathOK()
	}
	if m := releaseEvery.FindStringSubmatch(v); m != nil {
		n := 0
		fmt.Sscan(m[1], &n)
		if n >= MinReleaseEvery && n <= MaxReleaseEvery {
			return false, n, c.releaseNotesPathOK()
		}
	}
	return false, 0, false
}

func (c Config) releaseNotesPathOK() bool {
	return badDocsPaths([]string{c.ReleaseNotesPath}) == "" && !strings.ContainsAny(c.ReleaseNotesPath, "*?[")
}

// badDocsPaths says what is wrong with a list of docs paths, or "".
func badDocsPaths(list []string) string {
	if len(list) > MaxDocsPaths {
		return fmt.Sprintf("at most %d paths", MaxDocsPaths)
	}
	for _, p := range list {
		t := strings.TrimSpace(p)
		if t == "" || len(t) > maxDocsPath || !utf8.ValidString(t) || strings.IndexFunc(t, unicode.IsControl) >= 0 ||
			strings.HasPrefix(t, "/") || strings.Contains(t, "..") {
			return fmt.Sprintf("paths of 1 to %d characters, relative to the repository's root (like docs/**)", maxDocsPath)
		}
	}
	return ""
}

// validateTeamTasks checks docs_tasks, docs, release_notes and
// release_notes_path, saying what to write instead.
func (c Config) validateTeamTasks() error {
	switch strings.ToLower(strings.TrimSpace(c.Conflicts)) {
	case "", "on", "off":
	default:
		return fmt.Errorf("conflicts must be on or off, not %q", c.Conflicts)
	}
	switch strings.ToLower(strings.TrimSpace(c.BranchUpdates)) {
	case "", "on", "off":
	default:
		return fmt.Errorf("branch_updates must be on or off, not %q", c.BranchUpdates)
	}
	switch strings.ToLower(strings.TrimSpace(c.DocsTasks)) {
	case "", "on", "off":
	default:
		return fmt.Errorf("docs_tasks must be on or off, not %q", c.DocsTasks)
	}
	switch strings.ToLower(strings.TrimSpace(c.Train.Mode)) {
	case "", TrainAuto, TrainOff:
	default:
		return fmt.Errorf("merge.train must be auto or off, not %q", c.Train.Mode)
	}
	if err := TrainSizeError(c.Train.Size); err != nil {
		return err
	}
	if err := TrainsAtOnceError(c.Train.AtOnce); err != nil {
		return err
	}
	if why := badDocsPaths(c.Docs.Paths); why != "" {
		return fmt.Errorf("docs.paths takes %s", why)
	}
	if why := badDocsPaths(c.Docs.Watch); why != "" {
		return fmt.Errorf("docs.watch takes %s", why)
	}
	if v := strings.ToLower(strings.TrimSpace(c.ReleaseNotes)); v != "" && v != "off" {
		if _, _, on := c.ReleaseNotesEvery(); !on {
			if !c.releaseNotesPathOK() {
				return fmt.Errorf("release_notes_path must be one file, like %s", DefaultReleaseNotesPath)
			}
			return fmt.Errorf("release_notes must be off, weekly or every_N_merges with N from %d to %d (like every_20_merges), not %q",
				MinReleaseEvery, MaxReleaseEvery, c.ReleaseNotes)
		}
	}
	return nil
}

// DefaultQuestionLabel is the question label when none is set, and what a
// value Mergepace can't read counts as (launch design, "The question
// label").
const DefaultQuestionLabel = "needs-answer"

// DefaultPlanLabel is the plan label when none is set, and what a value
// Mergepace can't read counts as (launch design, "The planner role").
const DefaultPlanLabel = "plan"

// MaxQuestionLabel is the longest question label: GitHub's limit for a
// label name.
const MaxQuestionLabel = 50

// BadQuestionLabel reports a question label that can't be used: empty,
// longer than MaxQuestionLabel characters, with a comma or a control
// character, or not valid text.
func BadQuestionLabel(l string) bool {
	if l == "" || !utf8.ValidString(l) || utf8.RuneCountInString(l) > MaxQuestionLabel || strings.Contains(l, ",") {
		return true
	}
	return strings.IndexFunc(l, unicode.IsControl) >= 0
}

// hiddenLabel is the error for a label in .mergepace.yml holding a
// character plaintext.Label refuses (control or format characters, line
// separators, invisible fillers): it can't be read, so the file is bad
// config, as any other value that can't be used.
const hiddenLabel = "%s has an invisible or control character in it; type the label again"

// MaxAgentLabels is how many labels agents.labels can list.
const MaxAgentLabels = 20

// validateAgentLabels checks agents.labels: at most MaxAgentLabels
// different labels of 1 to 50 characters, without commas, none of them
// the task label (every task would count as taken).
func (c Config) validateAgentLabels() error {
	f := c.Agents.Labels
	if len(f) > MaxAgentLabels {
		return fmt.Errorf("agents.labels can have at most %d labels", MaxAgentLabels)
	}
	for i, l := range f {
		if strings.TrimSpace(l) == "" || len([]rune(l)) > MaxQuestionLabel || strings.Contains(l, ",") {
			return fmt.Errorf("agents.labels labels must be 1 to %d characters, without commas", MaxQuestionLabel)
		}
		if !plaintext.Label(l) {
			return fmt.Errorf(hiddenLabel, "an agents.labels label")
		}
		if strings.EqualFold(strings.TrimSpace(l), strings.TrimSpace(c.Tasks.Label)) {
			return fmt.Errorf("agents.labels can't list the task label %q: every task would count as taken. List only the labels that start another agent", l)
		}
		for _, o := range f[:i] {
			if strings.EqualFold(o, l) {
				return fmt.Errorf("agents.labels lists %q twice", l)
			}
		}
	}
	return nil
}

// MaxFirst is the most tasks routing.first can list, and MaxFirstDays how
// far ahead each one can end.
const (
	MaxFirst     = 10
	MaxFirstDays = 7
)

// FirstTask is one task of routing.first: its ref ("#12", or another
// tracker's own ref) and when it stops being handed out first.
type FirstTask struct {
	Ref   string    `json:"ref"`
	Until time.Time `json:"until"`
}

// NormalFirstRef is ref as routing.first keeps it: trimmed, and a bare
// number ("12") written as "#12".
func NormalFirstRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref != "" && strings.Trim(ref, "0123456789") == "" {
		return "#" + ref
	}
	return ref
}

// FirstRefError says in plain words what is wrong with a task ref for
// routing.first (as NormalFirstRef wrote it), or nil: "#" and digits, or a
// letter and then letters, digits, "-", "_" or "." (up to 50 characters, the
// refs other trackers use), as one ref in the task source.
func FirstRefError(ref string) error {
	if ref == "" || len(ref) > 50 || !utf8.ValidString(ref) {
		return errors.New("write a task number like 12, or another tracker's ID like LIN-482")
	}
	digits := strings.HasPrefix(ref, "#") && len(ref) > 1 && strings.Trim(ref[1:], "0123456789") == ""
	if digits {
		return nil
	}
	for i, r := range ref {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && (r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == ':')
		if !ok {
			return errors.New("write a task number like 12, or another tracker's ID like LIN-482")
		}
	}
	return nil
}

// ActiveFirst is the tasks of list still handed out first at now: not ended,
// and not ending more than MaxFirstDays ahead (a longer one can't have been
// saved by Mergepace: it is ignored, the strict way), at most MaxFirst, in
// list order.
func ActiveFirst(list []FirstTask, now time.Time) []FirstTask {
	var out []FirstTask
	for _, f := range list {
		if !f.Until.After(now) || f.Until.After(now.Add(MaxFirstDays*24*time.Hour+time.Minute)) || FirstRefError(f.Ref) != nil {
			continue
		}
		if len(out) == MaxFirst {
			break
		}
		out = append(out, f)
	}
	return out
}

// FirstError says in plain words what is wrong with list as routing.first
// saved at now, or nil: at most MaxFirst tasks, each a ref FirstRefError
// accepts and none twice, each ending after now and at most MaxFirstDays
// ahead.
func FirstError(list []FirstTask, now time.Time) error {
	if len(list) > MaxFirst {
		return fmt.Errorf("at most %d tasks can be handed out first. Remove one, then add this one", MaxFirst)
	}
	for i, f := range list {
		if err := FirstRefError(f.Ref); err != nil {
			return err
		}
		for _, o := range list[:i] {
			if strings.EqualFold(o.Ref, f.Ref) {
				return fmt.Errorf("%s is already handed out first", f.Ref)
			}
		}
		if !f.Until.After(now) || f.Until.After(now.Add(MaxFirstDays*24*time.Hour+time.Minute)) {
			return fmt.Errorf("a task can be handed out first for at most %d days", MaxFirstDays)
		}
	}
	return nil
}

// FoldersFirstOn reports whether routing.folders_first is on: not set is on
// (today's order), and only an explicit false turns it off.
func (c Config) FoldersFirstOn() bool {
	return c.Routing.FoldersFirst == nil || *c.Routing.FoldersFirst
}

// MaxOneAtATime is the most entries routing.one_at_a_time can list.
const MaxOneAtATime = 50

// OneAtATimeError says in plain words what is wrong with list as
// routing.one_at_a_time, or nil when it can be used: at most MaxOneAtATime
// entries, each one file or glob of at most mergerule.MaxPattern
// characters, relative to the repository (no leading "/", no ".."),
// without spaces, commas or hidden characters, and none twice.
func OneAtATimeError(list []string) error {
	if len(list) > MaxOneAtATime {
		return fmt.Errorf("at most %d files can be handed out one at a time. Remove some, then save", MaxOneAtATime)
	}
	for i, p := range list {
		if msg := badOneAtATime(p); msg != "" {
			return errors.New(msg)
		}
		for _, q := range list[:i] {
			if q == p {
				return fmt.Errorf("%q is listed twice. Remove one, then save", p)
			}
		}
	}
	return nil
}

// badOneAtATime says what is wrong with one entry of routing.one_at_a_time,
// or "" when it can be used.
func badOneAtATime(p string) string {
	short := p
	if r := []rune(short); len(r) > 40 {
		short = string(r[:40])
	}
	switch {
	case p == "" || strings.ContainsAny(p, " ,\t\r\n"):
		return "write one file or glob per line, without spaces or commas"
	case len(p) > mergerule.MaxPattern || !utf8.ValidString(p):
		return fmt.Sprintf("a file or glob can be at most %d characters. Shorten the one starting %q", mergerule.MaxPattern, short)
	case strings.IndexFunc(p, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0:
		return fmt.Sprintf("remove the hidden characters from the one starting %q", short)
	case strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") || strings.Contains(p, "/../") || strings.HasSuffix(p, "/.."):
		return fmt.Sprintf("give %q from the top of the repository, without a leading / or ..", short)
	}
	return ""
}

// MaxFocus is how many focus labels a repository can set.
const MaxFocus = 10

// validateFocus checks tasks.focus: at most MaxFocus different labels of 1
// to 50 characters, without commas.
func (c Config) validateFocus() error {
	f := c.Tasks.Focus
	if len(f) > MaxFocus {
		return fmt.Errorf("tasks.focus can have at most %d labels", MaxFocus)
	}
	for i, l := range f {
		if strings.TrimSpace(l) == "" || len([]rune(l)) > MaxQuestionLabel || strings.Contains(l, ",") {
			return fmt.Errorf("tasks.focus labels must be 1 to %d characters, without commas", MaxQuestionLabel)
		}
		if !plaintext.Label(l) {
			return fmt.Errorf(hiddenLabel, "a tasks.focus label")
		}
		for _, o := range f[:i] {
			if strings.EqualFold(o, l) {
				return fmt.Errorf("tasks.focus lists %q twice", l)
			}
		}
	}
	return nil
}

// validateQuestionLabel checks tasks.question_label and tasks.plan_label:
// each 1 to 50 characters, different from the task, urgent, strong and
// light labels and from each other; and that none of these labels holds a
// hidden character (plainLabel).
func (c Config) validateQuestionLabel() error {
	t := c.Tasks
	if BadQuestionLabel(t.QuestionLabel) {
		return fmt.Errorf("tasks.question_label must be 1 to %d characters, without commas", MaxQuestionLabel)
	}
	if BadQuestionLabel(t.PlanLabel) {
		return fmt.Errorf("tasks.plan_label must be 1 to %d characters, without commas", MaxQuestionLabel)
	}
	for _, o := range []struct{ name, label string }{
		{"tasks.label", t.Label}, {"tasks.urgent_label", t.UrgentLabel},
		{"tasks.strong_label", t.StrongLabel}, {"tasks.light_label", t.LightLabel},
		{"tasks.question_label", t.QuestionLabel}, {"tasks.plan_label", t.PlanLabel},
	} {
		if !plaintext.Label(o.label) {
			return fmt.Errorf(hiddenLabel, o.name)
		}
	}
	for _, o := range []struct{ name, label string }{
		{"tasks.label", t.Label}, {"tasks.urgent_label", t.UrgentLabel},
		{"tasks.strong_label", t.StrongLabel}, {"tasks.light_label", t.LightLabel},
	} {
		if o.label == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(o.label), t.QuestionLabel) {
			return fmt.Errorf("tasks.question_label must differ from %s", o.name)
		}
		if strings.EqualFold(strings.TrimSpace(o.label), t.PlanLabel) {
			return fmt.Errorf("tasks.plan_label must differ from %s; set tasks.plan_label to another label", o.name)
		}
	}
	if strings.EqualFold(t.QuestionLabel, t.PlanLabel) {
		return errors.New("tasks.plan_label must differ from tasks.question_label")
	}
	return nil
}
