// Package runner starts, watches and ends trials of "Mergepace tries
// changes and keeps what helps" (docs/design/learning/README.md, "The
// loop", "Numbers", "When a change is kept"; #553, #556). It is one job on
// the due-work scheduler (internal/duework) that reads saved facts only,
// never the code host. It tries the three numbers (reviewers at once, the
// most agents at once, the most open pull requests per folder) and
// measures the two changes Mergepace already makes that can be switched by
// day (folders with nothing open first, and "One pull request at a time"
// for a file), one trial at a time per repository, the problem the Report
// names with the most waiting first. A kept number is looked at again 30
// days after it was kept, and put back when it no longer passes.
//
// A trial's value is laid over the saved setting by Value and On, where
// the router and the dispatcher read the settings in force, and never
// written into it: an ended or unreadable trial gives the saved value. A
// kept value is saved through Source.SaveKept, as an ordinary change with
// its history and Undo.
//
// The package knows no server, page or vendor: what it reads and saves is
// the Source and the learn.Store it is given.
package runner
