package askwho

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// failing asks and gets err.
type failing struct{ err error }

func (f failing) Ask(context.Context, string, string, string, string) (string, error) {
	return "", f.err
}

func (failing) Name(string) string { return "helper" }

// A helper refused with a 4xx other than 429 is one error, once; a 429, a
// 5xx and a plain failure are not errors, and an answer that works makes
// the next refusal new.
func TestRefusedHelperLogsErrorOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		err    error
		errors int // Error lines over two asks
	}{
		{"400", &integration.Error{Status: 400}, 1},
		{"401", &integration.Error{Status: 401}, 1},
		{"429", &integration.Error{Status: 429, RateLimited: true}, 0},
		{"500", &integration.Error{Status: 500}, 0},
		{"plain", errors.New("no route"), 0},
		{"hidden 401", &hiddenError{msg: "cleaned", cause: &integration.Error{Status: 401}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf strings.Builder
			c := Chooser{Host: &host{}, Now: func() time.Time { return time.Time{} }, Log: slog.New(slog.NewTextHandler(&buf, nil)), Refused: &Refusals{}}
			picks := []Pick{{Helper: "hosted", Asker: failing{tc.err}, CountKey: "k", PerMonth: 5}}
			for range 2 {
				c.Ask(context.Background(), counts{"k": 5}, "acme/app", picks, "", "s", "u")
			}
			if got := strings.Count(buf.String(), "level=ERROR"); got != tc.errors {
				t.Fatalf("%d error lines, want %d:\n%s", got, tc.errors, buf.String())
			}
		})
	}
}

// With nothing remembered, every refusal is logged.
func TestRefusedHelperWithoutMemoryLogsEach(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	c := Chooser{Log: slog.New(slog.NewTextHandler(&buf, nil))}
	for range 2 {
		c.logAskFailed("acme/app", Pick{Helper: "hosted"}, &integration.Error{Status: 400})
	}
	if got := strings.Count(buf.String(), "level=ERROR"); got != 2 {
		t.Fatalf("%d error lines, want 2", got)
	}
}
