package route

import (
	"fmt"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// BenchmarkTaskTiers works out the tier of 60 waiting tasks with the
// default risky-files list, as one read of a repository's tasks does.
func BenchmarkTaskTiers(b *testing.B) {
	var paths [][]string
	for i := range 60 {
		paths = append(paths, []string{fmt.Sprintf("web/part%d/page.go", i), fmt.Sprintf("web/part%d/page_test.go", i), "docs/guide/**", fmt.Sprintf("lib/area%d/**", i%9)})
	}
	b.Run("one by one", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			for _, p := range paths {
				TaskTier(nil, p, mergerule.Sensitive, "", "")
			}
		}
	})
	b.Run("list read once", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			t := newTiers(mergerule.Sensitive, "", "")
			for _, p := range paths {
				t.of(nil, p)
			}
		}
	})
}
