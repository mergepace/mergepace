package github

import (
	"net/http"
	"net/http/httptest"
)

// inProcess is an http.RoundTripper that answers from a handler in the test's
// own goroutine, with no listener: a test can then run inside a synctest
// bubble (docs/dev/testing-time.md), where a real httptest.Server can't.
type inProcess struct{ h http.Handler }

func (ip inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	in := r
	if in.Body == nil { // a server's request always has a body
		in = r.Clone(r.Context())
		in.Body = http.NoBody
	}
	ip.h.ServeHTTP(w, in)
	if err := r.Context().Err(); err != nil {
		return nil, err // the caller gave up while the handler held the answer
	}
	return w.Result(), nil
}

// inProcessClient is an http.Client whose calls h answers in-process.
func inProcessClient(h http.Handler) *http.Client {
	return &http.Client{Transport: inProcess{h}}
}
