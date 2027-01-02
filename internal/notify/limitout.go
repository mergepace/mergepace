package notify

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// KindLimitOut: the code host's hourly limit for the installation ran out, for the
// admins of its repositories. It is an alert: work stops until the limit
// resets, and nothing a person does brings it back sooner.
const KindLimitOut = "host_limit_out"

// LimitOutPath is where a limit-out notice leads under the repository's
// address on Mergepace: Report › the host's calls page.
const LimitOutPath = "/report#calls"

// LimitOut describes one hourly limit running out: the installation's
// owner, when it resets, and which use took most of it. Case is the
// operator case that opened for it; it makes the notice's key, so the
// store keeps one notice per person and repository for each time the limit
// runs out, however many repositories or server copies see it.
type LimitOut struct {
	// Host is the code host's name as people know it (from its adapter).
	Host     string
	Owner    string
	Until    time.Time
	Top      string
	TopCalls int
	Calls    int
	Case     int64
}

// HostLimitOut is the notice for repo's admins that the code host's hourly limit
// ran out. It says what stopped, which use took most of it and when it
// goes on by itself, in Mergepace's own words and numbers: the caller's
// name is cleaned and short, and nothing from the host's answer is in it.
// None without a repository, a reset time or a case.
func HostLimitOut(repo string, o LimitOut, now time.Time, l Links) (Draft, bool) {
	if repo == "" || o.Until.IsZero() || o.Case <= 0 {
		return Draft{}, false
	}
	d := Draft{To: Admins, Item: Item{Repo: repo, Kind: KindLimitOut, Link: l.repo(repo)}}
	if d.Link != "" {
		d.Link += LimitOutPath
	}
	// A notification is 90 characters at most: the plain fact first, then
	// what took most of it, shortened until it fits. The repository is in
	// the notice's own line; the numbers are one press away, on the report.
	host := hostOwn(o.Host)
	short := host + " limit ran out: Mergepace stopped until " + resetOn(o.Until) + "."
	if !o.Until.After(now) {
		short = host + " limit ran out: Mergepace stopped and goes on by itself."
	}
	d.Text = short
	if top := CleanText(strings.ToLower(o.Top), 30); top != "" && o.TopCalls > 0 && o.Calls > 0 {
		pct := o.TopCalls * 100 / o.Calls
		d.Text = fit(fmt.Sprintf("%s limit ran out: stopped until %s. Most went to %s (%d%%).", host, resetOn(o.Until), top, pct), short)
	}
	d.Key = KindLimitOut + ":" + strings.ToLower(o.Owner) + ":" + strconv.FormatInt(o.Case, 10)
	return d, true
}

// LimitOutRepos is the most repositories one limit running out tells the
// admins of: a server with more has the rest told when they open one.
const LimitOutRepos = 200

// TellLimitOut gives the admins of the repositories under o's installation
// the host-limit notice (HostLimitOut), one each per repository and time
// it ran out (o.Case): delivering it again, from another server copy or
// after a restart, adds nothing. The installation "token" is one budget for
// every repository; any other is its owner's, and "app" (the App's own
// calls, which belong to no repository) tells nobody.
//
// It reads only the store: the people are those it knows have admin access,
// as they last had it (r.Access is left nil, so no call to the host is made), so
// it works while the host refuses Mergepace's calls.
func TellLimitOut(ctx context.Context, st Store, r Recipients, l Links, o LimitOut, now time.Time) error {
	if st == nil || o.Case <= 0 || o.Owner == "" || o.Owner == "app" {
		return nil
	}
	r.Access = nil
	repos, err := st.ViewedRepos(ctx, now.Add(-SeenFor))
	if err != nil {
		return err
	}
	told := 0
	for _, repo := range repos {
		owner, _, _ := strings.Cut(repo, "/")
		if o.Owner != "token" && !strings.EqualFold(owner, o.Owner) {
			continue
		}
		if told++; told > LimitOutRepos {
			break
		}
		d, ok := HostLimitOut(repo, o, now, l)
		if !ok {
			continue
		}
		if _, err := Deliver(ctx, st, d, r, now); err != nil {
			return err
		}
	}
	return nil
}

// hostOwn is "<Host>'s", or "The host's" when no name is known.
func hostOwn(host string) string {
	if host = CleanText(host, 20); host == "" {
		return "The host's"
	}
	return host + "'s"
}
