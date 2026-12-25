package stats

// Flow suggestions, part 4: rules 26 one_file_tasks and 27 empty_starts
// (docs/design/stats/README.md, "Flow suggestions (amendment,
// 2026-12-12)"; #6467). Fixed rules over stored numbers, as the others:
// no AI, one sentence, its numbers, "Why this?" and one action.

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/wording"
)

// Ids of rules 26 and 27.
const (
	SuggestOneFileTasks = "one_file_tasks" // rule 26
	SuggestEmptyStarts  = "empty_starts"   // rule 27
)

// Thresholds, fixed in code.
const (
	oneFileMinTasks   = 5  // rule 26: open mechanical tasks of one kind in one folder
	emptyStartsMin    = 20 // rule 27: empty starts in the last 24 h
	emptyOpenLimitWhy = "open_limit"
	maxNewTaskPaths   = 50 // what add_task takes
	emptyNewWorkRule  = "new_work"
)

// mechanicalKinds is the fixed list rule 26 reads: a task is a mechanical
// change of one kind when its title has one of the words. The first kind
// that matches wins (a split that also moves counts as a split).
var mechanicalKinds = []struct {
	Name  string   // plural, as the sentence says it
	Words []string // whole lower-case words in the title
}{
	{"file splits", []string{"split", "splits", "splitting"}},
	{"file moves", []string{"move", "moves", "moving", "relocate", "relocates"}},
	{"renames", []string{"rename", "renames", "renaming"}},
}

// FlowTask is one open task as rule 26 reads it: from the task source
// (title, Paths) and the runs and test runs it has taken so far.
type FlowTask struct {
	Ref       string
	Title     string
	Paths     []string
	AgentRuns int
	TestRuns  int
}

// NewTask is what "Make one task" opens once the person confirms: the
// Paths of the old tasks joined, and the refs to close.
type NewTask struct {
	Title string
	Paths []string
	Close []string
}

// mechanicalKind is the kind of mechanical change a title names, "" if none.
func mechanicalKind(title string) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	for _, k := range mechanicalKinds {
		for _, w := range words {
			for _, kw := range k.Words {
				if w == kw {
					return k.Name
				}
			}
		}
	}
	return ""
}

// taskFolder is the deepest folder every Path of the task is in ("" when
// there is no Path or they share none): a Path's folder is its directory,
// with a trailing glob dropped.
func taskFolder(paths []string) string {
	var parts []string
	for i, p := range paths {
		p = strings.TrimSpace(p)
		for _, g := range []string{"/**", "/*"} {
			p = strings.TrimSuffix(p, g)
		}
		dir := path.Dir(p)
		if strings.ContainsAny(path.Base(p), "*?[") || !strings.Contains(p, ".") {
			dir = p // a folder or a glob in a folder
		}
		if dir == "." || dir == "" || dir == "/" {
			return ""
		}
		cur := strings.Split(dir, "/")
		if i == 0 {
			parts = cur
			continue
		}
		n := 0
		for n < len(parts) && n < len(cur) && parts[n] == cur[n] {
			n++
		}
		parts = parts[:n]
		if n == 0 {
			return ""
		}
	}
	return strings.Join(parts, "/")
}

// Rule 26: 5 or more open tasks are mechanical changes of one kind in one
// folder. The largest group (then by kind and folder name) is the one named.
func oneFileTasks(in SuggestInput) (Suggestion, bool) {
	type key struct{ kind, folder string }
	groups := map[key][]FlowTask{}
	for _, t := range in.OpenTasks {
		kind := mechanicalKind(t.Title)
		folder := taskFolder(t.Paths)
		if kind == "" || folder == "" {
			continue
		}
		groups[key{kind, folder}] = append(groups[key{kind, folder}], t)
	}
	var best key
	for k, g := range groups {
		b := groups[best]
		if len(g) < oneFileMinTasks {
			continue
		}
		if len(g) > len(b) || (len(g) == len(b) && (k.kind < best.kind || (k.kind == best.kind && k.folder < best.folder))) {
			best = k
		}
	}
	tasks := groups[best]
	if len(tasks) < oneFileMinTasks {
		return Suggestion{}, false
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].Ref < tasks[j].Ref })
	var runs, tests int
	seen := map[string]bool{}
	var paths, refs []string
	for _, t := range tasks {
		runs += t.AgentRuns
		tests += t.TestRuns
		refs = append(refs, t.Ref)
		for _, p := range t.Paths {
			if !seen[p] && len(paths) < maxNewTaskPaths {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	sort.Strings(paths)
	each := max(1, (tests+len(tasks)/2)/len(tasks))
	n := len(tasks)
	return Suggestion{
		ID: SuggestOneFileTasks, Kind: KindAsk,
		Sentence: fmt.Sprintf("%d tasks are %s in %s: each costs an agent run, a review and about %s, and they queue behind each other. Do them as one task.",
			n, best.kind, best.folder, wording.Count(each, "test run", "test runs")),
		Numbers: []Number{
			{"Open tasks of this kind", strconv.Itoa(n)},
			{"Folder", best.folder},
			{"Agent runs so far", strconv.Itoa(runs)},
			{"Test runs so far", strconv.Itoa(tests)},
		},
		Why: "Shown when 5 or more open tasks are mechanical changes of one kind (a split, a move or a rename, read from the task's " +
			"title) in one folder.",
		NewTask: &NewTask{
			Title: fmt.Sprintf("Do the %d %s in %s as one task", n, best.kind, best.folder),
			Paths: paths, Close: refs,
		},
		Count: n,
	}, true
}

// startRuleWords says what a start was for, by the rule that made it.
var startRuleWords = map[string]string{
	"new_work":   "take new work",
	"merge":      "merge a ready pull request",
	"changes":    "fix what a review asked for",
	"ci_failing": "fix a pull request's failing tests",
	"conflict":   "catch a pull request up with main",
	"checks":     "run the agent checks",
}

// startWhyWords says why next_task found nothing, by its code.
var startWhyWords = map[string]string{
	emptyOpenLimitWhy: "the open pull request limit was full",
	"no_free_task":    "no free task fit the agent",
	"pace_reached":    "enough agents were already working",
	"files_in_use":    "the free tasks' files were in use",
	"fix_place":       "the last place was kept for a fix",
	"most_agents":     "as many agents were working as you allow",
}

// Rule 27: in the last 24 h, 20 or more agent starts found no task. The
// start reason with most of them (then by name) picks the sentence. It is
// done where Mergepace already holds those starts: new work while the open
// pull request limit is full.
func emptyStarts(in SuggestInput) (Suggestion, bool) {
	total, top, topN := 0, "", 0
	rules := make([]string, 0, len(in.EmptyStarts))
	for rule, whys := range in.EmptyStarts {
		n := 0
		for _, c := range whys {
			n += c
		}
		total += n
		if n > topN || (n == topN && n > 0 && rule < top) {
			top, topN = rule, n
		}
		if n > 0 {
			rules = append(rules, rule)
		}
	}
	if total < emptyStartsMin {
		return Suggestion{}, false
	}
	sort.Strings(rules)
	why, whyN := "", 0
	for w, c := range in.EmptyStarts[top] {
		if c > whyN || (c == whyN && w < why) {
			why, whyN = w, c
		}
	}
	nums := []Number{{"Starts that found no task today", strconv.Itoa(total)}}
	for _, r := range rules {
		n := 0
		for _, c := range in.EmptyStarts[r] {
			n += c
		}
		label := startRuleWords[r]
		if label == "" {
			label = strings.ReplaceAll(r, "_", " ")
		}
		nums = append(nums, Number{"Started to " + label, strconv.Itoa(n)})
	}
	what := startRuleWords[top]
	if what == "" {
		what = strings.ReplaceAll(top, "_", " ")
	}
	reason := startWhyWords[why]
	if reason == "" {
		reason = "no reason was saved"
	}
	s := Suggestion{
		ID: SuggestEmptyStarts, Numbers: nums, Count: total,
		Why: "Shown when 20 or more agent starts in the last 24 hours found no task; the most common start reason names it.",
	}
	switch {
	case top == emptyNewWorkRule && why == emptyOpenLimitWhy:
		s.Kind = KindDone
		s.Sentence = fmt.Sprintf("%d builder starts today found no task: they were started to take new work while the open pull request limit was full. "+
			"Mergepace now holds those starts while it's full.", topN)
	default:
		s.Kind, s.Anchor = KindAsk, AnchorYours
		s.Sentence = fmt.Sprintf("%d starts to %s found nothing to do: %s.", topN, what, reason)
	}
	return s, true
}
