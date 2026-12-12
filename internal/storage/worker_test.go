package storage

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

// holdWorker leaves subsequent jobs queued without relying on SQLite timing.
func holdWorker(t *testing.T, s *Store) func() {
	t.Helper()
	started, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	submit(t.Context(), s, func(*gorm.DB) (int, error) {
		close(started)
		<-release
		return 1, nil
	})
	<-started
	return resume
}

func TestAsyncReadOrderAndCancellation(t *testing.T) {
	s := openTest(t, ":memory:")
	resume := holdWorker(t, s)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	queued := make(chan func() error, 1)
	go func() {
		lookup := s.SentencesAsync(ctx, 1, 10)
		queued <- func() error { _, err := lookup(); return err }
	}()
	select {
	case await := <-queued:
		cancel()
		resume()
		if err := await(); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("submission waited for SQLite")
	}
	if _, err := s.Sentences(t.Context(), 1, 10); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerDrainAndBackpressure(t *testing.T) {
	s := openTest(t, ":memory:")
	resume := holdWorker(t, s)
	var order []int
	for i := range cap(s.worker.jobs) {
		submit(t.Context(), s, func(*gorm.DB) (int, error) {
			order = append(order, i)
			return i, nil
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Enabled(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	resume()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(order) != cap(s.worker.jobs) {
		t.Fatal("queue not drained", order)
	}
	for i, value := range order {
		if i != value {
			t.Fatal(order)
		}
	}
	if _, err := s.Enabled(t.Context()); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}
