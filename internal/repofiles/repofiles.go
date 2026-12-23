// Package repofiles tells which files a repository should have are there:
// an agent instructions file, CONTRIBUTING, a pull request template and so
// on (docs/design/projects, "Files a repository should have").
//
// It reads nothing. The caller passes in the facts (the file lists of the
// folders where a kind counts, the .gitignore lines, whether a CI check ran
// on the default branch recently, the instruction files the agent adapters
// declare) and Check gives one result per kind: present, missing or can't
// check. Anything unreadable or unknown is "can't check", never "missing":
// nobody gets a task from a guess.
//
// Kinds sit in a Registry. Adding one is one Register call with a Kind;
// the checks don't change. The package names no git host, CI or agent:
// folders and vendor files come from the caller.
package repofiles

import (
	"errors"
	"path"
	"strings"
)

// Status is what Check found for one kind. The zero value is CantCheck, so a
// result nobody filled in never reads as "missing".
type Status int

const (
	// CantCheck: a list, file or answer the check needs was unreadable or unknown.
	CantCheck Status = iota
	// Present: the file (or lines, or CI check) is there.
	Present
	// Missing: everything needed was read and it isn't there.
	Missing
)

func (s Status) String() string {
	switch s {
	case Present:
		return "present"
	case Missing:
		return "missing"
	}
	return "can't check"
}

// Tri is a yes, no or unknown answer. The zero value is Unknown.
type Tri int

const (
	Unknown Tri = iota
	Yes
	No
)

// Folder is the file list of one folder where a kind counts: the root (Path
// "" or "."), docs, or the git host's own settings folder. The caller
// decides which folders there are; nothing here names one.
//
// Files are entry names, with a trailing "/" for a folder (ISSUE_TEMPLATE/).
// Readable is false (the zero value) when the list couldn't be read.
type Folder struct {
	Path     string
	Files    []string
	Readable bool
}

// Text is a file's lines, for the kinds that look inside one (.gitignore).
// Readable is false (the zero value) when the file couldn't be read; a
// readable Text with Exists false means the file is not there.
type Text struct {
	Exists   bool
	Lines    []string
	Readable bool
}

// Facts is everything Check looks at. The caller reads it once and passes it
// in.
type Facts struct {
	// Folders are the folders where a kind counts, root first.
	Folders []Folder
	// Gitignore is the root .gitignore.
	Gitignore Text
	// CIRan: did a CI check run on the default branch in the last 30 days?
	CIRan Tri
	// VendorFiles are the instruction files the agent adapters declare
	// (for example "SOMEAGENT.md" or ".tool/rules/", a trailing "/" for a
	// folder), as paths from the repository root.
	VendorFiles []string
	// SkillDirs are the folders where an agent looks for skills, as paths
	// from the repository root (SharedSkillsFolder, and each folder an
	// agent adapter declares). Only the skills kind reads them.
	SkillDirs []SkillDir
	// Repo is the repository's name, for "Can't find <skill> in <repo>".
	Repo string
	// SkillsInForce are the skills in force for the repository whose folder
	// is in this repository.
	SkillsInForce []SkillRef
}

// SharedSkillsFolder is the folder every agent tool can read skills from.
const SharedSkillsFolder = ".agents/skills"

// SkillDir is one skills folder: the names of the folders in it that hold a
// SKILL.md. Readable is false (the zero value) when it couldn't be read; a
// readable SkillDir with no Skills means the folder is empty or not there.
type SkillDir struct {
	Path     string
	Skills   []string
	Readable bool
}

// SkillRef is a skill in force whose folder (for example
// ".agents/skills/debugging") is in this repository.
type SkillRef struct {
	Name string
	Dir  string
}

// Result is one kind's answer.
type Result struct {
	Kind   string
	Status Status
	// Paths are the files found (the matching entries, or the .gitignore).
	Paths []string
	// VendorFiles: for agents, the vendor instruction files found when
	// AGENTS.md is missing; for skills, the vendor skills folders found when
	// the shared one has none ("only vendor files").
	VendorFiles []string
	// Why says in plain words what made it can't check, what lines
	// .gitignore lacks, or which skills in force can't be found. Empty
	// otherwise.
	Why string
}

// Kind is one entry of the registry.
type Kind struct {
	// Name is the stable name used in settings (repo_files: {<name>: ...}).
	Name string
	// File is the file name an agent writes when the kind is missing.
	// Empty when it comes from elsewhere (the CI adapter names the CI file).
	File string
	// Names are the entry names that count as present inside a folder, matched
	// without regard to case, with * as wildcard (README*). A trailing "/"
	// means a folder.
	Names []string
	// RootOnly: only the root folder counts.
	RootOnly bool
	// DefaultOff: with no setting at any level the kind is off, not
	// recommended (most repositories don't need it).
	DefaultOff bool
	// Tell decides the result. Nil means: look for Names in the folders.
	Tell func(k Kind, f Facts) Result
}

// Registry is an ordered set of kinds.
type Registry struct {
	kinds []Kind
}

// Register adds a kind at the end. It refuses an empty or repeated name.
func (r *Registry) Register(k Kind) error {
	if k.Name == "" {
		return errors.New("repofiles: a kind needs a name")
	}
	for _, e := range r.kinds {
		if e.Name == k.Name {
			return errors.New("repofiles: kind " + k.Name + " is already registered")
		}
	}
	r.kinds = append(r.kinds, k)
	return nil
}

// Kinds returns the kinds in order.
func (r *Registry) Kinds() []Kind { return append([]Kind(nil), r.kinds...) }

// Check gives one result per kind, in registry order.
func (r *Registry) Check(f Facts) []Result {
	out := make([]Result, 0, len(r.kinds))
	for _, k := range r.kinds {
		tell := k.Tell
		if tell == nil {
			tell = tellFiles
		}
		res := tell(k, f)
		res.Kind = k.Name
		out = append(out, res)
	}
	return out
}

// Check runs the default registry.
func Check(f Facts) []Result { return Default().Check(f) }

func isRoot(p string) bool { return p == "" || p == "." || p == "/" }

func matchName(pattern, entry string) bool {
	ok, err := path.Match(strings.ToLower(pattern), strings.ToLower(entry))
	return err == nil && ok
}

// find returns the entries matching any pattern in the folders that count,
// and whether some folder that could hold one couldn't be read (or none was
// given).
func find(k Kind, folders []Folder) (found []string, unsure bool) {
	seen := false
	for _, fo := range folders {
		if k.RootOnly && !isRoot(fo.Path) {
			continue
		}
		seen = true
		if !fo.Readable {
			unsure = true
			continue
		}
		for _, e := range fo.Files {
			for _, p := range k.Names {
				if matchName(p, e) {
					found = append(found, joinPath(fo.Path, e))
					break
				}
			}
		}
	}
	return found, unsure || !seen
}

func joinPath(dir, name string) string {
	if isRoot(dir) {
		return name
	}
	return strings.TrimSuffix(dir, "/") + "/" + name
}

func tellFiles(k Kind, f Facts) Result {
	found, unsure := find(k, f.Folders)
	switch {
	case len(found) > 0:
		return Result{Status: Present, Paths: found}
	case unsure:
		return Result{Status: CantCheck, Why: "a folder's file list couldn't be read"}
	}
	return Result{Status: Missing}
}
