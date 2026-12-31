package route

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
)

// The names of the chats a person guides by hand through the connector
// (#5719, #1674). The connector can't tell two chats of one account apart
// (lease.Lease.Holder is the account), so only their names do: a name that
// holds a claim is one chat's, and another chat gets a free name instead of
// the first one's task.

// PersonAgent is the agent name a person's own chat uses to work by hand
// on a connector whose launcher has several roles (#5719): that connector's
// runs carry their start's ID, and a call without one is the person's. A
// chat may add a label of its own: PersonAgent, "-" and the label.
const PersonAgent = "person"

// maxPersonLabel is the longest label after PersonAgent.
const maxPersonLabel = 40

// HandGuided says whether agent (login/name, as the connector names it) is
// a person's own hand-guided session: its name after the login is
// PersonAgent, or PersonAgent with a label of letters, digits and single
// hyphens ("person-task-1"). A name that ends in a start ID never is.
func HandGuided(agent string) bool {
	_, name, ok := strings.Cut(strings.TrimSpace(agent), "/")
	if !ok {
		return false
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == PersonAgent {
		return true
	}
	label, ok := strings.CutPrefix(name, PersonAgent+"-")
	if !ok || len(label) > maxPersonLabel {
		return false
	}
	if _, _, start := launcher.StartIDFromAgent(name); start {
		return false
	}
	for part := range strings.SplitSeq(label, "-") {
		if part == "" || strings.Trim(part, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
			return false
		}
	}
	return true
}

// chatName says whether agent, calling as holder, is a hand-guided chat on
// the connector: its holder is an account (lease.AccountHolder). A call
// with an access key is never one.
func chatName(agent, holder string) bool {
	return strings.HasPrefix(holder, "account:") && HandGuided(agent)
}

// nameTaken is the answer to a hand-guided chat that asks for work under a
// name that already holds one of active: the name is another chat's, or
// the chat's own, which goes on with its claim ID. ok is false for a free
// name and for every other caller.
func nameTaken(active []lease.Lease, agent, holder string) (res Result, ok bool) {
	if !chatName(agent, holder) {
		return Result{}, false
	}
	i := slices.IndexFunc(active, func(l lease.Lease) bool { return mine(l, agent, holder) })
	if i < 0 {
		return Result{}, false
	}
	login, name, _ := strings.Cut(strings.TrimSpace(agent), "/")
	return Result{Status: Wait, Reason: fmt.Sprintf("The name %s is in use: a chat has been working on %s under it since %s. "+
		"If you are another chat, call again with the agent name %s. "+
		"If that claim is yours, go on with its claim ID (renew_claim, add_files, release_claim); for a second task, use the new name too.",
		name, active[i].Task, active[i].Granted.UTC().Format("2 Jan 15:04 UTC"), freePersonName(active, login))}, true
}

// freePersonName is PersonAgent with a random ID ("person-7f3c") that none
// of login's active claims uses.
func freePersonName(active []lease.Lease, login string) string {
	for {
		var id [2]byte
		_, _ = rand.Read(id[:]) // never fails (crypto/rand)
		name := PersonAgent + "-" + hex.EncodeToString(id[:])
		if !slices.ContainsFunc(active, func(l lease.Lease) bool { return lease.SameAgent(l.Agent, login+"/"+name) }) {
			return name
		}
	}
}

// ownTask keeps one chat's task from another: a hand-guided chat that
// asked for work and got a claim its name held already (res is a renewal,
// not a new claim) gets nameTaken's answer instead. Any other answer stays.
func (r *Router) ownTask(ctx context.Context, repo, agent string, res Result) (Result, error) {
	holder := HolderFrom(ctx)
	if res.Lease == nil || res.Lease.Renewed.IsZero() || !chatName(agent, holder) {
		return res, nil
	}
	active, err := r.Leases.ReadActive(repo, r.now())
	if err != nil {
		return Result{}, err
	}
	if taken, ok := nameTaken(active, agent, holder); ok {
		return taken, nil
	}
	// It ended since: its name is free, so asking again gets a new claim.
	return Result{Status: Wait, Reason: "The claim this name held just ended. Ask again."}, nil
}
