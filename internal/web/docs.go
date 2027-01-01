package web

// The user guide at /docs (#648): the Markdown under docs/guide, embedded
// at build time (package guide) and rendered once into the app's layout,
// with a contents list and a search within the page. The pages are public
// (no sign-in) and show nothing per person or repository. Only the guide is
// served: links to other files under docs/ lead to DocsBase
// (MERGEPACE_DOCS_URL), never to this server, and show as plain text when
// it isn't set (#1881). The "What's new" page is built from one file per
// entry under docs/guide/whats-new (package guide has the format, #1925).

import (
	"bufio"
	"html"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mergepace/mergepace/docs/guide"
)

// docPage is one rendered guide page.
type docPage struct {
	// Name is the page's address under /docs: its file name without
	// ".md", e.g. "getting-started" or "how-to/add-a-second-agent".
	Name  string
	Title string
	Body  template.HTML
	// Contents are the page's sections (## and ###), for its contents list.
	Contents []docHeading
	// IDs are every anchor on the page: headings and troubleshooting entries.
	IDs map[string]bool
	// text is the page's Markdown in lower case, for searching help.
	text string
}

// docHeading is one entry of a page's contents list.
type docHeading struct {
	ID, Text string
	Sub      bool // a ### under a ##
}

// docsSite is the whole rendered guide.
type docsSite struct {
	pages map[string]*docPage
	// order is the index's order: getting started, concepts, what's
	// new, the how-tos, troubleshooting, the reference pages, and
	// anything else by name.
	order []*docPage
}

// docView is what the docs template shows: one page, the index (Page nil),
// or "no such page" (Missing).
type docView struct {
	Page    *docPage
	Pages   []*docPage
	Groups  []docGroup // the index, when not searching
	Query   string     // the search words, cut to docQueryMax
	Results []*docPage // the pages that match Query, at most docResultsMax
	Search  bool       // a search was made (Results may be empty)
	Missing bool
	Off     bool // the guide failed to load on this server
}

// docsFirst orders the index: these first (the Start group), then the
// how-tos, troubleshooting, the reference pages, and anything else by name.
var docsFirst = []string{"getting-started", "new-to-this", "concepts", "whats-new"}

// docGroup is one heading of the index and its pages.
type docGroup struct {
	Title string
	Pages []*docPage
}

// Index group titles, in the order the index shows them. Reference holds
// everything else and comes last.
const (
	groupStart     = "Start"
	groupDaily     = "Day to day"
	groupWrong     = "When something's wrong"
	groupTeam      = "Team and access"
	groupLeaving   = "Leaving"
	groupMore      = "More how-tos"
	groupReference = "Reference"
)

var docGroupOrder = []string{groupStart, groupDaily, groupWrong, groupTeam, groupLeaving, groupMore, groupReference}

// howToGroup gives each how-to (by page name) its one goal. A how-to
// missing here lands in "More how-tos", so a new page never disappears.
var howToGroup = map[string]string{
	"how-to/add-a-second-agent":           groupStart,
	"how-to/claude-code":                  groupStart,
	"how-to/webhook":                      groupStart,
	"how-to/linear":                       groupStart,
	"how-to/jira":                         groupStart,
	"how-to/clickup":                      groupStart,
	"how-to/set-merge-rules-solo":         groupStart,
	"how-to/write-a-good-task":            groupStart,
	"how-to/i-dont-write-code":            groupStart,
	"how-to/pause-everything":             groupDaily,
	"how-to/fix-errors-from-your-app":     groupWrong,
	"how-to/pause-for-a-holiday":          groupDaily,
	"how-to/pause-one-agent":              groupDaily,
	"how-to/land-any-pull-request":        groupStart,
	"how-to/go-away":                      groupDaily,
	"how-to/settings":                     groupDaily,
	"how-to/read-the-report":              groupDaily,
	"how-to/get-told-on-github":           groupDaily,
	"how-to/upgrade":                      groupDaily,
	"how-to/answer-a-question":            groupDaily,
	"how-to/fix-main-when-tests-fail":     groupWrong,
	"how-to/fix-a-flaky-test":             groupWrong,
	"how-to/when-mergepace-is-down":       groupWrong,
	"how-to/when-work-gets-stuck":         groupWrong,
	"how-to/undo-a-merge":                 groupWrong,
	"how-to/a-claim-whose-run-went-quiet": groupWrong,
	"how-to/see-and-undo-a-change":        groupWrong,
	"troubleshooting":                     groupWrong,
	"how-to/people":                       groupTeam,
	"how-to/set-rules-for-a-workspace":    groupTeam,
	"how-to/rotate-keys":                  groupTeam,
	"how-to/plan-providers":               groupTeam,
	"how-to/someone-leaves":               groupLeaving,
	"how-to/stop-using":                   groupLeaving,
	"how-to/uninstall":                    groupLeaving,
}

// docGroups sorts the ordered pages into groups: Start (the pages in
// docsFirst, then the how-tos for getting going), the how-tos by goal (see
// howToGroup), and Reference (everything else, reference/ first). A how-to
// with no goal lands in "More how-tos". Empty groups are left out.
func docGroups(order []*docPage) []docGroup {
	idx := map[string]int{}
	g := make([]docGroup, len(docGroupOrder))
	for i, t := range docGroupOrder {
		g[i].Title = t
		idx[t] = i
	}
	for _, p := range order {
		i := idx[groupReference]
		switch {
		case docRank(p.Name) < len(docsFirst):
			i = idx[groupStart]
		case howToGroup[p.Name] != "":
			i = idx[howToGroup[p.Name]]
		case strings.HasPrefix(p.Name, "how-to/"):
			i = idx[groupMore]
		}
		g[i].Pages = append(g[i].Pages, p)
	}
	var out []docGroup
	for _, x := range g {
		if len(x.Pages) > 0 {
			out = append(out, x)
		}
	}
	return out
}

// The most of a help search: the query's length (longer is cut, not
// refused) and the pages listed.
const (
	docQueryMax   = 100
	docResultsMax = 20
)

// docSearch lists the pages whose title or text holds every word of q (any
// case), best first: pages whose title holds every word, then pages whose
// headings do, then the rest, each in index order. What's new pages come
// last. It reads the pages already in memory, and lists at most
// docResultsMax.
func docSearch(order []*docPage, q string) []*docPage {
	words := strings.Fields(strings.ToLower(q))
	var out []*docPage
	if len(words) == 0 {
		return out
	}
	holds := func(hay string) bool {
		for _, w := range words {
			if !strings.Contains(hay, w) {
				return false
			}
		}
		return true
	}
	var tier [4][]*docPage // title, headings, text, What's new
	for _, p := range order {
		title := strings.ToLower(p.Title)
		if !holds(title + "\n" + p.text) {
			continue
		}
		i := 2
		switch {
		case p.Name == whatsNewName || strings.HasPrefix(p.Name, whatsNewName+"/"):
			i = 3
		case holds(title):
			i = 0
		default:
			var heads strings.Builder
			for _, h := range p.Contents {
				heads.WriteString(strings.ToLower(h.Text) + "\n")
			}
			if holds(heads.String()) {
				i = 1
			}
		}
		tier[i] = append(tier[i], p)
	}
	for _, t := range tier {
		out = append(out, t...)
	}
	if len(out) > docResultsMax {
		out = out[:docResultsMax]
	}
	return out
}

func docRank(name string) int {
	for i, n := range docsFirst {
		if n == name {
			return i
		}
	}
	n := len(docsFirst)
	switch {
	case strings.HasPrefix(name, "how-to/"):
		return n
	case name == "troubleshooting":
		return n + 1 // after the how-tos
	case strings.HasPrefix(name, "reference/"):
		return n + 2 // after troubleshooting
	}
	return n + 3
}

// guides holds the built-in guide rendered once per docs base: it is the
// same for every Server (guide.Files is built in, and a docsSite is never
// changed once loaded), and rendering it per Server cost about 18 MB each
// (2026-11-21: tests making a Server each ran CI's -race run out of memory).
var guides struct {
	mu    sync.Mutex
	sites map[string]*docsSite
}

// builtGuide is loadDocs(guide.Files, outside), rendered once per outside.
func builtGuide(outside string) (*docsSite, error) {
	guides.mu.Lock()
	defer guides.mu.Unlock()
	if site := guides.sites[outside]; site != nil {
		return site, nil
	}
	site, err := loadDocs(guide.Files, outside)
	if err != nil {
		return nil, err
	}
	if guides.sites == nil {
		guides.sites = map[string]*docsSite{}
	}
	guides.sites[outside] = site
	return site, nil
}

// loadDocs renders every *.md page in fsys, and the What's new page from
// its entries in fsys's whats-new folder (package guide has the format).
// outside is where links to other docs files point (the docs on the code
// host).
func loadDocs(fsys fs.FS, outside string) (*docsSite, error) {
	news, err := fs.Sub(fsys, whatsNewName)
	if err != nil {
		return nil, err
	}
	return loadGuide(fsys, news, outside)
}

// loadGuide is loadDocs with the What's new entries in news: with none
// (or news nil), fsys's own whats-new.md, if any, is the page. fsys's
// whats-new folder holds entries, never pages.
func loadGuide(fsys fs.FS, news fs.FS, outside string) (*docsSite, error) {
	site := &docsSite{pages: map[string]*docPage{}}
	newsSrc, weeks, _, err := whatsNewSources(news)
	if err != nil {
		return nil, err
	}
	var names []string
	err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p == whatsNewName {
			return fs.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(p, ".md") {
			names = append(names, strings.TrimSuffix(p, ".md"))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, n := range names {
		known[n] = true
	}
	if newsSrc != "" {
		known[whatsNewName] = true
		for _, w := range weeks {
			known[whatsNewName+"/"+w.name] = true
		}
		// Its links are relative to the entries' folder, as on the code host.
		link := docLinker(whatsNewName+"/README", known, outside)
		p := renderDocIn(whatsNewName, newsSrc, link, known)
		site.pages[whatsNewName] = p
		site.order = append(site.order, p)
		// Each week's page is reachable by link, not listed in the index.
		for _, w := range weeks {
			site.pages[whatsNewName+"/"+w.name] = renderDocIn(whatsNewName+"/"+w.name, w.src, link, known)
		}
	}
	for _, n := range names {
		if site.pages[n] != nil {
			continue // whats-new.md, when the entries make the page
		}
		src, err := fs.ReadFile(fsys, n+".md")
		if err != nil {
			return nil, err
		}
		p := renderDocIn(n, string(src), docLinker(n, known, outside), known)
		site.pages[n] = p
		site.order = append(site.order, p)
	}
	sort.SliceStable(site.order, func(i, j int) bool {
		a, b := site.order[i], site.order[j]
		if ra, rb := docRank(a.Name), docRank(b.Name); ra != rb {
			return ra < rb
		}
		return a.Name < b.Name
	})
	return site, nil
}

// whatsNewName is the What's new page's name, built from its entries.
const whatsNewName = "whats-new"

// newsKinds are the sections of each week on What's new, in page order.
var newsKinds = []string{"You can now", "Mergepace now"}

// newsEntry is one file of What's new (package guide has the format).
type newsEntry struct {
	file string
	week time.Time // a Monday
	kind int       // index into newsKinds
	body string    // Markdown list items
}

// maxMainLeads is the most leads What's new's main page lists for the
// newest week, so a busy week can't make the page long (#2935).
const maxMainLeads = 120

// newsTop is how many entries of a week show in a line each; the rest of
// the week is folded under "Everything else" (#5664).
const newsTop = 5

// newsItems splits an entry's Markdown into its top-level list items, each
// with its continuation lines.
func newsItems(body string) []string {
	var items []string
	for _, l := range strings.Split(body, "\n") {
		if indent(l) == 0 && docItemRe.MatchString(l) || len(items) == 0 {
			items = append(items, l)
			continue
		}
		items[len(items)-1] += "\n" + l
	}
	return items
}

// newsWeek is one week's own page: /docs/whats-new/<name>, name being the
// week's Monday (YYYY-MM-DD), and its Markdown.

type newsWeek struct {
	name, src string
}

// whatsNewSources builds What's new from the files in news: README.md (the
// title and introduction). The main page (src) shows the newest week's
// entries as their bold leads, each linked to the full entry on that
// week's page, then one link for every older week. weeks are those pages,
// newest first: each week's entries in full, "You can now" before
// "Mergepace now", the newest file first within each (by file name, which
// starts with its date). bad lists the files left out because their front
// matter or entry can't be read: they never break the page. With no
// entries (or news nil), src is "".
func whatsNewSources(news fs.FS) (src string, weeks []newsWeek, bad []string, err error) {
	if news == nil {
		return "", nil, nil, nil
	}
	files, err := fs.Glob(news, "*.md")
	if err != nil {
		return "", nil, nil, err
	}
	intro := "# What's new\n"
	var entries []newsEntry
	for _, f := range files {
		b, err := fs.ReadFile(news, f)
		if err != nil {
			return "", nil, nil, err
		}
		if f == "README.md" {
			intro = string(b)
			continue
		}
		e, ok := parseNewsEntry(string(b))
		if !ok {
			bad = append(bad, f)
			continue
		}
		e.file = f
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return "", nil, bad, nil
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		switch {
		case !a.week.Equal(b.week):
			return a.week.After(b.week)
		case a.kind != b.kind:
			return a.kind < b.kind
		}
		return a.file > b.file
	})
	var main, week strings.Builder
	main.WriteString(strings.TrimRight(intro, "\n") + "\n")
	var older []string
	flush := func(e newsEntry) {
		if week.Len() > 0 {
			weeks = append(weeks, newsWeek{e.week.Format(time.DateOnly), week.String()})
			week.Reset()
		}
	}
	var last newsEntry
	shown, more := 0, false
	// Each week shows its first newsTop entries in a line each, then the
	// rest folded under "Everything else" (#5664); an entry's full text is
	// one click in. count is the entries written for the week so far.
	count, weekFold, mainFold := 0, false, false
	kind := -1     // the kind last written for the week
	foldKind := -1 // the kind labelled last inside a fold
	for i, e := range entries {
		newWeek := i == 0 || !e.week.Equal(entries[i-1].week)
		title := "Week of " + e.week.Format("2 January 2006")
		page := e.week.Format(time.DateOnly) + ".md"
		onMain := e.week.Equal(entries[0].week)
		if newWeek {
			if weekFold {
				week.WriteString(":::\n")
				weekFold = false
			}
			if mainFold {
				main.WriteString(":::\n")
				mainFold = false
			}
			flush(last)
			count, kind = 0, -1
			week.WriteString("# What's new: " + strings.ToLower(title[:1]) + title[1:] + "\n\n[All of What's new](README.md)\n")
			if i == 0 {
				main.WriteString("\n## " + title + "\n")
			} else {
				older = append(older, "- ["+title+"]("+page+")")
			}
		}
		for _, item := range newsItems(e.body) {
			if count == newsTop {
				week.WriteString("\n:::details Everything else\n")
				if onMain {
					main.WriteString("\n:::details Everything else\n")
				}
				weekFold, mainFold = true, onMain
				foldKind = -1
			}
			inFold := count >= newsTop
			if inFold {
				if foldKind != e.kind {
					foldKind = e.kind
					week.WriteString("\n**" + newsKinds[e.kind] + "**\n\n")
					if onMain {
						main.WriteString("\n**" + newsKinds[e.kind] + "**\n\n")
					}
				}
			} else if kind != e.kind {
				kind = e.kind
				week.WriteString("\n## " + newsKinds[e.kind] + "\n\n")
				if onMain {
					main.WriteString("\n### " + newsKinds[e.kind] + "\n\n")
				}
			}
			count++
			lead := newsLead(strings.SplitN(item, "\n", 2)[0])
			week.WriteString(":::details " + lead + "\n" + item + "\n:::\n")
			if !onMain {
				continue
			}
			if !inFold {
				main.WriteString(":::details " + lead + "\n" + item + "\n:::\n")
				continue
			}
			// The rest of the newest week is one link each, to its page.
			if shown >= maxMainLeads {
				more = true
				continue
			}
			shown++
			main.WriteString("- [" + lead + "](" + page + ")\n")
		}
		last = e
	}
	if weekFold {
		week.WriteString(":::\n")
	}
	if mainFold {
		main.WriteString(":::\n")
	}
	flush(last)
	newest := entries[0].week.Format(time.DateOnly) + ".md"
	switch {
	case more:
		main.WriteString("\nThe newest changes are listed here. [Every change this week](" + newest + ") has the rest.\n")
	case shown == 0:
		// A quiet week links no lead to its page: link it once, so every
		// week's page stays reachable from here (#2935).
		main.WriteString("\n[This week on its own page](" + newest + ")\n")
	}
	if len(older) > 0 {
		main.WriteString("\n## Earlier weeks\n\n" + strings.Join(older, "\n") + "\n")
	}
	return main.String(), weeks, bad, nil
}

// newsLead is an entry's bold lead (its list item's "**…**"), or, without
// one, the start of its text, as link text: no brackets in it.
func newsLead(item string) string {
	m := docItemRe.FindStringSubmatch(item)
	t := strings.TrimSpace(m[2])
	if rest, ok := strings.CutPrefix(t, "**"); ok {
		if lead, _, ok := strings.Cut(rest, "**"); ok && strings.TrimSpace(lead) != "" {
			t = "**" + strings.TrimSpace(lead) + "**"
			return strings.NewReplacer("[", "", "]", "").Replace(t)
		}
	}
	t = docPlain(t)
	if r := []rune(t); len(r) > 80 {
		t = strings.TrimSpace(string(r[:80])) + "…"
	}
	return strings.NewReplacer("[", "", "]", "").Replace(t)
}

// parseNewsEntry reads one What's new file: front matter between "---"
// lines with week (a date; another day than Monday counts as its week)
// and kind, then the entry. Text that isn't a list item becomes one. An
// entry with a heading would break the page's weeks, so it is refused; so
// is front matter with another key, or with week or kind given twice, so
// that a typo can't drop or change an entry silently.
func parseNewsEntry(src string) (newsEntry, bool) {
	var e newsEntry
	src = strings.ReplaceAll(src, "\r\n", "\n")
	rest, ok := strings.CutPrefix(src, "---\n")
	if !ok {
		return e, false
	}
	head, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return e, false
	}
	kind := -1
	seen := map[string]bool{}
	for _, l := range strings.Split(head, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			return e, false
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		k = strings.ToLower(strings.TrimSpace(k))
		if seen[k] {
			return e, false
		}
		seen[k] = true
		switch k {
		case "week":
			w, err := time.Parse(time.DateOnly, v)
			if err != nil {
				return e, false
			}
			e.week = w.AddDate(0, 0, -((int(w.Weekday()) + 6) % 7))
		case "kind":
			for i, n := range newsKinds {
				if strings.EqualFold(v, n) {
					kind = i
				}
			}
		default:
			return e, false
		}
	}
	if e.week.IsZero() || kind < 0 {
		return e, false
	}
	e.kind = kind
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(body), "\n") {
		l = strings.TrimRight(l, " \t")
		if docHeadingRe.MatchString(strings.TrimSpace(l)) && indent(l) < 4 {
			return e, false
		}
		if strings.HasPrefix(strings.TrimSpace(l), docFoldMark) {
			return e, false // a fold of its own would break the page's
		}
		lines = append(lines, l)
	}
	if lines[0] == "" {
		return e, false
	}
	if !docItemRe.MatchString(lines[0]) {
		for i := range lines {
			if lines[i] != "" {
				lines[i] = "  " + lines[i]
			}
		}
		lines[0] = "- " + strings.TrimSpace(lines[0])
	}
	e.body = strings.Join(lines, "\n")
	return e, true
}

// docsMoved are pages that have another name now (#237), by their old name.
// The old address leads to the new one, and so do links to it from What's
// new entries, which stay as they were written.
var docsMoved = map[string]string{
	"organizations-and-projects":             "workspaces-and-projects",
	"how-to/set-rules-for-an-organization":   "how-to/set-rules-for-a-workspace",
	"reference/organization-rules-in-detail": "reference/workspace-rules-in-detail",
}

// docLinker resolves a Markdown link on page name: a guide page becomes
// /docs/…, another docs file a link to the docs on the code host, a web
// address stays as it is. Anything else ("" back) is shown as plain text.
func docLinker(name string, known map[string]bool, outside string) func(string) (href string, external bool) {
	return func(u string) (string, bool) {
		u = strings.TrimSpace(u)
		switch {
		case u == "":
			return "", false
		case strings.HasPrefix(u, "#"):
			return u, false
		case strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://"):
			return u, true
		case strings.Contains(u, ":") || strings.HasPrefix(u, "/") || strings.HasPrefix(u, "\\"):
			return "", false // other schemes, and addresses on this server
		}
		target, frag, _ := strings.Cut(u, "#")
		if frag != "" {
			frag = "#" + frag
		}
		in := path.Join(path.Dir(name), target)
		if in == whatsNewName+"/README.md" && known[whatsNewName] {
			return "/docs/" + whatsNewName + frag, false // the page's introduction
		}
		if p, ok := strings.CutSuffix(in, ".md"); ok && !strings.HasPrefix(in, "../") {
			if to := docsMoved[p]; to != "" && !known[p] {
				p = to
			}
			if known[p] {
				return "/docs/" + p + frag, false
			}
		}
		full := path.Join("guide", path.Dir(name), target) // relative to docs/
		if outside == "" || full == ".." || strings.HasPrefix(full, "../") {
			return "", false
		}
		return strings.TrimRight(outside, "/") + "/" + full + frag, true
	}
}

var (
	docHeadingRe = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
	docItemRe    = regexp.MustCompile(`^ {0,3}([-*+]|\d{1,9}[.)])\s+(.*)$`)
	// docAnchorRe is an entry's anchor, on its own line at the start of a
	// paragraph: <a id="…"></a>. It is the only HTML the guide may use.
	docAnchorRe = regexp.MustCompile(`^<a id="([a-z0-9-]+)"></a>$`)
)

// renderDoc renders one page of the guide's Markdown: headings, paragraphs,
// lists, quotes, fenced code, tables, and inline code, bold, italics and
// links.
// Everything else is shown as text: no HTML from the file is passed on
// except an entry's anchor (docAnchorRe).
func renderDoc(name, src string, link func(string) (string, bool)) *docPage {
	return renderDocIn(name, src, link, nil)
}

// renderDocIn is renderDoc for a page of a guide whose pages are known
// (by name, as in docsSite.pages): a mention of one of them as a repository
// path ("docs/merge-rules.md") becomes a link to it (see docPathRe).
func renderDocIn(name, src string, link func(string) (string, bool), known map[string]bool) *docPage {
	p := &docPage{Name: name, Title: name, IDs: map[string]bool{}, text: strings.ToLower(docPlain(src))}
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(src))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		lines = append(lines, strings.TrimRight(strings.ReplaceAll(sc.Text(), "\t", "    "), " "))
	}
	r := &docRenderer{page: p, link: link, known: known}
	var b strings.Builder
	b.WriteString("<section>")
	r.blocks(&b, lines, true)
	b.WriteString("</section>")
	p.Body = template.HTML(b.String())
	return p
}

type docRenderer struct {
	page   *docPage
	link   func(string) (string, bool)
	known  map[string]bool
	titled bool
	inLink bool // rendering a link's label: no link inside it
}

// docPathRe is a repository path to a docs page as written in the Markdown
// files: docs/<page>, docs/<page>.md or docs/<page>/, the page's name in
// lower case with dashes and slashes. People see no repository paths
// (#2935): docPath shows it as the page's name, linked when the guide has
// the page. A glob (docs/**) or a file (docs/conf.py) isn't one: the
// match must not run on into a file extension, or be followed by "*".
var docPathRe = regexp.MustCompile(`(^|[^\w./-])docs/([a-z][a-z0-9-]*(?:/[a-z][a-z0-9-]*)*)(\.md|/)?`)

// docPath renders s's repository paths to docs pages as the page's name,
// linked to /docs/<page> when the guide has it; the rest of s is escaped text.
func (r *docRenderer) docPath(s string) string {
	var b strings.Builder
	for {
		m := docPathRe.FindStringSubmatchIndex(s)
		if m == nil {
			b.WriteString(html.EscapeString(s))
			return b.String()
		}
		end := m[1]
		name := s[m[4]:m[5]]
		if m[6] < 0 && end < len(s) && (s[end] == '*' || s[end] == '.' && end+1 < len(s) && isWordByte(s[end+1])) {
			// docs/** or docs/conf.py: not a page.
			b.WriteString(html.EscapeString(s[:end]))
			s = s[end:]
			continue
		}
		b.WriteString(html.EscapeString(s[:m[3]]))
		label := html.EscapeString(docPathName(name))
		if r.known[name] && !r.inLink {
			b.WriteString(`<a href="/docs/` + html.EscapeString(name) + `">` + label + "</a>")
		} else {
			b.WriteString(label)
		}
		s = s[end:]
	}
}

// docPathName is how a page's path reads: its last part, spaced and
// capitalised ("how-to/pause-one-agent" is "Pause one agent").
func docPathName(p string) string {
	p = strings.ReplaceAll(path.Base(p), "-", " ")
	return strings.ToUpper(p[:1]) + p[1:]
}

// id makes a heading's anchor the way the code host does, so links work
// both here and there; a repeat gets -1, -2, ….
func (r *docRenderer) id(text string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(docPlain(text)) {
		switch {
		case unicode.IsLetter(c) || unicode.IsDigit(c) || c == '-' || c == '_':
			b.WriteRune(c)
		case c == ' ':
			b.WriteByte('-')
		}
	}
	id := b.String()
	for n, base := 1, id; r.page.IDs[id]; n++ {
		id = base + "-" + strconv.Itoa(n)
	}
	r.page.IDs[id] = true
	return id
}

// docPlain is a heading's text without its Markdown: link text stays,
// the marks go.
var docLinkRe = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)

func docPlain(s string) string {
	s = docLinkRe.ReplaceAllString(s, "$1")
	return strings.NewReplacer("`", "", "**", "", "*", "", "\\", "").Replace(s)
}

func indent(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }

// docFoldMark starts and ends a fold in a page's Markdown: ":::details
// Title" … ":::" (What's new uses it, #5664).
const docFoldMark = ":::"

// blocks renders lines; top is false inside a quote (no sections there).
func (r *docRenderer) blocks(b *strings.Builder, lines []string, top bool) {
	for i := 0; i < len(lines); {
		l := lines[i]
		t := strings.TrimSpace(l)
		switch {
		case t == "":
			i++
		case strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~"):
			fence := t[:3]
			var code []string
			i++
			for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), fence) {
				code = append(code, lines[i])
				i++
			}
			i++ // the closing fence
			b.WriteString("<pre><code>" + html.EscapeString(strings.Join(code, "\n")) + "</code></pre>\n")
		case docHeadingRe.MatchString(t) && indent(l) < 4:
			m := docHeadingRe.FindStringSubmatch(t)
			level := len(m[1])
			id := r.id(m[2])
			if top && level == 2 {
				b.WriteString("</section><section>")
			}
			if level == 1 && !r.titled {
				r.titled = true
				r.page.Title = docPlain(m[2])
			}
			if top && (level == 2 || level == 3) {
				r.page.Contents = append(r.page.Contents, docHeading{ID: id, Text: docPlain(m[2]), Sub: level == 3})
			}
			h := "h" + strconv.Itoa(level)
			b.WriteString("<" + h + ` id="` + id + `">` + r.inline(m[2]) + "</" + h + ">\n")
			i++
		case strings.HasPrefix(t, docFoldMark+"details ") && indent(l) < 4:
			// ":::details Title" … ":::": a fold, the title its one line.
			title := strings.TrimSpace(strings.TrimPrefix(t, docFoldMark+"details "))
			var inner []string
			for depth := 1; ; {
				i++
				if i >= len(lines) {
					break
				}
				switch ft := strings.TrimSpace(lines[i]); {
				case strings.HasPrefix(ft, docFoldMark+"details "):
					depth++
				case ft == docFoldMark:
					depth--
				}
				if depth == 0 {
					i++
					break
				}
				inner = append(inner, lines[i])
			}
			class := ""
			if title == "Everything else" {
				class = ` class="ui-fold"`
			}
			b.WriteString("<details" + class + "><summary>" + r.inline(title) + "</summary>\n")
			r.blocks(b, inner, false)
			b.WriteString("</details>\n")
		case strings.HasPrefix(t, ">") && indent(l) < 4:
			var inner []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
				q := strings.TrimPrefix(strings.TrimSpace(lines[i]), ">")
				inner = append(inner, strings.TrimPrefix(q, " "))
				i++
			}
			b.WriteString("<blockquote>")
			r.blocks(b, inner, false)
			b.WriteString("</blockquote>\n")
		case docItemRe.MatchString(l):
			i = r.list(b, lines, i)
		case isTableStart(lines, i):
			i = r.table(b, lines, i)
		default:
			var para []string
			for i < len(lines) {
				t := strings.TrimSpace(lines[i])
				if t == "" || (len(para) > 0 && r.startsBlock(lines, i)) {
					break
				}
				para = append(para, t)
				i++
			}
			id := ""
			if m := docAnchorRe.FindStringSubmatch(para[0]); m != nil && !r.page.IDs[m[1]] {
				id = m[1]
				r.page.IDs[id] = true
				para = para[1:]
			}
			if id != "" {
				b.WriteString(`<p id="` + id + `">`)
			} else {
				b.WriteString("<p>")
			}
			b.WriteString(r.inline(strings.Join(para, "\n")) + "</p>\n")
		}
	}
}

// startsBlock says lines[i] ends the paragraph above it. A line starting
// with "|" does only when it starts a table (isTableStart): any other is
// text of the paragraph.
func (r *docRenderer) startsBlock(lines []string, i int) bool {
	l := lines[i]
	t := strings.TrimSpace(l)
	if indent(l) >= 4 {
		return false
	}
	return strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") || strings.HasPrefix(t, ">") ||
		docHeadingRe.MatchString(t) || docItemRe.MatchString(l) || isTableStart(lines, i)
}

// docTableSepRe is a table's second line: | --- | :---: | … (with at
// least one "|", which isTableStart checks: a bare --- isn't one).
var docTableSepRe = regexp.MustCompile(`^\|?\s*:?-{3,}:?\s*(\|\s*:?-{3,}:?\s*)*\|?$`)

// isTableStart says lines[i] is a table's header row: a line starting with
// "|" followed by a separator line with at least one "|".
func isTableStart(lines []string, i int) bool {
	if i+1 >= len(lines) || indent(lines[i]) >= 4 {
		return false
	}
	sep := strings.TrimSpace(lines[i+1])
	return strings.HasPrefix(strings.TrimSpace(lines[i]), "|") && strings.Contains(sep, "|") && docTableSepRe.MatchString(sep)
}

// tableCells splits a table row on "|", except an escaped "\|". As on
// the code host (GFM), cells are split before code spans, so a "|" inside
// `code` splits too (write it "\|"), and a backtick only pairs with
// another in its own cell: one with no other there shows as itself.
func tableCells(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimPrefix(row, "|")
	if strings.HasSuffix(row, "|") && !strings.HasSuffix(row, "\\|") {
		row = strings.TrimSuffix(row, "|")
	}
	var cells []string
	var cur strings.Builder
	for i := 0; i < len(row); i++ {
		c := row[i]
		switch {
		case c == '\\' && i+1 < len(row) && row[i+1] == '|':
			cur.WriteByte('|')
			i++
		case c == '|':
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

// table renders the table starting at lines[i] and returns the line after
// it: the rows run until a line that doesn't start with "|".
func (r *docRenderer) table(b *strings.Builder, lines []string, i int) int {
	head := tableCells(lines[i])
	b.WriteString(`<div class="docs-table"><table><thead><tr>`)
	for _, c := range head {
		b.WriteString("<th>" + r.inline(c) + "</th>")
	}
	b.WriteString("</tr></thead><tbody>\n")
	i += 2
	for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|") && indent(lines[i]) < 4 {
		cells := tableCells(lines[i])
		b.WriteString("<tr>")
		for k := range head {
			c := ""
			if k < len(cells) {
				c = cells[k]
			}
			b.WriteString("<td>" + r.inline(c) + "</td>")
		}
		b.WriteString("</tr>\n")
		i++
	}
	b.WriteString("</tbody></table></div>\n")
	return i
}

// list renders the list starting at lines[i] and returns the line after it.
// An item's text runs on over indented lines; a blank line ends the list
// unless another item of it follows.
func (r *docRenderer) list(b *strings.Builder, lines []string, i int) int {
	first := docItemRe.FindStringSubmatch(lines[i])
	ordered := first[1] != "-" && first[1] != "*" && first[1] != "+"
	tag := "ul"
	if ordered {
		tag = "ol"
	}
	b.WriteString("<" + tag + ">\n")
	for i < len(lines) {
		m := docItemRe.FindStringSubmatch(lines[i])
		if m == nil {
			break
		}
		if o := m[1] != "-" && m[1] != "*" && m[1] != "+"; o != ordered {
			break
		}
		text := []string{m[2]}
		i++
		for i < len(lines) {
			l := lines[i]
			t := strings.TrimSpace(l)
			if t == "" || docItemRe.MatchString(l) || (indent(l) < 2 && r.startsBlock(lines, i)) {
				break
			}
			text = append(text, t)
			i++
		}
		b.WriteString("<li>" + r.inline(strings.Join(text, "\n")) + "</li>\n")
		// A blank line between items keeps the list going.
		j := i
		for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
			j++
		}
		if j > i && j < len(lines) && docItemRe.MatchString(lines[j]) {
			i = j
		}
	}
	b.WriteString("</" + tag + ">\n")
	return i
}

// inline renders a run of text: `code`, **bold**, *italics* or _italics_,
// [links](…) and backslash escapes; everything else is escaped text.
func (r *docRenderer) inline(s string) string {
	var b strings.Builder
	text := func(t string) { b.WriteString(r.docPath(t)) }
	for i := 0; i < len(s); {
		j := strings.IndexAny(s[i:], "`*_[\\")
		if j < 0 {
			text(s[i:])
			break
		}
		text(s[i : i+j])
		i += j
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && strings.IndexByte("\\`*_[]()#+-.!>{}", s[i+1]) >= 0:
			text(s[i+1 : i+2])
			i += 2
			continue
		case c == '`':
			if k := strings.IndexByte(s[i+1:], '`'); k >= 0 {
				code := s[i+1 : i+1+k]
				if m := docPathRe.FindStringSubmatch(code); m != nil && m[0] == code && !strings.Contains(code, "*") {
					b.WriteString(r.docPath(code)) // a path to a page, not code
				} else {
					b.WriteString("<code>" + html.EscapeString(code) + "</code>")
				}
				i += k + 2
				continue
			}
		case strings.HasPrefix(s[i:], "**"):
			if k := strings.Index(s[i+2:], "**"); k > 0 {
				b.WriteString("<strong>" + r.inline(s[i+2:i+2+k]) + "</strong>")
				i += k + 4
				continue
			}
		case c == '*' || c == '_':
			// Italics only around a word: not inside snake_case or 2*3.
			before := i == 0 || !isWordByte(s[i-1])
			if k := strings.IndexByte(s[i+1:], c); before && k > 0 && s[i+1] != ' ' && s[i+k] != ' ' &&
				(i+k+2 >= len(s) || !isWordByte(s[i+k+2])) {
				b.WriteString("<em>" + r.inline(s[i+1:i+1+k]) + "</em>")
				i += k + 2
				continue
			}
		case c == '[':
			if close := strings.Index(s[i:], "]("); close > 0 {
				if end := strings.IndexByte(s[i+close+2:], ')'); end >= 0 {
					label := s[i+1 : i+close]
					href, external := r.link(s[i+close+2 : i+close+2+end])
					was := r.inLink
					r.inLink = href != ""
					switch {
					case href == "":
						b.WriteString(r.inline(label))
					case external:
						b.WriteString(`<a href="` + html.EscapeString(href) + `" rel="noopener noreferrer">` + r.inline(label) + "</a>")
					default:
						b.WriteString(`<a href="` + html.EscapeString(href) + `">` + r.inline(label) + "</a>")
					}
					r.inLink = was
					i += close + 3 + end
					continue
				}
			}
		}
		text(s[i : i+1])
		i++
	}
	return b.String()
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// docs serves /docs (the index) and /docs/<page>. It needs no sign-in: the
// pages are the same for everyone. The header is openPageData's, as on
// /privacy and /terms: whoever is signed in sees the same links here as
// elsewhere, the Organizations link for whoever runs the server included
// (#2149), and behind the server's password nobody who hasn't typed it
// sees signed-in links.
func (s *Server) docs(w http.ResponseWriter, r *http.Request) {
	site := s.docsSite
	d := s.openPageData(r)
	name := strings.TrimSuffix(r.PathValue("page"), "/")
	switch {
	case site == nil:
		w.WriteHeader(http.StatusServiceUnavailable)
		d.Title, d.Doc = "Help isn't available on this server", &docView{Off: true}
	case name == "":
		v := &docView{Pages: site.order, Groups: docGroups(site.order)}
		if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
			if rs := []rune(q); len(rs) > docQueryMax {
				q = strings.TrimSpace(string(rs[:docQueryMax]))
			}
			v.Search, v.Query, v.Results = true, q, docSearch(site.order, q)
		}
		d.Title, d.Doc = "Help", v
	default:
		p, ok := site.pages[name]
		if to := docsMoved[name]; !ok && to != "" && r.URL.RawPath == "" {
			http.Redirect(w, r, "/docs/"+to, http.StatusMovedPermanently)
			return
		}
		if !ok || r.URL.RawPath != "" {
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNotFound)
			d.Title, d.Doc = "Page not found", &docView{Missing: true}
			break
		}
		d.Title, d.Doc = p.Title, &docView{Page: p}
	}
	s.render(w, "docs", "layout.html", d)
}

// publicHeader is the header for a page anyone may open: the brand and the
// running build, nobody's name and no repositories.
func (s *Server) publicHeader() header {
	h := header{Commit: s.commit()}
	h.CommitShort = h.Commit
	if len(h.CommitShort) > 7 {
		h.CommitShort = h.CommitShort[:7]
	}
	// The project's repository is private for the beta (#1881): the
	// build links to its commit only when the docs live elsewhere too
	// (MERGEPACE_DOCS_URL), as plain text otherwise.
	if isHex(h.Commit) && s.docsOutside() != "" {
		h.CommitURL = commitURLBase + h.Commit
	}
	return h
}

// docsOutside is where links to docs outside the guide lead: DocsBase, or
// "" (no such links) when it isn't set (#1881).
func (s *Server) docsOutside() string {
	if base := strings.TrimRight(s.DocsBase, "/"); base != "" {
		return base
	}
	return defaultDocsBase
}

// screenHelp is the guide page for each screen, for the header's Help
// link: by the repository tab it shows, else by the page template's name.
var screenHelp = map[string]string{
	tabToday:  "/docs/concepts#tasks",
	tabRules:  "/docs/how-to/set-merge-rules-solo",
	tabAgents: "/docs/how-to/add-a-second-agent",
	tabReport: "/docs/how-to/read-the-report",
	"people":  "/docs/how-to/people",
	"needs":   "/docs/how-to/get-told-on-github",
	"home":    "/docs/getting-started",
}

// helpFor is the Help link of a screen: its guide page, or the guide's index.
func helpFor(page, tab string) string {
	if h, ok := screenHelp[tab]; ok && tab != "" {
		return h
	}
	if h, ok := screenHelp[page]; ok {
		return h
	}
	return "/docs"
}

// troubleshooting links each message that has an entry in the guide's
// Troubleshooting page to that entry (its anchor). A message matches when
// it contains the text; the first match wins.
var troubleshooting = []struct{ text, id string }{
	{"No open issues are labelled", "no-labelled-tasks"},
	{"Every ready task is already taken", "all-taken"},
	{"Every free task touches files already in progress", "files-in-use"},
	{"Every free task waits for other tasks", "waits-for-other-tasks"},
	{"needs a stronger agent than this", "needs-stronger-agent"},
	{"No free task still carries the", "label-gone"},
	{"Tests pass on main, so there is nothing to fix", "main-passes"},
	{"is fixing them. Merges wait for the fix", "agents-on-hold"},
	{"Tests are failing on main", "main-failing"},
	{" failed on main", "main-failing"}, // a named run (#309): "\"deploy\" failed on main, so this task …"
	{"Mergepace is installed on many repositories", "say-which-repository"},
	{"You have no repository with the Mergepace app installed", "no-repository"},
	{"No active claim with that ID", "claim-expired"},
	{"Only a session of the same account can take it over", "claim-held"},
	{"is still working on this task", "claim-active"},
	{"Waiting for tests to finish", "tests-not-passing"},
	{"Only you can approve pull requests here", "only-you-approve"},
	{"can never approve", "too-few-approvers"},
	{"Usage needs a database", "usage-needs-database"},
	{"Couldn't reach Mergepace at", "cli-cant-reach"},
	{"GitHub isn't answering", "host-not-answering"},
	{"Couldn't read the repository from GitHub just now", "host-read-failed"},
	// The refusals of the organization's limits (orglimits.FullError, and
	// orgReposUnread): repositories, then keys and launchers.
	{"repositories on this server, the most it allows", "org-limits"},
	{", the most this server allows", "org-limits"},
	{"couldn't read its database to count", "org-limits"},
}

// troubleshootingFor is the link to msg's Troubleshooting entry, or "".
func troubleshootingFor(msg string) string {
	if msg == "" {
		return ""
	}
	for _, t := range troubleshooting {
		if strings.Contains(msg, t.text) {
			return "/docs/troubleshooting#" + t.id
		}
	}
	return ""
}
