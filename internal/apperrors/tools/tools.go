// Package tools lists every error tool Mergepace knows: the signed webhook
// of package apperrors and the adapters in the folders below. It is where a
// new tool is added (one import and one line), so package apperrors, which
// the adapters import, never imports them.
package tools

import (
	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/apperrors/tools/sentry"
	"github.com/mergepace/mergepace/internal/integration"
)

// Tools are the error tools, by name.
func Tools() *integration.Registry[apperrors.Tool] {
	var r integration.Registry[apperrors.Tool]
	r.Register(apperrors.Webhook{})
	r.Register(sentry.Sentry{})
	return &r
}
