package dispatch

import "fmt"

// HeldNotOwned: a pull request Mergepace's own App opened needs a builder
// (failing tests, changes asked, a conflict or missing checks), but it
// isn't a hand-off Mergepace has on record, so no builder may own it and
// none is started (RepoFacts.NotOwned, #228). Without this line the
// dispatcher skipped it silently while Today promised a fix on the next
// run (#220). It doesn't end by itself: a person pushes the fix, or closes
// the pull request and hands its task out again.
const HeldNotOwned HoldCode = "not_owned"

// NotOwnedWhy is the HeldNotOwned hold's sentence for pull request pr.
func NotOwnedWhy(pr int) string {
	return fmt.Sprintf("#%d was opened by Mergepace's app, but not as a hand-off Mergepace has on record (or that record is older than 30 days), so no builder is started for it. A person pushes the fix, or closes it and hands its task out again.", pr)
}

// NotOwnedBotWhy is the same hold's sentence for pull request pr that an
// account other than Mergepace's app opened, which no builder may own (#927).
func NotOwnedBotWhy(pr int) string {
	return fmt.Sprintf("#%d was opened by a bot that agents.authors doesn't list, so no builder may own it and none is started. A person pushes the fix or closes it, or lists the bot in agents.authors so builders may fix its pull requests.", pr)
}

// notOwned holds each pull request in NotOwned with its reason. It runs
// before the start budget and usage checks, so the reason shows whatever
// else holds the run.
func (d *decider) notOwned() {
	for _, pr := range d.f.NotOwned {
		d.holdReason(HeldNotOwned, pr, "", NotOwnedWhy(pr))
	}
	for _, pr := range d.f.NotOwnedBot {
		d.holdReason(HeldNotOwned, pr, "", NotOwnedBotWhy(pr))
	}
}
