package route

import "github.com/mergepace/mergepace/internal/codehost"

// ended is r once it ended as word says (a saved run's conclusion).
func ended(r codehost.Run, word string) codehost.Run {
	as := savedRuns([]savedRun{{Conclusion: word}})[0]
	r.Result, r.Failure = as.Result, as.Failure
	return r
}
