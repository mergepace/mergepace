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
