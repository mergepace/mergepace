package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// kinds in the server's file (#1232): none by default, both halves of each
// kind read, a list over the limits refused, and lock: takes kinds as
// open or locked, never stricter.
func TestKinds(t *testing.T) {
	t.Parallel()
	if k := Default().Kinds; k != nil {
		t.Fatalf("default kinds %+v", k)
	}
	body := `kinds:
  - name: Database
    files: ["**/migrations/**", "**/*.sql"]
    labels: [db]
    text: Locks on large tables.
    size: strong
    advice: true
    builders:
      on: true
      text: Add first, remove in a later migration.
      size: strong
      connection: browser
  - name: Bug fix
    labels: [bug]
    no_review: true
    builders: {on: true, text: First a test that fails.}
lock:
  kinds: {mode: locked}
`
	c, err := parse(Default(), FileName, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := []reviewkinds.Kind{
		{Name: "Database", Files: []string{"**/migrations/**", "**/*.sql"}, Labels: []string{"db"}, Text: "Locks on large tables.", Size: "strong", Advice: true,
			Builders: &reviewkinds.Builders{On: true, Text: "Add first, remove in a later migration.", Size: "strong", Connection: "browser"}},
		{Name: "Bug fix", Labels: []string{"bug"}, NoReview: true, Builders: &reviewkinds.Builders{On: true, Text: "First a test that fails."}},
	}
	if !reflect.DeepEqual(c.Kinds, want) {
		t.Errorf("kinds %+v", c.Kinds)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("validate: %v", err)
	}
	if m := c.Lock.Mode("kinds"); m != LockLocked {
		t.Errorf("lock %q", m)
	}
	for in, msg := range map[string]string{
		"kinds:\n  - name: Database\n    files: [a]\n    size: strong\n":            "kinds: Database needs a text",
		"kinds:\n  - name: Database\n    files: [a]\n    text: x\n    size: huge\n": "standard or strong",
		"kinds:\n  - name: D\n    text: x\n    size: strong\n    color: red\n":      "color",
	} {
		c, err := parse(Default(), FileName, []byte(in))
		if err == nil {
			err = c.Validate()
		}
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: %v, want %q", in, err, msg)
		}
	}
	if _, err := parse(Default(), FileName, []byte("lock:\n  kinds: {mode: stricter}\n")); err == nil {
		t.Error("lock: kinds stricter was accepted")
	}
}
