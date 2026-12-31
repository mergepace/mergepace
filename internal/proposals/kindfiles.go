package proposals

import (
	"errors"
	"fmt"

	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// checkFiles says what is wrong with kind_files change c, or nil: a kind's
// name, one to reviewkinds.MaxProposed patterns kept, each with at least one
// file, and no more dropped ones than could be sent. The patterns themselves
// are outside text, checked only as reviewkinds.CheckProposed does.
func checkFiles(c Change) error {
	if c.Setting != "" || c.Value != nil || c.Role != "" || c.Text != "" || c.IssueTitle != "" || c.IssueBody != "" || c.hasSplit() {
		return errors.New("A kind_files proposal holds only the kind's name and its file patterns. Send the other changes as their own proposals.")
	}
	if err := text("kind's name", c.KindName, reviewkinds.MaxNameLen, true); err != nil {
		return err
	}
	if len(c.Files) == 0 {
		return errors.New("None of the file patterns matches a file on the default branch, so there is nothing to propose. Send patterns that match its files.")
	}
	if len(c.Dropped) > reviewkinds.MaxProposed {
		return fmt.Errorf("Send at most %d file patterns.", reviewkinds.MaxProposed)
	}
	if err := reviewkinds.CheckProposed(reviewkinds.FoundPatterns(c.Files)); err != nil {
		return err
	}
	for _, f := range c.Files {
		if f.Files < 1 {
			return fmt.Errorf("The pattern %q matches no file on the default branch. Leave it out.", f.Pattern)
		}
	}
	return nil
}

// FilesLooser are the "Looser:" lines of applying kind_files change c over
// current, the kinds of work in force ([]reviewkinds.Kind): none when the
// kind isn't on (applying then turns nothing on), else what its reviewer
// would no longer read. A current that isn't a list of kinds counts as not
// known: then the change is looser unless it only adds (fail closed).
func FilesLooser(current any, c Change) []string {
	if c.Kind != KindFiles {
		return nil
	}
	ks, ok := current.([]reviewkinds.Kind)
	if !ok && current != nil {
		return []string{fmt.Sprintf("Looser: Mergepace can't read the kinds of work in force, so the %s reviewer may no longer read some of its files.", c.KindName)}
	}
	now, on := reviewkinds.WithFiles(ks, c.KindName, reviewkinds.FoundPatterns(c.Files))
	if !on {
		return nil
	}
	return reviewkinds.Looser(ks, now)
}
