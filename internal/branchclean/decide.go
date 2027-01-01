// Package branchclean deletes agents' branches that were left over once
// their task ended (#1647): a branch that never got a pull request, or one
// pushed again after its merge, or the <branch>-2 a builder pushed when the
// name was taken. The code host deletes a branch when its pull request
// merges, and Mergepace's own mergepace/ branches are cleaned elsewhere
// (internal/savework, merge trains); nothing else deleted these.
//
// Facts decide (Decide): a branch is deleted only when it is an agent's
// branch, its task's issue is closed, no open change comes from it or goes
// into it, no claim is live on it, it isn't the default or a protected
// branch, and its last push is older than the wait. A fact that can't be
// read keeps it. Its head is read again right before the delete, so a push
// in between keeps it, and each delete is recorded with the branch's name
// and last commit, so it can be made again.
package branchclean

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
)

// Tri is a fact that may be unread.
type Tri int8

const (
	Unread Tri = iota // couldn't be read: counts as the answer that keeps the branch
	No
	Yes
)

// TriOf is Yes for true and No for false.
func TriOf(b bool) Tri {
	if b {
		return Yes
	}
	return No
}

// Facts are what decides one branch.
type Facts struct {
	Branch codehost.Branch
	// Default is true for the repository's default branch.
	Default bool
	// Task is the issue the branch's name says it is for (Match), 0 for a
	// branch that isn't an agent's.
	Task int
	// Issue is the task's issue as read: "open", "closed", or "" unread.
	Issue string
	// From and Into say whether an open change comes from the branch or
	// goes into it.
	From, Into Tri
	// Claimed says whether a claim is live on the branch's task or on the
	// branch itself.
	Claimed Tri
	// LastPush is when the branch was last pushed to, as far as Mergepace
	// knows; zero when it can't tell.
	LastPush time.Time
}

// Why is why a branch is kept, or WhyDelete.
type Why string

const (
	WhyDelete    Why = "delete"
	WhyDefault   Why = "default branch"
	WhyProtected Why = "protected"
	WhyNotAgent  Why = "not an agent's branch"
	WhyIssueOpen Why = "its issue is open"
	WhyFrom      Why = "an open pull request comes from it"
	WhyInto      Why = "an open pull request goes into it"
	WhyClaimed   Why = "a claim is live on it"
	WhyRecent    Why = "pushed to within the wait"
	WhyUnread    Why = "a fact couldn't be read"
)

// Decide says whether the branch f is about may be deleted at now, wait
// after its last push, and if not, why not. Every fact must say so: one
// that is unread keeps the branch (fail closed).
func Decide(f Facts, wait time.Duration, now time.Time) (bool, Why) {
	switch {
	case f.Default:
		return false, WhyDefault
	case f.Branch.Protected:
		return false, WhyProtected
	case f.Task <= 0:
		return false, WhyNotAgent
	case f.Issue == "open":
		return false, WhyIssueOpen
	case f.From == Yes:
		return false, WhyFrom
	case f.Into == Yes:
		return false, WhyInto
	case f.Claimed == Yes:
		return false, WhyClaimed
	case f.Issue != "closed" || f.From != No || f.Into != No || f.Claimed != No || f.LastPush.IsZero() || wait <= 0:
		return false, WhyUnread
	case now.Sub(f.LastPush) < wait:
		return false, WhyRecent
	}
	return true, WhyDelete
}

// Matcher tells an agent's branch from the repository's branch name
// pattern (agents.branch_name), and gives the issue it is for.
type Matcher struct{ re *regexp.Regexp }

// ownPrefix starts Mergepace's own branches, which are cleaned elsewhere
// and never here.
const ownPrefix = "mergepace/"

// NewMatcher reads pattern as config.BranchNameOrDefault does: one that
// can't be used is the default.
func NewMatcher(pattern string) Matcher {
	p := config.BranchNameOrDefault(pattern)
	var b strings.Builder
	b.WriteString("^")
	for p != "" {
		switch {
		case strings.HasPrefix(p, "-{slug}"):
			b.WriteString(`(?:-[a-z0-9-]{1,80})?`)
			p = p[len("-{slug}"):]
		case strings.HasPrefix(p, "{slug}"):
			b.WriteString(`[a-z0-9-]{0,80}`)
			p = p[len("{slug}"):]
		case strings.HasPrefix(p, "{type}"):
			b.WriteString(`[a-z0-9-]{1,20}`)
			p = p[len("{type}"):]
		case strings.HasPrefix(p, "{issue}"), strings.HasPrefix(p, "{task}"):
			b.WriteString(`([1-9][0-9]{0,9})`)
			p = p[strings.IndexByte(p, '}')+1:]
		default:
			b.WriteString(regexp.QuoteMeta(p[:1]))
			p = p[1:]
		}
	}
	// A builder whose branch name was taken pushes <branch>-2, -3, …
	b.WriteString(`(?:-[0-9]{1,3})?$`)
	return Matcher{re: regexp.MustCompile(b.String())}
}

// Task is the issue branch is an agent's branch for, or 0 when it isn't
// one: it doesn't fit the pattern, it is one of Mergepace's own, or the
// numbers in it disagree.
func (m Matcher) Task(branch string) int {
	if m.re == nil || strings.HasPrefix(branch, ownPrefix) {
		return 0
	}
	sub := m.re.FindStringSubmatch(branch)
	if sub == nil {
		return 0
	}
	n := 0
	for _, s := range sub[1:] {
		v, err := strconv.Atoi(s)
		if err != nil || n != 0 && v != n {
			return 0
		}
		n = v
	}
	return n
}
