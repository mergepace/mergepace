package main

import (
	"context"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot/presses"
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

// Without the database the counts are dropped, and nothing waits or fails.
func TestSavePressesWithoutDatabase(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithTimeout(context.Background(), 2*presses.Every)
		defer stop()
		savePresses(ctx, presses.New(time.Now), store.WeakWho{Everyone: true}, func() *store.DB { return nil }, time.Now, slog.New(slog.DiscardHandler))
	})
}
