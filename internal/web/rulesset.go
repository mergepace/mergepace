package web

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/wording"
)

// setRow is one line of "Set for you" on the Merging page (ui design, "Rules
// and settings without typing", build step 1): what Mergepace worked out
// or uses, read-only. From marks a value that comes from the server;
// Link and Href are the one way on, when there is one.
type setRow struct {
	Name, Text string
	From       string
	Link, Href string
	// Control is the row's control for admins, saved at once (build step
	// 5): setBudget (Picks, and Value under "Other"), setAgents (a
	// stepper: Value between Min and Max; setReviewers is one too) or setMerges (a switch: On,
	// Disabled when the server has merging off everywhere). "" for none.
	Control  string
	Picks    []budgetPick
	Value    int
	Min, Max int
	// Version is the version a control sends when it isn't the page's
	// (setReviewers: the usage settings', which cover it).
	Version  string
	Other    bool // the budget isn't one of the picks: "Other" shown open
	On       bool
	Disabled bool
	// Found is what was found in the repository's files, under the risky
	// files row; nil on any other row.
	Found *foundView
}

// limitsCard is the Rules page's one-line card "How much agents may do":
// the limits in force, and the link to where they are changed.
type limitsCard struct{ Text, Href string }

// budgetPick is one of the budget's choices.
type budgetPick struct {
	N  int
	On bool
}

// budgetPicks are the budget's choices (agent starts a day); "Other" takes
// any number from 1 to settings.MaxDailyStarts.
var budgetPicks = []int{12, 24, 48, 96}

// The actions of the "Set for you" controls (posted to the settings
// address, with the version the page showed).

// setState is what the "Set for you" controls show besides the rows.
type setState struct {
	// Version is the version of the values the controls show, sent with
	// every change (setVersion).
	Version string
	// Saved: the change just made was saved; Unchanged: it changed nothing.
	Saved, Unchanged bool
	// Stale: the values changed since the page was shown; nothing was saved.
	Stale   bool
	Problem string
	Confirm *setConfirm
	// Limits is the one-line card "How much agents may do" under the merge
	// choice (#3135); nil while the settings can't be read.
	Limits *limitsCard
}

// setConfirm is the "Looser:" confirmation of a control's change: "Use it"
// sends Field=Value back with Action and the version it confirmed.
type setConfirm struct {
	Action, Field, Value string
	Lines                []string
	// Version is the version Lines were worked out against: "Use it"
	// sends it, so it saves only if nothing changed in between.
	Version string
}

// labelsMissing says which of task and question repo is missing, from the
// cached label list when canEdit (the Rules page reads it for admins
// anyway), else from the Setup checks' task label row. known is true when
// both are known to be there or missing; a label that couldn't be read is
// never taken as there.
func (s *Server) labelsMissing(ctx context.Context, repo, task, question string, canEdit bool) (taskMissing, questionMissing, known bool) {
	if canEdit && s.pickerSource(repo) != nil {
		// A slow code host doesn't hold the whole page: past the wait,
		// the row says it doesn't know.
		ctx, cancel := context.WithTimeout(ctx, s.labelsWaitFor())
		defer cancel()
		if labels, ok := s.pickerLabels(ctx, repo); ok {
			has := func(l string) bool {
				// Label names on a code host don't differ by case alone.
				return slices.ContainsFunc(labels, func(x string) bool { return strings.EqualFold(x, l) })
			}
			return !has(task), !has(question), true
		}
	}
	if s.Setup == nil {
		return false, false, false
	}
	rows, _, ok := s.Setup.Latest(repo)
	if !ok {
		return false, false, false
	}
	for _, r := range rows {
		if r.Key != setupcheck.KeyTaskLabel {
			continue
		}
		// The task label is there when its row is done, or only the
		// issues are missing; unknown otherwise. It counts only when the
		// check read this one: a renamed label waits for the next check.
		taskRead := strings.EqualFold(strings.TrimSpace(r.Label), strings.TrimSpace(task))
		taskMissing = taskRead && labelMissing(r)
		taskKnown := taskRead && (taskMissing || labelThere(r))
		// The question label counts only when the check read this one.
		questionKnown := r.QuestionExists != setupcheck.NotRead && strings.EqualFold(strings.TrimSpace(r.Question), strings.TrimSpace(question))
		questionMissing = questionKnown && r.QuestionExists == setupcheck.No
		return taskMissing, questionMissing, taskKnown && questionKnown
	}
	return false, false, false
}

// labelsWaitDefault is how long the Rules page waits for the label list
// before its Labels row says it doesn't know.
const labelsWaitDefault = 2 * time.Second

// labelsWaitFor is how long the Rules page waits for the label list.
func (s *Server) labelsWaitFor() time.Duration {
	if s.labelsWait != 0 {
		return s.labelsWait
	}
	return pageWait(labelsWaitDefault)
}

// quoted is a label name as the page shows it.
func quoted(label string) string { return "“" + label + "”" }

// hours is "an hour", "2 hours" or "1.5 hours".
func hours(h float64) string {
	if h == 1 {
		return "an hour"
	}
	return strconv.FormatFloat(h, 'f', -1, 64) + " hours"
}

// plural is "1 pattern" or "21 patterns".
var plural = wording.Count

// foundView is what "Set for you › Risky files" says about the entries
// found in the repository's own files (ui design, "Lists found in each
// repository", "On screen"). The states are: found (Kinds and Entries),
// none_found (neither), cut_short (CutShort: "at least"), cant_read
// (CantRead: the last saved entries are in force), turned_off (Off), locked
// (Locked: no control) and read_only (CanEdit false: no control).
type foundView struct {
	// Held is the page's versions for its forms (mergeForm.Held).
	Held string
	// Kinds fold the entries to one line: "dependency files (`go.mod`)".
	Kinds []foundKind
	// Entries are the full list, each with where it came from; More is how
	// many more were found than kept.
	Entries []foundEntry
	More    int
	// Off are the found entries this repository turned off (a pattern in
	// the list of Entries too, or one no longer found).
	Off []string
	// CutShort: there may be more ("at least"). CantRead: the tree can't
	// be read just now, so the last saved entries are used (from ReadAt,
	// when any are saved: Saved). CantLoad: the saved ones couldn't be read
	// yet, so more files may count as risky.
	CutShort, CantRead, CantLoad, Saved bool
	ReadAt                              string
	// Locked: a level above locks the setting (Marker names it, LockNote
	// says who can unlock it and Place is the level in words); CanEdit:
	// the repository's admins see the controls (they save under Version).
	Locked, CanEdit bool
	Marker          *uiPill
	LockNote, Place string
	// Unread: the levels above couldn't be read, so nothing can be turned
	// off or on just now (fail closed).
	Unread bool
	// Stricter is the sentence of a level above that lets this repository
	// only treat more found files as risky; NoOff are the entries it
	// doesn't let this repository turn off (no button).
	Stricter string
	NoOff    map[string]bool
	// EditNote is why settings can't be changed when it isn't "not an
	// admin" (mergeForm.EditNote).
	EditNote      string
	Version, Repo string
}

// foundKind is one fold of the found entries: a kind and up to two example
// patterns.
type foundKind struct {
	Name     string
	Examples []string
}

// foundEntry is one found pattern and the file it came from (none for
// code under docs folders, which is added whether or not one exists).
type foundEntry struct{ Pattern, From string }

// foundNow is repo's found entries, as withFound and the pages read them:
// once per head through the pages' code host, else the last saved ones.
func (s *Server) foundNow(ctx context.Context, repo string) codehost.FoundNow {
	if keptHost(ctx) {
		// A page drawn from kept state: the entries in force, and the read
		// behind the page brings them up to date. With none kept they are
		// read as always.
		if now, ok := s.trees().KeptFound(repo); ok {
			return now
		}
	}
	var rd codehost.TreeReader
	if host := s.pickerSource(repo); host != nil {
		rd = pickerTrees{host}
	}
	return s.trees().Found(ctx, rd, repo, "", time.Time{})
}

// foundUnreadText is why nothing about the found files can be changed
// while the levels above can't be read.
const foundUnreadText = "Mergepace can't read the settings above this repository just now, so found files can't be turned off or on. Try again in a minute."

// UnreadText is foundUnreadText, for the template.
func (v *foundView) UnreadText() string { return foundUnreadText }
