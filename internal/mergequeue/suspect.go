package mergequeue

import (
	"path"
	"slices"
	"strings"
)

// What a red train looks at before it splits (docs/design/launch, "Merge
// planner", #1169): a failure that is only a known flaky test, or a lost
// machine, is run again once on the same commit (RunAgain); otherwise the
// one pull request that changes a failed test's file, or else its folder,
// is the likely culprit (Suspect), tested alone after the others. The guess
// only picks what is tested first: a pull request is blamed only when it
// fails alone, twice (Running.Red).

// Failure is one thing that failed on a train's commit: a test that failed
// in job Job (Test and File "" when the job named none), as the code host
// says. KnownFlaky: the same job and test failed and then passed on one
// commit recently. MachineLost: the job ended without naming a failed test
// because the machine running it was lost.
type Failure struct {
	Job, Test, File         string
	KnownFlaky, MachineLost bool
}

// RunAgain says whether a train whose run failed with fs is run again once,
// on the same commit, before any split: only when every failure is a known
// flaky test, or a job that named no failed test and lost its machine. No
// failures known says no.
func RunAgain(fs []Failure) bool {
	if len(fs) == 0 {
		return false
	}
	for _, f := range fs {
		lost := f.MachineLost && f.Test == ""
		if !f.KnownFlaky && !lost {
			return false
		}
	}
	return true
}

// Suspect is the one pull request in pulls that changes the file of a
// failed test in fs or, when none does, the one that changes a file in
// that test's folder: the likely culprit. It is 0 when no failure names a
// file, when any pull request's files aren't known (a guess could then be
// wrong for want of them), or when two or more match at the step that
// decides.
func Suspect(pulls []TrainPull, fs []Failure) int {
	var files []string
	for _, f := range fs {
		if p := cleanPath(f.File); p != "" && !slices.Contains(files, p) {
			files = append(files, p)
		}
	}
	if len(files) == 0 || len(pulls) < 2 {
		return 0
	}
	for _, p := range pulls {
		if len(p.Files) == 0 {
			return 0
		}
	}
	if n, found := onlyMatch(pulls, files, sameFile); found {
		return n
	}
	n, _ := onlyMatch(pulls, files, sameFolder)
	return n
}

// onlyMatch is the one pull request one of whose files match says matches
// one of files; found is true when at least one matched (n is then 0 when
// more than one did).
func onlyMatch(pulls []TrainPull, files []string, match func(changed, failed string) bool) (n int, found bool) {
	hits := 0
	for _, p := range pulls {
		if slices.ContainsFunc(p.Files, func(c string) bool {
			c = cleanPath(c)
			return c != "" && slices.ContainsFunc(files, func(f string) bool { return match(c, f) })
		}) {
			hits++
			n = p.Number
		}
	}
	if hits != 1 {
		n = 0
	}
	return n, hits > 0
}

// sameFile says whether changed (a repository path) is failed, the file a
// test runner named: the same path, or, when the runner named only the
// file (Go prints "a_test.go:12"), the same file name.
func sameFile(changed, failed string) bool {
	if strings.Contains(failed, "/") {
		return changed == failed
	}
	return path.Base(changed) == failed
}

// sameFolder says whether changed is in failed's folder. A runner that
// named only the file names no folder.
func sameFolder(changed, failed string) bool {
	if !strings.Contains(failed, "/") {
		return false
	}
	return path.Dir(changed) == path.Dir(failed)
}

// cleanPath is p as a repository path: no "./" in front or slashes around;
// "" for none.
func cleanPath(p string) string {
	p = strings.Trim(strings.TrimPrefix(strings.TrimSpace(p), "./"), "/")
	if p == "" || p == "." {
		return ""
	}
	return path.Clean(p)
}
