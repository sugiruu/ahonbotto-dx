package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ahonbotto-dx/internal/player"
	"ahonbotto-dx/internal/storage"
)

type parallelProvider struct{ upstream }

func (parallelProvider) Stream(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("opus")), nil
}

func quotaTrack(i int) player.Track { return player.Track{ID: fmt.Sprintf("%011d", i)} }

func TestQuotaReservations(t *testing.T) {
	for _, tc := range []struct {
		name  string
		slots int
	}{{"guild", 4}, {"global", 16}} {
		t.Run(tc.name, func(t *testing.T) {
			m := memory{}
			s := New(&parallelProvider{}, m, privateCacheDir(t), 4, 0)
			var wg sync.WaitGroup
			readers := make([]io.ReadCloser, 24)
			for i := range readers {
				wg.Go(func() {
					guild := "one"
					if tc.name == "global" {
						guild = fmt.Sprint(i)
					}
					r, err := s.Open(t.Context(), guild, quotaTrack(i))
					if err != nil {
						t.Error(err)
						return
					}
					readers[i] = r
				})
			}
			wg.Wait()
			files, err := os.ReadDir(s.dir)
			check(t, err)
			if len(files) != tc.slots || len(m) != tc.slots {
				t.Errorf("reserved %d files and %d rows, want %d", len(files), len(m), tc.slots)
			}
			for _, r := range readers {
				if r != nil {
					consume(t, r)
				}
			}
			files, err = os.ReadDir(s.dir)
			check(t, err)
			if len(files) != tc.slots || len(m) != tc.slots {
				t.Errorf("published %d files and %d rows, want %d", len(files), len(m), tc.slots)
			}
		})
	}
}

func TestQuotaChargesActualBytesAndReleases(t *testing.T) {
	m := memory{}
	p := &upstream{}
	s := New(p, m, privateCacheDir(t), 8, 0)
	open := func(i int) io.ReadCloser {
		r, err := s.Open(t.Context(), "one", quotaTrack(i))
		check(t, err)
		return r
	}
	for i := range 7 {
		consume(t, open(i))
	}
	if len(m) != 7 {
		t.Fatal("unused reservation retained", len(m))
	}
	p.stream = strings.NewReader("123456789")
	r := open(7)
	_, err := io.ReadAll(r)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
	check(t, r.Close())
	p.stream = nil
	consume(t, open(7))
	if len(m) != 7 {
		t.Fatal("cached without room for reservation", len(m))
	}
	consume(t, openTrack(t, s, "two"))
	check(t, s.Invalidate(t.Context(), "one", quotaTrack(0)))
	check(t, open(8).Close())
	consume(t, open(9))
	key, err := cacheKey("one", quotaTrack(9))
	check(t, err)
	if !m[key].done || len(m) != 8 {
		t.Fatal("lost quota after abort or invalidation", m)
	}
}

func TestQuotaRestart(t *testing.T) {
	for _, recoverFirst := range []bool{true, false} {
		t.Run(fmt.Sprint(recoverFirst), func(t *testing.T) {
			dir := privateCacheDir(t)
			path := filepath.Join(t.TempDir(), "cache.db")
			db, err := storage.Open(path)
			check(t, err)
			s := New(&upstream{}, db, dir, 32, 0)
			for i := range 6 {
				r, err := s.Open(t.Context(), "one", quotaTrack(i))
				check(t, err)
				consume(t, r)
			}
			check(t, db.Close())
			db, err = storage.Open(path)
			check(t, err)
			defer db.Close()
			s = New(&upstream{}, db, dir, 4, 0)
			if recoverFirst {
				check(t, s.Recover(t.Context()))
			}
			consume(t, openTrack(t, s, "one"))
			files, err := os.ReadDir(dir)
			check(t, err)
			if len(files) != 1 {
				t.Fatalf("restart left %d four-byte entries", len(files))
			}
			keys, err := db.Expired(t.Context(), 1<<62)
			check(t, err)
			if len(keys) != len(files) {
				t.Fatal("stale rows", keys)
			}
		})
	}
}

func TestHashCancellationStopsReading(t *testing.T) {
	f, err := os.CreateTemp(privateCacheDir(t), "data")
	check(t, err)
	defer f.Close()
	const size = 1 << 20
	check(t, f.Truncate(size))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	probe := verificationContext{ctx, func() {
		pos, err := f.Seek(0, io.SeekCurrent)
		check(t, err)
		if pos > 0 {
			cancel()
		}
	}}
	_, err = verifyCacheFile(probe, f, size, [32]byte{})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	pos, err := f.Seek(0, io.SeekCurrent)
	check(t, err)
	if pos <= 0 || pos >= size {
		t.Fatalf("read %d bytes before cancellation", pos)
	}
}

func TestQuotaInvalidatedReaders(t *testing.T) {
	m := memory{}
	s := New(&upstream{}, m, privateCacheDir(t), 4, 0)
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	open := func(i int) io.ReadCloser {
		r, err := s.Open(t.Context(), "one", quotaTrack(i))
		check(t, err)
		return r
	}
	for i := range 4 {
		consume(t, open(i))
	}
	a, b := open(0), open(0)
	check(t, s.Invalidate(t.Context(), "one", quotaTrack(0)))
	consume(t, a)
	consume(t, open(4))
	if len(m) != 3 {
		t.Fatal("released space before last reader closed", m)
	}
	consume(t, b)
	consume(t, open(4))
	if len(m) != 4 {
		t.Fatal("did not reclaim space", m)
	}
	now = now.Add(time.Hour)
	check(t, s.Cleanup(t.Context()))
	consume(t, open(5))
	if len(m) != 1 {
		t.Fatal("expiry did not restore capacity", m)
	}
}

func TestQuotaRejectsExpandedTemp(t *testing.T) {
	m := memory{}
	s := New(&upstream{}, m, privateCacheDir(t), 4, 0)
	r := openTrack(t, s, "one")
	_, err := io.ReadAll(r)
	check(t, err)
	files, err := os.ReadDir(s.dir)
	check(t, err)
	check(t, os.Truncate(filepath.Join(s.dir, files[0].Name()), 100))
	check(t, r.Close())
	files, err = os.ReadDir(s.dir)
	check(t, err)
	if len(files) != 0 || len(m) != 0 {
		t.Fatal("published expanded file", files, m)
	}
}

func TestQuotaLastCloseRejectsSwappedDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	s := New(&upstream{}, memory{}, dir, 4, 0)
	consume(t, openTrack(t, s, "one"))
	r := openTrack(t, s, "one")
	track := player.Track{ID: id}
	key, err := cacheKey("one", track)
	check(t, err)
	check(t, s.Invalidate(t.Context(), "one", track))
	other := privateCacheDir(t)
	victim := filepath.Join(other, key)
	check(t, os.WriteFile(victim, []byte("safe"), 0600))
	check(t, os.Rename(dir, dir+".old"))
	check(t, os.Symlink(other, dir))
	_ = r.Close()
	_, err = os.Stat(victim)
	check(t, err)
}
