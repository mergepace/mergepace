package notify

import "time"

// ModelChecksUsedUp is the notice for repo's admins that the month's model
// checks for stuck-work recovery are used up (recovery design, "A monthly
// limit"): until the month ends recovery uses Mergepace's rules alone.
// hosted says it is the hosted model's checks (the organization's plan),
// not its own model connection's. Its key holds the month and which one,
// so the store keeps it once per person and repository however many
// checks are refused or server copies run, and the next month gets its
// own. The words are Mergepace's own; nothing from outside text.
func ModelChecksUsedUp(repo string, hosted bool, month time.Time, l Links) (Draft, bool) {
	if repo == "" || month.IsZero() {
		return Draft{}, false
	}
	month = time.Date(month.UTC().Year(), month.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	d := Draft{To: Admins, Item: Item{Repo: repo, Kind: KindModelChecksUsedUp, Link: l.repo(repo)}}
	if d.Link != "" {
		d.Link += "/agents?open=helper"
	}
	scope := "connection"
	if hosted {
		scope = "hosted"
	}
	d.Text = "The AI helper's checks in " + repo + " are used up until " + resetOn(month.AddDate(0, 1, 0)) +
		". Mergepace still looks at stuck work, without AI."
	d.Key = KindModelChecksUsedUp + ":" + month.Format("2006-01") + ":" + scope
	return d, true
}
