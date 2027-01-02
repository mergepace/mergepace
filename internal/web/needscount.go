package web

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

// One Needs you count (docs/design/lean, rule 7: the one Needs-you number).
// needslist.List is the list, and every number is its count: the app bar's
// pill, Today, Home and the Notifications page. Each repository's part is
// Today's own (liveData.Needs) wherever its cards are kept, so a repository
// never needs five things on one page and one on the next. A repository with
// no cards kept has what its row on All repositories knows (orgSnapshotRow).
//
// Counting never reads the git host or starts a read: the cards are the
// ones kept or saved, and access comes from the answers already kept. Only
// the Notifications page, which lists the repositories by that count, has
// old cards read again first (needsReadAgain).

const (
	// needLinesFor is how long a person's lines for a repository are reused:
	// every page's app bar asks for them. An event about the repository
	// drops them at once (needLinesStale), and Today replaces them.
	needLinesFor = 30 * time.Second
	needLinesMax = 5000

	// needsReadMax is how many repositories the Notifications page starts
	// a read of old cards for at once.
	needsReadMax = 10
)

// needLinesKept is one person's lines for one repository.
type needLinesKept struct {
	lines []orgNeed
	at    time.Time
}

// needLinesKey is "person|owner/name"; views' owner grouping applies.
func (s *Server) needLinesKey(r *http.Request, repo string) string {
	_, id := s.userID(r)
	return strconv.FormatInt(id, 10) + "|" + strings.ToLower(repo)
}

// needLines is what Today lists under Needs you in repo for the person on
// r; ok is false when no cards are kept for it. Without the person's
// "Looser:" changes and the server's own item, which are read once for all
// repositories (personNeeds).
func (s *Server) needLines(ctx context.Context, r *http.Request, repo string) (lines []orgNeed, ok bool) {
	key, now := s.needLinesKey(r, repo), s.Now()
	var last needLinesKept
	var had bool
	s.needLinesMu.Lock()
	if s.needLinesLRU != nil {
		if last, had = s.needLinesLRU.Get(key); had && now.Sub(last.at) < needLinesFor {
			s.needLinesMu.Unlock()
			return last.lines, true
		}
	}
	s.needLinesMu.Unlock()
	// While the full list can't be worked out (no cards kept yet, or the
	// read was cut short) the last full list stands: never the shorter list
	// a row alone knows, which would make the pages disagree.
	d, has := todaySnap.held(s, repo)
	if !has || d.Err != "" || d.Limited || d.PullsUnread || d.Removed {
		return last.lines, had
	}
	ctx = withKeptHost(keptIDsOnly(ctx))
	s.itemsForViewer(ctx, r.WithContext(ctx), &d, true)
	if ctx.Err() != nil {
		return last.lines, had // cut short: a count from half the reads would look real
	}
	lines = needLinesOf(d)
	s.keepNeedLines(r, repo, lines)
	return lines, true
}

// needLinesOf is d's Needs you as lines, less what is counted once for all
// repositories.
func needLinesOf(d liveData) []orgNeed {
	red := map[string]bool{}
	for i, l := range d.Stuck {
		if l.Kind == stuck.MainRed {
			red[d.stuckRow(i, l).Title] = true
		}
	}
	limit := d.APILimit
	d.Looser, d.Rotation = nil, ""
	d.APILimit = nil
	var out []orgNeed
	for _, row := range d.Needs().All {
		it := listItem(d.Repo, row)
		if it.Href == "" {
			it.Href = repoPath(d.Repo) + "/today#waiting"
		}
		out = append(out, lineOf(it, red[row.Title]))
	}
	if limit != nil {
		out = append(out, lineOf(limitItem(d.Repo, limit), false))
	}
	return out
}

// lineOf is it as a line of Home, named by its repository.
func lineOf(it needslist.Item, red bool) orgNeed {
	return orgNeed{Text: it.Repo + ": " + it.Title, Link: it.Href, red: red, item: it}
}

// withItems is b, repo's row, with every line as an item, and with the
// conflicts and alerts the person on r may see (repoFindingsFor) where b's
// lines aren't Today's, which has them. It is a copy: the kept row stays.
func withItems(s *Server, r *http.Request, repo string, b orgBuilt) orgBuilt {
	b.needs = slices.Clone(b.needs)
	for i, n := range b.needs {
		if n.item.ID != "" {
			continue
		}
		title := n.Text
		if rest, ok := strings.CutPrefix(title, repo+": "); ok {
			title = rest
		} else if rest, ok := strings.CutPrefix(title, repo+" "); ok {
			title = rest
		}
		row := uiRow{Title: title, Href: n.Link, Holds: 1} // how much isn't known here
		if n.Link != "" {
			row.Action = needLink("Open it", n.Link)
		}
		b.needs[i].item = rowItem(repo, row)
	}
	if !b.row.listed {
		for _, row := range s.repoFindingsFor(r, repo).rows(nil) {
			b.needs = append(b.needs, lineOf(rowItem(repo, row), false))
		}
	}
	return b
}

// needsOf is the list from every repository's row (withItems) and what is
// the person's (personNeeds, which has the Shared items for every row).
func needsOf(rows []orgBuilt, person []needslist.Item) needslist.List {
	var items []needslist.Item
	for _, b := range rows {
		for _, n := range b.needs {
			if !n.item.Shared {
				items = append(items, n.item)
			}
		}
	}
	return needslist.New(append(items, person...))
}

// keepNeedLines keeps lines for the person on r, as Today just showed them.
func (s *Server) keepNeedLines(r *http.Request, repo string, lines []orgNeed) {
	key := s.needLinesKey(r, repo)
	s.needLinesMu.Lock()
	defer s.needLinesMu.Unlock()
	if s.needLinesLRU == nil {
		s.needLinesLRU = listcache.NewLRU[string, needLinesKept](needLinesMax, needLinesMax, viewOwner)
	}
	s.needLinesLRU.Put(key, needLinesKept{lines: lines, at: s.Now()})
}

// needLinesStale makes everyone's lines for repo out of date: something
// changed there. They are worked out again from the cards at the next
// count, and stand only while the cards can't be read (needLines).
func (s *Server) needLinesStale(repo string) {
	end := "|" + strings.ToLower(repo)
	s.needLinesMu.Lock()
	defer s.needLinesMu.Unlock()
	if s.needLinesLRU == nil {
		return
	}
	var keys []string
	s.needLinesLRU.Range(func(k string, _ needLinesKept) bool {
		if strings.HasSuffix(k, end) {
			keys = append(keys, k)
		}
		return true
	})
	for _, k := range keys {
		if v, ok := s.needLinesLRU.Get(k); ok {
			v.at = time.Time{}
			s.needLinesLRU.Put(k, v)
		}
	}
}

// withNeedLines is b with Today's lines for the person on r in place of the
// row's own, when Today's cards are kept.
func (s *Server) withNeedLines(ctx context.Context, r *http.Request, repo string, b orgBuilt) orgBuilt {
	lines, ok := s.needLines(ctx, r, repo)
	if !ok {
		return b
	}
	b.needs, b.row.needs, b.row.listed = lines, len(lines), true
	return b
}

// needsList is what needs the person on r in repos: the one list, which the
// pill and every page count. own is Today's data when the page is Today's
// (its repository's part comes from it), else nil. Every page's app bar asks
// for it: nothing here waits for the code host, the file lists that are due
// again included (foundNow).
func needsList(ctx context.Context, s *Server, r *http.Request, repos []string, own *liveData) needslist.List {
	if own != nil {
		s.keepNeedLines(r, own.Repo, needLinesOf(*own))
	}
	person := personNeeds(ctx, s, r, repos)
	if len(repos) > orgReposMax {
		repos = repos[:orgReposMax]
	}
	ctx = withKeptHost(keptIDsOnly(ctx))
	h := s.homeRowsFor(r) // the rows saved for this copy too, as on All repositories
	return needsOf(buildOrgRows(repos, func(repo string) orgBuilt {
		b := orgBuilt{row: orgRow{listed: true}}
		var ok bool
		if b.needs, ok = s.needLines(ctx, r, repo); !ok {
			b = s.orgRowSafe(ctx, repo, h.build)
		}
		return withItems(s, r.WithContext(ctx), repo, b)
	}), person)
}

// needsReadAgain starts a read of the cards of the repositories the
// Notifications page lists (needy, of repos) when they are old: with no
// event, a thing that ended by itself stayed in their count until someone
// opened Today. It never waits: the page answers at once with the last
// count, and the next count, a refresh later, is from the new cards.
func needsReadAgain(s *Server, r *http.Request, repos []string, needy map[string]int) {
	if s.Router == nil {
		return
	}
	started := 0
	for _, repo := range repos {
		if started == needsReadMax {
			break
		}
		if needy[strings.ToLower(repo)] == 0 {
			continue
		}
		if _, kept := todaySnap.held(s, repo); !kept {
			continue // counted from its row on All repositories, not from cards
		}
		if _, _, age, wait := s.livePeekFor(r, repo); wait != nil && age >= liveFresh {
			started++
			s.goBackground("needs-read-again", func() {
				<-wait
				s.needLinesStale(repo)
			})
		}
	}
}

// waitingPill is the pill of a change only other people can approve: it
// stands under "Waiting for others" and isn't counted for this person.
const waitingPill = "Waiting for others"

// listItem is a Needs-you row as an item, with what only the list cares
// about: a question comes after what holds up work, and a change the
// person can't approve is waiting for others, whose words are its line.
func listItem(repo string, row uiRow) needslist.Item {
	it := rowItem(repo, row)
	it.Asks = row.Reply != nil || len(row.Answers) > 0
	if row.Pill != nil && row.Pill.Text == waitingPill {
		it.Others = cmp.Or(row.Line, waitingPill)
	}
	return it
}
