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

// Moving one of a repository's decisions to its whole workspace, and back
// (knowledge design, "Who gets it?": one save, with one Undo). The row
// moves as it is: its words, the issue it answers, who recorded it and
// when. The caller has checked who may (a person with write access who may
// change the workspace's rules, asked fresh at the save).

// ErrFull refuses a move to a place that already has MaxPerRepo decisions
// standing: nothing standing is ever deleted to make room.
var ErrFull = errors.New("nothing was moved: there are already 5,000 decisions there, the most that is kept. Strike one that no longer holds, then try again")

// Move is one decision moving between the repository Repo and the
// workspace with ID Workspace: to the workspace, or back to Repo, at When.
type Move struct {
	ID        int64
	Repo      string
	Workspace string
	Back      bool
	When      time.Time
}

// Mover moves a decision (store.DB). It answers the decision where it is
// now, ErrGone when it isn't standing where it was to move from (struck or
// moved since it was read), and ErrFull when the other place is full.
type Mover interface {
	MoveDecision(ctx context.Context, m Move) (Decision, error)
}

// MoveForWorkspace moves the decision with the ID in id between repo and
// the workspace ws, or back when back, at now: ErrUnknownID for an ID that
// isn't one, ErrNoPlace without both places, and the Mover's errors.
func MoveForWorkspace(ctx context.Context, st Mover, repo, ws, id string, back bool, now time.Time) (Decision, error) {
	n, err := ParseID(id)
	if err != nil {
		return Decision{}, err
	}
	repo, ws = strings.TrimSpace(repo), strings.TrimSpace(ws)
	if repo == "" || ws == "" {
		return Decision{}, ErrNoPlace
	}
	return st.MoveDecision(ctx, Move{ID: n, Repo: repo, Workspace: ws, Back: back, When: now})
}
