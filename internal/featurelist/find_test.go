package featurelist_test

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/docs/guide"
	"github.com/mergepace/mergepace/internal/featurelist"
)

// names are a server's, as internal/web fills them in; the package itself
// names no code host or task tool, so they are test data.
var names = func() featurelist.Names {
	data, err := os.ReadFile("testdata/names.tsv")
	if err != nil {
		panic(err)
	}
	n := strings.Split(strings.TrimSpace(string(data)), "\t")
	return featurelist.Names{Host: n[0], HostKey: n[1], Trackers: n[2]}
}()

// person may open every page but the operator's.
func person(f featurelist.Feature) bool { return f.Page != featurelist.Cases }

// first are the IDs of the first three q finds.
func first(q string) []string {
	var ids []string
	for _, f := range names.Find(q, person) {
		ids = append(ids, f.ID)
	}
	return ids[:min(3, len(ids))]
}

type phrase struct {
	text string
	want []string
}

// readPhrases reads a file of testdata: a text, a tab, the IDs that answer it.
func readPhrases(t *testing.T, file string) []phrase {
	t.Helper()
	data, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var out []phrase
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		text, ids, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("%s: no tab in %q", file, line)
		}
		p := phrase{text, strings.Split(ids, ",")}
		for _, id := range p.want {
			if _, ok := featurelist.ByID(id); !ok {
				t.Errorf("%s: %q wants %s, which isn't a feature", file, text, id)
			}
		}
		out = append(out, p)
	}
	return out
}

// found counts the phrases with a right answer in the first three.
func found(t *testing.T, list []phrase) int {
	t.Helper()
	n := 0
	for _, p := range list {
		got := first(p.text)
		if slices.ContainsFunc(got, func(id string) bool { return slices.Contains(p.want, id) }) {
			n++
		} else {
			t.Logf("%q finds %v, want one of %v", p.text, got, p.want)
		}
	}
	return n
}

func TestFindPhrases(t *testing.T) {
	t.Parallel()
	list := readPhrases(t, "phrases.tsv")
	if len(list) != 120 {
		t.Fatalf("%d phrases, want 4 sets of 30", len(list))
	}
	for i := 0; i < len(list); i += 30 {
		n := found(t, list[i:i+30])
		t.Logf("set %d: %d of 30", i/30+1, n)
		if n < 28 {
			t.Errorf("set %d: %d of 30 in the first 3, want at least 28", i/30+1, n)
		}
	}
}

// Every page of the guide, by its title.
func TestFindGuideTitles(t *testing.T) {
	t.Parallel()
	want := map[string][]string{}
	for _, p := range readPhrases(t, "guides.tsv") {
		want[p.text] = p.want
	}
	err := fs.WalkDir(guide.Files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(path, "whats-new/") && path != "whats-new/README.md" {
			return err
		}
		text, err := fs.ReadFile(guide.Files, path)
		if err != nil {
			return err
		}
		line, _, _ := strings.Cut(string(text), "\n")
		title, ok := strings.CutPrefix(line, "# ")
		if !ok {
			t.Errorf("%s doesn't start with its title", path)
			return nil
		}
		ids := want[path]
		delete(want, path)
		if ids == nil {
			t.Errorf("%s (%q) has no line in testdata/guides.tsv: say which feature its title has to find", path, title)
		} else if found(t, []phrase{{title, ids}}) == 0 {
			t.Errorf("the title of %s finds no right feature", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for path := range want {
		t.Errorf("testdata/guides.tsv has %s, which isn't a page of the guide", path)
	}
}

// People go on using the names of the pages and settings they knew.
func TestFindOldNames(t *testing.T) {
	t.Parallel()
	for old, want := range map[string]string{
		"Customize": "eng", "Merge train": "speed z_train", "Who works here": "builders", "Rules": "level addrule", "Team": "builders z_team",
		"Notifications": "told", "Account": "signin delme", "Setup": "setup", "Projects": "group", "Principles": "r1", "Agent rules": "addrule",
		"Merge rules": "level", "Rules for a workspace": "defaults", "Model key": "helper", "Going away": "away", "Launchers": "connections",
		"Settings file": "eng", "CI statuses": "z_ts", "Instructions sent": "z_prompt", "Error tool": "errors", "Recent changes": "changes",
	} {
		found := first(old)
		if !slices.ContainsFunc(strings.Fields(want), func(id string) bool { return slices.Contains(found, id) }) {
			t.Errorf("%q finds %v, want one of %s", old, found, want)
		}
	}
}

func TestFindNothing(t *testing.T) {
	t.Parallel()
	for _, q := range []string{"", "  ", "xyzzy", "the", "?!", "how do I", strings.Repeat("qzx ", 5000),
		"xyzzy plugh nothing", "weather in paris tomorrow", "lorem ipsum dolor sit amet", "best pizza near me"} {
		if got := names.Find(q, nil); len(got) != 0 {
			t.Errorf("%.20q finds %s, want nothing", q, got[0].ID)
		}
	}
}

// Only what the person may open is found, and never more than a few.
func TestFindAsksWhatIsAllowed(t *testing.T) {
	t.Parallel()
	if got := featurelist.Find("operator log", person); slices.ContainsFunc(got, func(f featurelist.Feature) bool { return f.Page == featurelist.Cases }) {
		t.Errorf("found the operator's page for somebody who isn't one: %v", got)
	}
	if got := featurelist.Find("operator log", nil); len(got) == 0 || got[0].ID != "o3" {
		t.Errorf("an operator doesn't find the log: %v", got)
	}
	for _, q := range []string{"agents", "merge", "a merge of an agent's change in a folder"} {
		if got := featurelist.Find(q, nil); len(got) == 0 || len(got) > 5 {
			t.Errorf("%q finds %d, want 1 to 5", q, len(got))
		}
	}
}

// A feature comes before the values people change less often, and a word is
// found in each of its forms, while it is typed, and with one slip in it.
func TestFindForms(t *testing.T) {
	t.Parallel()
	for q, want := range map[string]string{
		"speed": "speed", "budgets": "budget", "conflicting": "conflict", "notif": "told", "NOTIFICATIONS!": "told", "sign-in": "signin",
		"notifcations": "told", "subscripton": "plan", "confluense": "docs2",
	} {
		if got := first(q); len(got) == 0 || got[0] != want {
			t.Errorf("%q finds %v, want %s first", q, got, want)
		}
	}
}

// The fresh phrases show how Find does with words nobody prepared it for.
// fresh.tsv was written before the ranking; the list's words were widened
// after its first run (21 of 30), so fresh2.tsv was written then and run
// once. Don't add words to the list for them; the numbers are only floors.
func TestFindFreshPhrases(t *testing.T) {
	t.Parallel()
	for file, least := range map[string]int{"fresh.tsv": 21, "fresh2.tsv": 24} {
		list := readPhrases(t, file)
		n := found(t, list)
		t.Logf("%s: %d of %d", file, n, len(list))
		if len(list) != 30 || n < least {
			t.Errorf("%s: %d of %d fresh phrases, want at least %d of 30", file, n, len(list), least)
		}
	}
}

// What is found has this server's names in every text, and asking with other
// names finds those.
func TestFindPutsNamesIn(t *testing.T) {
	t.Parallel()
	for _, n := range []featurelist.Names{names, {Host: "Codehost", HostKey: "codehost", Trackers: "One or Two"}} {
		got := n.Find("enforced on "+n.Host, person)
		if len(got) == 0 || got[0].Name != "Enforced on "+n.Host {
			t.Errorf("%s finds %v", n.Host, got)
		}
	}
}

func BenchmarkFind(b *testing.B) {
	for b.Loop() {
		names.Find("why is my pull request waiting", person)
	}
}
