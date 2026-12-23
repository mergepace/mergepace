package main

import "github.com/mergepace/mergepace/internal/web"

// launcherDB saves which instructions each start's run was given, start_info's
// role_text_version with the first kept (store.DB.SaveStartText, #549):
// without it, web's type assertion fails and no version is saved, so no two
// runs' instructions can be compared.
var _ web.StartTextSaver = launcherDB{}
