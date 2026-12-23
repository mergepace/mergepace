package notify

import (
	"fmt"
	"time"
)

// Away mode (launch design, "A ready-made team (amendment, 2026-11-07)",
// "Away mode"; settings.Away): while a repository's admin is away, only
// urgent notifications go out (AwayKeeps); everything else waits for the
// digest, which tells what happened from Mergepace's own records. When away
// mode ends with a stricter choice it made still on, the admins get one
// "You're back" notice (AwayBack).

// KindAwayBack: away mode ended with a stricter choice it made still on
// (a pause, or Hand out work), for the repository's admins: what would get
// looser, once. Nothing loosens until an admin does it.
const KindAwayBack = "away_back"

// AwayBackFor is how long after away mode ends its "You're back" notice is
// given, to the admins who look at the repository in that time: well
// within KeepFor, so a notice already kept and later cleaned isn't given
// again.
const AwayBackFor = 7 * 24 * time.Hour

// Away is a repository's away mode as Deliver reads it (Recipients.Away).
type Away struct {
	// On: away mode is on now.
	On bool
	// Paused: the pause in force is the one away mode chose ("Pause new
	// work"), a hold a person chose, which never notifies.
	Paused bool
}

// AwayKeeps reports whether a notification of kind still goes out while
// away mode a is on: tests failing on main (and the line that ends it),
// CI not starting, security findings, recovery's notices (a stuck team is
// urgent) and everything paused (the stop-all switch), unless that pause is
// the one away mode chose. A looser change
// to the settings and the "You're back" notice always go out. Everything
// else is held: it isn't delivered, and the digest says it. A start that is
// blocked has no notification of its own yet; it comes in the digest.
func AwayKeeps(kind string, a Away) bool {
	if !a.On {
		return true
	}
	switch kind {
	case KindMainRed, KindMainGreen, KindCINotStarted, KindSecurity, KindSettingsLooser, KindSettingsKept, KindAwayBack, KindRecovery:
		return true
	case KindPaused:
		return !a.Paused
	}
	return false
}

// AwayBack is the "You're back" notice for repo's admins: away mode, set to
// end at until, has ended and looser lists what an admin would loosen by
// undoing its choices ("resume new work", "agents merge again";
// settings.AwayLooser). It reads "Welcome back. Away mode in acme/app is
// over. Choose what resumes." and leads to the repository's page. Its key holds
// the end, so it is kept once per person however many server copies or
// restarts deliver it, and a later away mode gets its own. None when
// nothing would get looser, or AwayBackFor after until (at now).
func AwayBack(repo string, until time.Time, looser []string, now time.Time, l Links) (Draft, bool) {
	var lines []string
	for _, s := range looser {
		if s = CleanText(s, 60); s != "" {
			lines = append(lines, s)
		}
	}
	if repo == "" || until.IsZero() || len(lines) == 0 || now.Before(until) || now.Sub(until) >= AwayBackFor {
		return Draft{}, false
	}
	d := Draft{To: Admins, Happened: until, Item: Item{Repo: repo, Kind: KindAwayBack, Link: l.repo(repo)}}
	// What would get looser is on the page this links to, as is the choice.
	d.Text = fit("Welcome back. Away mode in "+repo+" is over. Choose what resumes.", "Welcome back. Away mode is over in "+repo+".")
	d.Key = fmt.Sprintf("%s:%d", KindAwayBack, until.UnixNano())
	return d, true
}
