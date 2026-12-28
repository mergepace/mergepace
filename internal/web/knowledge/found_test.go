package knowledge

import (
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost"
)

func TestFoundIn(t *testing.T) {
	t.Parallel()
	tree := codehost.NewTree([]string{"ARCHITECTURE.md", "CONTRIBUTING.md", "docs/security.md", "skills/a/SKILL.md", "skills/b/SKILL.md", "README.md"}, true)
	doc := func(address string) Doc {
		return Doc{Ref: agentrules.Reference{Source: "git", Address: address}}
	}
	for _, x := range []struct {
		name string
		docs []Doc
		want []string // + for a ticked one
	}{
		{"nothing yet", nil, []string{"+ARCHITECTURE.md", "+CONTRIBUTING.md", "+security.md"}},
		{"what is listed is left out", []Doc{doc("Acme/App:architecture.md@main"), doc("acme/app:docs")}, []string{"+CONTRIBUTING.md", "a", "b"}},
		{"another repository's is not this one's", []Doc{doc("acme/api:ARCHITECTURE.md")}, []string{"+ARCHITECTURE.md", "+CONTRIBUTING.md", "+security.md"}},
		{"three are enough", []Doc{doc("x/y:1.md"), doc("x/y:2.md"), doc("x/y:3.md")}, nil},
	} {
		var got []string
		for _, r := range FoundIn("acme/app", tree, x.docs) {
			on := ""
			if r.On {
				on = "+"
			}
			got = append(got, on+r.Title)
		}
		if !slices.Equal(got, x.want) {
			t.Errorf("%s: %q, want %q", x.name, got, x.want)
		}
	}
}
