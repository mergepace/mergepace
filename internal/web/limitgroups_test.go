package web

import (
	"testing"
)

// Every limit is in one of the named groups, not under "Other".
func TestEveryLimitHasAGroup(t *testing.T) {
	t.Parallel()
	v := &limitsView{}
	for _, defs := range [][]limitDef{limitDefs, limitFormDefs} {
		for _, d := range defs {
			v.Rows = append(v.Rows, limitRow{Key: d.Key, Name: d.Name})
		}
	}
	n := 0
	for _, g := range v.Groups() {
		n += len(g.Rows)
		if g.ID == "other" {
			t.Errorf("no group names %v: add them to internal/limitgroups", g.Keys)
		}
	}
	if n != len(limitDefs)+len(limitFormDefs) {
		t.Errorf("%d limits in the groups, want %d", n, len(limitDefs)+len(limitFormDefs))
	}
}
