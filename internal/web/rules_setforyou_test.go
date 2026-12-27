package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// No page says "Set for you" about a limit, nor the old names for them.
func TestTemplatesNameNoOldLimitHome(t *testing.T) {
	t.Parallel()

	files, err := filepath.Glob("templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("templates: %v, %d", err, len(files))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"How much can agents use?", "tasks a day", "starts a day are under Set for you", "under Rules › Set for you"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s still says %q", f, bad)
			}
		}
	}
}
