package stats

// Empty runs (#22): when starts that did nothing are a large share of a
// week's starts, Needs you says so and names the most common cause.
const (
	// EmptyRunsShare is the share of a week's starts that did nothing
	// above which the item shows: more than 10 in 100.
	EmptyRunsShare = 10
	// EmptyRunsMin is how many empty starts there must be at least, so a
	// quiet week with two starts never makes an item.
	EmptyRunsMin = 10
)

// EmptyRuns is a week's starts and how many of them found no task.
type EmptyRuns struct {
	// Starts are the launcher starts of the week; Empty those of them that
	// asked for new work and found none.
	Starts, Empty int
	// TopWhy is the answer most of them got ("" when none was saved);
	// TopCount how many.
	TopWhy   string
	TopCount int
}

// EmptyRunsOf joins a week's grouped start_empty events (a grouped count
// of one repository's events) with how many starts there were. Finished
// runs that asked for new work once more at the end are one cheap call,
// not a wasted run, so they are not counted.
func EmptyRunsOf(groups []PreventedGroup, starts int) EmptyRuns {
	es := EmptyStartsOf(groups)
	return EmptyRuns{Starts: starts, Empty: es.NewWork + es.Unknown, TopWhy: es.TopWhy, TopCount: es.TopWhyCount}
}

// Over reports whether the item shows: at least EmptyRunsMin empty starts
// and more than EmptyRunsShare in 100 of the starts. With no starts known
// it is false (nothing to compare), and it closes by itself once the
// share is back under the limit.
func (e EmptyRuns) Over() bool {
	return e.Starts > 0 && e.Empty >= EmptyRunsMin && e.Empty*100 > e.Starts*EmptyRunsShare
}
