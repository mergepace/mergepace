package levels

import (
	"fmt"
	"strings"
)

// Values the workspace sets on a repository (docs/design/workspace/README.md,
// "The model" and "In the code"; #232). A repository's entry for a setting
// can keep, next to its own value, the value and lock the workspace set on
// it (Entry.Workspace): "Set by the workspace" (locked) or "Set by the
// workspace, may be made stricter" (stricter). So a locked or only-stricter
// value copied down from a project keeps its meaning once projects hold no
// settings.
//
// Resolve walks those values as a level of their own, between the
// organization and the repository: their locks bind the repository's own
// value exactly as a project's did before projects became groups.
// Migration 0216 (#326) copied each project's values down onto its
// repositories this way.
//
// A value copied from a project keeps the project it came from
// (FromWorkspace.CopiedFrom). Rules for agents and references are named
// after it as before (agentrules.Project: "Rules from project Mobile app",
// principle ids project:pN), so a waiver or an override of a project's
// principle still matches, and its references are still found where the
// project's were saved. Every other setting is named after the workspace.

// Setter says who set a value a repository carries from above it.
type Setter string

// SetByWorkspace is a value the workspace set on the repository. It is the
// only setter Mergepace knows: any other counts as the strictest (locked).
const SetByWorkspace Setter = "workspace"

// FromWorkspace is the value and lock the workspace set on one repository
// for one setting, kept next to the repository's own value.
//
// Lock says what the repository may do: Open ("Repositories may change
// this": the value is only the repository's default), Stricter ("Set by
// the workspace, may be made stricter") or Locked ("Set by the
// workspace"). A nil Value with a lock that isn't open locks (or floors
// with) the value in force above, as a lock without a value does at any
// level; Level.Validate refuses saving one.
type FromWorkspace struct {
	SetBy Setter `json:"set_by"`
	Value any    `json:"value,omitempty"`
	Lock  Lock   `json:"lock,omitempty"`
	// CopiedFrom is the project the value was copied from when projects
	// became groups (a Group ref: its ID and name), nil for one the
	// workspace set itself.
	CopiedFrom *Ref `json:"copied_from,omitempty"`
}

// namedFrom is the level a setting's value at a level is named after in
// what Resolve answers: the project a workspace value of rules for agents
// or references was copied from (so their principle ids, labels and saved
// references stay the project's), else the level itself.
func namedFrom(d Def, l *Level, e Entry) Ref {
	if d.keepBelow && e.copiedFrom != nil && e.copiedFrom.Kind == Group && e.copiedFrom.ID != "" {
		return *e.copiedFrom
	}
	return l.Ref
}

// lock is w's lock as Resolve uses it: a setter Mergepace doesn't know
// counts as locked (the strictest); an unknown lock is left for resolve,
// which counts it as locked too.
func (w FromWorkspace) lock() Lock {
	if w.SetBy != SetByWorkspace {
		return Locked
	}
	return w.Lock
}

// workspaceRef names the level of the values the workspace set on a
// repository: the chain's organization (the workspace), so a lock it gives
// is "locked by" the workspace on every screen and in every refusal, or a
// plain name when the chain has none.
func workspaceRef(c Chain) Ref {
	if c.Org != nil {
		return c.Org.Ref
	}
	return Ref{Kind: Org, Name: "workspace"}
}

// setByWorkspace is the level of the values the workspace set on repo, as
// Resolve walks it, named ref; nil when repo carries none.
func setByWorkspace(repo *Level, ref Ref) *Level {
	if repo == nil {
		return nil
	}
	var out *Level
	for s, e := range repo.Settings {
		if e.Workspace == nil {
			continue
		}
		if out == nil {
			out = &Level{Ref: ref, Settings: map[Setting]Entry{}}
		}
		out.Settings[s] = Entry{Value: e.Workspace.Value, Lock: e.Workspace.lock(), copiedFrom: e.Workspace.CopiedFrom}
	}
	return out
}

// walk is the levels Resolve walks for chain, top first: the server, the
// organization, the values the workspace set on the repository
// (setByWorkspace) and the repository. Missing levels are nil, except the
// workspace's values, which are left out when there are none, so a chain
// without them walks the three levels of the chain. The repository is
// always last.
func walk(c Chain, server *Level) []*Level {
	top := []*Level{server, c.Org}
	if ws := setByWorkspace(c.Repo, workspaceRef(c)); ws != nil {
		top = append(top, ws)
	}
	return append(top, c.Repo)
}

// above is the levels above a level of kind k in walk's top, top first
// (all but the repository for Repo).
func above(top []*Level, k Kind) []*Level {
	switch k {
	case Server:
		return nil
	case Org:
		return top[:1]
	}
	return top[:len(top)-1]
}

// checkWorkspaceValues is Level.Validate's check of the values the
// workspace set on a repository: only a repository carries them, the
// setter must be one Mergepace knows, a lock that isn't open needs its
// value, and the value and lock must pass the checks any level's do.
func checkWorkspaceValues(l Level) error {
	var ws Level
	for s, e := range l.Settings {
		w := e.Workspace
		if w == nil {
			continue
		}
		if l.Ref.Kind != Repo {
			return fmt.Errorf("%s at %s has a value set by the workspace, but only a repository carries those. Set it at %s itself.", s, where(l.Ref), where(l.Ref))
		}
		if w.SetBy != SetByWorkspace {
			return fmt.Errorf("%s at %s was set by %q, which Mergepace doesn't know. Only the workspace sets values on a repository.", s, where(l.Ref), w.SetBy)
		}
		if w.Value == nil && w.Lock != "" && w.Lock != Open {
			return fmt.Errorf("%s at %s is set by the workspace without a value. Set the value as well as the lock.", s, where(l.Ref))
		}
		if ws.Settings == nil {
			ws = Level{Ref: Ref{Kind: Org, Name: "workspace (on " + levelName(l.Ref) + ")"}, Settings: map[Setting]Entry{}}
		}
		ws.Settings[s] = Entry{Value: w.Value, Lock: w.Lock}
	}
	if ws.Settings == nil {
		return nil
	}
	return ws.Validate()
}

// RepoSaveHeld says why the value the workspace set on repo stops the
// repository saving v as its own value of s, or nil when it doesn't: one
// "Set by the workspace" stops every change, one "Set by the workspace,
// may be made stricter" stops a value looser than the workspace's (v nil,
// the repository's own value removed, is never looser: the workspace's
// then applies). A setter or lock Mergepace doesn't know counts as "Set by
// the workspace", and a workspace value it can't use as the strictest
// (fail closed). It looks at the repository's own entry only: locks of the
// levels above are Resolve's (Resolved.LockedBy and Floors).
func RepoSaveHeld(repo Level, s Setting, v any) error {
	w := repo.Settings[s].Workspace
	if w == nil {
		return nil
	}
	d, ok := Lookup(s)
	if !ok {
		return fmt.Errorf("Unknown setting %q. It can't be saved.", s)
	}
	name := strings.ToLower(d.Name)
	if on, _ := v.(bool); on && d.anyOn {
		return nil // pausing is never blocked
	}
	switch lock := w.lock(); {
	case lock == "" || lock == Open:
		return nil
	case lock == Stricter && d.CanBeStricter():
		if v == nil {
			return nil
		}
		if _, usable := d.usable(w.Value); !usable {
			return fmt.Errorf("The workspace's value of %s can't be read, so this repository can't change it. Ask a workspace admin to set it again.", name)
		}
		if LooserThan(s, w.Value, v) {
			return fmt.Errorf("%s is set by the workspace, and this repository may only make it stricter: %s. Pick a stricter value, or ask a workspace admin.", d.Name, d.StricterWay)
		}
		return nil
	}
	return fmt.Errorf("%s is set by the workspace, so this repository can't change it. Only workspace admins can change it.", d.Name)
}

// Above is c without the repository's own values and locks: what the
// repository follows when it sets none of its own. The values the
// workspace set on it stay (Entry.Workspace), since they sit above the
// repository's own, where a project's level did (#327).
func Above(c Chain) Chain {
	if c.Repo == nil {
		return c
	}
	var ws *Level
	for s, e := range c.Repo.Settings {
		if e.Workspace == nil {
			continue
		}
		if ws == nil {
			ws = &Level{Ref: c.Repo.Ref, Settings: map[Setting]Entry{}}
		}
		ws.Settings[s] = Entry{Workspace: e.Workspace}
	}
	c.Repo = ws
	return c
}

// workspaceNamed names a workspace in a preview or a decision, which can be
// about two of them: "workspace fabrikam", or "the workspace" when its name
// isn't known.
func workspaceNamed(name string) string {
	if name == "" || name == "workspace" {
		return "the workspace"
	}
	return "workspace " + name
}
