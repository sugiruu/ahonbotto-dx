package main

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
)

func TestExplicitMode(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	t.Chdir(t.TempDir())
	t.Setenv("DISCORD_TOKEN", "")
	for _, args := range [][]string{nil, {"register"}, {"register", "0"}, {"register", "-1"}, {"register", "01"}, {"register", "global", "bad"}, {"check", "run"}, {"unknown"}, {"run", "now"}} {
		if err := execute(t.Context(), args); err == nil || err.Error() != usage {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"register", "global"}, {"register", "123"}, {"run"}} {
		if err := execute(t.Context(), args); err == nil || err.Error() != "DISCORD_TOKEN is required" {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestOffline(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	t.Chdir(t.TempDir())
	t.Setenv("DISCORD_TOKEN", "")
	if err := execute(t.Context(), []string{"check"}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkersShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := workers{ctx: ctx}
	var n atomic.Int32
	done := func(ctx context.Context) error { <-ctx.Done(); n.Add(1); return ctx.Err() }
	w.launch("first", done)
	var callers sync.WaitGroup
	for range 10 {
		callers.Go(func() { w.launch("late", done) })
	}
	cancel()
	w.wait()
	count := n.Load()
	callers.Wait()
	w.launch("after shutdown", done)
	w.wait()
	if count == 0 || n.Load() != count {
		t.Fatal(count, n.Load())
	}
}

func TestManagedConfiguration(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("DISCORD_TOKEN", "other")
	t.Setenv("AHONBOTTO_MANAGED", "1")
	if err := os.WriteFile(".env", []byte("DISCORD_TOKEN=managed"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig()
	if err != nil || cfg.Token != "managed" {
		t.Fatal("unexpected service credential")
	}
}
