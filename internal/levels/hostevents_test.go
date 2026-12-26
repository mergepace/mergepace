package levels

import (
	"strings"
	"testing"
)

// A transfer's entry says what moved, then the preview's lines ("Looser:"
// first); without a preview it never reads as if nothing got looser.
func TestTransferText(t *testing.T) {
	t.Parallel()
	pv := &Preview{Lines: []string{"Transferring acme/app from workspace fabrikam to workspace acme changes:", "Looser: x."}, Looser: true}
	got := TransferText("fabrikam/app", "acme/app", pv)
	want := "fabrikam/app is now acme/app. Transferring acme/app from workspace fabrikam to workspace acme changes: Looser: x."
	if got != want {
		t.Errorf("TransferText =\n%q\nwant\n%q", got, want)
	}
	// Same name (a delivery that names no old name).
	if got := TransferText("", "acme/app", pv); strings.Contains(got, " is now ") {
		t.Errorf("no old name: %q", got)
	}
	// No preview: Mergepace couldn't tell.
	got = TransferText("fabrikam/app", "acme/app", nil)
	if !strings.Contains(got, "couldn't tell what got looser") || strings.Contains(got, "Nothing gets looser") {
		t.Errorf("no preview: %q", got)
	}
}

func TestHostEventTexts(t *testing.T) {
	t.Parallel()
	for got, want := range map[string]string{
		RenamedText("fabrikam/old", "fabrikam/new"): "fabrikam/old is now fabrikam/new.",
		PausedText("acme/app", 2):                   "Paused: its 2 launchers were set up for the old owner. Someone with write access to acme/app resumes them on its Agents tab.",
		PausedText("acme/app", 1):                   "Paused: its launcher was set up for the old owner. Someone with write access to acme/app resumes it on its Agents tab.",
		LeftProjectText("acme/app", "Mobile"):       "acme/app left project Mobile: it moved to another account, and a project holds its own workspace's repositories only.",
		UninstalledText("fabrikam"):                 "Mergepace was uninstalled from fabrikam. Its settings are kept 30 days: installing Mergepace again before then brings them back.",
		ReinstalledText("fabrikam"):                 "Mergepace was installed again on fabrikam: its settings are back.",
		UninstalledGoneText("fabrikam"):             "fabrikam's settings were deleted: Mergepace was uninstalled from it more than 30 days ago.",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
