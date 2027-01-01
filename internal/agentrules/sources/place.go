package sources

import (
	"context"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
)

// Picking what a connection may read: a person who connects a source gives
// its key first, and picks from what that key can see, so nobody types a
// space's or a project's short name. The names are shown to that person
// only, never saved or logged.

// MaxPlaces is the most places one key is asked for.
const MaxPlaces = 100

// PlaceSeen is an entry of a connection's scope that its key can see.
type PlaceSeen struct {
	// Entry is what the scope lists, Title its name.
	Entry string `json:"entry"`
	Title string `json:"title"`
}

// Placer is a source whose key can say which entries of its scope it can
// see. All its Scope's entries are of its first option.
type Placer interface {
	DocSource
	// Places lists at most MaxPlaces of them, with conn's options and
	// secrets; conn's scope plays no part.
	Places(ctx context.Context, conn integration.Connection) ([]PlaceSeen, error)
	// Listing is whether r is a call Places makes. Spec's Reaches refuses
	// those: no saved connection may make them for a repository.
	Listing(r integration.Request) bool
}

// PlacesOf are the places p's key can see, each once, with a title on one
// line, and only those its scope would take.
func PlacesOf(ctx context.Context, p Placer, conn integration.Connection) ([]PlaceSeen, error) {
	got, err := p.Places(ctx, conn)
	if err != nil {
		return nil, err
	}
	scope := p.Spec().Scope
	seen := map[string]bool{}
	var out []PlaceSeen
	for _, x := range got {
		k := strings.ToLower(x.Entry)
		if k == "" || seen[k] || len(out) == MaxPlaces || len(scope) > 0 && scope[0].Validate != nil && scope[0].Validate(x.Entry) != nil {
			continue
		}
		seen[k] = true
		x.Title = listTitle(x.Title)
		out = append(out, x)
	}
	return out, nil
}

// readWords is what a test says it read: "Read 1 page: Handbook.", or the
// first names and how many more. one and many are the word for one and for
// several; left is how many weren't tried.
func readWords(one, many string, names []string, left int) string {
	count := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.Itoa(n) + " " + many
	}
	shown := names[:min(len(names), 3)]
	out := "Read " + count(len(names), one, many) + ": " + strings.Join(shown, ", ")
	if more := len(names) - len(shown); more > 0 {
		out += " and " + count(more, "other", "others")
	}
	if left > 0 {
		return out + ". " + count(left, "other wasn't", "others weren't") + " tried."
	}
	return out + "."
}
