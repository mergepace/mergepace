package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
)

// Open security alerts, kept per repository (events first): the merge
// decision only asks whether any is open, and Setup how many (up to
// AlertsCountMax), so each kind's open list is read with as small a page
// as the question needs and the answer kept for alertsFresh. The alert
// webhooks (dependabot_alert, code_scanning_alert, secret_scanning_alert)
// forget it (ForgetSecurityAlerts), so the next question reads again; the
// time limit is only a backstop for a missed delivery. A webhook reaches
// one server copy: with AlertMarks (the database) it marks the change
// there, and every copy uses its kept answer only while the mark is the
// one it read with, so a copy that didn't get the delivery reads again on
// its next question. A mark that can't be read never lets a kept answer
// stand. A read that fails isn't kept: the caller fails as it did before
// (closed).

// Kept answers of openAlerts.
const (
	alertsFresh = 30 * time.Minute
	// alertsOffFresh is how long "can't be read" is kept for Dependabot
	// alerts: no webhook says that a person turned them on, and until it is
	// read again every pull request is held as if an alert were open.
	alertsOffFresh = 5 * time.Minute
	alertsKeptMax  = 5000
)

// alertKindAnswer is what one read of a kind's open alerts said: n alerts
// on a page of upTo (n == upTo: at least that many), or noAccess (not
// given to the app, or the feature is off).
type alertKindAnswer struct {
	n, upTo  int
	noAccess bool
	at       time.Time
	gen      int64 // the AlertMarks mark read with it; -1: unknown, never used again
}

// AlertMarks counts each repository's alert changes for every server copy
// (store.DB, through cmd/mergepace): BumpAlerts on an alert webhook,
// AlertsGen before a read of the alerts (0 when never bumped).
type AlertMarks interface {
	AlertsGen(ctx context.Context, repo string) (int64, error)
	BumpAlerts(ctx context.Context, repo string) error
}

// alertMarksWait bounds one read or write of the AlertMarks.
const alertMarksWait = 2 * time.Second

// KeepAlertMarks shares the alert webhooks between server copies through
// marks (see AlertMarks). Without it a kept answer is forgotten only by
// this copy's webhooks and the time limit.
func (c *Client) KeepAlertMarks(marks AlertMarks) {
	c.keptMu.Lock()
	c.alertMarks = marks
	c.keptMu.Unlock()
}

func (c *Client) marks() AlertMarks {
	c.keptMu.Lock()
	defer c.keptMu.Unlock()
	return c.alertMarks
}

// alertsGen reads repo's mark: 0 without AlertMarks, -1 when it can't be
// read (then nothing kept is used, nor what is read kept for use).
func (c *Client) alertsGen(ctx context.Context, owner, name string) int64 {
	m := c.marks()
	if m == nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, alertMarksWait)
	defer cancel()
	gen, err := m.AlertsGen(ctx, strings.ToLower(owner+"/"+name))
	if err != nil {
		c.log().Warn("github: reading the alert mark", "repo", owner+"/"+name, "err", err)
		return -1
	}
	return gen
}

// fresh is how long a, the answer for kind, may be used. Code scanning is
// off in most repositories and only its alerts add to the answer, so its "no
// access" keeps the longer time.
func (a alertKindAnswer) fresh(kind string) time.Duration {
	if a.noAccess && kind == "dependabot" {
		return alertsOffFresh
	}
	return alertsFresh
}

// enough says whether a gives the count up to upTo: no access, an exact
// count (a page that wasn't full), or a page at least as large.
func (a alertKindAnswer) enough(upTo int) bool {
	return a.noAccess || a.n < a.upTo || a.upTo >= upTo
}

// alertsState is the kept answers, by host, repository and kind; its zero
// value is ready. The repositories are kept on listcache.LRU grouped by
// owner: when it is full, the busiest organization gives up its oldest
// repository, never another organization's. A repository's kinds map is
// replaced, never changed in place, so a reader may use it unlocked.
type alertsState struct {
	mu sync.Mutex
	m  *listcache.LRU[string, map[string]alertKindAnswer] // repo key → kind → answer
}

// lru makes the cache on first use (st.mu held).
func (st *alertsState) lru() *listcache.LRU[string, map[string]alertKindAnswer] {
	if st.m == nil {
		st.m = listcache.NewLRU[string, map[string]alertKindAnswer](alertsKeptMax, alertsKeptMax, alertsOwner)
	}
	return st.m
}

// alertsOwner is the lower-case owner in an alertsKey (host, NUL, owner/name).
func alertsOwner(key string) string {
	_, repo, _ := strings.Cut(key, "\x00")
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}

func (c *Client) alertsKey(owner, name string) string {
	return c.BaseURL + "\x00" + strings.ToLower(owner+"/"+name)
}

// ForgetSecurityAlerts drops what is kept of the repository's open
// security alerts: an alert webhook says they changed. With AlertMarks
// it marks the change for every server copy; an error says the mark
// couldn't be written (this copy forgot all the same).
func (c *Client) ForgetSecurityAlerts(ctx context.Context, owner, name string) error {
	st := &c.kept().alerts
	st.mu.Lock()
	st.lru().Delete(c.alertsKey(owner, name))
	st.mu.Unlock()
	m := c.marks()
	if m == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, alertMarksWait)
	defer cancel()
	return m.BumpAlerts(ctx, strings.ToLower(owner+"/"+name))
}

// openAlerts counts kind's ("dependabot", "code-scanning") open alerts,
// up to upTo (one page of that size). noAccess: they can't be read (not
// given to the app, or turned off).
func (c *Client) openAlerts(ctx context.Context, owner, name, kind string, upTo int) (n int, noAccess bool, err error) {
	key, now := c.alertsKey(owner, name), c.now()
	// The mark is read before GitHub: a webhook that comes during the
	// read moves it past the one kept with the answer.
	gen := c.alertsGen(ctx, owner, name)
	st := &c.kept().alerts
	st.mu.Lock()
	kinds, _ := st.lru().Get(key)
	st.mu.Unlock()
	a, ok := kinds[kind]
	if ok && gen >= 0 && a.gen == gen && now.Sub(a.at) < a.fresh(kind) && !now.Before(a.at) && a.enough(upTo) {
		return min(a.n, upTo), a.noAccess, nil
	}
	var batch []struct {
		Number int `json:"number"`
	}
	err = c.get(ctx, fmt.Sprintf("%s/%s/alerts?state=open&per_page=%d", repoPath(owner, name), kind, upTo), &batch)
	var ge *Error
	switch {
	case errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound) &&
		!strings.Contains(strings.ToLower(ge.Body), "rate limit"):
		a = alertKindAnswer{upTo: upTo, noAccess: true, at: now, gen: gen}
	case err != nil:
		return 0, false, err
	default:
		a = alertKindAnswer{n: min(len(batch), upTo), upTo: upTo, at: now, gen: gen}
	}
	st.mu.Lock()
	old, _ := st.lru().Get(key)
	merged := make(map[string]alertKindAnswer, len(old)+1)
	for k, v := range old {
		merged[k] = v
	}
	merged[kind] = a
	st.lru().Put(key, merged)
	st.mu.Unlock()
	return a.n, a.noAccess, nil
}
