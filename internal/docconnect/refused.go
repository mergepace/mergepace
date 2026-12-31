package docconnect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/store"
)

// When a source refuses the sign-in (#1260; docs/design/docsources, "When a
// source says no"): a token that ran out makes the connection say so, once,
// rather than each document failing alone. Agents keep the text read
// before, marked with the day it was read; a connection an admin removed
// or revoked sends nothing, as before (Reader, Gate).

// RefusedError is a read's reason when title refused the connection's
// sign-in.
func RefusedError(title string) error {
	return fmt.Errorf("%s refused Mergepace's sign-in: its token or key may have run out. A workspace admin can sign in again under the workspace's Knowledge › Documents; until then agents get the text read before.", title)
}

// RefusedLine is the Documents row's words for a connection refused since
// since ("Refused since Fri Dec 25, 09:12 UTC.").
func RefusedLine(since string) string { return "Refused since " + since + "." }

// Refused is one connection of a workspace whose source refuses its
// sign-in: a Needs you item for its admins, one for each connection, never
// one for each document.
//
// Left is set instead for a connection stopped because the person who
// signed in for it left the workspace (#1366): they are named, and an
// admin connects it again.
type Refused struct {
	// Name and Title are the source's (its Spec).
	Name, Title string
	Since       time.Time
	// Left is the login of the person who signed in and left; "" for a
	// refusal.
	Left string
}

// Text is the item's title.
func (r Refused) Text() string {
	if r.Left != "" {
		return r.Title + " stopped: " + r.Left + " left the workspace"
	}
	return r.Title + " refused Mergepace's sign-in"
}

// Line is the item's one sentence: why, and what next.
func (r Refused) Line() string {
	if r.Left != "" {
		return "It read with " + r.Left + "'s account, so it stopped. An admin connects it again. Until then agents get the text read before."
	}
	return "Sign in again to read its documents. Until then agents get the text read before."
}

// Detail is the item's line of since when.
func (r Refused) Detail(when func(time.Time) string) string {
	if r.Left != "" {
		return "Stopped " + when(r.Since) + "."
	}
	return RefusedLine(when(r.Since))
}

// Action is the item's button.
func (r Refused) Action() string {
	if r.Left != "" {
		return "Connect again"
	}
	return "Sign in again"
}

// leftName is who left, in words, for c (Left).
func leftName(c store.Connection) string {
	if n := strings.TrimSpace(c.SignerLeft); n != "" {
		return n
	}
	return "the person who signed in"
}

// RefusedOf are conns' refused connections, and those whose signer left
// (store.Connection.Left), to the sources in all that read through a
// connection, in all's order: one each.
func RefusedOf(all []sources.DocSource, conns []store.Connection) []Refused {
	var out []Refused
	for _, src := range all {
		if _, through := sources.ThroughOf(src); !through {
			continue
		}
		i := slices.IndexFunc(conns, func(c store.Connection) bool { return c.Integration == src.Name() })
		switch {
		case i < 0:
		case conns[i].Left():
			out = append(out, Refused{Name: src.Name(), Title: src.Spec().Title, Since: *conns[i].SignerLeftAt, Left: leftName(conns[i])})
		case conns[i].Refused():
			out = append(out, Refused{Name: src.Name(), Title: src.Spec().Title, Since: *conns[i].RefusedAt})
		}
	}
	return out
}

// Lister lists a level's connections (*store.DB is one).
type Lister interface {
	LevelConnections(ctx context.Context, level, levelID string) ([]store.Connection, error)
}

var _ Lister = (*store.DB)(nil)

// RefusedFor are the refused connections of workspace (its level ID), read
// from the database only: none when it can't be read.
func RefusedFor(ctx context.Context, st Lister, workspace string) []Refused {
	if st == nil || workspace == "" {
		return nil
	}
	conns, err := st.LevelConnections(ctx, Level, workspace)
	if err != nil {
		return nil
	}
	return RefusedOf(sources.Default.All(), conns)
}

// Stale is what an agent is told of a page served while its connection's
// source refuses the sign-in: the day it was read, and why it may be old.
type Stale struct {
	// ReadOn is the day ("2026-12-24") of the page's own last good read
	// (#1364): the text served was read then. "" when it isn't known (a
	// page last read well before Mergepace saved that day): the note then
	// says only that it was read before the refusal.
	ReadOn string
	Note   string
}

// errNoConn is a Gate read that found no connection.
var errNoConn = errors.New("no connection")

// ReadOn says, for a page from src read through workspace's connection
// that Serves allowed, whether its source refuses the sign-in now, or its
// signer left the workspace (#1366): then
// the text served is the one read before, marked with lastGood, the day
// that page was last read well (zero when it isn't known: "Read before"
// the refusal, which is all that is known). ok is false while it doesn't
// refuse, or the connection can't be read.
func (g *Gate) ReadOn(ctx context.Context, src sources.Through, workspace string, lastGood time.Time) (Stale, bool) {
	c, err := g.conn(ctx, src, workspace)
	if err != nil {
		return Stale{}, false
	}
	var since time.Time
	var why string
	switch {
	case c.Left():
		// The person who signed in left the workspace (#1366): no name
		// goes to agents.
		since = *c.SignerLeftAt
		why = fmt.Sprintf("%s stopped on %s, as the person who connected it left the workspace", src.Spec().Title, since.UTC().Format("2 January"))
	case c.Refused():
		since = *c.RefusedAt
		why = fmt.Sprintf("%s refuses Mergepace's sign-in since %s", src.Spec().Title, since.UTC().Format("2 January"))
	default:
		return Stale{}, false
	}
	var out Stale
	read := "Read before " + since.UTC().Format("2 January 2006")
	if !lastGood.IsZero() {
		out.ReadOn = lastGood.UTC().Format(time.DateOnly)
		read = "Read on " + lastGood.UTC().Format("2 January 2006")
	}
	out.Note = read + ": " + why + ", so this may be out of date."
	return out, true
}
