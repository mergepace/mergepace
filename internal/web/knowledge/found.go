package knowledge

import (
	"path"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/docpick"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// What a repository already has (docs/design/knowledge/README.md, "The
// pages"): up to FoundMost documents and skills of its files, offered while
// agents get fewer than that many. Nothing is sent before someone adds it.
const (
	FoundMost = 3
	// FoundKey is kept with the repository's put-off things once someone
	// pressed Not now.
	FoundKey = "found_docs"
)

// Found is the card; the zero value draws nothing but its place.
type Found struct {
	Repo string
	Rows []PickRow
	Save ui.Action
	Hide *ui.Action
	// Swap puts it in the place of the one on the page.
	Swap bool
}

// FoundIn are the rows to offer of repo's files t, beside docs, what agents
// already get: documents ticked, skills not, as agents act on them.
func FoundIn(repo string, t *codehost.Tree, docs []Doc) []PickRow {
	if len(docs) >= FoundMost {
		return nil
	}
	had := Had(docs)
	listed := func(p string) bool { return had[strings.ToLower(repo+":"+p)] != "" }
	var left []docpick.Item
	for _, i := range docpick.Start(t) {
		if len(left) < FoundMost && !listed(i.Path) && !listed(path.Dir(i.Path)) {
			left = append(left, i)
		}
	}
	rows := Rows(repo, left, nil, nil)
	for i := range rows {
		rows[i].On = rows[i].WhenName == ""
	}
	return rows
}
