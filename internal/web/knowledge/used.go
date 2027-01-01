package knowledge

import (
	"fmt"
	"time"

	"github.com/mergepace/mergepace/internal/wording"
)

// UsedWindow is how far back "Sent with 12 tasks" looks, and how long a
// document or skill must have been listed before it counts as not used
// (docs/design/knowledge/README.md, "What is used").
const UsedWindow = 30 * 24 * time.Hour

// Use is what the saved receipts say of the last UsedWindow: how many runs
// received anything (Runs) and how many received each document or skill
// (Sent, by its saved ID). It is built from the saved receipts only.
type Use struct {
	Runs int
	Sent map[int64]int
}

// Ran is whether tasks ran in that time. Without it a count of 0 says
// nothing (nothing was sent because nothing ran, or the receipts aren't
// known), so no count is said.
func (u Use) Ran() bool { return u.Runs > 0 }

// Count is how many tasks got document id; known is false when that isn't
// known, and then it is never to be shown as 0.
func (u Use) Count(id int64) (n int, known bool) {
	if !u.Ran() || id == 0 {
		return 0, false
	}
	return u.Sent[id], true
}

// Often is what a document or skill costs, in words: its size (about a
// quarter of a token to a character, as everywhere here) and how many tasks
// got it in the last 30 days. Nothing is said of a number that isn't known,
// and "Not sent in the last 30 days" only of one listed that long (added).
// "" when neither is known.
func Often(size int, u Use, id int64, added, now time.Time) string {
	var out string
	if size > 0 {
		out = fmt.Sprintf("About %s tokens each time it is sent.", wording.Thousands((size+3)/4))
	}
	return join(out, Sent(u, id, added, now))
}

// Sent is "Sent with 12 tasks in the last 30 days." or, for one listed that
// long and sent to none, "Not sent in the last 30 days." "" when that isn't
// known: never a 0 that only means nothing was counted.
func Sent(u Use, id int64, added, now time.Time) string {
	n, known := u.Count(id)
	switch {
	case !known:
		return ""
	case n > 0:
		return "Sent with " + wording.Count(n, "task", "tasks") + " in the last 30 days."
	case Listed(added, now):
		return "Not sent in the last 30 days."
	}
	return ""
}

func join(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + " " + b
}

// Listed is whether something added at added has been listed for the whole
// window. An unknown time (zero) never counts.
func Listed(added, now time.Time) bool {
	return !added.IsZero() && !added.After(now.Add(-UsedWindow))
}

// NotUsed marks, in docs, the documents that were not sent in the last 30
// days: only those listed that long, and only when tasks ran in that time.
// They are listed together as "Not used lately".
func NotUsed(docs []Doc, u Use, now time.Time) {
	for i, d := range docs {
		n, known := u.Count(d.SavedID)
		docs[i].Stale = known && n == 0 && Listed(d.Added, now)
	}
}
