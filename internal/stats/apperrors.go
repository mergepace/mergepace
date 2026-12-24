package stats

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
)

// Errors from a team's own app, as the task's page and the Report say them
// (docs/design/errors/README.md, "What a person sees"). Everything here is
// worked out from what is saved (the kinds and the watches): no read of
// another service, no Server.

// ErrorKind is one saved kind of error, as the numbers need it.
type ErrorKind struct {
	Key                         string // the kind's saved key (apperrors.Report.Key)
	Type, File, Function, Group string
	Text                        string // outside text; "" once it was deleted
	Fatal                       bool
	Versions                    []string // newest last
	Seen                        int64
	FirstSeen, LastSeen         time.Time
}

// ErrorRef is the ref of the task made for a kind with this key.
func ErrorRef(key string) string {
	return apperrors.RefPrefix + key[:min(len(key), apperrors.KindRefLen)]
}

// ErrorTask is what a task made from an error shows: facts, the helper's
// notes, why it waits and what happened after the deploy.
type ErrorTask struct {
	Facts []ErrorFact
	// Quote is the error's text, outside text: shown quoted, never with
	// links made from it. "" when none is kept.
	Quote string
	// Notes is "Suggested by <who>" with the lines, "" By: none.
	NotesBy    string
	NotesLines []string
	// Waits says why the task waits, "" when it doesn't.
	Waits string
	// Result is the sentence about the fix after the deploy, "" before any
	// fix merged.
	Result string
}

// ErrorFact is one line of the facts list.
type ErrorFact struct{ Name, Value string }

// ErrorTaskFor builds the page's part for the task ref: its kinds' facts,
// the notes and wait read from its text (shown), and the watch of its fix
// (nil when none). It returns nil for a task that isn't from an error.
func ErrorTaskFor(ref string, kinds []ErrorKind, w *apperrors.Watch, shown apperrors.Shown, now time.Time) *ErrorTask {
	if !strings.HasPrefix(ref, apperrors.RefPrefix) {
		return nil
	}
	mine := kindsOf(ref, kinds, w)
	if len(mine) == 0 && w == nil && shown.By == "" {
		return nil
	}
	t := &ErrorTask{NotesBy: shown.By, NotesLines: shown.Lines}
	if len(mine) > 0 {
		var first, last time.Time
		var seen int64
		var versions []string
		for _, k := range mine {
			seen += k.Seen
			if first.IsZero() || k.FirstSeen.Before(first) {
				first = k.FirstSeen
			}
			last = laterOf(last, k.LastSeen)
			for _, v := range k.Versions {
				if !slices.Contains(versions, v) {
					versions = append(versions, v)
				}
			}
		}
		t.Facts = append(t.Facts,
			ErrorFact{"First seen", ago(first, now)},
			ErrorFact{"How often", strconv.FormatInt(seen, 10) + " times, the last " + ago(last, now)})
		if len(versions) > 0 {
			t.Facts = append(t.Facts, ErrorFact{"In version", strings.Join(versions[max(0, len(versions)-3):], ", ")})
		}
		if len(mine) == 1 {
			t.Quote = mine[0].Text
		}
	}
	if shown.WaitsFor != "" {
		t.Waits = "It waits for " + shown.WaitsFor + ", because the helper thinks they share a cause. It starts when the error is seen again, or after 7 days."
	}
	if w != nil {
		t.Result = errorResult(*w, now)
	}
	return t
}

// kindsOf are the saved kinds the task ref is about: those of the watch,
// else the one whose key makes the ref.
func kindsOf(ref string, kinds []ErrorKind, w *apperrors.Watch) []ErrorKind {
	want := []string{ref}
	if w != nil && len(w.Kinds) > 0 {
		want = w.Kinds
	}
	var out []ErrorKind
	for _, k := range kinds {
		if slices.Contains(want, ErrorRef(k.Key)) {
			out = append(out, k)
		}
	}
	return out
}

// errorResult is what happened to the fix after the deploy, in plain words
// (docs/design/errors, "After the deploy").
func errorResult(w apperrors.Watch, now time.Time) string {
	switch w.State {
	case apperrors.Fixed:
		return "Fixed. Not seen in the " + strconv.Itoa(int(apperrors.QuietFor/time.Hour)) + " hours since the deploy."
	case apperrors.Reopened:
		return "Seen again " + ago(w.Since, now) + " in a version that has the fix, so the task is open again."
	case apperrors.ToPerson:
		return "Seen again after the second fix. It needs you: no agent starts on it."
	case apperrors.Unseen:
		return "Merged. Mergepace can't see your deploys, so it can't tell if the error stopped. Setup shows the step."
	case apperrors.Released:
		return "Seen again, so it no longer waits for another task."
	case apperrors.Watching:
		if w.DeployedAt.IsZero() {
			return "Merged " + ago(w.MergedAt, now) + ". Waiting for the deploy."
		}
		return "Deployed " + ago(w.DeployedAt, now) + ". Watching for " + strconv.Itoa(int(apperrors.QuietFor/time.Hour)) + " hours to see that it stays quiet."
	}
	return ""
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// ago says how long before now t was; "not known" for no time.
func ago(t, now time.Time) string {
	if t.IsZero() {
		return "not known"
	}
	d := now.Sub(t)
	if d < time.Minute {
		return "just now"
	}
	return Duration(d) + " ago"
}

// ErrorNumbers are the Report's numbers about app errors for a period.
type ErrorNumbers struct {
	// Fixed is how many error tasks were fixed and stayed quiet.
	Fixed int
	// Median is the usual time from first seen to fixed, 0 when none is
	// known.
	Median time.Duration
	// Back is how many came back after a fix.
	Back int
	// Waited is how many tasks waited for another's fix; Quiet of them
	// stayed quiet.
	Waited, Quiet int
}

// Any says whether there is something to show.
func (n ErrorNumbers) Any() bool { return n.Fixed+n.Back+n.Waited > 0 }

// ErrorNumbersFor counts the watches that reached their state in
// [from, end). A watch holds the state of the task's latest fix only.
func ErrorNumbersFor(kinds []ErrorKind, watches []apperrors.Watch, from, end time.Time) ErrorNumbers {
	var n ErrorNumbers
	var took []time.Duration
	for _, w := range watches {
		if w.Since.Before(from) || !w.Since.Before(end) {
			continue
		}
		if w.WaitsFor != "" {
			switch w.State {
			case apperrors.Fixed:
				n.Waited++
				n.Quiet++
			case apperrors.Released:
				n.Waited++
			}
			continue
		}
		switch w.State {
		case apperrors.Fixed:
			n.Fixed++
			if w.Fixes > 1 {
				n.Back++
			}
			var first time.Time
			for _, k := range kindsOf(w.Ref, kinds, &w) {
				if first.IsZero() || k.FirstSeen.Before(first) {
					first = k.FirstSeen
				}
			}
			if !first.IsZero() && w.Since.After(first) {
				took = append(took, w.Since.Sub(first))
			}
		case apperrors.Reopened, apperrors.ToPerson:
			n.Back++
		}
	}
	if len(took) > 0 {
		slices.Sort(took)
		n.Median = took[len(took)/2]
	}
	return n
}
