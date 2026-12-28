package settings

import (
	"strings"

	"github.com/mergepace/mergepace/internal/config"
)

// LandLooser says what gets looser when merging.land_label goes from off to
// a label, or to another one (#1563): Mergepace then merges pull requests no
// agent claimed a task for. Turning it off is never looser. Nil when nothing
// gets looser.
func LandLooser(was, now config.Config) []string {
	from, to := was.Merging.LandLabel, now.Merging.LandLabel
	if to == "" || strings.EqualFold(from, to) {
		return nil
	}
	return []string{"Looser: Mergepace will merge a pull request with the label " + to + " although no agent claimed a task for it, when your merge rules allow it. Only a label from someone with write access, or from an agent you listed, counts."}
}
