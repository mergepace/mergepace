package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/whoseturn"
)

// A change whose agent gave up (#1809): a person with write access, not
// only an admin, starts one run again; a double press starts one; the same
// press on another kind of stuck item stays the admin's.
func TestStartAgainWriteAccess(t *testing.T) {
	t.Parallel()
	t.Run("write access starts one run", func(t *testing.T) {
		t.Parallel()
		app, _, kicks, press, live := startBuilderSiteLive(t, "write", stuckPRLine(stuck.FailingNotFixed))
		if body := live(); !strings.Contains(body, whoseturn.StartAgainAction) {
			t.Errorf("no %q on the change:\n%s", whoseturn.StartAgainAction, body)
		}
		if body := press(url.Values{"pr": {"42"}}); !strings.Contains(body, startBuilderNote(42)) {
			t.Errorf("the answer doesn't say an agent is starting:\n%s", body)
		}
		if got := asks(app); len(got) != 1 || got[0].PR != 42 || kicks() != 1 {
			t.Errorf("asks %+v, kicks %d, want one of each for #42", got, kicks())
		}
		app.WaitLiveReads()
		seedLive(app, "acme/app", true, time.Now(), liveData{Repo: "acme/app", Stuck: []stuckLine{stuckPRLine(stuck.FailingNotFixed)}}, false)
		if body := press(url.Values{"pr": {"42"}}); !strings.Contains(body, "already started") {
			t.Errorf("a double press doesn't say so:\n%s", body)
		}
		if len(asks(app)) != 1 || kicks() != 1 {
			t.Errorf("a double press started again: %d asks, %d kicks", len(asks(app)), kicks())
		}
	})
	t.Run("write access on another kind is refused", func(t *testing.T) {
		t.Parallel()
		app, _, kicks, press := startBuilderSite(t, "write", stuckPRLine(stuck.ChecksMissing))
		if body := press(url.Values{"pr": {"42"}}); !strings.Contains(body, startBuilderRefused) {
			t.Errorf("not refused:\n%s", body)
		}
		if len(asks(app)) != 0 || kicks() != 0 {
			t.Errorf("refused press started: %d asks, %d kicks", len(asks(app)), kicks())
		}
	})
	t.Run("read access is refused", func(t *testing.T) {
		t.Parallel()
		app, _, kicks, press := startBuilderSite(t, "read", stuckPRLine(stuck.FailingNotFixed))
		body := press(url.Values{"pr": {"42"}})
		if strings.Contains(body, startBuilderNote(42)) || len(asks(app)) != 0 || kicks() != 0 {
			t.Errorf("read access started an agent (%d asks, %d kicks):\n%s", len(asks(app)), kicks(), body)
		}
	})
}
