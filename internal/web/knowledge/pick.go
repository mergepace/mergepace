package knowledge

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/docpick"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// The picker of documents and skills (docs/design/knowledge/README.md, "The
// picker"): the files of one repository at a time, to search and tick, from
// the list Mergepace keeps.

// AddressID is the panel that takes an address, for what the picker can't
// list.
const AddressID = "z_address"

// The picker's own fields: whose files, the words looked for, what is ticked
// ("skill acme/app:skills/release"), and when agents use a ticked skill (the
// field's name ends with its address).
const (
	PickIn    = "in"
	PickFind  = "find"
	PickField = "pick"
	pickWhen  = "when."
	// PickRead asks the code host for a list that isn't kept yet.
	PickRead = "read"
	// PickMost is how many it shows at a time.
	PickMost = 8
)

// Pick is the picker as the page draws it.
type Pick struct {
	Save ui.Action
	// Page is the page's address, for a search without script; Part the
	// list's own.
	Page, Part string
	// In is whose files it lists, Repos the ones to choose from (none: only
	// this one).
	In, Find string
	Repos    []ui.PanelOption
	List     PickList
	// Fit says how many more fit, once some are listed.
	Fit   string
	Paste *ui.Action
}

// PickList is the part of it that changes with the search.
type PickList struct {
	Rows []PickRow
	// Say is how many there are, or why there are none; Cut says when the
	// list isn't whole.
	Say, Cut string
	// Wait is where the list is asked for while it is read, and Plain the
	// same for a browser without script.
	Wait, Plain string
}

// PickRow is one document, folder or skill.
type PickRow struct {
	Value, Title, Line string
	On                 bool
	// Have says agents already get it ("Added", "From acme"): no box.
	Have string
	// WhenName is the field that asks when agents use it, for a skill.
	WhenName, When string
}

// PickFrom is whose files a search or a sent form asks for: here when it
// doesn't say.
func PickFrom(q url.Values, here string) string {
	if in := strings.TrimSpace(q.Get(PickIn)); in != "" {
		return in
	}
	return here
}

// PickedDocs are the documents and skills ticked in a form, each once.
func PickedDocs(form url.Values) (out []agentrules.Reference) {
	for _, v := range form[PickField] {
		kind, address, _ := strings.Cut(strings.TrimSpace(v), " ")
		r := agentrules.Reference{Source: "git", Address: address, Title: DocTitle(address)}
		if address == "" || slices.ContainsFunc(out, func(x agentrules.Reference) bool { return x.Address == address }) {
			continue
		}
		if kind == string(docpick.Skill) {
			r.Kind, r.Name, r.When = agentrules.KindSkill, strings.ToLower(r.Title), strings.TrimSpace(form.Get(pickWhen+address))
			r.Title = ""
		}
		out = append(out, r)
	}
	return out
}

// Rows are the picker's rows: what is ticked first, wherever it is, then what
// was found in repo's files. had says what agents already get, by address in
// lower case (Had).
func Rows(repo string, found []docpick.Item, form url.Values, had map[string]string) (out []PickRow) {
	ticked := map[string]bool{}
	for _, r := range PickedDocs(form) {
		ticked[r.Address] = true
		in, p, _ := strings.Cut(r.Address, ":")
		row := PickRow{Title: DocTitle(r.Address), Line: p, On: true}
		if !strings.EqualFold(in, repo) {
			row.Line = in + ": " + p
		}
		kind := docpick.Document
		if r.IsSkill() {
			kind = docpick.Skill
			row.Line, row.WhenName, row.When = "A skill, "+row.Line, pickWhen+r.Address, r.When
		}
		row.Value = string(kind) + " " + r.Address
		out = append(out, row)
	}
	for _, i := range found {
		address := repo + ":" + i.Path
		if ticked[address] {
			continue
		}
		row := PickRow{Value: string(i.Kind) + " " + address, Title: i.Name(), Line: i.Path, Have: had[strings.ToLower(address)]}
		switch i.Kind {
		case docpick.Folder:
			row.Line = "The folder " + i.Path + ", " + wording.Count(i.Files, "text file", "text files")
		case docpick.Skill:
			row.Line, row.WhenName = "A skill, "+i.Path, pickWhen+address
		}
		out = append(out, row)
	}
	return out
}

// Had says of docs, by address in lower case, how agents already get each.
func Had(docs []Doc) map[string]string {
	out := map[string]string{}
	for _, d := range docs {
		address, _, _ := strings.Cut(d.Ref.Address, "@")
		if d.Ref.Source != "git" {
			continue
		}
		out[strings.ToLower(address)] = "Added"
		if d.From != "" {
			out[strings.ToLower(address)] = "From " + d.From
		}
	}
	return out
}

// Counted says how many of total are shown, and what to do to see the rest.
func Counted(shown, total int, find string) string {
	switch {
	case total == 0 && find != "":
		return "Nothing here is named like that."
	case total == 0:
		return "No document, folder or skill found in these files."
	case shown < total:
		return "Showing " + strconv.Itoa(shown) + " of " + strconv.Itoa(total) + ". Search to find the others."
	}
	return wording.Count(total, "found", "found") + "."
}

// Fits says how many more fit beside n listed ones; "" while none are.
func Fits(n int) string {
	if n == 0 {
		return ""
	}
	return wording.Count(agentrules.MaxReferences-n, "more fits.", "more fit.")
}

// TooMany is why add more can't be added beside n listed ones, "" when they
// fit.
func TooMany(n, add int) string {
	over := n + add - agentrules.MaxReferences
	if over <= 0 {
		return ""
	}
	most := strconv.Itoa(agentrules.MaxReferences) + " documents and skills is the most"
	if n == 0 {
		return most + ". Untick " + strconv.Itoa(over) + "."
	}
	return most + ", and " + strconv.Itoa(n) + " are listed. Untick " + strconv.Itoa(over) + "."
}
