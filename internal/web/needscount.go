package web

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/stuck"
)

// One Needs you count (docs/design/app, "Today": the one Needs-you set).
// Today's list (liveData.Needs) is the set. The app bar's pill, All
// repositories and the repository menu count that same list for every
// repository whose cards are kept, so a repository never needs five things
// on one page and one on the next. A repository with no cards kept counts
// what its row on All repositories knows (orgSnapshotRow).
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

	// needsReadWait is how long the Notifications page waits for old cards
	// to be read again, and needsReadMax for how many repositories.
	needsReadWait = 2 * time.Second
	needsReadMax  = 10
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
// repositories (looserRows, viewerNeeds).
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
	limit := d.APILimit != nil
	d.Looser, d.Rotation = nil, ""
	d.APILimit = nil
	var out []orgNeed
	for _, row := range d.Needs().All {
		link := row.Href
		if link == "" && row.Action != nil && row.Action.Post == "" {
			link = row.Action.Href
		}
		if link == "" {
			link = repoPath(d.Repo) + "/today#waiting"
		}
		out = append(out, orgNeed{Text: d.Repo + ": " + row.Title, Link: link, red: red[row.Title]})
	}
	if limit {
		out = append(out, orgNeed{Text: d.Repo + ": GitHub calls are running low", Link: repoPath(d.Repo) + "/report#github-calls", shared: true})
	}
	return out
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

// needsOpen is how many things need the person on r in repos: the pill's
// number, on Today and everywhere else. own is Today's data when the page
// is Today's (its repository counts from it), else nil.
func (s *Server) needsOpen(ctx context.Context, r *http.Request, repos []string, own *liveData) int {
	if own != nil {
		s.keepNeedLines(r, own.Repo, needLinesOf(*own))
	}
	n, _ := s.needsNow(ctx, r, repos)
	on := map[string]bool{}
	for _, repo := range repos {
		on[strings.ToLower(repo)] = true
	}
	n += len(s.looserRows(ctx, r, func(it notify.Item) bool { return on[strings.ToLower(it.Repo)] }))
	return n + s.viewerNeeds(ctx, r, repos)
}

// needsReadAgain reads the cards of the repositories the Notifications page
// lists (needy, of repos) again when they are old: with no event, a thing
// that ended by itself stayed in their count until someone opened Today. It
// says whether to count again. What isn't in after needsReadWait goes on
// behind the page, which then shows the last count.
func needsReadAgain(ctx context.Context, s *Server, r *http.Request, repos []string, needy map[string]int) (again bool) {
	if s.Router == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, needsReadWait)
	defer cancel()
	reads := map[string]chan struct{}{}
	for _, repo := range repos {
		if len(reads) == needsReadMax {
			break
		}
		if needy[strings.ToLower(repo)] == 0 {
			continue
		}
		if _, kept := todaySnap.held(s, repo); !kept {
			continue // counted from its row on All repositories, not from cards
		}
		if _, _, age, wait := s.livePeekFor(r, repo); wait != nil && age >= liveFresh {
			reads[repo] = wait
		}
	}
	for repo, wait := range reads {
		select {
		case <-wait:
		case <-ctx.Done():
		}
		select {
		case <-wait: // also when it ended just as the time ran out
			s.needLinesStale(repo)
			again = true
		default:
		}
	}
	return again
}
