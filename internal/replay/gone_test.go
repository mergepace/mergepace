package replay

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

// goneHost has lost the files of some changes.
type goneHost struct {
	*codehosttest.Fake
	gone []int
}

func (h goneHost) ChangeFiles(_ context.Context, _ string, number int) (codehost.Files, error) {
	if slices.Contains(h.gone, number) {
		return codehost.Files{}, codehost.ErrNotFound
	}
	return codehost.Files{Paths: []string{"a.go"}}, nil
}

// One old change whose files the host lost doesn't stop the report; a host
// that reads none of them does.
func TestFetchFilesLeavesOutWhatIsGone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		gone []int
		fail bool
		said bool
	}{
		{nil, false, false}, {[]int{2}, false, true}, {[]int{1, 2}, true, false},
	} {
		d := Data{RepoID: "7", FilesPending: true, Pulls: []Pull{{Change: codehost.Change{Number: 1}}, {Change: codehost.Change{Number: 2}}}}
		var said []string
		err := FetchFiles(context.Background(), goneHost{Fake: codehosttest.NewFake(), gone: c.gone}, &d, func(m string) { said = append(said, m) })
		if (err != nil) != c.fail || d.FilesPending != c.fail {
			t.Errorf("gone %v: err %v, still pending %v", c.gone, err, d.FilesPending)
		}
		if got := strings.Contains(strings.Join(said, "\n"), "1 of 2 pull requests"); got != c.said {
			t.Errorf("gone %v: said %q", c.gone, said)
		}
	}
}
