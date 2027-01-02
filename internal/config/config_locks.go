package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/plaintext"
)

// Lock modes under lock: (docs/design/projects, "Locks").
const (
	// LockOpen lets lower levels set their own value (the default).
	LockOpen = "open"
	// LockLocked stops lower levels changing the server's value.
	LockLocked = "locked"
	// LockStricter lets lower levels change it only in the setting's
	// stricter direction; only for settings that have one.
	LockStricter = "stricter"
)

// LockSettings are the settings lock: takes besides merge, in the order of
// the design's file, each with whether it has a stricter direction (so
// "stricter" is allowed on it).
var LockSettings = []struct {
	Name     string
	Stricter bool
}{
	{"label", false},
	{"sources", false},
	{"agents", true},
	{"aim_hours", false},
	{"claim_minutes", false},
	{"instructions", false},
	{"risky_files", true},
	{"reviewers", true},
	{"agent_detection", true},
	{"launchers", false},
	{"start_budget", true},
	{"starts_paused", true},
	{"agent_rules", false},
	{"references", false},
	// kinds: they add up, as rules for agents do, so a lock only stops a
	// lower level adding or changing one (docs/design/kinds).
	{"kinds", false},
	{"mode", true},
	{"routing.one_at_a_time", true},
	{"routing.folders_first", true},
	// skills_only: on is stricter (only the skills in force).
	{"skills_only", true},
	// tasks.planner_tasks: the planner writing its own tasks is stricter
	// than Mergepace writing them in a task source.
	{"tasks.planner_tasks", true},
	// prompts.about_code: off is stricter (agents are sent less).
	{"prompts.about_code", true},
	// save_work: off is stricter (nothing is pushed to the repository).
	{"save_work", true},
	// leftover_branches: off is stricter, then a longer wait (less is
	// deleted from the repository).
	{"leftover_branches", true},
	// ci.rerun_failed_on_main: off is stricter (the re-run writes to the
	// repository's CI).
	{"ci.rerun_failed_on_main", true},
	// suggestions.apply: ask is stricter, then auto, then try;
	// suggestions.ranges: a narrower range is stricter (learning design,
	// "Settings").
	{"suggestions.apply", true},
	{"suggestions.ranges", true},
	{"ci.trusted_statuses", true},
	// merge.train: off is stricter (a train writes branches to the
	// repository). merge.train_size has no stricter direction (#5914).
	{"merge.train", true},
	{"merge.train_size", false},
	// merge.trains_at_once: fewer is stricter (more trains take more test
	// machines; never more pull requests the rules allow).
	{"merge.trains_at_once", true},
	// recovery.mode: off is stricter, then tell, then fix (fix acts);
	// recovery.helper and recovery.after_minutes have no stricter
	// direction; fewer actions a day or checks a month is stricter.
	{"recovery.mode", true},
	{"recovery.helper", false},
	{"recovery.after_minutes", false},
	{"recovery.actions_a_day", true},
	{"recovery.checks_a_month", true},
}

// lockNames are the keys lock: takes, as the refusal of an unknown one
// lists them: the settings, then merge.
func lockNames() []string {
	var out []string
	for _, s := range LockSettings {
		out = append(out, s.Name)
	}
	return append(out, "merge")
}

// Lock is lock: in the server's file. Its own UnmarshalYAML and
// MarshalYAML read and write it, so its fields have no keys of their own
// (yaml:"-"): lock.merge.mode, lock.merge.floor and lock.<setting>.mode are
// the file's keys.
type Lock struct {
	// Merge is lock.merge: its mode and, with LockStricter, the floor.
	Merge MergeLock `yaml:"-"`
	// Modes are the other settings' modes, by name (LockSettings); a
	// setting left out is LockOpen.
	Modes map[string]string `yaml:"-"`
}

// MergeLock is lock.merge.
type MergeLock struct {
	// Mode is LockOpen, LockLocked or LockStricter.
	Mode string
	// Floor is decided with every repository's rules when Mode is
	// LockStricter (the server's minimum).
	Floor mergerule.Policy
}

// DefaultFloor is the server's minimum every server has unless its file
// turns it off: failing tests block every merge (owner, 2026-10-31).
func DefaultFloor() mergerule.Policy {
	return mergerule.Policy{
		Rules: []mergerule.Rule{{
			Name: "Tests not passing",
			When: mergerule.Cond{CI: mergerule.NotPassing},
			Then: mergerule.Outcome{Kind: mergerule.Never},
		}},
		Default: mergerule.Outcome{Kind: mergerule.AgentMerges},
	}
}

// DefaultLock is lock: when the file has none: merge only stricter with
// DefaultFloor, everything else open.
func DefaultLock() Lock {
	return Lock{Merge: MergeLock{Mode: LockStricter, Floor: DefaultFloor()}}
}

// Mode is the lock mode of setting name: LockOpen when it isn't set, except
// merge, which is LockStricter (the default floor) unless set: settings
// built without Default never lose the floor.
func (l Lock) Mode(name string) string {
	if name == "merge" {
		if l.Merge.Mode == "" {
			return LockStricter
		}
		return l.Merge.Mode
	}
	if m := l.Modes[name]; m != "" {
		return m
	}
	return LockOpen
}

// MergeFloor is the server's set of rules decided with every repository's
// own, and the words that name it in a decision ("Line 1 (Tests not
// passing), from this server's minimum"). With lock.merge locked, until
// levels apply the lock (projects design, build step 6), the server's own
// merge rules (serverRules) are that set, so locking is never looser than
// the minimum. ok is false when lock.merge is open.
func (l Lock) MergeFloor(serverRules mergerule.Policy) (p mergerule.Policy, level string, ok bool) {
	switch l.Mode("merge") {
	case LockStricter:
		f := l.Merge.Floor
		if len(f.Rules) == 0 && f.Default.Kind == "" {
			f = DefaultFloor() // not set (a Lock built without DefaultLock)
		}
		return f, "this server's minimum", true
	case LockLocked:
		return serverRules, "this server's rules", true
	}
	return mergerule.Policy{}, "", false
}

// UnmarshalYAML reads lock:. A section without merge keeps the default
// floor; an unknown setting, field or mode is refused, saying what is
// known (as KnownFields does for the rest of the file).
func (l *Lock) UnmarshalYAML(n *yaml.Node) error {
	*l = DefaultLock()
	if n.Kind != yaml.MappingNode {
		if n.Tag == "!!null" {
			return nil // "lock:" with nothing under it
		}
		return fmt.Errorf("line %d: lock must list settings, e.g. merge: {mode: stricter}", n.Line)
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		name := k.Value
		stricter, known := false, name == "merge"
		if known {
			stricter = true
		}
		for _, s := range LockSettings {
			if s.Name == name {
				stricter, known = s.Stricter, true
			}
		}
		if !known {
			return fmt.Errorf("line %d: Unknown setting under lock: %q. Known settings: %s", k.Line, name, strings.Join(lockNames(), ", "))
		}
		if seen[name] {
			return fmt.Errorf("line %d: lock names %s twice: keep one", k.Line, name)
		}
		seen[name] = true
		mode, floor, err := readLockEntry(name, v, stricter)
		if err != nil {
			return err
		}
		if name != "merge" {
			if l.Modes == nil {
				l.Modes = map[string]string{}
			}
			l.Modes[name] = mode
			continue
		}
		l.Merge = MergeLock{Mode: mode}
		switch {
		case floor != nil:
			l.Merge.Floor = *floor
		case mode == LockStricter:
			l.Merge.Floor = DefaultFloor() // "only stricter" without a floor keeps the default one
		}
	}
	return nil
}

// readLockEntry reads lock.<name>: {mode: …}, and for merge its floor.
func readLockEntry(name string, v *yaml.Node, stricter bool) (string, *mergerule.Policy, error) {
	modes := "open or locked"
	if stricter {
		modes = "open, locked or stricter"
	}
	if v.Kind != yaml.MappingNode {
		return "", nil, fmt.Errorf("line %d: lock.%s must be written {mode: open}; its mode can be %s", v.Line, name, modes)
	}
	mode := ""
	var floor *mergerule.Policy
	for i := 0; i+1 < len(v.Content); i += 2 {
		k, x := v.Content[i], v.Content[i+1]
		switch {
		case k.Value == "mode":
			if x.Kind != yaml.ScalarNode {
				return "", nil, fmt.Errorf("line %d: lock.%s.mode can be %s", x.Line, name, modes)
			}
			mode = x.Value
		case k.Value == "floor" && name == "merge":
			p, err := readFloor(x)
			if err != nil {
				return "", nil, err
			}
			floor = &p
		default:
			fields := "mode"
			if name == "merge" {
				fields = "mode, floor"
			}
			return "", nil, fmt.Errorf("line %d: Unknown field under lock.%s: %q. Known fields: %s", k.Line, name, k.Value, fields)
		}
	}
	switch mode {
	case LockOpen, LockLocked:
	case LockStricter:
		if !stricter {
			return "", nil, fmt.Errorf("line %d: lock.%s can be open or locked.", v.Line, name)
		}
	case "":
		return "", nil, fmt.Errorf("line %d: lock.%s needs a mode: %s", v.Line, name, modes)
	default:
		return "", nil, fmt.Errorf("line %d: lock.%s.mode is %q: it can be %s", v.Line, name, mode, modes)
	}
	if floor != nil && mode != LockStricter {
		return "", nil, fmt.Errorf("line %d: lock.merge.floor is used only with mode: stricter. Set mode: stricter, or remove the floor", v.Line)
	}
	return mode, floor, nil
}

// readFloor reads lock.merge.floor as merge rules, refusing unknown fields
// as the rest of the file does: a typo in a condition would otherwise leave
// it out and match everything. A preset isn't a floor (presets are a
// repository's whole rules); the floor names its own lines and default,
// and may turn agent_checks on (#154): every repository below then needs
// agent checks to pass, as the floor's own set is decided with each. It
// may list needs_no_tests (#3361): a pull request no check ran on then
// passes the floor only when the floor's own list covers it, so a level
// below can only use those patterns or fewer (with none, as in
// DefaultFloor, no repository can use "Needs no tests").
func readFloor(n *yaml.Node) (mergerule.Policy, error) {
	b, err := yaml.Marshal(n)
	if err != nil {
		return mergerule.Policy{}, fmt.Errorf("line %d: lock.merge.floor can't be read: %w", n.Line, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var p mergerule.Policy
	if err := dec.Decode(&p); err != nil && !errors.Is(err, io.EOF) {
		return p, fmt.Errorf("line %d: lock.merge.floor: %w", n.Line, err)
	}
	if p.Preset != "" || p.Review != (mergerule.Review{}) || len(p.Reviewers) > 0 || p.MaxPerHour != 0 || p.StopAfterBreak != "" || p.FreshBase != nil || p.ApprovalCarriesOver != nil || p.AutoRevert != nil || p.Queue != "" {
		return p, fmt.Errorf("line %d: lock.merge.floor takes only rules, default, agent_checks and needs_no_tests", n.Line)
	}
	if p.Default.Kind == "" {
		return p, fmt.Errorf("line %d: lock.merge.floor needs a default, e.g. default: {kind: agent_merges}", n.Line)
	}
	p = p.Normalize()
	if err := p.Validate(); err != nil {
		return p, fmt.Errorf("line %d: lock.merge.floor: %w", n.Line, err)
	}
	return p, nil
}

// MarshalYAML writes l as the file says it, so the server's settings shown
// on a page read back the same: merge with its floor (only when stricter),
// then each setting that isn't open.
func (l Lock) MarshalYAML() (any, error) {
	type entry struct {
		Mode  string            `yaml:"mode"`
		Floor *mergerule.Policy `yaml:"floor,omitempty"`
	}
	n := &yaml.Node{Kind: yaml.MappingNode}
	add := func(name string, e entry) error {
		var v yaml.Node
		if err := v.Encode(e); err != nil {
			return err
		}
		n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: name}, &v)
		return nil
	}
	m := entry{Mode: l.Mode("merge")}
	if f, _, ok := l.MergeFloor(mergerule.Policy{}); ok && m.Mode == LockStricter {
		m.Floor = &f
	}
	if err := add("merge", m); err != nil {
		return nil, err
	}
	for _, s := range LockSettings {
		if mode := l.Mode(s.Name); mode != LockOpen {
			if err := add(s.Name, entry{Mode: mode}); err != nil {
				return nil, err
			}
		}
	}
	return n, nil
}

// RerunFailedOnMainLines are the lines that turn ci.rerun_failed_on_main on.
const RerunFailedOnMainLines = "ci:\n  rerun_failed_on_main: true\n"

// RepoRerunFailedOnMain reads only ci.rerun_failed_on_main from a
// repository's own .mergepace.yml (b); other keys are left alone, as
// RepoFlakyIssues does. A file that can't be parsed, is larger than a
// .mergepace.yml may be, or has a value that isn't true counts as off
// (fail closed): the setting writes to the repository's CI.
func RepoRerunFailedOnMain(b []byte) bool {
	return repoCITrue(b, "rerun_failed_on_main")
}

// RerunStoppedOnPullsLines are the lines that turn ci.rerun_stopped_on_pulls on.
const RerunStoppedOnPullsLines = "ci:\n  rerun_stopped_on_pulls: true\n"

// RepoRerunStoppedOnPulls reads only ci.rerun_stopped_on_pulls from a
// repository's own .mergepace.yml (b), exactly as RepoRerunFailedOnMain
// reads its setting: a file that can't be parsed, is too large, or has a
// value that isn't true counts as off (fail closed).
func RepoRerunStoppedOnPulls(b []byte) bool {
	return repoCITrue(b, "rerun_stopped_on_pulls")
}

// RerunReportedFlakyOnPullsLines are the lines that turn
// ci.rerun_reported_flaky_on_pulls on.
const RerunReportedFlakyOnPullsLines = "ci:\n  rerun_reported_flaky_on_pulls: true\n"

// RepoRerunReportedFlakyOnPulls reads only ci.rerun_reported_flaky_on_pulls
// from a repository's own .mergepace.yml (b), exactly as
// RepoRerunFailedOnMain reads its setting: a file that can't be parsed, is
// too large, or has a value that isn't true counts as off (fail closed).
func RepoRerunReportedFlakyOnPulls(b []byte) bool {
	return repoCITrue(b, "rerun_reported_flaky_on_pulls")
}

// repoCITrue reads only ci.<key> from a repository's own .mergepace.yml
// (b) and says whether it is the yes-or-no value true. Anything else
// counts as off (fail closed): a file that can't be parsed or is larger
// than a .mergepace.yml may be, a missing key, a quoted "true", or any
// other value.
func repoCITrue(b []byte, key string) bool {
	on, _ := repoCIOf(b, key)
	return on
}

// RepoRerunOff reports whether a repository's own .mergepace.yml (b) keeps
// the re-run setting key (ci.rerun_failed_on_main, ci.rerun_stopped_on_pulls
// or ci.rerun_reported_flaky_on_pulls) off, which Mergepace's default then
// doesn't undo (defaults design, section 2, #1918): the key is there with
// a value that isn't true, or the file can't be read (fail closed). A file
// without the key, or without a ci: section, keeps nothing off.
func RepoRerunOff(b []byte, key string) bool {
	name, ok := strings.CutPrefix(key, "ci.")
	if !ok {
		return true
	}
	_, off := repoCIOf(b, name)
	return off
}

// repoCIOf is what ci.<key> in a repository's own .mergepace.yml (b) says:
// on for the yes-or-no value true; off for anything else that is there, and
// for a file that can't be parsed or is larger than a .mergepace.yml may
// be (fail closed); neither when the key isn't there.
func repoCIOf(b []byte, key string) (on, off bool) {
	if len(b) > maxRepoFile {
		return false, true
	}
	var f struct {
		CI map[string]yaml.Node `yaml:"ci"`
	}
	if err := yaml.NewDecoder(bytes.NewReader(b)).Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return false, true
	}
	n, ok := f.CI[key]
	if !ok {
		return false, false
	}
	on = n.Kind == yaml.ScalarNode && n.Tag == "!!bool" && strings.EqualFold(n.Value, "true")
	return on, !on
}

// ciKeysIn are the keys under ci: in the settings file b, whatever their
// values; none for a file that can't be read (parse reports that).
func ciKeysIn(b []byte) map[string]bool {
	var f struct {
		CI map[string]yaml.Node `yaml:"ci"`
	}
	if err := yaml.NewDecoder(bytes.NewReader(b)).Decode(&f); err != nil {
		return nil
	}
	out := make(map[string]bool, len(f.CI))
	for k := range f.CI {
		out[k] = true
	}
	return out
}

// Limits of ci.not_mine_other_prs and the number used when it isn't set.
const (
	NotMineOtherPRsDefault = 3
	NotMineOtherPRsMin     = 2
	NotMineOtherPRsMax     = 20
)

// NotMineOtherPRs is the value of ci.not_mine_other_prs: 0 when not set or
// not usable. It never fails to read, so a bad value can't stop a file
// from loading; it just counts as not set (and so as 3).
type NotMineOtherPRs int

// UnmarshalYAML keeps a whole number from 2 to 20 and treats anything
// else as not set.
func (v *NotMineOtherPRs) UnmarshalYAML(n *yaml.Node) error {
	*v = notMineOtherPRsOf(n)
	return nil
}

func notMineOtherPRsOf(n *yaml.Node) NotMineOtherPRs {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
		return 0
	}
	i, err := strconv.ParseInt(n.Value, 10, 32)
	if err != nil || i < NotMineOtherPRsMin || i > NotMineOtherPRsMax {
		return 0
	}
	return NotMineOtherPRs(i)
}

// RepoNotMineOtherPRs reads only ci.not_mine_other_prs from a repository's
// own .mergepace.yml (b): 0 when it isn't set, isn't a whole number from 2
// to 20, or the file can't be parsed or is too large (fail closed: the
// caller then uses the server's value or 3).
func RepoNotMineOtherPRs(b []byte) int {
	if len(b) > maxRepoFile {
		return 0
	}
	var f struct {
		CI struct {
			N yaml.Node `yaml:"not_mine_other_prs"`
		} `yaml:"ci"`
	}
	if err := yaml.NewDecoder(bytes.NewReader(b)).Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return 0
	}
	return int(notMineOtherPRsOf(&f.CI.N))
}

// NotMineOtherPRsFor is the number to use: the repository's own value when
// it set a usable one, else the server's, else 3.
func NotMineOtherPRsFor(server NotMineOtherPRs, repo int) int {
	switch {
	case repo >= NotMineOtherPRsMin && repo <= NotMineOtherPRsMax:
		return repo
	case server >= NotMineOtherPRsMin && server <= NotMineOtherPRsMax:
		return int(server)
	}
	return NotMineOtherPRsDefault
}

// TrustedStatus is one entry of ci.trusted_statuses (#5884): a commit
// status named Name (its context) posted by the account By counts as
// passed even when By made commits in the pull request. ByID, when not 0,
// is By's code host account ID, and then only a status whose creator has
// that ID counts (a login can be renamed and taken by someone else).
type TrustedStatus struct {
	Name string `yaml:"name" json:"name"`
	By   string `yaml:"by" json:"by"`
	ByID int64  `yaml:"by_id,omitempty" json:"by_id,omitempty"`
}

// Limits of ci.trusted_statuses: how many pairs, and the longest status
// name (GitHub's own limit for a status context).
const (
	MaxTrustedStatuses = 20
	MaxStatusName      = 255
)

// trustedLogin is a code host account a trusted status may name: a GitHub
// login, or an app's "<slug>[bot]" account.
var trustedLogin = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})(?:\[bot\])?$`)

// Matches says whether a status named name, made by the account login
// (any case) whose ID is id, is this pair: the same name exactly, the same
// login, and, when ByID is set, the same ID (an unknown id, 0, doesn't
// match then).
func (t TrustedStatus) Matches(name, login string, id int64) bool {
	if t.Name == "" || t.By == "" || name != t.Name || !strings.EqualFold(login, t.By) {
		return false
	}
	return t.ByID == 0 || t.ByID == id
}

// TrustedStatusesError says in plain words what is wrong with list as
// ci.trusted_statuses, or nil when it can be used: at most
// MaxTrustedStatuses pairs, each with a status name (at most MaxStatusName
// characters, no hidden characters) and an account, none twice.
func TrustedStatusesError(list []TrustedStatus) error {
	if len(list) > MaxTrustedStatuses {
		return fmt.Errorf("at most %d trusted statuses can be listed. Remove some, then save", MaxTrustedStatuses)
	}
	for i, t := range list {
		switch {
		case strings.TrimSpace(t.Name) == "":
			return errors.New("each trusted status needs a name: the status name your CI posts, such as ci")
		case t.Name != strings.TrimSpace(t.Name) || len(t.Name) > MaxStatusName || !plaintext.Plain(t.Name):
			return fmt.Errorf("%q can't be a status name: write it as your CI posts it, at most %d characters", t.Name, MaxStatusName)
		case !trustedLogin.MatchString(t.By):
			return fmt.Errorf("%q isn't an account name: write the account that posts the %q status, such as octo-ci", t.By, t.Name)
		case t.ByID < 0:
			return fmt.Errorf("the account ID of %s can't be below 0", t.By)
		}
		for _, o := range list[:i] {
			if o.Name == t.Name && strings.EqualFold(o.By, t.By) {
				return fmt.Errorf("%q by %s is listed twice. Remove one, then save", t.Name, t.By)
			}
		}
	}
	return nil
}

// TrustedStatusesIn is list as it is used: a copy when TrustedStatusesError
// accepts it, else none (fail closed: a list Mergepace can't read trusts no
// status).
func TrustedStatusesIn(list []TrustedStatus) []TrustedStatus {
	if len(list) == 0 || TrustedStatusesError(list) != nil {
		return nil
	}
	return slices.Clone(list)
}

// LockedTrustedStatuses is the ci.trusted_statuses a repository whose own
// list is own gets under the server's file c: own while lock: leaves it
// open; with "stricter", only own's pairs the server lists too (fewer pairs
// is stricter, and a server that lists none lets none be trusted); locked,
// the server's. Either list unreadable counts as empty.
func (c Config) LockedTrustedStatuses(own []TrustedStatus) []TrustedStatus {
	server := TrustedStatusesIn(c.CI.TrustedStatuses)
	own = TrustedStatusesIn(own)
	switch c.Lock.Mode("ci.trusted_statuses") {
	case LockOpen:
		return own
	case LockStricter:
		return NarrowTrustedStatuses(server, own)
	}
	return server
}

// NarrowTrustedStatuses is own kept to the pairs floor lists too: fewer
// pairs is stricter, so a level under a "stricter" floor can only remove
// pairs, never add one, and a floor that lists none lets none be trusted.
// A pair of floor with an account ID keeps only own's pair with the same
// ID. Both lists are as used (TrustedStatusesIn); the result is never nil.
func NarrowTrustedStatuses(floor, own []TrustedStatus) []TrustedStatus {
	out := []TrustedStatus{}
	for _, t := range own {
		for _, f := range floor {
			if f.Matches(t.Name, t.By, t.ByID) { // the floor's ID, if set, must be own's too
				out = append(out, t)
				break
			}
		}
	}
	return out
}

// validateMergeLists checks the pull request checklist,
// merging.standalone_folders, merging.linked_folders and
// merging.land_label.
func (c Config) validateMergeLists() error {
	if err := c.PRChecklist.Problem(); err != nil {
		return err
	}
	if err := mergerule.StandaloneFoldersError(c.Merging.StandaloneFolders); err != nil {
		return fmt.Errorf("merging.standalone_folders: %w", err)
	}
	if err := mergerule.LinkedFoldersError(c.Merging.LinkedFolders); err != nil {
		return fmt.Errorf("merging.linked_folders: %w", err)
	}
	if err := LandLabelError(c.Merging.LandLabel, c.Tasks.QuestionLabel); err != nil {
		return fmt.Errorf("merging.land_label: %w", err)
	}
	return nil
}

// LandLabelError says why label can't be merging.land_label: a label the
// code host can't hold, or question, the label that holds a pull request
// until someone answers. "" is fine: off.
func LandLabelError(label, question string) error {
	label = strings.TrimSpace(label)
	switch {
	case label == "":
		return nil
	case BadQuestionLabel(label):
		return fmt.Errorf("must be 1 to %d characters, without commas", MaxQuestionLabel)
	case !plaintext.Label(label):
		return errors.New("has a hidden character; type the label again")
	case strings.EqualFold(label, strings.TrimSpace(question)):
		return errors.New("must differ from tasks.question_label, which holds a pull request")
	}
	return nil
}

// LockedLandLabel is merging.land_label for a repository whose own label is
// own, under the server's file c (#1563), with the same lock as
// merging.standalone_folders: own, or the server's while the server locks
// the merge rules (lock.merge: locked). A label that can't be used is "":
// off.
func (c Config) LockedLandLabel(own string) string {
	if c.Lock.Mode("merge") == LockLocked {
		own = c.Merging.LandLabel
	}
	if LandLabelError(own, c.Tasks.QuestionLabel) != nil {
		return ""
	}
	return strings.TrimSpace(own)
}

// LockedLinkedFolders is merging.linked_folders for a repository whose own
// list is own, under the server's file c (#920), with the same locks as
// merging.standalone_folders: own, or the server's while the server locks
// the merge rules (lock.merge: locked). A list that can't be read is kept
// as it is: it links every folder (mergerule.LinkedOf), never none.
func (c Config) LockedLinkedFolders(own []string) []string {
	if c.Lock.Mode("merge") == LockLocked {
		own = c.Merging.LinkedFolders
	}
	return slices.Clone(own)
}

// LockedStandaloneFolders is merging.standalone_folders for a repository
// whose own list is own, under the server's file c (#498): own, or the
// server's while the server locks the merge rules (lock.merge: locked). A
// list Mergepace can't read counts as none.
func (c Config) LockedStandaloneFolders(own []string) []string {
	if c.Lock.Mode("merge") == LockLocked {
		own = c.Merging.StandaloneFolders
	}
	return mergerule.StandaloneFoldersIn(own)
}

// LockedTrain is merge.train, merge.train_size and merge.trains_at_once a repository whose own
// values are own gets under the server's file c (#5914): own's while lock:
// leaves each open; merge.train "stricter" lets own only turn the train
// off; locked, the server's. A mode Mergepace can't read counts as off
// (TrainOn), so it is never looser than the server's.
func (c Config) LockedTrain(own Train) Train {
	out := own
	switch c.Lock.Mode("merge.train") {
	case LockOpen:
	case LockStricter:
		if !c.TrainOn() {
			out.Mode = TrainOff
		}
	default:
		out.Mode = c.Train.Mode
	}
	if c.Lock.Mode("merge.train_size") != LockOpen {
		out.Size = c.Train.Size
	}
	switch c.Lock.Mode("merge.trains_at_once") {
	case LockOpen:
	case LockStricter:
		// Only fewer trains than the server's: more is the server's.
		if TrainsAtOnceOf(own.AtOnce) > c.TrainsAtOnce() {
			out.AtOnce = c.Train.AtOnce
		}
	default:
		out.AtOnce = c.Train.AtOnce
	}
	return out
}

// LockedRerunFailedOnMain is ci.rerun_failed_on_main for a repository whose
// own value is own, under the server's file c (#98): own while lock: leaves
// it open; "stricter" lets own only turn it off (off is stricter: the re-run
// writes to the repository's CI); locked, the server's. A mode Mergepace
// can't read counts as off, so it is never looser than the server's.
// heldOff says a lock above holds it off, so the repository's own
// .mergepace.yml can't turn it on either (CI.RerunFailedOnMainHeldOff).
func (c Config) LockedRerunFailedOnMain(own bool) (on, heldOff bool) {
	mode := c.Lock.Mode("ci.rerun_failed_on_main")
	switch mode {
	case LockOpen:
		on = own
	case LockStricter:
		on = own && c.CI.RerunFailedOnMain
	case LockLocked:
		on = c.CI.RerunFailedOnMain
	}
	return on, !on && mode != LockOpen
}
