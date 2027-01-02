// Package livepublic serves the live page (docs/design/visitors/README.md,
// "The live page"): what anyone sees at /live/{owner}/{name} without signing
// in, and the same facts at /live/{owner}/{name}.json.
//
// A visit reads one saved row and nothing else: never the code host, never
// Today's cards. The row is written behind Today's own reads (Publish), holds
// only internal/livepage's fields, and says whether the repository was
// confirmed public. Anything else (not listed, private, gone, not confirmed)
// is the same "not found".
package livepublic

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/livepage"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/web/snap"
	"github.com/mergepace/mergepace/internal/web/ui"
)

const (
	// page is the saved row's name in the page store.
	page = "live_public"
	// remake is how long one answer serves everyone before the row is read
	// again.
	remake = 15 * time.Second
	// confirmedFor is how long a repository counts as public after it was
	// last confirmed: a backstop for a missed webhook.
	confirmedFor = 24 * time.Hour
	// unaskedFor is how long after that the page stays while the code host
	// can't be asked: a moment's trouble doesn't take it away, and a
	// repository turned private meanwhile isn't shown for longer.
	unaskedFor = time.Hour
	// keptAfterError is how long the last answer still serves while the row
	// can't be read.
	keptAfterError = time.Minute
	// countFor is how long the count of a week's merges is used while no
	// newer merge came in.
	countFor = 10 * time.Minute
	readTime = 2 * time.Second
	saveTime = 10 * time.Second
)

// Answer is what the code host says about a repository.
type Answer int

// The answers. The zero value hides the page.
const (
	NotPublic Answer = iota // private, or no longer there under its name
	Public
	NotAsked // the code host couldn't be asked just now
)

// Row is what is saved for a listed repository.
type Row struct {
	// Public: the code host said the repository is public, last at
	// Confirmed. At is when the read this row was made from began.
	Public    bool          `json:"public"`
	Confirmed time.Time     `json:"confirmed"`
	At        time.Time     `json:"at"`
	View      livepage.View `json:"view"`
	// Newest is the newest merge's number and Counted when the week's merges
	// were counted and that merge's steps read: both are kept while they
	// can't have changed much.
	Newest  int       `json:"newest"`
	Counted time.Time `json:"counted"`
	// Own: the merges and the steps are the repository's own, none from an
	// older one that had its name (#1573). A row saved before that says no,
	// so nothing of it is kept.
	Own bool `json:"own"`
}

// Deps is what the page takes from the server.
type Deps struct {
	// Listed is the repository's name as the server's setting writes it.
	Listed func(repo string) (string, bool)
	// Store keeps the rows, nil for none (then there is no live page).
	Store func() snap.Store
	// Allow counts a visit from r's address.
	Allow func(r *http.Request) (ok bool, wait time.Duration)
	// Refuse answers a visit over the limit.
	Refuse func(w http.ResponseWriter, wait time.Duration)
	// Render draws the page.
	Render func(w http.ResponseWriter, code int, s Screen)
	Now    func() time.Time
	Log    *slog.Logger
}

// Page is the live page of every listed repository.
type Page struct {
	Deps
	mu   sync.Mutex
	kept map[string]*answer // by the listed name, so never more than the list
}

// answer is a repository's last read row.
type answer struct {
	mu    sync.Mutex
	row   Row
	ok    bool
	read  time.Time // when the row was last asked for
	right time.Time // when it was last read without an error
}

// New is a page on d.
func New(d Deps) *Page { return &Page{Deps: d, kept: map[string]*answer{}} }

func (p *Page) slot(name string) *answer {
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.kept[name]
	if a == nil {
		a = &answer{}
		p.kept[name] = a
	}
	return a
}

// view is repo's public view now, and whether there is one.
func (p *Page) view(ctx context.Context, repo string) (string, livepage.View, bool) {
	name, listed := p.Listed(repo)
	if !listed {
		return "", livepage.View{}, false
	}
	a, now := p.slot(name), p.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.read.IsZero() || now.Sub(a.read) >= remake {
		// The read serves everyone, so it doesn't end with this visitor.
		row, found, err := p.load(context.WithoutCancel(ctx), name)
		a.read = now
		switch {
		case err == nil:
			a.row, a.ok, a.right = row, found, now
		case now.Sub(a.right) >= keptAfterError:
			a.ok = false // it may have turned private meanwhile
		}
	}
	if !a.ok || !a.row.Public || now.Sub(a.row.Confirmed) >= confirmedFor {
		return "", livepage.View{}, false
	}
	v := a.row.View
	if v.Updated.IsZero() || now.Sub(v.Updated) > livepage.BehindAfter {
		v.Behind = livepage.BehindWords
	}
	return name, v, true
}

func (p *Page) load(ctx context.Context, name string) (row Row, found bool, err error) {
	st := p.Store()
	if st == nil {
		return Row{}, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	b, _, found, err := st.PageSnap(ctx, name, page)
	if err == nil && found {
		err = json.Unmarshal(b, &row)
	}
	if err != nil {
		p.Log.Warn("live page: couldn't read its saved answer", "repo", name, "err", err)
		return Row{}, false, err
	}
	if row.Confirmed.IsZero() {
		row.Confirmed = row.At // saved before the two were kept apart (#1139)
	}
	return row, found, nil
}

func (p *Page) save(ctx context.Context, name string, row Row) error {
	st := p.Store()
	if st == nil {
		return nil
	}
	b, err := json.Marshal(row)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTime)
	defer cancel()
	return st.SavePageSnap(ctx, name, page, b, row.At)
}

// Facts is what a read of Today's cards gives the live page.
type Facts struct {
	livepage.Facts
	// Newest is the newest merge's number, 0 for none.
	Newest int
	// Unread: it isn't known yet since when the repository exists, so none of
	// its merges can be told from an older repository's with the same name.
	// The facts then hold none, and the last ones known to be its own stay.
	Unread bool
	// Public asks whether the repository is public; fresh means a kept
	// answer won't do.
	Public func(ctx context.Context, fresh bool) Answer
	// Week counts the merges of the last 7 days, and Events are the saved
	// events of the newest merge's pull request.
	Week   func(ctx context.Context) (int, error)
	Events func(ctx context.Context) ([]events.Event, error)
	// Headline is the week's headline numbers from saved rows; nil for none
	// (too few pull requests, nothing counted) and an error when they
	// couldn't be read, which keeps the last row's.
	Headline func(ctx context.Context) (*livepage.WeekFacts, error)
}

// Publish saves repo's public view from the facts of a read of Today's cards.
// It does nothing for a repository that isn't listed, and saves "not public"
// unless the code host says it is public. When the code host can't be asked,
// a page confirmed less than unaskedFor ago stays, and a hidden one stays
// hidden. at is when the read began: a row saved after that (Hide) wins.
func (p *Page) Publish(ctx context.Context, repo string, at time.Time, f Facts) {
	name, listed := p.Listed(repo)
	if !listed {
		return
	}
	last, found, err := p.load(ctx, name)
	shown := err == nil && found && last.Public
	confirmed := at
	answer := f.Public(ctx, !shown)
	if answer == NotAsked {
		if err != nil {
			return // nor can the last answer be read: leave it as it is
		}
		confirmed = last.Confirmed
	}
	if answer == NotPublic || answer == NotAsked && (!shown || at.Sub(confirmed) >= unaskedFor) {
		if err := p.save(ctx, name, Row{At: at}); err != nil {
			p.Log.Error("live page: couldn't save that a repository isn't public", "repo", name, "err", err)
		}
		return
	}
	own := last.Public && last.Own // else nothing of the last row is kept
	row := Row{Public: true, Confirmed: confirmed, At: at, Newest: f.Newest, Counted: last.Counted, Own: true}
	switch {
	case f.Unread:
		row.Newest, row.Counted = 0, time.Time{}
	case own && last.Newest == f.Newest && at.Sub(last.Counted) < countFor:
		f.MergesLast7, f.Followed = last.View.Main.Merges7Days, nil
		for _, s := range last.View.Followed.Steps {
			f.Followed = append(f.Followed, livepage.Step{Words: s.Words, At: s.At})
		}
	default:
		n, werr := f.Week(ctx)
		evs, eerr := f.Events(ctx)
		if werr != nil || eerr != nil {
			p.Log.Warn("live page: couldn't read the merges", "repo", name, "week", werr, "events", eerr)
		} else {
			row.Counted = at
		}
		f.MergesLast7, f.Followed = n, Steps(evs)
	}
	var weekErr error
	if f.Headline != nil {
		f.WeekNumbers, weekErr = f.Headline(ctx)
		if weekErr != nil {
			p.Log.Warn("live page: couldn't read the week's numbers", "repo", name, "err", weekErr)
		}
	}
	row.View = livepage.Build(f.Facts, at)
	if weekErr != nil && own {
		row.View.Week = last.View.Week
	}
	if f.Unread && own {
		row.Newest, row.Counted = last.Newest, last.Counted
		row.View.Merges, row.View.Main.Merges7Days, row.View.Followed = last.View.Merges, last.View.Main.Merges7Days, last.View.Followed
	}
	if err := p.save(ctx, name, row); err != nil {
		p.Log.Warn("live page: couldn't save its answer", "repo", name, "err", err)
	}
}

// Hide takes repo's live page away now: it turned private, or Mergepace was
// removed from it. The next read that finds it public brings it back.
func (p *Page) Hide(ctx context.Context, repo string) {
	name, listed := p.Listed(repo)
	if !listed {
		return
	}
	now := p.Now()
	a := p.slot(name)
	a.mu.Lock()
	a.ok, a.read, a.right = false, now, now
	a.mu.Unlock()
	if err := p.save(ctx, name, Row{At: now}); err != nil {
		p.Log.Error("live page: couldn't take a page away on every server copy", "repo", name, "err", err)
	}
}

// Steps is a merged change from opened to its newest merge, in at most
// livepage.MaxSteps steps. It names nobody.
func Steps(evs []events.Event) []livepage.Step {
	evs = slices.Clone(evs)
	slices.SortStableFunc(evs, func(a, b events.Event) int { return a.At.Compare(b.At) })
	var out []livepage.Step
	add := func(e events.Event, words string) { out = append(out, livepage.Step{Words: words, At: e.At}) }
	// Merged, undone and merged again: the newest merge ends it.
	merged := -1
	for i, e := range evs {
		if e.Kind == events.PRMerged {
			merged = i
		}
	}
	if merged >= 0 {
		evs = evs[:merged+1]
	}
	approved, tested := -1, -1 // the last one of each counts
	for i, e := range evs {
		switch e.Kind {
		case events.Approved:
			approved = i
		case events.CIPassed, events.CIFailed:
			tested = i
		}
	}
	var opened, failed bool
	lastTest := make([]string, len(evs)) // the newest test result before each event
	var seen string
	for i, e := range evs {
		lastTest[i] = seen
		if e.Kind == events.CIPassed || e.Kind == events.CIFailed {
			seen = e.Kind
		}
	}
	for i, e := range evs {
		switch e.Kind {
		case events.PROpened:
			if !opened {
				opened = true
				if e.Agent != "" {
					add(e, "An agent opened it")
				} else {
					add(e, "It was opened")
				}
			}
		case events.CIFailed:
			if !failed {
				failed = true
				add(e, "Its tests failed")
			}
		case events.CIPassed:
			if i == tested { // a check that passes first says nothing about the others
				if failed {
					add(e, "It was fixed, and its tests passed")
				} else {
					add(e, "Its tests passed")
				}
			}
		case events.Approved:
			if i == approved {
				if lastTest[i] == events.CIFailed {
					add(e, "A reviewer agent approved it. Mergepace still waited, because tests failed.")
				} else {
					add(e, "A reviewer agent approved it")
				}
			}
		case events.PRMerged:
			if i == merged {
				add(e, "It merged")
			}
		}
	}
	return out
}

// Screen is the page as drawn.
type Screen struct {
	// Found is false for "not found"; nothing else is set then.
	Found bool
	Repo  string
	livepage.View
	Rows []ui.LineRow
	// Ago is how old it is, in words ("3 minutes ago").
	Ago string
}

// AgeLine says how old the page is: "Nothing has moved for 55 minutes" only
// when no change is on the way, else "Updated 55 minutes ago".
func (s Screen) AgeLine() string {
	if len(s.Changes)+s.MoreChanges == 0 && s.Ago != "just now" {
		return "Nothing has moved for " + strings.TrimSuffix(s.Ago, " ago")
	}
	return "Updated " + s.Ago
}

// Title is the line's heading.
func (s Screen) Title() string {
	switch n := len(s.Changes) + s.MoreChanges; {
	case n == 0:
		return s.Quiet
	case n == 1:
		return "1 change on the way to main"
	default:
		return strconv.Itoa(n) + " changes on the way to main"
	}
}

func screen(repo string, v livepage.View, now time.Time) Screen {
	s := Screen{Found: true, Repo: repo, View: v, Ago: setupcheck.Ago(max(now.Sub(v.Updated), 0))}
	for _, c := range v.Changes {
		s.Rows = append(s.Rows, ui.LineRow{Title: c.Title, Words: c.Words, Place: placeOf(c.Place), State: stateOf(c.Words)})
	}
	return s
}

func placeOf(name string) ui.Place {
	return ui.Place(max(slices.Index(ui.Places[:], name), 0))
}

// stateOf is the pill's look for its words: moving, waiting or not started.
// Words it doesn't know wait.
func stateOf(words string) string {
	switch words, _, _ = strings.Cut(words, ","); words {
	case "Writing", "Starting", "Testing", "Fixing", "In review", "Merging", "Next to merge":
		return ui.StateNow
	case "Draft":
		return ui.StateNext
	}
	return ui.StateHold
}

// ServeHTTP answers /live/{owner}/{name} and /live/{owner}/{name}.json.
func (p *Page) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, asJSON := strings.CutSuffix(r.PathValue("name"), ".json")
	w.Header().Set("X-Robots-Tag", "noindex")
	if asJSON {
		w.Header().Set("Access-Control-Allow-Origin", "*") // public facts, for any website
	}
	if ok, wait := p.Allow(r); !ok {
		p.Refuse(w, wait)
		return
	}
	repo, v, ok := p.view(r.Context(), r.PathValue("owner")+"/"+name)
	switch {
	case asJSON:
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if !ok {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"There's nothing at this address."}` + "\n"))
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=15")
		_ = json.NewEncoder(w).Encode(v)
	case !ok:
		p.Render(w, http.StatusNotFound, Screen{})
	default:
		p.Render(w, http.StatusOK, screen(repo, v, p.Now()))
	}
}
