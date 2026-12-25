// Package clockcheck keeps server code on the clock it is given. Its test
// fails on a direct time.Now() in non-test code of internal/web,
// internal/store, internal/route, internal/dispatch and cmd/mergepace,
// unless the call is on Allowed: a test's fake clock can't reach a call
// that reads the real one (#5481).
package clockcheck

// Entry allows the time.Now() calls of one function.
type Entry struct {
	File   string // from the repository root, with slashes; may be a path.Match pattern
	Func   string // "Name", or "Type.Name" for a method; "(package level)" outside a function
	Reason string // why the real clock is right here, or the task that moves it
}

// Allowed are the direct time.Now() calls that stay. A call that should use
// the server's clock says which task moves it; that task removes its entry.
var Allowed = []Entry{
	{"cmd/mergepace/cilogin.go", "busyWait", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/main.go", "replayError", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/main.go", "runReplay", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/main.go", "runServe", "to move onto the server's clock (follow-up task, no issue yet)"},
	{"cmd/mergepace/persist_dbs_host.go", "alertMarksDB.BumpAlerts", "to move onto the server's clock (follow-up task, no issue yet)"},
	{"cmd/mergepace/setup.go", "readyThenStart", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/setup.go", "runSetup", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/setup.go", "setupWithCode", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/sim.go", "simMain", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/stats.go", "statsUsageDB.UsageInputs", "to move onto the server's clock (follow-up task, no issue yet)"},
	{"cmd/mergepace/usage.go", "runUsageCmd", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/work.go", "runWork", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/work.go", "workCmd.pass", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/work_start.go", "workCmd.runStartWhy", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/work_start.go", "workCmd.runRole", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/work_wait.go", "workCmd.sendUsage", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/work_wait.go", "workCmd.takeOffer", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/work_agent.go", "printWorkJSON", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"cmd/mergepace/work_agentuser.go", "agentRunDir", "CLI command running in its own process: it reads the real clock, and nothing injects one"},
	{"internal/dispatch/run_pace.go", "Runner.Loop", "the loop is paced by a real ticker (time.NewTicker), so its minute starts on the same wall clock"},
	{"internal/dispatch/run.go", "Runner.now", "the default clock: the field a test sets to a fake one decides what it returns"},
	{"internal/route/builtin.go", "Builtin.now", "the default clock: the field a test sets to a fake one decides what it returns"},
	{"internal/route/*_issues.go", "WriterCache.now", "the default clock: the field a test sets to a fake one decides what it returns"},
	{"internal/route/route.go", "Router.now", "the default clock: the field a test sets to a fake one decides what it returns"},
	{"internal/route/savedsnapshot.go", "Router.FlushSaved", "real timer (time.AfterFunc) and when it fires: they run on the wall clock"},
	{"internal/route/savedsnapshot.go", "Router.queueSavedLocked", "real timer (time.AfterFunc) and when it fires: they run on the wall clock"},
	{"internal/store/approvalcarry.go", "ApprovalRows.NewestApproved", "needs a clock on store.DB (a field in store.go, held by #5442): moves with the store.go task"},
	{"internal/store/levels.go", "DB.MakeProjectWith", "needs a clock on store.DB (a field in store.go, held by #5442): moves with the store.go task"},
	{"internal/store/workspaces.go", "makeWorkspaceTx", "needs a clock on store.DB (a field in store.go, held by #5442): moves with the store.go task"},
	{"internal/store/settingsrows.go", "DB.PatchSettingsSafety", "needs a clock on store.DB (a field in store.go, held by #5442): moves with the store.go task"},
	{"internal/store/claims.go", "claims.open", "how long this copy may count its locks as held, against the time its last renewal was sent: a real wait, tested in synctest"},
	{"internal/store/claims.go", "claims.dropLostLocked", "how long this copy may count its locks as held, against the time its last renewal was sent: a real wait, tested in synctest"},
	{"internal/store/claims.go", "claims.touch", "how long this copy may count its locks as held, against the time its last renewal was sent: a real wait, tested in synctest"},
	{"internal/store/claims.go", "RepoLock.Held", "how long this copy may count its locks as held, against the time its last renewal was sent: a real wait, tested in synctest"},
	{"internal/store/lockconn.go", "repoLocks.open", "how long to wait before a refused database connection is tried again: a real wait, tested in synctest"},
	{"internal/store/store.go", "ApprovalRows.Add", "to move onto the server's clock (follow-up task, no issue yet)"},
	{"internal/store/store.go", "ApprovalRows.For", "to move onto the server's clock (follow-up task, no issue yet)"},
	{"internal/store/store.go", "DB.migrateFrom", "how long the wait for the migration lock took, for the log"},
	{"internal/store/store_orgdelete.go", "orgDeleteStage.countWithin", "deadline for a database call"},
	{"internal/web/api.go", "writeLimit", "Retry-After and rate-limit text: counts down to the git host's reset time on the real clock"},
	{"internal/web/export.go", "exportWriter.page", "write deadline on a connection"},
	{"internal/web/mcp_status.go", "Server.emptyStartsHeld", "to move onto the server's clock (follow-up task, no issue yet)"},
	{"internal/web/mcp.go", "routeFail", "to move onto the server's clock (follow-up task, no issue yet)"},
	{"internal/web/merge_agentchecks.go", "Server.reportChecks", "Retry-After and rate-limit text: counts down to the git host's reset time on the real clock"},
	{"internal/web/merge_stops.go", "mergeFail", "Retry-After and rate-limit text: counts down to the git host's reset time on the real clock"},
	{"internal/web/setup.go", "SetupSettings.now", "the default clock: the field a test sets to a fake one decides what it returns"},
	{"internal/web/taskhook.go", "Server.taskHook", "read deadline on a connection"},
	{"internal/web/webhook_main.go", "Server.now", "the default clock: the field a test sets to a fake one decides what it returns"},
	{"internal/web/webhook_rename.go", "Server.renameContext", "deadline for a call that outlives the request"},
	{"internal/web/webhook.go", "Server.webhook", "read deadline on a connection"},
	{"internal/web/workhub.go", "retrySoon", "Retry-After jitter, not a time that is saved or compared"},
}
