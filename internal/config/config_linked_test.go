package config

import (
	"reflect"
	"strings"
	"testing"
)

// merging.linked_folders (#920): none by default; a list that can't be used
// is refused when the file is read; the server's lock on the merge rules
// keeps a repository to the server's list, as for standalone_folders.
func TestLinkedFolders(t *testing.T) {
	t.Parallel()
	if got := Default().Merging.LinkedFolders; len(got) != 0 {
		t.Fatalf("default %q, want none", got)
	}
	c, err := parse(Default(), "x.yml", []byte("merging:\n  linked_folders: ['backend/migrations + backend/db']\n"))
	if err != nil || !reflect.DeepEqual(c.Merging.LinkedFolders, []string{"backend/migrations + backend/db"}) || !c.Merging.Enabled {
		t.Fatalf("set: %+v %v", c.Merging, err)
	}
	for _, bad := range []string{"merging: {linked_folders: [backend/db]}", "merging: {linked_folders: ['. + a']}"} {
		if _, err := parse(Default(), "x.yml", []byte(bad+"\n")); err == nil || !strings.Contains(err.Error(), "linked_folders") {
			t.Errorf("%s: %v, want a refusal naming it", bad, err)
		}
	}
	own := []string{"api + gen"}
	if got := c.LockedLinkedFolders(own); !reflect.DeepEqual(got, own) {
		t.Errorf("not locked: %q, want the repository's own", got)
	}
	if got := c.LockedLinkedFolders([]string{"backend/db"}); !reflect.DeepEqual(got, []string{"backend/db"}) {
		t.Errorf("own can't be read: %q, want it kept (it links every folder), never dropped", got)
	}
	c.Lock.Merge.Mode = LockLocked
	if got := c.LockedLinkedFolders(own); !reflect.DeepEqual(got, []string{"backend/migrations + backend/db"}) {
		t.Errorf("locked: %q, want the server's", got)
	}
}
