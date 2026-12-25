package levels

import (
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// "Only stricter" for lists and merge rules (docs/design/projects/README.md,
// "Only stricter" and "Resolving", step 3):
//   - risky files: a lower level's list is used added to the floor's;
//   - trusted reviewer accounts: a lower level may only keep accounts from the
//     floor's list (the lists are intersected);
//   - agent accounts and branch prefixes: added to the floor's;
//   - merge rules: a pull request is decided by the set in force and every set
//     locked "only stricter" above it, each with its own facts, so a lower
//     level can't weaken a floor by trusting its own reviewer account, by a
//     shorter risky-files list or by detecting fewer agents' pull requests.

// MergeSet is one set of merge rules a pull request is decided with, and what
// that set sees of it. Resolve lists them in Effective.MergeSets.
type MergeSet struct {
	// Level is the level whose rules these are: a "stricter" level, or for the
	// set in force the level in force (the one that locks the merge rules,
	// else the one whose rules they are).
	Level Ref `json:"level"`
	// Policy is the set's rules, with Reviewers set to the set's trusted
	// reviewer accounts (Reviewers below).
	Policy mergerule.Policy `json:"policy"`
	// RiskyFiles is the risky-files list in force at Level, added to the
	// repository's list in force: what the set's @risky will match.
	RiskyFiles []string `json:"risky_files,omitempty"`
	// Reviewers are the reviewer accounts trusted at Level or above (with the
	// floors above it intersected). An account trusted only below Level
	// doesn't count for this set.
	Reviewers []string `json:"reviewers,omitempty"`
	// Agents is the agent detection in force at Level, added to the
	// repository's in force, with the server's lists added: what "opened by
	// an agent" means for this set. A level keeps only what it adds to the
	// server's lists (Copy), so they count for every set, whatever a level
	// below sets.
	Agents Detection `json:"agents"`
}

// mergeSets builds Effective.MergeSets from the levels Resolve walked, the
// settings in force for the repository and where the merge rules come from.
// It reads nothing but those, so it runs on every Resolve.
func mergeSets(top []*Level, eff Effective, merge place) ([]MergeSet, error) {
	m := eff.Get(Merge)
	if !m.Set || merge.inForce < 0 {
		return nil, nil
	}
	repoRisky, _ := eff.Get(RiskyFiles).Value.([]string)
	repoAgents, _ := eff.Get(AgentDetection).Value.(Detection)
	// The server's lists (claude/, codex/ and the rest), added to every set:
	// a repository that adds one prefix keeps counting them as agents'.
	srv, err := inForceAt(AgentDetection, top[:1])
	if err != nil {
		return nil, err
	}
	serverAgents, _ := srv.(Detection)
	sets := make([]MergeSet, 0, len(m.Floors)+1)
	add := func(pos int, policy mergerule.Policy) error {
		at := top[:pos+1]
		risky, err := inForceAt(RiskyFiles, at)
		if err != nil {
			return err
		}
		trusted, err := inForceAt(Reviewers, at)
		if err != nil {
			return err
		}
		agents, err := inForceAt(AgentDetection, at)
		if err != nil {
			return err
		}
		s := MergeSet{Level: top[pos].Ref}
		s.RiskyFiles = addFolded(asList(risky), repoRisky)
		s.Reviewers = slices.Clone(asList(trusted))
		a, _ := agents.(Detection)
		s.Agents = addDetection(addDetection(a, repoAgents), serverAgents)
		s.Policy = policy
		s.Policy.Reviewers = s.Reviewers
		sets = append(sets, s)
		return nil
	}
	for i, pos := range merge.floors {
		p, ok := m.Floors[i].Value.(mergerule.Policy)
		if !ok { // Resolve only records usable values
			continue
		}
		if err := add(pos, p); err != nil {
			return nil, err
		}
	}
	p, _ := m.Value.(mergerule.Policy)
	// A "stricter" level between From and a lock without its own value
	// floors with From's rules, decided with its own facts.
	for _, pos := range slices.Concat(merge.between, []int{merge.inForce}) {
		if err := add(pos, p); err != nil {
			return nil, err
		}
	}
	return sets, nil
}

// inForceAt is the value of a setting in force at the last level of at, as
// if it were the repository: its own lock doesn't bind it, the floors above
// it do. nil when nothing at or above it sets the setting.
func inForceAt(s Setting, at []*Level) (any, error) {
	d, _ := Lookup(s)
	r, _, err := resolve(d, at)
	if err != nil || !r.Set {
		return nil, err
	}
	return r.Value, nil
}

func asList(v any) []string {
	l, _ := v.([]string)
	return l
}

// Facts is a pull request's facts as set s sees them, built from one read
// of the pull request for every set:
//   - base: its Reviewers are the approvals that count whatever accounts are
//     trusted (agent sessions through Mergepace, "Review on <SHA>: Approve"
//     lines from writers, people); its ByAgent is ignored;
//   - approvedBy: the accounts whose latest review approves the head commit
//     and that count only as trusted reviewer accounts; those s trusts are
//     added to Reviewers;
//   - byAgent: the caller's "opened by an agent" check run with a detection;
//     s's own is passed.
func (s MergeSet) Facts(base mergerule.Facts, approvedBy []string, byAgent func(Detection) bool) mergerule.Facts {
	f := base
	f.Reviewers = append(slices.Clone(base.Reviewers), s.Trusted(approvedBy)...)
	f.ByAgent = byAgent != nil && byAgent(s.Agents)
	return f
}

// Trusted is the accounts of approvedBy that s trusts (case and spaces
// don't matter), in the order given.
func (s MergeSet) Trusted(approvedBy []string) []string {
	var out []string
	for _, a := range approvedBy {
		if hasFolded(s.Reviewers, a) {
			out = append(out, strings.TrimSpace(a))
		}
	}
	return out
}

// WithFound is e with found, the risky entries found in the repository's
// own files (settings.JoinFound; ui design, "Lists found in each
// repository"), joined into every merge set: added to its risky-files list
// (what its @risky matches) and to its rules (mergerule.Policy.WithFound,
// which joins them into a "Risky files" line only where that never makes it
// looser). Found entries belong to the repository, so they join every
// level's set, as they join the repository's list in force; they never
// shorten a list. e itself isn't changed.
func (e Effective) WithFound(found []string) Effective {
	if len(found) == 0 || len(e.MergeSets) == 0 {
		return e
	}
	sets := slices.Clone(e.MergeSets)
	for i := range sets {
		sets[i].RiskyFiles = addFolded(sets[i].RiskyFiles, found)
		sets[i].Policy = sets[i].Policy.WithFound(found)
	}
	e.MergeSets = sets
	return e
}

// MergeChain is the chain mergerule.DecideChain decides, top first, each set
// with its own facts (see MergeSet.Facts). Empty when no level sets merge
// rules: DecideChain then allows nothing.
func (e Effective) MergeChain(base mergerule.Facts, approvedBy []string, byAgent func(Detection) bool) []mergerule.Set {
	out := make([]mergerule.Set, len(e.MergeSets))
	for i, s := range e.MergeSets {
		out[i] = mergerule.Set{Level: SetName(s.Level), Policy: s.Policy, Facts: s.Facts(base, approvedBy, byAgent)}
	}
	return out
}

// SetName is a set's level as the merge decision says it after "from":
// "this server's minimum", "organization fabrikam", "project Mobile app",
// "repository fabrikam/app".
func SetName(r Ref) string {
	switch r.Kind {
	case Server:
		return "this server's minimum"
	case Org:
		return workspaceNamed(r.Name)
	}
	return string(r.Kind) + " " + r.Name
}

// Lists reports whether a pull request's head branch or author is one d
// names: a branch prefix, or an account (case doesn't matter). Callers add
// their own rules (forks, other apps' bots) around it.
func (d Detection) Lists(branch, author string) bool {
	for _, p := range d.BranchPrefixes {
		if p != "" && strings.HasPrefix(branch, p) {
			return true
		}
	}
	return author != "" && hasFolded(d.Authors, author)
}

// fold is the form lists are compared in: case and spaces don't matter.
func fold(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func hasFolded(list []string, s string) bool {
	k := fold(s)
	if k == "" {
		return false
	}
	for _, x := range list {
		if fold(x) == k {
			return true
		}
	}
	return false
}

// addFolded is floor with the entries of v it lacks added after it (case
// and spaces don't matter; blanks and repeats are dropped). It returns a new
// list. Used for risky files (matched without regard to case, as
// mergerule's paths are) and agent accounts.
func addFolded(floor, v []string) []string {
	out := make([]string, 0, len(floor)+len(v))
	for _, x := range slices.Concat(floor, v) {
		if strings.TrimSpace(x) == "" || hasFolded(out, x) {
			continue
		}
		out = append(out, strings.TrimSpace(x))
	}
	return out
}

// addExact is addFolded for branch prefixes, which match case and all.
func addExact(floor, v []string) []string {
	out := make([]string, 0, len(floor)+len(v))
	for _, x := range slices.Concat(floor, v) {
		if x == "" || slices.Contains(out, x) {
			continue
		}
		out = append(out, x)
	}
	return out
}

// intersect is the accounts of v that floor also lists (case and spaces
// don't matter), in v's order. It returns a new list, never nil.
func intersect(floor, v []string) []string {
	out := []string{}
	for _, x := range v {
		if hasFolded(floor, x) && !hasFolded(out, x) {
			out = append(out, strings.TrimSpace(x))
		}
	}
	return out
}

// addDetection is the floor's branch prefixes and agent accounts with v's
// added.
func addDetection(floor, v Detection) Detection {
	return Detection{
		BranchPrefixes: addExact(floor.BranchPrefixes, v.BranchPrefixes),
		Authors:        addFolded(floor.Authors, v.Authors),
	}
}
