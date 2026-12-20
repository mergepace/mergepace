package main

import (
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// useTokenReport gives app the keeper of the helper's suggestions on the
// database conn holds (docs/design/recovery/README.md, "Other uses of the
// helper"; #159), so every server copy lists the same waiting suggestions
// and a restart never asks the helper twice in a week. The weekly job
// itself is app.KeepTokenReports, started with the other jobs.
func useTokenReport(app *web.Server, conn func() *store.DB) {
	app.HelperUses = helperUses(conn)
}
