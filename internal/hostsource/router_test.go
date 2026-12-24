package hostsource_test

import (
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/route"
)

// The router and the settings read through these; it finds the optional ones
// by their type, so one that no longer fits would turn off with no error.
var (
	_ route.Source        = (*hostsource.Repo)(nil)
	_ route.FileLister    = (*hostsource.Repo)(nil)
	_ route.CommitPulls   = (*hostsource.Repo)(nil)
	_ codehost.FileReader = (*hostsource.Repo)(nil)
	_ route.RepoFiles     = hostsource.Files{}
)
