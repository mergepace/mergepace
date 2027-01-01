package githubhost

import (
	"net/url"
	"strings"
)

// FileAt is the file or folder a link to GitHub's own page of one names, as
// Mergepace writes it: "acme/handbook:docs/rules.md@main". ok is false for
// any other address, on any other host. A branch with a slash in its name
// can't be told from the folders after it: its first part is taken, and the
// read says what it didn't find.
func (w Web) FileAt(link string) (address string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return "", false
	}
	base, err := url.Parse(string(w))
	if err != nil || u.Scheme != base.Scheme || !strings.EqualFold(strings.TrimPrefix(u.Host, "www."), base.Host) {
		return "", false
	}
	path, under := strings.CutPrefix(u.Path, strings.TrimRight(base.Path, "/")+"/")
	part := strings.SplitN(strings.Trim(path, "/"), "/", 5)
	if !under || len(part) != 5 {
		return "", false
	}
	switch part[2] {
	case "blob", "tree", "edit", "raw", "blame":
	default:
		return "", false
	}
	address = part[0] + "/" + part[1] + ":" + part[4]
	if part[3] != "HEAD" {
		address += "@" + part[3]
	}
	return address, true
}
