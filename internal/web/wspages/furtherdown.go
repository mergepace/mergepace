package wspages

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// What the workspace's Knowledge page shows of the repositories below it
// (docs/design/knowledge/README.md, "The pages"): the few that added the
// most, and with a search or See all the rest, never more than ShowMost rows.
const (
	// Top is how many repositories "Further down" lists to begin with.
	Top = 5
	// ShowMost is the most rows it ever draws.
	ShowMost = 100
)

// Added is what one repository added to its own Knowledge, from saved facts.
type Added struct {
	Name        string
	Rules, Docs int
	Href        string
	// Sent is how many tasks got a document or skill in the last 30 days;
	// 0 when none did or it isn't known, and then nothing is said of it.
	Sent int
}

// Total is how many things the repository added.
func (a Added) Total() int { return a.Rules + a.Docs }

// Line is the repository's row line: "2 rules, 1 document".
func (a Added) Line() string {
	var parts []string
	if a.Rules > 0 {
		parts = append(parts, plural(a.Rules, "rule", "rules"))
	}
	if a.Docs > 0 {
		parts = append(parts, plural(a.Docs, "document or skill", "documents and skills"))
	}
	line := "Nothing added of its own."
	if len(parts) > 0 {
		line = wording.AndList(parts) + "."
	}
	if a.Sent > 0 {
		line += " Documents and skills went with " + plural(a.Sent, "task", "tasks") + " in the last 30 days."
	}
	return line
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// Further is the section "Further down".
type Further struct {
	Rows []ui.Row
	// Total is how many repositories the person sees; Matched how many the
	// search found (all of them with none); More is how many the rows leave
	// out, and SeeAll says whether to offer the rest.
	Total, Matched, More int
	SeeAll               bool
	Find                 string
}

// FurtherDown works out the section from repos, which are only those the
// person may see (nothing outside them is ever drawn). Without find it lists
// the Top that added the most and offers See all when there are more; with
// find, or all, it lists the matches, at most ShowMost. A repository that
// added nothing is only listed by a search or See all.
func FurtherDown(repos []Added, find string, all bool) Further {
	find = strings.TrimSpace(find)
	f := Further{Total: len(repos), Find: find}
	list := slices.Clone(repos)
	if find != "" {
		low := strings.ToLower(find)
		list = slices.DeleteFunc(list, func(a Added) bool { return !strings.Contains(strings.ToLower(a.Name), low) })
	}
	f.Matched = len(list)
	slices.SortFunc(list, func(a, b Added) int {
		return cmp.Or(cmp.Compare(b.Total(), a.Total()), strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)))
	})
	limit := ShowMost
	if find == "" && !all {
		list = slices.DeleteFunc(list, func(a Added) bool { return a.Total() == 0 })
		limit = Top
		f.SeeAll = f.Total > min(len(list), Top)
	}
	if len(list) > limit {
		f.More = len(list) - limit
		list = list[:limit]
	}
	for _, a := range list {
		f.Rows = append(f.Rows, ui.Row{Title: a.Name, Line: a.Line(), Href: a.Href,
			Action: &ui.Action{Label: "Open", Aria: "Open Knowledge of " + a.Name, Href: a.Href}})
	}
	return f
}
