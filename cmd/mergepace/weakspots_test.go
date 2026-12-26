package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/store"
)

// At its defaults a server counts nothing.
func TestPressesFor(t *testing.T) {
	t.Parallel()
	if pressesFor(config.Default(), time.Now) != nil {
		t.Error("a server counts presses without being asked")
	}
	cfg := config.Default()
	cfg.WeakSpots.Own = []string{"acme"}
	if pressesFor(cfg, time.Now) == nil {
		t.Error("a server that counts its own workspace counts no presses")
	}
	savePresses(context.Background(), nil, store.WeakWho{}, nil, time.Now, slog.New(slog.DiscardHandler)) // returns at once
}
