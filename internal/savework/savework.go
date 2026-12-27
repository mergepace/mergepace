// Package savework saves a run's edits as it goes (no work lost, design
// docs/design/resume/README.md, sections 1 and 2): the script that commits
// them to the claim's saved branch from an index of its own, the claim it
// reads, the fixed lines its last save carries, and the loop that runs it
// every 5 minutes for agents that have no hooks (mergepace work).
//
// The script is mergepace-save.sh: the same text as the agent adapter's
// docs/agents/claude-code/mergepace-save.sh (a test keeps them the same).
package savework

import (
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Script is the saving script, run with sh.
//
//go:embed mergepace-save.sh
var Script string

// Every is how often a run's edits are saved while it works, at most.
const Every = 5 * time.Minute

// The fixed lines of a save's commit message (design section 2), each at
// the start of a line: "Mergepace-Start: s-7f3c01a9b2".
const (
	LineStart    = "Mergepace-Start"
	LineStopped  = "Mergepace-Stopped"
	LineResetsAt = "Mergepace-Resets-At"
	LineLeftOut  = "Mergepace-Left-Out"
)

// Why a run stopped, as the last save says it.
const (
	Credits   = "credits"
	TimeLimit = "time_limit"
	Error     = "error"
)

// Stop is what a save's commit message says: the run's start, why it
// stopped and when its credits reset (zero when not said), and the files
// it left out, each with its reason in brackets.
type Stop struct {
	StartID  string
	Reason   string
	ResetsAt time.Time
	LeftOut  []string
}

var startRe = regexp.MustCompile(`^s-[0-9a-f]{4,32}$`)

// Parse reads the fixed lines of a save's commit message. A line that
// isn't one of them, or whose value can't be read, is ignored; of a line
// said twice, the first counts. A reason other than the three is left
// empty, and so is a reset time without a reason.
func Parse(msg string) Stop {
	var s Stop
	seen := map[string]bool{}
	for _, l := range strings.Split(msg, "\n") {
		name, val, ok := strings.Cut(strings.TrimRight(l, "\r"), ":")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		if name == LineLeftOut {
			if val != "" && len(s.LeftOut) < 100 {
				s.LeftOut = append(s.LeftOut, val)
			}
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		switch name {
		case LineStart:
			if startRe.MatchString(val) {
				s.StartID = val
			}
		case LineStopped:
			if val == Credits || val == TimeLimit || val == Error {
				s.Reason = val
			}
		case LineResetsAt:
			if t, err := time.Parse(time.RFC3339, val); err == nil {
				s.ResetsAt = t
			}
		}
	}
	if s.Reason == "" {
		s.ResetsAt = time.Time{}
	}
	return s
}

// Claim is what the script saves: to Branch (one per claim, which
// Mergepace names under mergepace/saved/), only the files Paths cover.
type Claim struct {
	Branch string
	Paths  []string
}

var (
	branchRe = regexp.MustCompile(`^mergepace/saved/[A-Za-z0-9._/-]{1,200}$`)
	pathRe   = regexp.MustCompile(`^[A-Za-z0-9._/*?{},@+=-]{1,300}$`)
)

// ValidBranch says whether b may be a saved branch: under mergepace/saved/
// and a name git takes. The script checks the same.
func ValidBranch(b string) bool {
	if !branchRe.MatchString(b) {
		return false
	}
	return !strings.Contains(b, "..") && !strings.Contains(b, "//") && !strings.Contains(b, "/.") &&
		!strings.HasSuffix(b, "/") && !strings.HasSuffix(b, ".lock")
}

func validPath(p string) bool {
	return pathRe.MatchString(p) && !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, ":") && !strings.Contains(p, "..")
}

// ClaimFile is where the script reads the claim, in the clone's git folder
// (never committed).
const ClaimFile = "mergepace-save"

// WriteClaim saves the claim and the run's start ID where the script reads
// them (.git/mergepace-save of the clone at dir). A branch that can't be a
// saved branch is refused, and paths it can't use are left out; with none
// left, nothing is written, so nothing is saved.
func WriteClaim(dir, startID string, c Claim) error {
	if !ValidBranch(c.Branch) {
		return errors.New("not a saved branch: " + c.Branch)
	}
	var b strings.Builder
	b.WriteString("branch=" + c.Branch + "\n")
	if startRe.MatchString(startID) {
		b.WriteString("start_id=" + startID + "\n")
	}
	n := 0
	for _, p := range c.Paths {
		if validPath(p) {
			b.WriteString("path=" + p + "\n")
			n++
		}
	}
	if n == 0 {
		return errors.New("the claim names no files the script can save")
	}
	gd := filepath.Join(dir, ".git")
	if st, err := os.Stat(gd); err != nil || !st.IsDir() {
		return errors.New("no git folder in " + dir)
	}
	return os.WriteFile(filepath.Join(gd, ClaimFile), []byte(b.String()), 0o600)
}
