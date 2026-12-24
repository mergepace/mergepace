package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// apiLimitWarnPercent is how much of the hourly GitHub limit is used when
// admins are told in Needs you (#3763).
const apiLimitWarnPercent = 70

// apiLimitNeed is the Needs you item about the GitHub limit: Text is the
// line, Href its one button ("See GitHub calls", Report › GitHub calls).
type apiLimitNeed struct {
	Text, Href string
}

// apiLimitNeedFor is repo's installation's item: set from 70% of the hourly
// limit used (the numbers GitHub sent, with the callers' counts already
// kept; it never calls GitHub) until GitHub's window resets. Nil below
// that, when nothing is known, or when the source doesn't count calls.
// Whether the viewer is an admin is the caller's. Installations are told
// once: every repository of one shows the same numbers.
func (s *Server) apiLimitNeedFor(ctx context.Context, repo string) *apiLimitNeed {
	if s.Router == nil || s.Router.SrcOf(repo) == nil {
		return nil
	}
	u, ok := s.Router.SrcOf(repo).(apiUser)
	if !ok {
		return nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	use, ok := u.HourUse(ctx, owner, name)
	if !ok {
		return nil
	}
	text, ok := apiLimitText(use, s.Now())
	if !ok {
		return nil
	}
	return &apiLimitNeed{Text: text, Href: "/r/" + repo + "/report#github-calls"}
}

// apiLimitText is the item's line for use at now, for example "GitHub
// calls: 3,520 of 5,000 used this hour, mostly merge checks. Resets at
// 17:00 UTC."; ok is false below the warning level or after the reset.
func apiLimitText(use github.HourUse, now time.Time) (string, bool) {
	used, ok := use.Used(now)
	if !ok || used*100 < use.Limit*apiLimitWarnPercent {
		return "", false
	}
	text := "GitHub calls: " + digits(used) + " of " + digits(use.Limit) + " used this hour"
	if names, _ := byWords(use.Calls); len(names) > 0 {
		text += ", mostly " + names[0]
	}
	return text + ". Resets at " + use.Reset.UTC().Format("15:04") + " UTC.", true
}
