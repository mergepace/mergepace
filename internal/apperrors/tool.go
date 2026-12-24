package apperrors

import (
	"net/http"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// Tool is one error tool a repository connects to: an adapter in the area
// integration.AreaErrorTool. Its connection keeps its secret (SecretKey);
// Hook checks each request with it, then reads it.
type Tool interface {
	integration.Connectable
	// Headers says whether h has the tool's signature headers in the
	// right form, checked before the body is read.
	Headers(h http.Header) bool
	// Signed checks that body was signed with secret, as h says. It
	// returns the request's signature, so the same request is counted
	// once. Every way it fails is one error: the answer says nothing
	// about why, so it can't tell a sender whether an address is
	// connected.
	Signed(secret []byte, h http.Header, body []byte, now time.Time) (sig string, err error)
	// Read reads a signed body: the errors in it, at most MaxPerRequest.
	// What it doesn't keep (Report's fields) is never read.
	Read(body []byte) ([]Report, error)
}

// SecretKey is the name of the signing secret in a tool's connection.
const SecretKey = "secret"

// Tools are the error tools Mergepace knows, by name.
func Tools() *integration.Registry[Tool] {
	var r integration.Registry[Tool]
	r.Register(Webhook{})
	return &r
}
