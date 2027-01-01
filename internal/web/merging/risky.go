package merging

import (
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// riskyPerson is how the answers of How careful end as they come.
const riskyPerson = "Risky files need a person."

// LevelLine is line, the words of an answer of How careful, ending with who
// risky files need under p, the rules in force: an answer leaves that as it
// is set, so the two never say different things (#1770).
func LevelLine(line string, p mergerule.Policy) string {
	then, ok := panels.Risky(p)
	if !ok {
		return line
	}
	return LevelLineFor(line, then)
}

// LevelLineFor is LevelLine with who risky files need already known.
func LevelLineFor(line string, then mergerule.Outcome) string {
	need := ""
	switch n := max(then.People, 1); {
	case then.Kind == mergerule.ReviewerAgent:
		need = wording.Count(then.ReviewersNeeded(), "reviewer agent", "reviewer agents")
	case then.Kind == mergerule.People && n > 1:
		need = wording.Count(n, "person", "people")
	default:
		return line
	}
	return strings.Replace(line, riskyPerson, "Risky files need "+need+".", 1)
}

// RiskyCount is the one number said of risky files: how many of the
// repository's files are risky now, "" while it isn't known or there are
// none.
func (f Facts) RiskyCount() string {
	if f.Risky == 0 {
		return ""
	}
	n := wording.Thousands(f.Risky) + " " + wording.Plural(f.Risky, "file is", "files are") + " risky"
	if f.AtLeast {
		n = "At least " + n
	}
	return n
}

// RiskyList is what the panel of Risky files says of saved, the team's own
// list (none: nobody set one): whether it adds to Mergepace's, and how many
// files each line covers.
func RiskyList(saved []string, files panels.Files) (says string, rows []ui.Row) {
	count := wording.Count(len(mergerule.Sensitive), "pattern", "patterns")
	says = "Mergepace always treats " + count + " as risky, such as sign-in, keys and database changes. What you write here adds to them."
	if len(saved) > 0 && !slices.Contains(saved, mergerule.RiskyMarker) {
		says = "This list is used in place of the " + count + " Mergepace comes with. To have those back, empty the box and save. What you write after that adds to them."
	}
	for _, g := range saved {
		if g == mergerule.RiskyMarker {
			continue
		}
		row := ui.Row{Title: g}
		none := false
		if row.Line, none = files.Line(g); none {
			row.Line, row.Tone = row.Line+" Check the name, or remove it.", ui.ToneWarn
		}
		rows = append(rows, row)
	}
	return says, rows
}

// FoundRows are the entries Mergepace found in the repository's own files, at
// most most of them. With together the code in docs folders, which is the
// same for every repository, is one row.
func FoundRows(found []match.Entry, files panels.Files, most int, together bool) (rows []ui.Row) {
	docs := false
	for _, e := range found {
		if together && match.IsDocsCode(e.Pattern) {
			docs = true
			continue
		}
		if most--; most < 0 {
			continue
		}
		row := ui.Row{Title: e.Pattern}
		if e.From != "" {
			row.Line = "From " + e.From + "."
		}
		if line, none := files.Line(e.Pattern); !none {
			row.Line = strings.TrimSpace(row.Line + " " + line)
		}
		rows = append(rows, row)
	}
	if docs {
		rows = append(rows, ui.Row{Title: "Code in any docs folder", Line: "Scripts and pages there can run, so they count as risky too."})
	}
	return rows
}
