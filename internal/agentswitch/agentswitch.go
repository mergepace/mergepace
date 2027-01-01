// Package agentswitch keeps which coding agents whoever runs the server
// turned off for every workspace (#1721): an agent that closed or broke is
// switched off on a page, without a code change, and on again the same way.
//
// An agent that is off isn't offered for new connections, and Mergepace
// starts nothing on the connections and workers that run it. They stay as
// they are, so turning it on again is all it takes. The package names no
// agent: the server passes the ones it knows.
package agentswitch

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/store"
)

// Agent is one agent that has a switch: its adapter's name, and its title
// on a page.
type Agent struct{ Name, Title string }

// Off is why and since when an agent is off.
type Off struct {
	Why   string
	Since time.Time
}

// Store saves the switches (*store.DB): a fact about the server for each
// agent that is off, so two presses on two agents never undo each other.
type Store interface {
	ServerFacts(ctx context.Context, prefix string) (map[string]store.ServerFact, error)
	SetServerFact(ctx context.Context, name string, f store.ServerFact) error
	ClearServerFact(ctx context.Context, name string) error
}

const (
	// factPrefix starts the name of an agent's fact.
	factPrefix = "agent_off:"
	// fresh is how long a read counts: another server copy's change is seen
	// within it.
	fresh = 30 * time.Second
	// again is how soon a read that failed is tried again.
	again = 5 * time.Second
	// wait bounds a read.
	wait = 2 * time.Second
)

// Switches answers which agents are off, from the database, read at most
// once in fresh. A nil Switches (no database) has every agent on.
type Switches struct {
	open func() (Store, error)
	now  func() time.Time

	mu   sync.Mutex
	off  map[string]Off // the last read that worked; nil: none did
	err  error          // the last read's, while off is nil
	next time.Time      // when to read again
}

// New is the switches saved in the store open gives, asked for each read and
// save: its error says that there is no database just now.
func New(open func() (Store, error), now func() time.Time) *Switches {
	return &Switches{open: open, now: now}
}

// read fills s.off when it is old. s.mu is held.
func (s *Switches) read(ctx context.Context) {
	now := s.now()
	if now.Before(s.next) {
		return
	}
	// A caller that goes away doesn't make the answer unread for the others.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
	defer cancel()
	var facts map[string]store.ServerFact
	db, err := s.open()
	if err == nil {
		facts, err = db.ServerFacts(ctx, factPrefix)
	}
	if err != nil {
		s.err, s.next = err, now.Add(again) // the last answer known stays
		return
	}
	s.off, s.err, s.next = make(map[string]Off, len(facts)), nil, now.Add(fresh)
	for name, f := range facts {
		s.off[strings.TrimPrefix(name, factPrefix)] = Off{Why: f.Value, Since: f.At}
	}
}

// All is the agents that are off, by name. The error says that they were
// never read.
func (s *Switches) All(ctx context.Context) (map[string]Off, error) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read(ctx)
	if s.off == nil {
		return nil, s.err
	}
	out := make(map[string]Off, len(s.off))
	for k, v := range s.off {
		out[k] = v
	}
	return out, nil
}

// Stopped is why nothing starts on agent name (titled title), in words that
// follow "stopped: "; "" while it is on, and for "", an agent Mergepace
// doesn't know. While the switches were never read, it isn't "" for any
// agent (fail closed), and the next call after a few seconds asks again.
func (s *Switches) Stopped(ctx context.Context, name, title string) string {
	if s == nil || name == "" {
		return ""
	}
	off, err := s.All(ctx)
	if err != nil {
		return "Mergepace couldn't read whether " + title + " is turned on here, and tries again by itself"
	}
	if _, is := off[name]; !is {
		return ""
	}
	return "whoever runs this server turned " + title + " off for everyone, and it starts again by itself once they turn it on"
}

// Turn turns agent name off, with why, or on. It counts at once here, and
// within fresh on the server's other copies.
func (s *Switches) Turn(ctx context.Context, name string, off bool, why string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	db, err := s.open()
	if err != nil {
		return err
	}
	if off {
		err = db.SetServerFact(ctx, factPrefix+name, store.ServerFact{Value: why, At: s.now()})
	} else {
		err = db.ClearServerFact(ctx, factPrefix+name)
	}
	s.next = time.Time{} // read it back, also when the save may have gone through
	return err
}
