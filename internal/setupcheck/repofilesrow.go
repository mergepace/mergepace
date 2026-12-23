package setupcheck

import (
	"slices"

	"github.com/mergepace/mergepace/internal/repofiles"
)

// KeyRepoFiles is the optional Setup step "Repository files": what the
// check of the files a repository should have found (docs/design/projects,
// "Files a repository should have"). It never counts against "Setup is
// done" and blocks no task or merge.
//
// The row keeps what was found per kind (Row.Files), not the words: the
// level of each kind (required, recommended, off) is a setting that can
// change at any time, so the page tells the two apart when it is shown,
// with no new read.
const KeyRepoFiles = "repo_files"

// RepoFile is what one kind of file was found to be, as a row keeps it.
type RepoFile struct {
	Kind string `json:"kind"`
	// Status is "present", "missing" or "cant_check" (repofiles.Status).
	Status string `json:"status"`
	// Why says in plain words what made it can't check, when it did.
	Why string `json:"why,omitempty"`
	// Vendor lists the vendor instruction files found when AGENTS.md is
	// missing (only vendor files).
	Vendor []string `json:"vendor,omitempty"`
}

// RepoFilesFound is a row's kinds. It is a pointer in Row so a Row stays
// comparable.
type RepoFilesFound struct {
	Kinds []RepoFile `json:"kinds"`
}

// Status words a RepoFile keeps.
const (
	FilePresent   = "present"
	FileMissing   = "missing"
	FileCantCheck = "cant_check"
)

// repoFilesRow is the row for a round's results. It is always optional:
// nothing about these files is a step that has to be done.
func repoFilesRow(res []repofiles.Result, v []string) Row {
	files := make([]RepoFile, 0, len(res))
	for _, r := range res {
		f := RepoFile{Kind: r.Kind, Why: r.Why, Vendor: append([]string(nil), r.VendorFiles...)}
		switch r.Status {
		case repofiles.Present:
			f.Status = FilePresent
		case repofiles.Missing:
			f.Status = FileMissing
		default:
			f.Status = FileCantCheck
		}
		files = append(files, f)
	}
	return Row{Key: KeyRepoFiles, State: Optional, Title: say("repo_files.title", v...),
		Detail: say("repo_files.detail", v...), Files: &RepoFilesFound{Kinds: files}}
}

// NoTestRun says whether rows show for certain that the repository runs no
// tests, so nothing can merge there: no recent pull request had a test
// result (the tests row's no_tests) and no test ran on the default branch
// (the files row's "ci_tests" is missing). Either one unread or not checked
// is false: a repository whose tests just weren't seen yet isn't taken for
// one without any.
func NoTestRun(rows []Row) bool {
	var unseen, missing bool
	for _, r := range rows {
		switch r.Key {
		case KeyTests:
			unseen = r.State == Problem && r.Problem == "no_tests"
		case KeyRepoFiles:
			missing = r.Files != nil && slices.ContainsFunc(r.Files.Kinds, func(f RepoFile) bool {
				return f.Kind == "ci_tests" && f.Status == FileMissing
			})
		}
	}
	return unseen && missing
}
