package config

import (
	"os"
	"path/filepath"
	"testing"
)

// loadBody returns a loader that writes body as a settings file in the
// test's own temporary folder and loads it with Load, so each test reads
// a file the way the server does.
func loadBody(t *testing.T) func(body string) (Config, error) {
	t.Helper()
	return func(body string) (Config, error) {
		p := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}
}
