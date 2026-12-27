package web

import (
	"testing"
)

// getPage is the Merging page as it is now.
func getPage(t *testing.T, site string) string {
	t.Helper()
	_, b := get(t, noFollow(), site+"/r/acme/app/merging")
	return b
}
