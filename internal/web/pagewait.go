package web

import (
	"time"

	"github.com/mergepace/mergepace/internal/web/pagewait"
)

// The page-wait logic lives in internal/web/pagewait; these are thin
// wrappers so pages here keep calling pageWait.

// patientPageWait is how long a page waits for its reads in tests.
const patientPageWait = pagewait.PatientWait

// pageWait is how long a page waits for a slow read before it answers
// with what it holds: d, or patientPageWait in tests.
func pageWait(d time.Duration) time.Duration { return pagewait.For(d) }

// noWait, set as a page wait in a test (rulesWait, labelsWait, looserWait),
// means the wait is over before it starts: the page answers with what is
// kept at once and the slow read runs on behind it. It stands for a slow
// code host or database without a real timer, so no test waits on the clock.
const noWait time.Duration = -1
