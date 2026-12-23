// Package mergecount counts the pull requests merged in a repository's last
// hour, for the merges-per-hour limit, and puts the count right after a
// missed update (#510).
//
// The count comes from the code host's updates. One Mergepace was too busy to
// take may have been a merge, so the limit holds the repository from then
// (the hold). The code host can be asked instead: Run reads the merges of the
// last hour once, and a complete answer ends the hold (Read.Ends) and is
// counted from then on (LastHour). Anything else leaves the hold as it is.
//
// The hold's own time is the key of its read, saved in a Store every server
// copy shares: a newer missed update has a later time, which an older read
// never ends.
package mergecount

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
)

const (
	// Window is the time the limit counts, and the longest a hold lasts.
	Window = time.Hour
	// Settle is how long after the newest missed update the read waits: the
	// host's list can lag a moment behind a merge, and a burst of missed
	// updates then makes one read.
	Settle = 30 * time.Second
	// MaxTries is how many reads one hold gets in all. A try that failed is
	// made again after retryAfter, then twice that, and so on, so the last
	// one is about 35 minutes after the first.
	MaxTries   = 4
	retryAfter = 5 * time.Minute
	// margin is how much further back than Window a read asks, so clocks
	// that differ a little leave out no merge.
	margin = 5 * time.Minute
)

// ErrCutShort is the read's error when the host's list didn't reach back an
// hour.
var ErrCutShort = errors.New("the list of merged pull requests was cut short")

// Merge is one merged pull request.
type Merge struct {
	PR int       `json:"pr"`
	At time.Time `json:"at"`
}

// Read is what is saved about the newest read of a repository's merges.
type Read struct {
	// Hold is when the hold the read is for began.
	Hold time.Time `json:"hold"`
	// Try counts the reads begun for Hold; Tried is when the last one began.
	Try   int       `json:"try"`
	Tried time.Time `json:"tried"`
	// Done: a read answered in full, with Merges.
	Done   bool    `json:"done,omitempty"`
	Merges []Merge `json:"merges,omitempty"`
}

// Ends says whether r ends the hold that began at hold: it answered in full
// for that hold or a newer one.
func (r Read) Ends(hold time.Time) bool {
	return r.Done && !hold.IsZero() && !hold.After(r.Hold)
}

// due says whether a read for the hold that began at hold is due at now.
func (r Read) due(hold, now time.Time) bool {
	if hold.IsZero() || now.Sub(hold) < Settle || now.Sub(hold) >= Window || hold.Before(r.Hold) {
		return false
	}
	if hold.After(r.Hold) || r.Try == 0 {
		return true
	}
	return !r.Done && r.Try < MaxTries && now.Sub(r.Tried) >= retryAfter<<(r.Try-1)
}

// Edit changes a saved read: the read to save, and whether to save it.
type Edit func(cur Read) (next Read, save bool)

// Store keeps each repository's newest Read, for every server copy.
type Store interface {
	// HoldRead is repo's saved read, the zero Read when there is none.
	HoldRead(ctx context.Context, repo string) (Read, error)
	// EditHoldRead saves what edit makes of repo's saved read, one edit at
	// a time across server copies, and returns what is saved then. Reads
	// begun over Window before now may be deleted.
	EditHoldRead(ctx context.Context, repo string, now time.Time, edit Edit) (Read, error)
}

// HostRead lists the pull requests merged since since at the code host.
// complete is false when the list was cut short before it reached since.
type HostRead func(ctx context.Context, since time.Time) (merges []Merge, complete bool, err error)

// Run reads repo's merges for the hold that began at hold, if a read is due
// at now, and says whether that ended the hold. The try is saved before the
// read, so no other copy makes it too; an answer overtaken meanwhile (by a
// newer hold's read, or a later try) is dropped. With an error the hold
// stays.
func Run(ctx context.Context, st Store, read HostRead, repo string, hold, now time.Time) (ended bool, err error) {
	saved, err := st.HoldRead(ctx, repo)
	if err != nil || !saved.due(hold, now) {
		return false, err
	}
	try := 0
	if _, err := st.EditHoldRead(ctx, repo, now, func(cur Read) (Read, bool) {
		try = 0
		if !cur.due(hold, now) {
			return cur, false
		}
		if hold.After(cur.Hold) {
			cur = Read{Hold: hold}
		}
		cur.Try, cur.Tried = cur.Try+1, now
		try = cur.Try
		return cur, true
	}); err != nil || try == 0 {
		return false, err
	}
	merges, complete, err := read(ctx, now.Add(-Window-margin))
	if err == nil && !complete {
		err = ErrCutShort
	}
	if err != nil {
		return false, err
	}
	_, err = st.EditHoldRead(ctx, repo, now, func(cur Read) (Read, bool) {
		ended = cur.Hold.Equal(hold) && cur.Try == try
		if ended {
			cur.Done, cur.Merges = true, merges
		}
		return cur, ended
	})
	return ended && err == nil, err
}

// LastHour counts the pull requests merged in the hour before now, each
// once: those logs says (events not marked a person's merge), Mergepace's own
// merges, whose event may not have come yet, and those the read of a hold
// found. A read merge the logs mark a person's isn't counted; one they don't
// know is, since it can't be told whose it was.
func LastHour(now time.Time, own, read []Merge, logs ...[]events.Event) int {
	counted, persons := map[int]bool{}, map[int]bool{}
	for _, log := range logs {
		for _, e := range log {
			switch {
			case e.Kind != events.PRMerged || e.PR <= 0 || now.Sub(e.At) >= Window:
			case stats.PersonPR(e):
				persons[e.PR] = true
			default:
				counted[e.PR] = true
			}
		}
	}
	for _, m := range own {
		if now.Sub(m.At) < Window {
			counted[m.PR] = true
		}
	}
	for _, m := range read {
		if now.Sub(m.At) < Window && !persons[m.PR] {
			counted[m.PR] = true
		}
	}
	return len(counted)
}

// Memory is a Store in this copy's memory, for a server with no database.
type Memory struct {
	mu    sync.Mutex
	reads map[string]Read // by lower-case repository
}

// HoldRead is Store's.
func (m *Memory) HoldRead(_ context.Context, repo string) (Read, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads[strings.ToLower(repo)], nil
}

// EditHoldRead is Store's.
func (m *Memory) EditHoldRead(_ context.Context, repo string, now time.Time, edit Edit) (Read, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := strings.ToLower(repo)
	next, save := edit(m.reads[k])
	if !save {
		return next, nil
	}
	for r, old := range m.reads {
		if now.Sub(old.Tried) >= Window {
			delete(m.reads, r)
		}
	}
	if m.reads == nil {
		m.reads = map[string]Read{}
	}
	m.reads[k] = next
	return next, nil
}
