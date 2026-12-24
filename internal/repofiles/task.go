package repofiles

import (
	"strings"

	"github.com/mergepace/mergepace/internal/taskform"
)

// Level is how much a kind matters to a repository (the setting
// repo_files: {<kind>: ...}). The zero value is Off, so a kind nobody set a
// level for never gets a task.
type Level int

const (
	Off Level = iota
	Recommended
	Required
)

// LicenseNone is the license answer "Not open source": no LICENSE file.
const LicenseNone = "none"

// TaskInput is what the caller adds to Check's results: each kind's level,
// the admin's answers, and the names that depend on the git host, CI or
// agents (the package names none).
type TaskInput struct {
	// Registry is where file names come from. Nil means Default().
	Registry *Registry
	// Levels is each kind's level by name. A kind not listed is Off.
	Levels map[string]Level
	// Dirs is the folder (for example ".host/") a kind's file goes in, by
	// kind name, from the git host. Absent means the repository root.
	Dirs map[string]string
	// CIFile is the file the CI adapter names for ci_tests. Empty means no
	// adapter names one, and ci_tests gets no task.
	CIFile string
	// VendorFiles are the vendor instruction files that get a one-line
	// pointer to AGENTS.md (a trailing "/" for a folder). Used only when
	// AGENTS.md is in the task.
	VendorFiles []string
	// License is the license the admin picked ("MIT", or LicenseNone for
	// "Not open source"). Empty means not answered.
	License string
	// SecurityChannel is how people should report security problems: the
	// host's private reporting (then SecurityPrivate) or an email address.
	// Empty means not answered.
	SecurityChannel string
	// SecurityPrivate says the channel is the git host's private reporting.
	SecurityPrivate bool
	// Owners are the accounts or teams the admin picked for CODEOWNERS.
	Owners []string
}

// Question names an answer the task still needs before its kind can go in.
type Question struct {
	// Kind is the kind that waits ("license", "security", "codeowners").
	Kind string
	// Ask is the question in plain words, for the row.
	Ask string
}

// TaskText is the one task that adds the missing files.
type TaskText struct {
	Title string
	// Paths are exactly the files the task may touch, in registry order.
	Paths []string
	// Body is the task text, with one Paths: line and a Done when line per
	// file.
	Body string
	// Tier is the task's tier.
	Tier string
	// Files are the kinds in the task, in registry order.
	Files []string
	// Open lists the kinds left out for want of an answer.
	Open []Question
}

// Task builds the one task from Check's results and the answers. It returns
// false when no file is to be written; Open then still names any question
// that is waiting.
func (in TaskInput) task(results []Result) (TaskText, bool) {
	reg := in.Registry
	if reg == nil {
		reg = Default()
	}
	files := map[string]string{}
	for _, k := range reg.Kinds() {
		files[k.Name] = k.File
	}
	var (
		t       = TaskText{Tier: "standard"}
		paths   []string
		dones   []string
		todo    []string
		extra   []string
		hasAgnt bool
	)
	for _, r := range results {
		if r.Status != Missing || in.Levels[r.Kind] == Off {
			continue
		}
		file := files[r.Kind]
		if r.Kind == "ci_tests" {
			file = in.CIFile
		}
		if file == "" {
			continue
		}
		file = in.Dirs[r.Kind] + file
		var done string
		switch r.Kind {
		case "license":
			if in.License == "" {
				t.Open = append(t.Open, Question{"license", "Which license?"})
				continue
			}
			if in.License == LicenseNone {
				continue
			}
			done = file + " holds the " + in.License + " license text, with the year and the owner the repository already names."
		case "security":
			if in.SecurityChannel == "" && !in.SecurityPrivate {
				t.Open = append(t.Open, Question{"security", "How should people report security problems?"})
				continue
			}
			ch := in.SecurityChannel
			if in.SecurityPrivate {
				ch = "the git host's private reporting"
			}
			done = file + " says to report security problems through " + ch + ", and names no person unless the repository already does."
			extra = append(extra, "Reporting channel for SECURITY.md: "+ch+". Use only this; never make up another contact.")
		case "codeowners":
			if len(in.Owners) == 0 {
				t.Open = append(t.Open, Question{"codeowners", "Who should own the code?"})
				continue
			}
			done = file + " lists only these owners: " + strings.Join(in.Owners, ", ") + "."
			extra = append(extra, "Owners for CODEOWNERS (use only these): "+strings.Join(in.Owners, ", ")+".")
		case "gitignore_secrets":
			if len(r.Paths) > 0 {
				done = file + " keeps every existing line and has the missing secret lines added at the end (" + r.Why + ")."
			} else {
				done = file + " exists and ignores .env* and private keys (*.pem, *.key)."
			}
		case "skills":
			done = file + " is a one-line README that says skills go in this folder. No skill content is written."
		case "agents":
			hasAgnt = true
			done = file + " is written from the repository itself and says Mergepace sends the rules with each task."
		default:
			done = file + " is written from the repository itself (its test and build commands, folders, language and README)."
		}
		todo = append(todo, r.Kind)
		paths = append(paths, pathFor(file))
		dones = append(dones, done)
	}
	if hasAgnt {
		for _, v := range in.VendorFiles {
			paths = append(paths, pathFor(v))
			dones = append(dones, v+" has one line at the top that points to AGENTS.md, and nothing else changed.")
		}
	}
	if len(todo) == 0 {
		return t, false
	}
	t.Files = todo
	t.Paths = paths
	var names []string
	for _, p := range todo {
		names = append(names, fileName(files, in, p))
	}
	t.Title = "Add missing repository files: " + strings.Join(names, ", ")

	var b strings.Builder
	b.WriteString("Add the repository files below in one pull request. Write each one from the repository itself (its test and build commands, folders, language and README), never from a fixed template.\n\n")
	b.WriteString("Rules:\n")
	b.WriteString("- Never edit an existing file, except one pointer line at the top of each vendor file listed below and the missing secret lines appended to .gitignore.\n")
	if hasAgnt {
		b.WriteString("- AGENTS.md says Mergepace sends the rules with each task. It holds no organization or project rules text.\n")
	}
	for _, e := range extra {
		b.WriteString("- " + e + "\n")
	}
	form := taskform.Task{Title: t.Title, What: strings.TrimSpace(b.String()), DoneWhen: dones}
	for _, p := range paths {
		form.Paths = append(form.Paths, taskform.Path{Name: p})
	}
	// The one writer: a file or answer it can't read back means no task
	// now, and the files are asked for again on the next read.
	body, err := taskform.Write(form)
	if err != nil {
		return TaskText{Open: t.Open}, false
	}
	t.Body = body
	return t, true
}

// Task builds the one task that adds the missing files from Check's results
// and the answers in in. It returns false when there is nothing to write;
// TaskText.Open still names any question waiting for an answer.
func Task(results []Result, in TaskInput) (TaskText, bool) { return in.task(results) }

func fileName(files map[string]string, in TaskInput, kind string) string {
	if kind == "ci_tests" {
		return in.CIFile
	}
	return strings.TrimSuffix(files[kind], "/")
}

// pathFor turns a folder ("x/") into a glob for its files.
func pathFor(p string) string {
	if strings.HasSuffix(p, "/") {
		return p + "**"
	}
	return p
}
