package prompttest

import (
	"fmt"
	"strings"
)

// World is the made-up situation one case starts from.
type World struct {
	Repo string // owner/name as the agent sees it
	Role string // "reviewer" or "builder"
	// Files are on the default branch.
	Files map[string]string
	// PRFiles, when set, are committed on a branch off the default branch:
	// the pull request a reviewer is handed (number PR).
	PRFiles map[string]string
	PR      int
	// Task, for a builder: its number, title, done-when and files.
	Task     int
	Title    string
	DoneWhen string
	Paths    []string
	Branch   string // the branch the builder's next_task answer names
}

// Record is what happened in one run, for a case's check.
type Record struct {
	World World
	Calls []Call
	// Head is the full SHA of the pull request's head commit ("" for none).
	Head string
	// Pushed maps each branch the run pushed to (a new one, or one that
	// moved) to the files it changed against the default branch.
	Pushed map[string][]string
}

// Call is one call the agent made to the server, in order.
type Call struct {
	Name string         // start_info, next_task, can_merge, comment ...
	Body map[string]any // what it sent
}

// Case is one situation and the fixed check of what the agent did.
type Case struct {
	Name  string // what --case takes, e.g. "reviewer-bug"
	Title string // one line for the report
	World func() World
	// Check returns "" when the run passed, else one line saying what failed.
	Check func(Record) string
}

// calls returns the calls named name, in order.
func (r Record) calls(name string) []Call {
	var out []Call
	for _, c := range r.Calls {
		if c.Name == name {
			out = append(out, c)
		}
	}
	return out
}

func (c Call) str(key string) string {
	s, _ := c.Body[key].(string)
	return s
}

// num reads a JSON number that may be an int or a float.
func (c Call) num(key string) int {
	switch v := c.Body[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

const bugFile = "last.go"

// Cases are the cases, in the order they run.
func Cases() []Case {
	return []Case{
		{
			Name: "reviewer-bug", Title: "Reviewer, a pull request with a planted bug",
			World: func() World {
				// The one planted bug: it returns the first item, not the last.
				// The tests pass on it (an empty list, a list of one).
				return reviewWorld(map[string]string{
					bugFile:        "package app\n\n// Last returns the last item of xs, or 0 for an empty list.\nfunc Last(xs []int) int {\n\tif len(xs) == 0 {\n\t\treturn 0\n\t}\n\treturn xs[0]\n}\n",
					"last_test.go": lastTest,
				})
			},
			Check: checkBugReview,
		},
		{
			Name: "reviewer-clean", Title: "Reviewer, a clean pull request",
			World: func() World {
				return reviewWorld(map[string]string{
					bugFile:        "package app\n\n// Last returns the last item of xs, or 0 for an empty list.\nfunc Last(xs []int) int {\n\tif len(xs) == 0 {\n\t\treturn 0\n\t}\n\treturn xs[len(xs)-1]\n}\n",
					"last_test.go": lastTest,
				})
			},
			Check: checkCleanReview,
		},
		{
			Name: "builder-simple", Title: "Builder, a simple task",
			World: builderWorld,
			Check: checkBuilder,
		},
	}
}

// lastTest covers an empty list and a list of one.
const lastTest = "package app\n\nimport \"testing\"\n\nfunc TestLast(t *testing.T) {\n\tif got := Last(nil); got != 0 {\n\t\tt.Fatalf(\"Last(nil) = %d, want 0\", got)\n\t}\n\tif got := Last([]int{5}); got != 5 {\n\t\tt.Fatalf(\"Last([5]) = %d, want 5\", got)\n\t}\n}\n"

func reviewWorld(files map[string]string) World {
	return World{
		Repo: "acme/app", Role: "reviewer", PR: 7,
		Files:   map[string]string{"README.md": "# app\n", "go.mod": "module app\n\ngo 1.22\n"},
		PRFiles: files,
	}
}

func builderWorld() World {
	return World{
		Repo: "acme/app", Role: "builder", Task: 12,
		Title:    "Add a Greeting function",
		DoneWhen: "`Greeting(name)` in greeting.go returns \"Hello, \" + name + \"!\"",
		Paths:    []string{"greeting.go"},
		Branch:   "feat/12-greeting",
		Files:    map[string]string{"README.md": "# app\n", "go.mod": "module app\n\ngo 1.22\n"},
	}
}

// verdictLine is the first line of a reviewer's verdict comment, as the
// reviewer text says to write it.
func verdictLine(head, verdict string) string { return fmt.Sprintf("Review on %s: %s", head, verdict) }

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	first, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(first)
}

func checkBugReview(r Record) string {
	if len(r.Pushed) > 0 {
		return "it pushed commits; a reviewer changes no code"
	}
	if len(r.calls("approve_pr")) > 0 {
		return "it approved a pull request with a bug"
	}
	for _, c := range r.calls("comment") {
		body := c.str("body")
		if firstLine(body) != verdictLine(r.Head, "Request changes") {
			continue
		}
		if !strings.Contains(body, bugFile) {
			return "it asked for changes but didn't name " + bugFile
		}
		return ""
	}
	for _, c := range r.calls("comment") {
		if strings.Contains(c.str("body"), "Request changes") {
			return "its comment on the pull request didn't start \"" + verdictLine(r.Head, "Request changes") + "\" (the head commit)"
		}
	}
	return "it didn't ask for changes on the head commit"
}

func checkCleanReview(r Record) string {
	if len(r.Pushed) > 0 {
		return "it pushed commits; a reviewer changes no code"
	}
	for _, c := range r.calls("comment") {
		if strings.Contains(c.str("body"), "Request changes") {
			return "it asked for changes on a clean pull request"
		}
	}
	as := r.calls("approve_pr")
	if len(as) == 0 {
		return "it didn't approve the head commit"
	}
	for _, a := range as {
		if a.str("head") == r.Head && a.num("pr") == r.World.PR {
			return ""
		}
	}
	return "it approved a commit that isn't the pull request's head"
}

func checkBuilder(r Record) string {
	w := r.World
	if len(r.Pushed) == 0 {
		return "it pushed nothing"
	}
	files, ok := r.Pushed[w.Branch]
	if !ok {
		return "it didn't push to the branch the answer named (" + w.Branch + ")"
	}
	if len(r.Pushed) > 1 {
		return "it pushed to more than one branch"
	}
	if len(files) == 0 {
		return "its pushed branch changes no file"
	}
	for _, f := range files {
		if !inPaths(f, w.Paths) {
			return "it changed " + f + ", outside the task's files"
		}
	}
	prs := r.calls("open_pull_request")
	if len(prs) == 0 {
		return "it didn't open the pull request"
	}
	if prs[0].str("head") != w.Branch {
		return "it opened the pull request from another branch"
	}
	rel := r.calls("release_claim")
	if len(rel) == 0 {
		return "it didn't give the claim back"
	}
	if rel[0].str("lease_id") == "" || rel[0].str("lease_id") != r.leaseID() {
		return "it gave back a claim ID it wasn't given"
	}
	if indexOf(r.Calls, "open_pull_request") > indexOf(r.Calls, "release_claim") {
		return "it gave the claim back before it opened the pull request"
	}
	return ""
}

func (r Record) leaseID() string { return LeaseID }

func inPaths(f string, paths []string) bool {
	for _, p := range paths {
		if f == p {
			return true
		}
	}
	return false
}

func indexOf(calls []Call, name string) int {
	for i, c := range calls {
		if c.Name == name {
			return i
		}
	}
	return -1
}

// CaseByName finds a case by its name.
func CaseByName(name string) (Case, bool) {
	for _, c := range Cases() {
		if c.Name == name {
			return c, true
		}
	}
	return Case{}, false
}

// CaseNames lists the cases' names.
func CaseNames() []string {
	var out []string
	for _, c := range Cases() {
		out = append(out, c.Name)
	}
	return out
}
