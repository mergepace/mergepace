package reviewkinds

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReadyMadeHasTheSevenWithinLimits(t *testing.T) {
	t.Parallel()
	want := []string{"Security", "Database", "Design", "Tests", "API compatibility", "Dependencies", "Speed"}
	var got []string
	for _, k := range ReadyMade() {
		got = append(got, k.Name)
		if k.Text == "" || utf8.RuneCountInString(k.Text) > MaxTextLen {
			t.Errorf("%s: text is empty or over %d characters", k.Name, MaxTextLen)
		}
		if k.Size != SizeStandard && k.Size != SizeStrong {
			t.Errorf("%s: bad size %q", k.Name, k.Size)
		}
		if !k.Needed() || len(k.Files) != 0 {
			t.Errorf("%s: ready-made starts needed, with no files until the repository gives them", k.Name)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func offerNamed(os []Offer, name string) (Offer, bool) {
	for _, o := range os {
		if o.Kind.Name == name {
			return o, true
		}
	}
	return Offer{}, false
}

func TestOffersComeFromTheFileList(t *testing.T) {
	t.Parallel()
	tree := []string{
		"go.mod", "main.go", "main_test.go",
		"db/migrations/001.sql", "db/migrations/002.sql", "queries/a.sql",
		"web/templates/page.html", "web/static/app.css",
		"api/openapi.yaml", "README.md",
	}
	offers := Offers(tree)
	for name, n := range map[string]int{"Database": 3, "Design": 2, "Tests": 1, "API compatibility": 1, "Dependencies": 1} {
		o, ok := offerNamed(offers, name)
		if !ok {
			t.Errorf("%s: not offered", name)
			continue
		}
		if o.Count != n {
			t.Errorf("%s: count %d, want %d", name, o.Count, n)
		}
		if err := o.Kind.Validate(); err != nil {
			t.Errorf("%s: an offer must be a kind that can be saved: %v", name, err)
		}
		if !strings.HasSuffix(o.Reason, ".") || strings.Count(o.Reason, ". ") > 0 {
			t.Errorf("%s: reason must be one sentence: %q", name, o.Reason)
		}
	}
	if o, ok := offerNamed(offers, "Security"); !ok || !slices.Contains(o.Kind.Files, "go.mod") {
		t.Errorf("Security should come from the risky files found: %+v", o)
	}
	if _, ok := offerNamed(offers, "Speed"); ok {
		t.Error("Speed's files are an admin's to name; it is never offered")
	}
	// Only patterns that call something are offered.
	d, _ := offerNamed(offers, "Database")
	if slices.Contains(d.Kind.Files, "alembic/**") {
		t.Errorf("a tool the repository doesn't use is not offered: %v", d.Kind.Files)
	}
}

func TestOffersByLanguage(t *testing.T) {
	t.Parallel()
	offers := Offers([]string{"/package.json", "src/app.test.ts", "db/migrate/1_a.rb", "Gemfile"})
	if o, ok := offerNamed(offers, "Tests"); !ok || o.Count != 1 {
		t.Errorf("tests by language: %+v", o)
	}
	if o, ok := offerNamed(offers, "Dependencies"); !ok || o.Count != 2 {
		t.Errorf("dependencies by tool: %+v", o)
	}
	if o, ok := offerNamed(offers, "Database"); !ok || o.Count != 1 {
		t.Errorf("database by tool: %+v", o)
	}
	if o, _ := offerNamed(offers, "Database"); !strings.Contains(o.Reason, "1 migration and SQL file.") {
		t.Errorf("reason: %q", o.Reason)
	}
}

func TestNoFilesNoOffers(t *testing.T) {
	t.Parallel()
	if got := Offers(nil); len(got) != 0 {
		t.Fatalf("an empty list gives no reason: %+v", got)
	}
}
