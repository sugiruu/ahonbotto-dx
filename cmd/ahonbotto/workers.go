package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/disgoorg/snowflake/v2"
)

// workers prevents late gateway callbacks from adding work during shutdown.
type workers struct {
	ctx    context.Context
	mu     sync.Mutex
	wg     sync.WaitGroup
	closed bool

	// Both interaction listeners reserve capacity under mu before launch.
	active, busy int
	guilds       map[snowflake.ID]int
}

func (w *workers) launch(task string, fn func(context.Context) error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.ctx.Err() != nil {
		return
	}
	w.launchLocked(task, fn)
}

// launchLocked starts an admitted job while the caller holds mu.
func (w *workers) launchLocked(task string, fn func(context.Context) error) {
	w.wg.Go(func() {
		if err := fn(w.ctx); err != nil && !errors.Is(err, context.Canceled) {
			// Provider URLs and interaction errors can contain secrets.
			slog.Warn("background task failed", "task", task, "kind", fmt.Sprintf("%T", err))
		}
	})
}

// wait stops admission before waiting so late callbacks cannot race shutdown.
func (w *workers) wait() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.wg.Wait()
}
