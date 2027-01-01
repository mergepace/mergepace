package taskhelp

import (
	"errors"
	"net/http"

	"github.com/mergepace/mergepace/internal/integration"
)

// NotFound says whether err is a tool's answer that what was asked for
// isn't there (404). A tool also answers so for what its key may not see:
// whoever reads "deleted" into it checks first that the key still sees the
// project or list the task was in.
func NotFound(err error) bool {
	var e *integration.Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}
