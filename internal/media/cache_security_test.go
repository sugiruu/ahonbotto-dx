package media

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"ahonbotto-dx/internal/player"
)

func TestCacheRefetchesUntrustedBytes(t *testing.T) {
	for _, scenario := range []string{"same size edit", "restart", "edited before publish"} {
		t.Run(scenario, func(t *testing.T) {
			p, m, dir := &upstream{}, memory{}, privateCacheDir(t)
			s := New(p, m, dir, 4, time.Hour)
			key, err := cacheKey("1", player.Track{ID: id})
			check(t, err)
			r := openTrack(t, s, "1")
			if scenario == "edited before publish" {
				data := make([]byte, 4)
				_, err := io.ReadFull(r, data)
				check(t, err)
				entries, err := os.ReadDir(dir)
				check(t, err)
				check(t, os.WriteFile(filepath.Join(dir, entries[0].Name()), []byte("evil"), 0600))
				_, err = io.ReadAll(r)
				check(t, err)
				check(t, r.Close())
			} else {
				consume(t, r)
				if scenario == "restart" {
					s = New(p, m, dir, 4, time.Hour)
				} else {
					check(t, os.WriteFile(filepath.Join(dir, key), []byte("evil"), 0600))
				}
			}
			consume(t, openTrack(t, s, "1"))
			consume(t, openTrack(t, s, "1"))
			if p.opens != 2 {
				t.Fatalf("got %d downloads, want one replacement", p.opens)
			}
		})
	}
}

func TestCacheRejectsUnsafeStorage(t *testing.T) {
	for _, scenario := range []string{"shared directory", "hard link", "symlink"} {
		t.Run(scenario, func(t *testing.T) {
			dir := privateCacheDir(t)
			s := New(&upstream{}, memory{}, dir, 4, time.Hour)
			consume(t, openTrack(t, s, "1"))
			key, err := cacheKey("1", player.Track{ID: id})
			check(t, err)
			path := filepath.Join(dir, key)
			other := filepath.Join(dir, "other")
			switch scenario {
			case "shared directory":
				check(t, os.Chmod(dir, 0755))
			case "hard link":
				check(t, os.Link(path, other))
			case "symlink":
				check(t, os.Rename(path, other))
				check(t, os.Symlink(other, path))
			}
			if r, err := s.Open(t.Context(), "1", player.Track{ID: id}); err == nil {
				r.Close()
				t.Fatal("accepted unsafe storage")
			}
		})
	}
}

type failingExpiry struct{ memory }

func (failingExpiry) Expired(context.Context, int64) ([]string, error) {
	return nil, errors.New("private-path-and-token")
}

func TestCleanupRedactsErrors(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	defer slog.SetDefault(old)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := New(nil, failingExpiry{memory{}}, privateCacheDir(t), 4, time.Hour)
		go s.RunCleanup(ctx)
		synctest.Wait()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
	})
	if !strings.Contains(logs.String(), "cleanup") || strings.Contains(logs.String(), "private-path-and-token") {
		t.Fatal(logs.String())
	}
}

// privateCacheDir models the permissions required of an existing cache.
func privateCacheDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	check(t, os.Chmod(dir, 0700))
	return dir
}

// swappingCache replaces the directory between metadata lookup and file open.
type swappingCache struct {
	memory
	dir string
}

func (m swappingCache) Complete(ctx context.Context, key string) (bool, error) {
	hit, err := m.memory.Complete(ctx, key)
	if !hit || err != nil {
		return hit, err
	}
	if err := os.Rename(m.dir, m.dir+".old"); err != nil {
		return false, err
	}
	return true, os.Symlink(m.dir+".old", m.dir)
}

func TestCacheRejectsSwappedDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	s := New(&upstream{}, swappingCache{memory{}, dir}, dir, 4, time.Hour)
	consume(t, openTrack(t, s, "1"))
	if r, err := s.Open(t.Context(), "1", player.Track{ID: id}); err == nil {
		r.Close()
		t.Fatal("followed replacement directory symlink")
	}
}

// verificationContext invalidates the entry at the cancellation check
// between hashing and returning a reader.
type verificationContext struct {
	context.Context
	invalidate func()
}

func (ctx verificationContext) Err() error {
	ctx.invalidate()
	return ctx.Context.Err()
}

func TestCacheInvalidationDuringVerification(t *testing.T) {
	m := memory{}
	s := New(&upstream{}, m, privateCacheDir(t), 4, time.Hour)
	consume(t, openTrack(t, s, "1"))
	track := player.Track{ID: id}
	key, err := cacheKey("1", track)
	check(t, err)
	ctx := verificationContext{t.Context(), func() { check(t, s.Invalidate(t.Context(), "1", track)) }}
	f, _, err := s.acquire(ctx, "1", key, filepath.Join(s.dir, key))
	if f != nil || !errors.Is(err, ErrBusy) || len(m) != 0 || len(s.leases) != 0 {
		t.Fatalf("invalidated acquisition returned %v, %v with metadata %v and leases %v", f, err, m, s.leases)
	}
	consume(t, openTrack(t, s, "1"))
}
