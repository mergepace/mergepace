package decisions

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Decisions for a whole workspace (knowledge design, "Decisions for a
// workspace"): recording and striking one, over a small store, with no page
// in it. The caller has checked who may.

// WorkspaceStore is what keeps a workspace's decisions (store.DB).
type WorkspaceStore interface {
	SaveDecision(ctx context.Context, d Decision) (Decision, error)
	StrikeWorkspaceDecision(ctx context.Context, ws string, id int64, who string, when time.Time) (bool, error)
}

var (
	// ErrGone refuses striking a decision that is gone, already struck or
	// of another repository or workspace.
	ErrGone = errors.New("that decision is already replaced or no longer kept: reload the page to see the list")
	// ErrUnknownID refuses a strike whose decision ID isn't one.
	ErrUnknownID = errors.New("Mergepace didn't know which decision to strike. Reload the page and press Strike on it again.")
)

// ParseID is the decision ID a Strike button sent, or ErrUnknownID.
func ParseID(id string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64)
	if err != nil || n <= 0 {
		return 0, ErrUnknownID
	}
	return n, nil
}

// From is how an agent's block marks a decision of the workspace named
// name.
func From(name string) string {
	if name = strings.TrimSpace(name); name == "" {
		return "your workspace"
	}
	return "workspace " + name
}

// Standing is how many of list still stand.
func Standing(list []Decision) int {
	n := 0
	for _, d := range list {
		if d.Struck == nil {
			n++
		}
	}
	return n
}

// RecordForWorkspace saves text as a decision for the workspace ws by who,
// at now. Text New refuses is refused, never cut.
func RecordForWorkspace(ctx context.Context, st WorkspaceStore, ws, text, who string, now time.Time) (Decision, error) {
	d, err := NewForWorkspace(ws, text, who, now)
	if err != nil {
		return Decision{}, err
	}
	return st.SaveDecision(ctx, d)
}

// StrikeForWorkspace marks the workspace ws's decision with the ID in id
// replaced by who, at now: ErrUnknownID for an ID that isn't one, ErrGone
// for one that isn't there to strike.
func StrikeForWorkspace(ctx context.Context, st WorkspaceStore, ws, id, who string, now time.Time) error {
	n, err := ParseID(id)
	if err != nil {
		return err
	}
	ok, err := st.StrikeWorkspaceDecision(ctx, ws, n, who, now)
	if err != nil {
		return err
	}
	if !ok {
		return ErrGone
	}
	return nil
}
