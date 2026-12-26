package web

// Today › Since you were last here (#3273; docs/design/ui, "After launch" ›
// Today and "Saving (one model)"): the saved changes of the repository's
// rules, mode and limits made since the person viewing last opened Today,
// newest first, each with who, before → after and when. The newest change
// of each setting has Undo (Restore the earlier rules, for the merge
// rules), for admins: it posts to the Rules page's Undo (undoRules), the
// path Rules › Recent changes uses, so it is checked again there and a
// change back that loosens anything asks "Looser:" first, listing every
// looser line, before anything is saved.
//
// Each person's last visit is kept in the database per person and
// repository (store.DB.LastVisit), so it survives a restart and every
// server copy reads the same one. Without sign-in there is no person, and
// without a database no history: the section isn't shown.

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// sinceShown is the most changes the section lists; the rest are "and N
// more", linking to Rules › Recent changes.
const sinceShown = 10

// sinceGap is how long after a person's latest page load a load still
// belongs to the same visit: a reload, or coming back from Undo, keeps
// the same "last here" time and list.
const sinceGap = 30 * time.Minute

// sinceWait bounds the reads, so the page never waits on them long.
const sinceWait = 3 * time.Second

// sinceUndo is the words of a change's Undo button; the merge rules use
// recentRestoreWords' "Restore the earlier rules", as on Rules.
const sinceUndo = "Undo"

// lastVisitStore keeps each person's last visit to a repository (store.DB).
type lastVisitStore interface {
	LastVisit(ctx context.Context, repo string, person int64, now time.Time, gap time.Duration) (time.Time, error)
}

// sinceLastView is the section; nil when it isn't shown (no change since
// the last visit, a first visit, nobody signed in, no database).
type sinceLastView struct {
	Repo string
	// Last is when the person was last here.
	Last time.Time
	List []sinceLine
	// More is how many more changes there are than listed; AtLeast says
	// there may be more than that (the read is capped).
	More    int
	AtLeast bool
	// CanEdit: the viewer is an admin here, so Undo is shown (and checked
	// again when pressed).
	CanEdit bool
	// Undoable: at least one line has Undo, so the page says they ask first.
	Undoable bool
	// Merged is how many pull requests merged since Last (from the events
	// Today already reads); Stuck is how many things are stuck now (the
	// Stuck now card's rows), set by the page. The mockup's first line
	// shows when either is above 0.
	Merged, Stuck int
}

// Summary is the section's first line, "3 pull requests merged · 1 stuck",
// or "" when there is nothing to say.
func (v *sinceLastView) Summary() string {
	var parts []string
	if v.Merged > 0 {
		parts = append(parts, plural(v.Merged, "pull request", "pull requests")+" merged")
	}
	if v.Stuck > 0 {
		parts = append(parts, strconv.Itoa(v.Stuck)+" stuck")
	}
	return strings.Join(parts, " · ")
}

// holdingWork is lines without tests that fail at random: those hold no
// work, so what counts things that are stuck leaves them out.
func holdingWork(lines []stuckLine) []stuckLine {
	return slices.DeleteFunc(slices.Clone(lines), func(l stuckLine) bool { return l.Kind == stuck.FlakyTest })
}

// sinceLine is one change: who · what: before → after · when, with Undo
// when it can be undone.
type sinceLine struct {
	Who, What, Change string
	At                time.Time
	// Setting and Version are what Undo sends; Undo is its button's words,
	// "" when the change can't be undone from here (a later change of the
	// same setting, or one the level's checks would refuse).
	Setting string
	Version int64
	Undo    string
}

// sinceLastFor records this page load as the viewer's visit to repo and
// returns the changes made since their visit before it.
func (s *Server) sinceLastFor(r *http.Request, repo string) *sinceLastView {
	_, person := s.userID(r)
	if person <= 0 {
		return nil
	}
	db := s.levelsStore()
	if db == nil {
		return nil
	}
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	visits, ok := db.(lastVisitStore)
	if !ok {
		return nil
	}
	rc, ok := db.(recentChangesStore)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), sinceWait)
	defer cancel()
	last, err := visits.LastVisit(ctx, repo, person, s.now(), sinceGap)
	if err != nil {
		s.Log.Warn("today: couldn't keep the last visit", "repo", repo, "err", err)
		return nil
	}
	if last.IsZero() {
		return nil // a first visit: nothing to compare with
	}
	sr, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	var list []store.RecentChange
	if err == nil {
		list, err = rc.RecentChanges(ctx, levels.Ref{Kind: levels.Repo, ID: store.RepoKey(sr.Host, sr.RepoID), Name: sr.Name}, store.MaxRecentChanges)
	}
	if err != nil {
		s.Log.Warn("today: couldn't read the changes since the last visit", "repo", repo, "err", err)
		return nil
	}
	return s.sinceLastView(ctx, r, repo, last, list, len(list) >= store.MaxRecentChanges)
}

// sinceLastView builds the section from list (newest first) for changes
// after last; capped says list is only the newest of more.
func (s *Server) sinceLastView(ctx context.Context, r *http.Request, repo string, last time.Time, list []store.RecentChange, capped bool) *sinceLastView {
	var after []store.RecentChange
	for _, c := range list {
		if c.At.After(last) {
			after = append(after, c)
		}
	}
	if len(after) == 0 {
		return nil
	}
	v := &sinceLastView{Repo: repo, Last: last, Merged: s.mergedAfter(repo, last)}
	if len(after) > sinceShown {
		v.More = len(after) - sinceShown
		v.AtLeast = capped && len(after) == len(list)
		after = after[:sinceShown]
	}
	v.CanEdit = s.canEdit(ctx, r, repo)
	var undoable []bool
	if v.CanEdit {
		undoable = s.recentRestorable(ctx, repo, after)
	}
	for i, c := range after {
		d, _ := levels.Lookup(c.Setting)
		line := sinceLine{Who: recentWho(c.By), What: d.Name, Change: recentChangeText(c), At: c.At}
		if i < len(undoable) && undoable[i] {
			line.Setting, line.Version, line.Undo = string(c.Setting), c.Version, sinceUndo
			if c.Setting == levels.Merge {
				line.Undo = recentRestoreWords(c.Setting)
			}
			v.Undoable = true
		}
		v.List = append(v.List, line)
	}
	return v
}

// mergedAfter counts the pull requests that merged in repo after last, from
// the events Today reads already (each pull request once); 0 without events.
func (s *Server) mergedAfter(repo string, last time.Time) int {
	if s.Events == nil {
		return 0
	}
	seen := map[int]bool{}
	for _, e := range s.Events.Recent(repo, events.KeepPerRepo) { // newest first
		if !e.At.After(last) {
			break
		}
		if e.Kind == events.PRMerged && e.PR > 0 {
			seen[e.PR] = true
		}
	}
	return len(seen)
}

// Rows are the changes as shared rows: what and the change, then who and
// when, with Undo where it can be (it posts to the Rules page's Undo).
func (v *sinceLastView) Rows() []uiRow {
	var out []uiRow
	for _, l := range v.List {
		row := uiRow{Title: l.What + ": " + l.Change, LineHTML: cells(cellText(l.Who+" · "), when(l.At))}
		if l.Undo != "" && v.CanEdit {
			row.Action = &uiAction{Label: l.Undo, Post: "/r/" + v.Repo + "/rules/undo", Plain: true, Aria: l.Undo + ": " + l.What,
				Fields: []uiField{{Name: "setting", Value: l.Setting}, {Name: "v", Value: strconv.FormatInt(l.Version, 10)}}}
		}
		out = append(out, row)
	}
	if v.More > 0 {
		more := "And " + strconv.Itoa(v.More) + " more on Rules › Recent changes"
		if v.AtLeast {
			more = "And at least " + strconv.Itoa(v.More) + " more on Rules › Recent changes"
		}
		out = append(out, uiRow{Title: more, Href: "/r/" + v.Repo + "/rules?open=recent#recent-changes"})
	}
	return out
}
