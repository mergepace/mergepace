package codehost

import (
	"context"
	"net/http"
	"time"
)

// Event is what a webhook event is about, as far as it names it: outside
// text, believed only once CheckEvent passed.
type Event struct {
	Change int    // a change's number; 0 when it names none
	SHA    string // the commit whose runs it tells of; "" for none
	Step   *Step  // what happened to Change itself; nil for anything else
}

// Step is one thing that happened to a change.
type Step struct {
	What          StepKind
	At            time.Time // zero when it can't be read
	Title, Body   string
	Head, Base    string // its branches
	HeadSHA       string
	FromFork      bool   // also when that can't be told
	DefaultBranch string // the repository's, "" when it isn't named
	MergeCommit   string // the commit that brought it in, once merged
}

// StepKind is the kind of a Step.
type StepKind string

// The kinds of a Step. StepClosed is closed without merging.
const (
	StepOpened   StepKind = "opened"
	StepReopened StepKind = "reopened"
	StepPushed   StepKind = "pushed"
	StepMerged   StepKind = "merged"
	StepClosed   StepKind = "closed"
)

// Hooker is the optional webhook part of a host (CapWebhooks;
// docs/design/hosts, section 1: one webhook per repository with a secret
// only Mergepace knows, re-checked daily and re-added if removed). It sits
// beside Host, not on it; the core asks with a type assertion, and a host
// without it is read without events (it polls). The core calls
// EnsureWebhook when a repository is connected, on the daily re-check and
// when the connection's webhook secret is replaced, and CheckEvent on every
// event that arrives, before it reads anything of the event.
//
// Secret: neither method logs it, returns it or puts it in an error, and
// no error holds the connection's token or the host's answer.
type Hooker interface {
	// EnsureWebhook makes sure repository repoID has exactly one webhook at
	// hookURL that sends every event Mergepace reacts to, with secret. A
	// complete hook there is left as it is (the host never shows its secret
	// back) unless replace is true: then it is written again with secret, so
	// a replaced secret reaches a hook that is otherwise complete. One at
	// hookURL that is incomplete is fixed, its secret set; with none, one is
	// added. It never makes a second hook at one address. wrote is true when
	// it wrote (added, fixed or replaced a hook), false when there was
	// nothing to do. An unusable secret or hookURL sends nothing; the host
	// refusing is an error that says what to do, never a guess that it
	// worked.
	EnsureWebhook(ctx context.Context, repoID, hookURL string, secret []byte, replace bool) (wrote bool, err error)

	// CheckEvent checks that an incoming event, with headers h and the exact
	// body, came from a hook holding secret: compared in constant time
	// through internal/integration/sign. A missing, repeated or wrong
	// secret or signature, or an empty secret, is refused with an error
	// that says what to do. A nil error is the only pass.
	CheckEvent(h http.Header, body, secret []byte) error
}
