package sources

import (
	"slices"
	"strings"
)

// FolderDoc is implemented by a source whose address can name a folder, read
// as one text: its files one after the other, each under a "## <name>"
// heading.
type FolderDoc interface {
	DocSource
	// FolderDoc is whether name can be one of the files of the folder at
	// address; always false for the address of a single document, where the
	// source can tell.
	FolderDoc(address, name string) bool
}

// FolderDocs splits the text read at address from the source named source
// into its files, when it is a folder's: it starts (after a line about files
// left out, if any) with the heading of the first. ok is false for a single
// document, whatever headings are in it, which then is read whole.
//
// A heading inside a file stays in that file: only one that names another
// file of the folder starts a new document.
func FolderDocs(source, address, text string) (names, bodies []string, ok bool) {
	src, known := Default.Lookup(source)
	folder, can := src.(FolderDoc)
	if !known || !can {
		return nil, nil, false
	}
	lines := strings.Split(text, "\n")
	first := slices.IndexFunc(lines, func(l string) bool {
		return strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "Read the first ")
	})
	if first < 0 {
		return nil, nil, false
	}
	starts := func(l string) (string, bool) {
		name, heading := strings.CutPrefix(l, "## ")
		name = strings.TrimSpace(name)
		return name, heading && !slices.Contains(names, name) && folder.FolderDoc(address, name)
	}
	if _, yes := starts(lines[first]); !yes {
		return nil, nil, false
	}
	var body []string
	for _, l := range lines[first:] {
		name, yes := starts(l)
		if !yes {
			body = append(body, l)
			continue
		}
		if len(names) > 0 {
			bodies = append(bodies, strings.TrimSpace(strings.Join(body, "\n")))
		}
		names, body = append(names, name), nil
	}
	return names, append(bodies, strings.TrimSpace(strings.Join(body, "\n"))), true
}
