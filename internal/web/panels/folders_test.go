package panels

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// saveRisky saves text in the risky files box over was, what is in force.
func saveRisky(t *testing.T, was []string, text string, files Files) (any, string, string) {
	t.Helper()
	codec := testCodec
	codec.Files = files
	var v Value
	if was != nil {
		v.V = was
	}
	list, wrongs := Changes(feature(t, "risky"), codecValues{fakeValues{"risky_files": v}, codec}, url.Values{"risky_files": {text}})
	if len(wrongs) > 0 {
		return nil, "", wrongs[0].Text
	}
	if len(list) != 1 {
		return nil, "", ""
	}
	return list[0].Value, list[0].Said, ""
}

type codecValues struct {
	fakeValues
	codec Codec
}

func (c codecValues) Codec() Codec { return c.codec }

// What a person types in the risky files box is saved as the folders it
// means, on top of Mergepace's own list unless a saved list replaced that.
func TestRiskyFilesBoxAddsToTheList(t *testing.T) {
	t.Parallel()
	const mark = mergerule.RiskyMarker
	for _, c := range []struct {
		name string
		was  []string
		text string
		want []string
	}{
		{"the first one", nil, "internal/ledger", []string{mark, "internal/ledger/**"}},
		{"spelled otherwise", nil, "/internal/ledger/\n./web/**\ngo.mod", []string{mark, "internal/ledger/**", "web/**", "go.mod"}},
		{"one more", []string{mark, "a/**"}, "a/**\nb", []string{mark, "a/**", "b/**"}},
		{"a list that replaced it stays one", []string{"a/**"}, "a/**\nb/", []string{"a/**", "b/**"}},
	} {
		got, said, wrong := saveRisky(t, c.was, c.text, Files{})
		if l, _ := got.([]string); !slices.Equal(l, c.want) || wrong != "" {
			t.Errorf("%s: saved %q (%s), want %q", c.name, got, wrong, c.want)
		}
		if strings.Contains(said, mark) {
			t.Errorf("%s: the change names %s: %q", c.name, mark, said)
		}
	}
	if got, _, _ := saveRisky(t, []string{mark, "a/**"}, "", Files{}); got != (Unset{}) {
		t.Errorf("an emptied box saves %#v, want Mergepace's own list", got)
	}
	if text := testCodec.Text("risky_files", []string{mark, "a/**"}); text != "a/**" {
		t.Errorf("the box shows %q, want only the team's own", text)
	}
}

// A line that covers nothing isn't saved without a word.
func TestRiskyFilesBoxRefusesAPlaceThatIsNotThere(t *testing.T) {
	t.Parallel()
	files := Files{Paths: []string{"internal/ledger/post.go", "app/[slug]/page.tsx"}, Whole: true}
	for text, refused := range map[string]bool{
		"internal/legder": true, "internal/ledger": false, "Internal/Ledger/": false, "app/[slug]": false, "**/billing/**": false, "internal/ledger\nweb/": true,
	} {
		_, _, wrong := saveRisky(t, nil, text, files)
		if (wrong != "") != refused {
			t.Errorf("%q: refused %q, want refused %v", text, wrong, refused)
		}
	}
	if _, _, wrong := saveRisky(t, nil, "internal/legder", files); !strings.Contains(wrong, "internal/legder/** covers no file") {
		t.Errorf("the refusal says %q", wrong)
	}
	if _, _, wrong := saveRisky(t, []string{"gone/**"}, "gone/**\ninternal/ledger", files); wrong != "" {
		t.Errorf("a line saved before is refused: %s", wrong)
	}
	files.Whole = false
	if _, _, wrong := saveRisky(t, nil, "internal/legder", files); wrong != "" {
		t.Errorf("refused though not every file is known: %s", wrong)
	}
}

func TestFilesLine(t *testing.T) {
	t.Parallel()
	all := Files{Paths: []string{"src/a.go", "src/b.go", "c.go"}, Whole: true}
	some := Files{Paths: all.Paths}
	for _, c := range []struct {
		f             Files
		pattern, want string
		none          bool
	}{
		{all, "src", "Covers 2 files now.", false}, {all, "c.go", "Covers 1 file now.", false}, {all, "web/**", "Covers no file now.", true},
		{some, "src/", "Covers at least 2 files now.", false}, {some, "web/**", "", false}, {Files{}, "src", "", false},
	} {
		if got, none := c.f.Line(c.pattern); got != c.want || none != c.none {
			t.Errorf("Line(%q) = %q, %v, want %q, %v", c.pattern, got, none, c.want, c.none)
		}
	}
}

// Lines says what each of several patterns covers, naming each; Uncovered
// finds the first new one that covers nothing, as Problem refuses it.
func TestFilesLinesAndUncovered(t *testing.T) {
	t.Parallel()
	all := Files{Paths: []string{"src/a.go", "src/b.go", "c.go"}, Whole: true}
	if got, none := all.Lines([]string{"src/**"}); got != "Covers 2 files now." || none {
		t.Errorf("one pattern: %q, %v", got, none)
	}
	if got, none := all.Lines([]string{"src/**", "web/**"}); got != "src/**: Covers 2 files now. web/**: Covers no file now." || !none {
		t.Errorf("two patterns: %q, %v", got, none)
	}
	if got, _ := (Files{}).Lines([]string{"src/**"}); got != "" {
		t.Errorf("files not known: %q", got)
	}
	for _, c := range []struct {
		lines, saved []string
		want         string
	}{
		{[]string{"src/**", "web/**"}, nil, "web/**"},
		{[]string{"web/**"}, []string{"web/**"}, ""},
		{[]string{"**/billing/**", "@risky"}, nil, ""},
	} {
		if got := all.Uncovered(c.lines, c.saved); got != c.want {
			t.Errorf("Uncovered(%q, %q) = %q, want %q", c.lines, c.saved, got, c.want)
		}
	}
	if got := all.Problem([]string{"web/**"}, nil); got != "Nothing was saved: "+NoFile("web/**") {
		t.Errorf("Problem = %q", got)
	}
}
