package knowledge

import (
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
)

// The ready-made sets are offered to someone who may add one, until there is a
// rule, each with one sentence and one press.
func TestReadyMadeFirst(t *testing.T) {
	t.Parallel()
	d := Desk{Base: "/r/acme/app", May: true, Checked: "v1"}
	rows := d.First(nil).Rows
	if len(rows) != len(agentrules.Packs()) {
		t.Fatalf("%d rows", len(rows))
	}
	for _, r := range rows {
		if r.Line == "" || r.Action == nil || r.Action.Label != "Add" || r.Action.Primary || len(r.Details) == 0 {
			t.Errorf("row %+v", r)
		}
	}
	if got := d.First([]Rule{{ID: "r1.1"}}); len(got.Rows) != 0 {
		t.Errorf("offered beside a rule: %+v", got)
	}
	d.May = false
	if got := d.First(nil); len(got.Rows) != 0 {
		t.Errorf("offered to someone who may not add one: %+v", got)
	}
}
