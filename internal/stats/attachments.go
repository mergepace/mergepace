package stats

import (
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/attachments"
)

// MoreAttached is the key of the Report's line on files attached to tasks
// (attachments design, build step 1).
const MoreAttached = "attached"

// AttachedWindow is the time the attached files line counts: the tasks
// handed out in the last 30 days, whatever period the Report shows, as
// the owner decides from 30 days of numbers.
const AttachedWindow = 30 * 24 * time.Hour

// AttachedCounts are the tasks handed out in a window and their files.
type AttachedCounts struct {
	// Handed is the tasks handed out; WithFiles those with a file.
	Handed, WithFiles int
	// ByKind is, for each kind, the tasks with at least one file of it.
	ByKind map[attachments.Kind]int
	// NotWriter is the tasks with a file whose text was written by someone
	// who can't write to the repository, or by someone Mergepace couldn't
	// tell (as the design counts them).
	NotWriter int
}

// CountAttached counts saved, the tasks kept (attachments.Saved), handed
// out in [from, to).
func CountAttached(saved []attachments.Saved, from, to time.Time) AttachedCounts {
	c := AttachedCounts{ByKind: map[attachments.Kind]int{}}
	for _, s := range saved {
		if s.At.Before(from) || !s.At.Before(to) {
			continue
		}
		c.Handed++
		if s.Count() == 0 {
			continue
		}
		c.WithFiles++
		if !s.Author.CanWrite() {
			c.NotWriter++
		}
		kinds := map[attachments.Kind]bool{}
		for _, f := range s.Files {
			kinds[f.Kind] = true
		}
		if s.More > 0 && len(kinds) == 0 {
			kinds[attachments.Other] = true
		}
		for k := range kinds {
			c.ByKind[k]++
		}
	}
	return c
}

// AttachedLine is the Report's line for c: how many of the tasks handed
// out had a file, by type, and how many came from someone who can't
// write. ok false when no task was handed out (the line is left out, never
// shown as 0).
func AttachedLine(c AttachedCounts) (MoreLine, bool) {
	if c.Handed == 0 {
		return MoreLine{}, false
	}
	l := MoreLine{
		Key:   MoreAttached,
		Label: "Tasks with attached files (30 days)",
		Value: fmt.Sprintf("%d of %d", c.WithFiles, c.Handed),
		Why: "The tasks handed out in the last 30 days whose text links to a file people attached on the git host, such as a screenshot. " +
			"Mergepace finds them by name only and opens none. Agents are told the names, but can't see the files yet.",
	}
	if c.WithFiles == 0 {
		l.Of = "none had a file"
		return l, true
	}
	var parts []string
	for _, k := range attachments.Kinds {
		n := c.ByKind[k]
		switch {
		case n == 0:
		case k == attachments.Other:
			parts = append(parts, fmt.Sprintf("%d with another type", n))
		default:
			parts = append(parts, fmt.Sprintf("%d with a %s", n, k.Label()))
		}
	}
	l.Of = strings.Join(parts, ", ")
	if c.NotWriter > 0 {
		l.Of += fmt.Sprintf(" · %d from someone who can't write here", c.NotWriter)
	}
	return l, true
}
