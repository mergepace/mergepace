package knowledge

import (
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// PanelOf is the panel a form about told rules or documents was sent from,
// over the lists as they are now: the rule or document it is about, or where
// it is added once it is gone.
func PanelOf(form url.Values, rules []agentrules.Block, refs []agentrules.Reference, saved bool) string {
	switch action := form.Get("action"); {
	case form.Has("accept"):
		return docAt(refs, form.Get("doc_at"))
	case action == "add":
		return "addrule"
	case action == "add_doc" && !saved:
		return AddressID
	case action == "add_doc" || action == "add_docs" || action == "again_doc":
		return "docs2"
	case action != "save":
		return SuggestedID
	}
	for name := range form {
		field, at, ok := strings.Cut(name, ".")
		switch {
		case !ok:
		case strings.HasPrefix(field, "rule_"):
			i, err := strconv.Atoi(at)
			if err != nil || i < 0 || saved && form.Has("rule_remove."+at) {
				return "addrule"
			}
			// By what the panel read, never by its place in the list: a
			// rule removed meanwhile must not open another one.
			if was := form.Get(WasField + "." + at); was != "" {
				j, where := Locate(rules, was, form.Get(NameField+"."+at))
				if where == Removed {
					return "addrule"
				}
				i = j
			}
			if i >= len(rules) || rules[i].IsPrinciple() {
				return "addrule"
			}
			return Of(ToldID, Print(rules[i]))
		case strings.HasPrefix(field, "ref_"):
			if saved && form.Has("ref_remove."+at) {
				return "docs2"
			}
			return docAt(refs, at)
		}
	}
	return "addrule"
}

func docAt(refs []agentrules.Reference, at string) string {
	i, err := strconv.Atoi(at)
	if err != nil || i < 0 || i >= len(refs) {
		return "docs2"
	}
	return DocKey(refs[i])
}

// PostedDoc is the document or skill a form adds: from "Add it", or, again,
// one an Undo puts back with everything it had. here is the repository it is
// added to.
func PostedDoc(form url.Values, here string, again bool) agentrules.Reference {
	get := func(name string) string { return strings.TrimSpace(form.Get(name)) }
	r := agentrules.Reference{Address: get(AddressField), MustRead: get(MustField) == "on"}
	if again {
		r.Source, r.Title, r.Kind, r.Name, r.When, r.Version = get("source"), get("title"), get("kind"), get("name"), get(WhenField), get("version")
		r.Roles = strings.FieldsFunc(get(RoleField), func(c rune) bool { return c == ',' })
		r.Files = strings.Fields(get("files"))
		return r
	}
	switch where := get(WhereField); where {
	case WhereSkill:
		r.Source, r.Kind, r.When = "git", agentrules.KindSkill, get(WhenField)
		if r.Address != "" {
			r.Name = strings.ToLower(DocTitle(r.Address))
		}
	case WhereApp:
		if r.Source = get(AppField); r.Address != "" {
			appOf(&r) // its address says which app it is in
		}
	default:
		r.Source = where
		if r.Address != "" {
			return Placed(r, r.Address, here)
		}
	}
	if r.Address != "" && r.Kind == "" {
		r.Title = DocTitle(r.Address)
	}
	return r
}

// Undo says what one save changed in the told rules and documents, and what
// its Undo sends: the opposite save, checked and asked about as any other. A
// save that changed more than one thing has none.
func Undo(wasRules, rules []agentrules.Block, wasRefs, refs []agentrules.Reference, version string) (said string, back []ui.Field) {
	d := Desk{Told: version}
	name := func(title string) string { return "“" + title + "”" }
	base := hidden("action", "save", "v", version)
	i, kind := oneChange(wasRules, rules)
	j, refKind := oneChange(wasRefs, refs)
	if refKind == several && len(refs) > len(wasRefs) && slices.EqualFunc(wasRefs, refs[:len(wasRefs)], func(a, b agentrules.Reference) bool { return reflect.DeepEqual(a, b) }) {
		refKind = more
	}
	switch {
	case kind != same && refKind != same || kind == several || refKind == several:
		return "house rules and documents", nil
	case kind == added:
		return name(rules[i].Title) + " → added", append(base, hidden("rule_remove."+strconv.Itoa(i), "1")...)
	case kind == removed:
		b := wasRules[i]
		return name(b.Title) + " → removed", append(base, hidden("new_title", b.Title, "new_text", b.Text, "new_role", strings.Join(b.Roles, ","))...)
	case kind == changed:
		b, at := wasRules[i], "."+strconv.Itoa(i)
		return name(rules[i].Title) + " changed", append(base, hidden("rule_title"+at, b.Title, "rule_text"+at, b.Text, "rule_roles"+at, "1", "rule_role"+at, strings.Join(b.Roles, ","))...)
	case refKind == added:
		return name(refs[j].Title) + " → added", append(base, hidden("ref_remove."+strconv.Itoa(j), "1")...)
	case refKind == more:
		for i := len(wasRefs); i < len(refs); i++ { // several at once, from the picker
			back = append(back, hidden("ref_remove."+strconv.Itoa(i), "1")...)
		}
		return wording.Count(len(refs)-len(wasRefs), "document", "documents") + " → added", append(base, back...)
	case refKind == removed:
		return name(wasRefs[j].Title) + " → removed", d.AgainDoc(wasRefs[j])
	case refKind == changed:
		r, at := wasRefs[j], "."+strconv.Itoa(j)
		back = append(base, hidden("ref_title"+at, r.Title, "ref_address"+at, r.Address, "ref_must"+at, onOff(r.MustRead), "ref_roles"+at, "1", "ref_role"+at, strings.Join(r.Roles, ","),
			"ref_opts"+at, "1", "ref_version"+at, r.Version, "ref_files"+at, strings.Join(r.Files, "\n"))...)
		return name(refs[j].Title) + " changed", back
	}
	return "house rules", nil
}

const (
	same = iota
	added
	removed
	changed
	several
	more // several, at the end
)

// oneChange is the one thing that differs between two lists, and where: in
// now for one added, in was for one removed.
func oneChange[T any](was, now []T) (at, kind int) {
	eq := func(a, b T) bool { return reflect.DeepEqual(a, b) }
	i := 0
	for i < len(was) && i < len(now) && eq(was[i], now[i]) {
		i++
	}
	switch {
	case i == len(was) && i == len(now):
		return 0, same
	case len(now) == len(was)+1 && slices.EqualFunc(was[i:], now[i+1:], eq):
		return i, added
	case len(now) == len(was)-1 && slices.EqualFunc(was[i+1:], now[i:], eq):
		return i, removed
	case len(now) == len(was) && slices.EqualFunc(was[i+1:], now[i+1:], eq):
		return i, changed
	}
	return 0, several
}
