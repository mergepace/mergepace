// Package agentswitchtest is the agents' switches in memory, for tests.
// agentswitch.Switches calls its store one at a time, so Facts has no lock.
package agentswitchtest

import (
	"context"
	"maps"
	"strings"

	"github.com/mergepace/mergepace/internal/agentswitch"
	"github.com/mergepace/mergepace/internal/store"
)

// Facts is server_facts in memory (agentswitch.Store). Err, when set, is
// every call's answer; Reads counts the reads.
type Facts struct {
	Saved map[string]store.ServerFact
	Err   error
	Reads int
}

// Open gives f, as agentswitch.New takes it.
func (f *Facts) Open() (agentswitch.Store, error) { return f, nil }

// ServerFacts is agentswitch.Store's.
func (f *Facts) ServerFacts(_ context.Context, prefix string) (map[string]store.ServerFact, error) {
	f.Reads++
	if f.Err != nil {
		return nil, f.Err
	}
	out := maps.Clone(f.Saved)
	maps.DeleteFunc(out, func(k string, _ store.ServerFact) bool { return !strings.HasPrefix(k, prefix) })
	return out, nil
}

// SetServerFact is agentswitch.Store's.
func (f *Facts) SetServerFact(_ context.Context, name string, v store.ServerFact) error {
	if f.Err != nil {
		return f.Err
	}
	if f.Saved == nil {
		f.Saved = map[string]store.ServerFact{}
	}
	f.Saved[name] = v
	return nil
}

// ClearServerFact is agentswitch.Store's.
func (f *Facts) ClearServerFact(_ context.Context, name string) error {
	if f.Err != nil {
		return f.Err
	}
	delete(f.Saved, name)
	return nil
}
