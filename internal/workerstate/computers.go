package workerstate

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
)

// Computer is a computer a worker waited from, as the database keeps it
// for every server copy (#1860): no key and no address, only the key's ID.
type Computer struct {
	// KeyID is its access key's ID (the nonce), never the key: two
	// computers with the same name stay two.
	KeyID string
	// Repos: the repositories a save is for; Repo: the one a listed
	// computer is of (lower case).
	Repos []string
	Repo  string
	// Role, Machine (the computer's name, cleaned by Machine), Agent (the
	// agent's kind) and Start (the command that starts it again) as the
	// worker said them.
	Role, Machine, Agent, Start string
	// At is when it was last here.
	At time.Time
}

// Book keeps the computers workers waited from, for every server copy and
// across restarts: store.DB's SaveComputer and ComputersLeft.
type Book interface {
	SaveComputer(ctx context.Context, c Computer) error
	ComputersLeft(ctx context.Context, repo string, now time.Time) ([]Computer, error)
}

// SaveEvery is the least time between two saves of one key's computer, so
// many workers don't write all the time.
const SaveEvery = time.Minute

// AllLeft is the computers that left, once for each key: gone, those this
// copy remembers (Stops.In), and saved, those the database keeps, with
// the later of the two times. read says saved could be read: then the
// database decides which left (one waiting on another copy, or whose key
// ended, isn't in it), and gone only adds a later time; otherwise gone is
// all there is. A saved one whose key waits here now (waitsNow) is left
// out. title names an agent's kind ("" when it isn't known). Newest first,
// in a steady order.
func AllLeft(gone []Stopped, saved []Computer, read bool, waitsNow func(key string) bool, title func(agent string) string) []Stopped {
	mine := make(map[string]Stopped, len(gone))
	for _, g := range gone {
		mine[g.Key] = g
	}
	byKey := mine
	if read {
		byKey = make(map[string]Stopped, len(saved))
	}
	for _, c := range saved {
		if waitsNow(c.KeyID) {
			continue
		}
		if g, ok := mine[c.KeyID]; ok && !c.At.After(g.At) {
			byKey[c.KeyID] = g
			continue
		}
		name := Agent{Title: title(c.Agent), Machine: Machine(c.Machine)}.Name()
		byKey[c.KeyID] = Stopped{Key: c.KeyID, Repos: []string{c.Repo}, Role: c.Role, Name: name, Start: Start(c.Start), At: c.At}
	}
	out := make([]Stopped, 0, len(byKey))
	for _, g := range byKey {
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b Stopped) int { return cmp.Or(b.At.Compare(a.At), strings.Compare(a.Key, b.Key)) })
	return out
}
