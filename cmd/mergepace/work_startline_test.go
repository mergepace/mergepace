package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mergepace/mergepace/internal/workerstate"
)

// The command that starts the worker again names its program by its path
// (from the home folder when it is there), so it works without the PATH,
// and the setup only where the computer has more than one (#1798, #1899).
func TestStartCommand(t *testing.T) {
	t.Parallel()
	one := []setupEntry{{name: "acme-app-builder-claude"}}
	two := append(one, setupEntry{name: "acme-shop-builder-codex", sub: "acme-shop-builder-codex"})
	for _, c := range []struct {
		exe, home string
		setups    []setupEntry
		picked    string
		want      string
	}{
		{"/home/ana/.local/bin/mergepace", "/home/ana", one, "", "~/.local/bin/mergepace work"},
		{"/usr/local/bin/mergepace", "/home/ana", one, "", "/usr/local/bin/mergepace work"},
		{"/home/anabel/bin/mergepace", "/home/ana", nil, "", "/home/anabel/bin/mergepace work"},
		{"/home/ana/.local/bin/mergepace", "/home/ana", two, "", "~/.local/bin/mergepace work --setup acme-app-builder-claude"},
		{"/home/ana/.local/bin/mergepace", "/home/ana", two, "acme-shop-builder-codex", "~/.local/bin/mergepace work --setup acme-shop-builder-codex"},
		{"/home/ana/.local/bin/mergepace", "", one, "", "/home/ana/.local/bin/mergepace work"},
	} {
		got := startCommand(c.exe, c.home, c.setups, c.picked)
		if got != c.want {
			t.Errorf("%s, %d setups, picked %q: %q, want %q", c.exe, len(c.setups), c.picked, got, c.want)
		}
		// The server shows it as it is: it is a plain command.
		if workerstate.Start(got) != got {
			t.Errorf("%q isn't shown as it is", got)
		}
	}
}

// Each wait carries the command, so the Agents page can show it.
func TestWaitSendsStartCommand(t *testing.T) {
	t.Parallel()
	var asked *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	w := newTestWorker(&fakeWork{}, srv, "builder", nil)
	w.slots, w.startLine = newSlots(1), "~/.local/bin/mergepace work --setup acme-app-builder-codex"
	if _, err := w.fork().waitOffers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := asked.URL.Query().Get(workerstate.StartParam); got != w.startLine {
		t.Errorf("start %q, want %q", got, w.startLine)
	}
}
