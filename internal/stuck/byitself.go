package stuck

import (
	"strings"
	"time"
)

const (
	// nothingToDo starts the fix of every item Mergepace is already dealing
	// with: it says what happens next, and a person has nothing to do.
	nothingToDo = "Nothing to do"
	// draftByItselfFor is how long an abandoned draft counts as Mergepace's:
	// builders were started for it by then, so one still abandoned is not
	// being helped by them.
	draftByItselfFor = 4 * time.Hour
	// byItselfFor is that time for everything else, longer than a night of
	// quiet hours or a day's limit on starts takes to pass.
	byItselfFor = 24 * time.Hour
)

// ByItself says that Mergepace, or an open task, is already dealing with the
// item, so nobody has to act: its fix says there is nothing to do, or names
// the task that fixes it. An item that lasts too long is a person's again,
// so nothing stays out of sight for good. A test being fixed has no such
// time: its task is on the list, and the item ends with FlakyWindow.
func (it Item) ByItself(now time.Time) bool {
	switch {
	case it.Kind == MainRed || it.Kind == NeedsAnswer || it.Since.IsZero():
		return false
	case it.Kind == FlakyTest:
		return strings.HasPrefix(it.Fix, beingFixedFix)
	case !strings.HasPrefix(it.Fix, nothingToDo):
		return false
	}
	limit := byItselfFor
	if it.Kind == AbandonedDraft {
		limit = draftByItselfFor
	}
	return now.Sub(it.Since) < limit
}
