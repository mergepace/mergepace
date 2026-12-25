package operator

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// daySources are the lanes of the last-24-hours picture, in the order the
// design draws them.
var daySources = []operator.Source{operator.Report, operator.Stuck, operator.Error, operator.Plan}

// dayLanes draws the cases opened in the last 24 hours, one lane per
// source: open ones need a person (a square), closed ones are closed (a
// circle). open is the open cases already read; the closed ones are read
// here. When they can't be read the picture is left out: the list still
// shows (the picture is never the page's only answer).
func (h *handler) dayLanes(ctx context.Context, db Store, open []store.OperatorCase, own map[string]bool) *ui.DayLanes {
	closed, err := db.OperatorCases(ctx, false, 0, 100)
	if err != nil {
		h.Log.Warn("operator page: couldn't read the closed cases", "err", err)
		return nil
	}
	to := h.Now()
	from := to.Add(-24 * time.Hour)
	lanes := make([]ui.DayLane, len(daySources))
	index := map[operator.Source]int{}
	for i, s := range daySources {
		lanes[i].Name = sourceName(s)
		index[s] = i
	}
	add := func(cs []store.OperatorCase, state string) {
		for _, c := range cs {
			if i, ok := index[c.Source]; ok {
				lanes[i].Marks = append(lanes[i].Marks, ui.DayMark{At: c.Opened, State: state})
			}
		}
	}
	add(open, ui.StateStop)
	add(leaveOut(closed, own), ui.StateDone)
	d := ui.NewDayLanes(from, to, lanes)
	return &d
}
