package access_test

import (
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/access"
)

func TestMayGroup(t *testing.T) {
	t.Parallel()
	down := errors.New("down")
	way := func(yes bool, err error, asked *[]string, name string) access.GroupWay {
		return func() (bool, error) {
			*asked = append(*asked, name)
			return yes, err
		}
	}
	for _, c := range []struct {
		name               string
		fresh              bool
		given, writes      bool
		givenErr, writeErr error
		ok, failed         bool
		first              string
		asked              int
	}{
		{name: "fresh asks the given role first", fresh: true, given: true, writes: true, ok: true, first: "given", asked: 1},
		{name: "a page asks write access first", writes: true, given: true, ok: true, first: "writes", asked: 1},
		{name: "fresh falls back to write access", fresh: true, writes: true, ok: true, first: "given", asked: 2},
		{name: "neither", fresh: true, first: "given", asked: 2},
		{name: "a failed read refuses and says so", fresh: true, givenErr: down, failed: true, first: "given", asked: 2},
		{name: "a yes after a failed read allows", writeErr: down, given: true, ok: true, first: "writes", asked: 2},
	} {
		var asked []string
		ok, failed := access.MayGroup(c.fresh, way(c.given, c.givenErr, &asked, "given"), way(c.writes, c.writeErr, &asked, "writes"))
		if ok != c.ok || failed != c.failed || asked[0] != c.first || len(asked) != c.asked {
			t.Errorf("%s: ok %v failed %v asked %v; want ok %v failed %v, %d asked, %s first", c.name, ok, failed, asked, c.ok, c.failed, c.asked, c.first)
		}
	}
}
