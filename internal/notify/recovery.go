package notify

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/wording"
)

// Recovery's message (docs/design/recovery/README.md, "Telling people";
// #140): when recovery tells about stuck work, the repository's admins get
// one notice per set of stuck things, in Mergepace's own words (the stuck
// refs and what Mergepace did), leading to the repository's page, where the
// Needs-you item has the helper's cause, the button and Why. The helper's
// cause is never in the notice: it is a model's text, shown only where it is
// quoted, labelled and escaped. Away mode keeps these (AwayKeeps): a stuck
// team is urgent.

// KindRecovery: recovery told about stuck work, for the repository's admins.
const KindRecovery = "recovery"

// RecoveryFoldFor: recovery notices that arrive within this of each other
// show as one line (Fold).
const RecoveryFoldFor = 10 * time.Minute

// recoveryRefsListed is how many stuck refs a notice names before "and N
// more".
const recoveryRefsListed = 5

// Recovery is recovery's notice for repo's admins: the stuck things in
// stuckKey (recovery.StuckKey: one check per set) were told at at, refs
// are their refs ("main", "PR #12") and did is what Mergepace did ("" when
// it only told). Its key holds the set, so it is one notice per admin for
// each set of stuck things, from any server copy.
func Recovery(repo, stuckKey string, refs []string, did string, at time.Time, l Links) (Draft, bool) {
	if repo == "" || stuckKey == "" || at.IsZero() {
		return Draft{}, false
	}
	d := Draft{To: Admins, Happened: at, Item: Item{Repo: repo, Kind: KindRecovery, Link: l.repo(repo), At: at}}
	d.Text = RecoveryText(repo, refs, did)
	h := sha256.Sum256([]byte(strings.ToLower(repo) + "|" + stuckKey))
	d.Key = KindRecovery + ":" + hex.EncodeToString(h[:12])
	return d, true
}

// RecoveryText is the notice's words, which the alert email uses too:
// "Work is stuck in acme/app (main and PR #12). Open it to see why." (what
// Mergepace did follows when it fits a notification).
func RecoveryText(repo string, refs []string, did string) string {
	var named []string
	for _, r := range refs {
		if r = CleanText(r, 40); r != "" {
			named = append(named, r)
		}
	}
	text := "Work is stuck in " + repo + "."
	if n := len(named); n > 0 {
		list := wording.AndMore(named[:min(n, recoveryRefsListed)], max(n-recoveryRefsListed, 0))
		text = fit("Work is stuck in "+repo+" ("+list+").", fmt.Sprintf("%d %s stuck in %s.", n, wording.Plural(n, "thing is", "things are"), repo))
	}
	if did = CleanText(did, 200); did != "" {
		text = fit(text+" Mergepace "+strings.TrimSuffix(did, ".")+".", text)
	}
	return fit(text+" Open it to see why.", text)
}

// foldRecovery makes recovery notices that came within RecoveryFoldFor of
// the newest of their run one line, at the newest's place: "Work is stuck
// in 3 repositories: …". items are newest first; others pass through.
func foldRecovery(items []Item) []Item {
	head := -1
	var repos []string
	out := make([]Item, 0, len(items))
	finish := func() {
		if head < 0 || len(repos) < 2 {
			return
		}
		out[head].Text = fit(fmt.Sprintf("Work is stuck in %d repositories: %s.", len(repos), wording.AndList(repos)), fmt.Sprintf("Work is stuck in %d repositories. Open one to see why.", len(repos)))
	}
	for _, it := range items {
		if it.Kind != KindRecovery {
			out = append(out, it)
			continue
		}
		if head >= 0 && out[head].At.Sub(it.At) <= RecoveryFoldFor {
			if !containsFold(repos, it.Repo) {
				repos = append(repos, it.Repo)
			}
			out[head].New = out[head].New || it.New
			continue
		}
		finish()
		head, repos = len(out), []string{it.Repo}
		out = append(out, it)
	}
	finish()
	return out
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
