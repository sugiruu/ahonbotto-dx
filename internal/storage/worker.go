package storage

import (
	"context"
	"errors"
	"sync"

	"gorm.io/gorm"
)

// ErrClosed indicates that the store no longer accepts new work.
var ErrClosed = errors.New("storage: store closed")

// A result is completed once, even if the caller stops waiting. Closing done
// publishes both fields to every waiter without blocking the SQLite worker.
type result[T any] struct {
	done  chan struct{}
	value T
	err   error
}

func (r *result[T]) Await() (T, error) {
	<-r.done
	return r.value, r.err
}

type worker struct {
	mu      sync.RWMutex
	jobs    chan func()
	closed  bool
	stopped chan struct{}
}

// start runs one FIFO executor per SQLite connection. The bounded queue
// applies backpressure to producers instead of spawning a goroutine per query.
func (w *worker) start() {
	w.jobs = make(chan func(), 64)
	w.stopped = make(chan struct{})
	go func() {
		defer close(w.stopped)
		for job := range w.jobs {
			job()
		}
	}()
}

func (w *worker) stop() {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.jobs)
	}
	w.mu.Unlock()
	<-w.stopped
}

// submit queues a context-bound operation. Jobs use the supplied GORM session
// directly, since submitting more work from the worker would deadlock it.
func submit[T any](ctx context.Context, s *Store, op func(*gorm.DB) (T, error)) *result[T] {
	r := &result[T]{done: make(chan struct{})}
	w := &s.worker
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		r.err = ErrClosed
		close(r.done)
		return r
	}
	job := func() {
		defer close(r.done)
		if r.err = ctx.Err(); r.err == nil {
			r.value, r.err = op(s.orm.WithContext(ctx))
		}
	}
	select {
	case w.jobs <- job:
	case <-ctx.Done():
		r.err = ctx.Err()
		close(r.done)
	}
	return r
}

// write waits for the actual commit outcome before a caller publishes state.
func write(ctx context.Context, s *Store, op func(*gorm.DB) error) error {
	_, err := submit(ctx, s, func(db *gorm.DB) (struct{}, error) { return struct{}{}, op(db) }).Await()
	return err
}
