package levels

import (
	"fmt"
	"strings"
)

// What the code host's own events do to levels (docs/design/projects/
// README.md, "Stable identities" and "Launchers at a level"): a
// repository renamed or transferred, an organization renamed, the app
// uninstalled from an owner or installed again. The store applies them
// and writes the audit entries; here are the entries' words. Everything
// here is pure.

// UninstalledKeepDays is how long, in days, an organization's own settings are kept
// after the app was uninstalled from it: installing it again within this
// time brings them back; after it, they are deleted.
const UninstalledKeepDays = 30

// RenamedText is the audit entry of a repository or an organization whose
// name changed on the code host: "fabrikam/old is now fabrikam/new."
func RenamedText(old, now string) string {
	return fmt.Sprintf("%s is now %s.", old, now)
}

// TransferText is the audit entry of a repository transferred to another
// owner: what moved ("fabrikam/app is now acme/app.", when the old name is
// known), then what changed for it (TransferPreview's lines, "Looser:"
// lines first). Without a preview (Mergepace couldn't tell what changed),
// it says so, so the entry never reads as if nothing got looser. Its
// launchers paused have an entry of their own (PausedText).
func TransferText(oldName, newName string, preview *Preview) string {
	var b strings.Builder
	if oldName != "" && !strings.EqualFold(oldName, newName) {
		b.WriteString(RenamedText(oldName, newName))
		b.WriteString(" ")
	}
	if preview != nil && len(preview.Lines) > 0 {
		b.WriteString(strings.Join(preview.Lines, " "))
	} else {
		fmt.Fprintf(&b, "%s moved to another account: it left its project and its old workspace's values and locks, and follows the new one's. Mergepace couldn't tell what got looser: check its settings.", newName)
	}
	return b.String()
}

// PausedText is the audit entry of a transferred repository's own
// launchers, paused because they were set up for the old owner.
func PausedText(repo string, n int) string {
	what, them := "its launcher was", "it"
	if n != 1 {
		what, them = fmt.Sprintf("its %d launchers were", n), "them"
	}
	return fmt.Sprintf("Paused: %s set up for the old owner. Someone with write access to %s resumes %s on its Agents tab.", what, repo, them)
}

// LeftProjectText is the audit entry, at a project, of a repository that
// left it because it moved to another organization.
func LeftProjectText(repo, project string) string {
	return fmt.Sprintf("%s left project %s: it moved to another account, and a project holds its own workspace's repositories only.", repo, project)
}

// UninstalledText is the audit entry of the app uninstalled from an
// organization.
func UninstalledText(org string) string {
	return fmt.Sprintf("Mergepace was uninstalled from %s. Its settings are kept %d days: installing Mergepace again before then brings them back.", org, UninstalledKeepDays)
}

// ReinstalledText is the audit entry of the app installed again on an
// organization within UninstalledKeepDays.
func ReinstalledText(org string) string {
	return fmt.Sprintf("Mergepace was installed again on %s: its settings are back.", org)
}

// UninstalledGoneText is the audit entry of an organization's own
// settings deleted UninstalledKeepDays after the app was uninstalled.
func UninstalledGoneText(org string) string {
	return fmt.Sprintf("%s's settings were deleted: Mergepace was uninstalled from it more than %d days ago.", org, UninstalledKeepDays)
}
