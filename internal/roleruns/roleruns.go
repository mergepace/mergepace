// Package roleruns says how often Mergepace started an agent for each feature
// that is a role (docs/design/lean/README.md, "What a feature did"): builders,
// reviewers, the planner, the security reviewer, the QA tester, the docs
// writer, the issue sorter and the improver. It counts saved starts only, and
// only those that came to work. A start keeps the role it was made for, so
// nothing is guessed: an agent somebody runs themselves isn't a start, and a
// role with none says nothing. The docs writer is a builder on a task of its
// own, so its count is the docs and release-notes tasks agents took.
package roleruns

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/wording"
)

// Days is how far back the count goes.
const Days = 7

// Docs is the key of the docs writer's tasks in a Store's answer, beside the
// launcher roles.
const Docs = "docs"

// DocsTask starts a docs task's ref, and NotesTask is the release-notes task's:
// route.DocsRefPrefix and route.ReleaseNotesRef, which internal/store can't
// import (a test compares them).
const (
	DocsTask  = "mergepace:docs-"
	NotesTask = "mergepace:release-notes"
)

// Store counts what is saved (store.DB).
type Store interface {
	// RoleRuns is how many starts of repo since since called Mergepace, by
	// the role they were made for, and under Docs the docs and release-notes
	// tasks an agent took.
	RoleRuns(ctx context.Context, repo string, since time.Time) (map[string]int, error)
}

// roles is each feature's key in the answer, by its ID in internal/featurelist.
var roles = map[string]string{
	"builders": string(launcher.RoleBuilder), "reviewers": string(launcher.RoleReviewer), "planner": string(launcher.RolePlanner),
	"security": string(launcher.RoleSecurity), "qa": string(launcher.RoleQA), "docs": Docs, "sorter": string(launcher.RoleTriage),
	"improver": string(launcher.RoleImprover),
}

// Counts is how often each role of a repository ran in the last Days days.
type Counts map[string]int

// Read counts repo's at now.
func Read(ctx context.Context, st Store, repo string, now time.Time) (Counts, error) {
	return st.RoleRuns(ctx, repo, now.AddDate(0, 0, -Days))
}

// Line is feature's line with what it did after it, or line as it is for a
// feature that is no role or has nothing saved.
func (c Counts) Line(feature, line string) string {
	role, ok := roles[feature]
	n := c[role]
	if !ok || n <= 0 {
		return line
	}
	times := strconv.Itoa(n) + " times"
	if n == 1 {
		times = "once"
	}
	did := "Started " + times
	if role == Docs {
		did = wording.Count(n, "task", "tasks") + " taken"
	}
	return strings.TrimSpace(line + " " + did + " in the last " + strconv.Itoa(Days) + " days.")
}
