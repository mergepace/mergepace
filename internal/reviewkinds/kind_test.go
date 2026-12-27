package reviewkinds

import (
	"strings"
	"testing"
)

func db() Kind {
	return Kind{Name: "Database", Files: []string{"**/migrations/**", "**/*.sql"}, Labels: []string{"schema"}, Text: "locks", Size: SizeStrong}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	if err := db().Validate(); err != nil {
		t.Fatal(err)
	}
	if !db().Needed() {
		t.Fatal("a kind is needed by default")
	}
	long := db()
	long.Text = strings.Repeat("é", MaxTextLen)
	if err := long.Validate(); err != nil {
		t.Fatalf("1,500 characters fit, counted as characters: %v", err)
	}
	long.Text += "x"
	for name, k := range map[string]Kind{
		"no name":   {Files: []string{"a"}, Text: "t", Size: SizeStrong},
		"no text":   {Name: "A", Files: []string{"a"}, Size: SizeStrong},
		"too long":  long,
		"no size":   {Name: "A", Files: []string{"a"}, Text: "t"},
		"bad size":  {Name: "A", Files: []string{"a"}, Text: "t", Size: "huge"},
		"no files":  {Name: "A", Text: "t", Size: SizeStrong},
		"blank pat": {Name: "A", Files: []string{" "}, Text: "t", Size: SizeStrong},
		"blank lab": {Name: "A", Labels: []string{""}, Text: "t", Size: SizeStrong},
	} {
		if k.Validate() == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestValidateList(t *testing.T) {
	t.Parallel()
	var ks []Kind
	for i := 0; i < MaxKinds; i++ {
		k := db()
		k.Name = string(rune('A' + i))
		ks = append(ks, k)
	}
	if err := ValidateList(ks); err != nil {
		t.Fatal(err)
	}
	if ValidateList(append(ks, db())) == nil {
		t.Fatal("9 kinds must be refused")
	}
	dup := []Kind{db(), db()}
	dup[1].Name = " database "
	if ValidateList(dup) == nil {
		t.Fatal("the same name twice must be refused")
	}
}

func TestCalled(t *testing.T) {
	t.Parallel()
	advice := Kind{Name: "Speed", Files: []string{"hot/**"}, Text: "t", Size: SizeStandard, Advice: true}
	ks := []Kind{db(), advice}
	names := func(c Changes) string {
		var n []string
		for _, k := range Called(ks, c) {
			n = append(n, k.Name)
		}
		return strings.Join(n, ",")
	}
	for _, tc := range []struct {
		name string
		c    Changes
		want string
	}{
		{"nothing matches", Changes{Files: []string{"main.go"}, Whole: true}, ""},
		{"file", Changes{Files: []string{"db/migrations/001.sql"}, Whole: true}, "Database"},
		{"root sql", Changes{Files: []string{"schema.sql"}, Whole: true}, "Database"},
		{"label, any case", Changes{Labels: []string{"Schema"}, Whole: true}, "Database"},
		{"both", Changes{Files: []string{"x.sql", "hot/a.go"}, Whole: true}, "Database,Speed"},
		{"list not whole calls needed only", Changes{Files: []string{"main.go"}}, "Database"},
		{"list not whole, advice kind matched", Changes{Files: []string{"hot/a.go"}}, "Database,Speed"},
		{"no list at all", Changes{}, "Database"},
	} {
		if got := names(tc.c); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCovers(t *testing.T) {
	t.Parallel()
	k := db()
	for _, tc := range []struct {
		name    string
		changed []string
		known   bool
		want    bool
	}{
		{"can't tell", nil, false, false},
		{"can't tell, files listed", []string{"a.go"}, false, false},
		{"nothing changed", nil, true, true},
		{"other files", []string{"a.go", "b/c.go"}, true, true},
		{"its file", []string{"a.go", "db/migrations/2.sql"}, true, false},
	} {
		if got := Covers(k, tc.changed, tc.known); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	labelOnly := Kind{Name: "L", Labels: []string{"x"}, Text: "t", Size: SizeStandard}
	if Covers(labelOnly, []string{"a.go"}, true) {
		t.Error("a kind called by labels alone can't be shown unchanged by files")
	}
}

// Version changes with what the kind asks of its reviewer (its text, files,
// labels and size), and with nothing else (#1235).
func TestVersion(t *testing.T) {
	t.Parallel()
	base := func() Kind {
		return Kind{Name: "Database", Files: []string{"a/**", "b/**"}, Labels: []string{"db"}, Text: "Locks.", Size: SizeStandard}
	}
	v := base().Version()
	for _, tc := range []struct {
		name string
		edit func(*Kind)
		same bool
	}{
		{"files in another order, one twice", func(k *Kind) { k.Files = []string{"b/**", "a/**", "b/**"} }, true},
		{"what it tells builders", func(k *Kind) { k.Builders = &Builders{On: true} }, true},
		{"spaces around its text", func(k *Kind) { k.Text = " Locks.\n" }, true},
		{"its text", func(k *Kind) { k.Text = "Locks and indexes." }, false},
		{"a file more", func(k *Kind) { k.Files = append(k.Files, "c/**") }, false},
		{"a label more", func(k *Kind) { k.Labels = append(k.Labels, "sql") }, false},
		{"a file as a label", func(k *Kind) { k.Files, k.Labels = k.Labels, k.Files }, false},
		{"its size", func(k *Kind) { k.Size = SizeStrong }, false},
	} {
		k := base()
		tc.edit(&k)
		if got := k.Version() == v; got != tc.same {
			t.Errorf("%s: same version %v, want %v", tc.name, got, tc.same)
		}
	}
}
