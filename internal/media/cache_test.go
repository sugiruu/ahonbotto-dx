package media

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"ahonbotto-dx/internal/player"
	"ahonbotto-dx/internal/storage"
)

type record struct {
	done   bool
	expiry int64
}
type memory map[string]record

func (m memory) Complete(_ context.Context, k string) (bool, error) {
	if !m[k].done {
		return false, nil
	}
	m[k] = record{done: true}
	return true, nil
}
func (m memory) Begin(_ context.Context, k string) error  { m[k] = record{}; return nil }
func (m memory) Finish(_ context.Context, k string) error { m[k] = record{done: true}; return nil }
func (m memory) Release(_ context.Context, k string, at int64) error {
	m[k] = record{m[k].done, at}
	return nil
}
func (m memory) Forget(_ context.Context, k string) error { delete(m, k); return nil }
func (m memory) Expired(_ context.Context, now int64) ([]string, error) {
	var keys []string
	for k, v := range m {
		if v.expiry != 0 && v.expiry <= now {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func openTrack(t *testing.T, s *Service, guild string) io.ReadCloser {
	t.Helper()
	r, err := s.Open(t.Context(), guild, player.Track{ID: id})
	check(t, err)
	return r
}
func consume(t *testing.T, r io.ReadCloser) {
	t.Helper()
	b, err := io.ReadAll(r)
	check(t, err)
	check(t, r.Close())
	if string(b) != "opus" {
		t.Fatalf("got %q", b)
	}
}

func TestCacheLeaseAndCleanup(t *testing.T) {
	ctx := t.Context()
	p := &upstream{}
	m := memory{}
	s := New(p, m, privateCacheDir(t), 4, time.Minute)
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	r := openTrack(t, s, "1")
	if _, err := s.Open(ctx, "1", player.Track{ID: id}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	consume(t, r)
	var key string
	for k := range m {
		key = k
	}
	if !owned.MatchString(key) || m[key] != (record{true, 1060}) {
		t.Fatal(m)
	}
	path := filepath.Join(s.dir, key)
	a, b := openTrack(t, s, "1"), openTrack(t, s, "1")
	consume(t, a)
	check(t, a.Close())
	if m[key].expiry != 0 {
		t.Fatal("released with active reader")
	}
	consume(t, openTrack(t, s, "2"))
	if p.opens != 2 || len(m) != 2 {
		t.Fatalf("streams %d cache %v", p.opens, m)
	}
	now = now.Add(time.Minute)
	check(t, s.Cleanup(ctx))
	if len(m) != 1 {
		t.Fatal(m)
	}
	consume(t, b)
	if m[key].expiry != 1120 {
		t.Fatal(m)
	}
	now = now.Add(time.Minute)
	check(t, s.Cleanup(ctx))
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || len(m) != 0 {
		t.Fatalf("expired %v %v", err, m)
	}
}

func TestCleanupRejectsLegacyPaths(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "cache")
	check(t, os.Mkdir(dir, 0700))
	victim := filepath.Join(root, "victim")
	check(t, os.WriteFile(victim, []byte("safe"), 0600))
	link := "dx-" + strings.Repeat("a", 64)
	check(t, os.Symlink(victim, filepath.Join(dir, link)))
	m := memory{victim: {true, 1}, "../victim": {true, 1}, link: {true, 1}}
	s := New(nil, m, dir, 0, 0)
	check(t, s.Cleanup(t.Context()))
	if len(m) != 3 {
		t.Fatal(m)
	}
	_, err := os.Lstat(filepath.Join(dir, link))
	check(t, err)
	_, err = os.Stat(victim)
	check(t, err)
}

type failOnceProvider struct {
	upstream
	fail func() error
}

// Stream fails on the first call and serves the usual test audio on retry.
func (p *failOnceProvider) Stream(ctx context.Context, id string) (io.ReadCloser, error) {
	if fail := p.fail; fail != nil {
		p.fail = nil
		return nil, fail()
	}
	return p.upstream.Stream(ctx, id)
}

func TestOpenCleansUpAfterProviderStreamFailure(t *testing.T) {
	track := player.Track{ID: id}
	key, err := cacheKey("1", track)
	check(t, err)
	m := memory{}
	p := &failOnceProvider{}
	s := New(p, m, privateCacheDir(t), 4, time.Minute)
	want := errors.New("provider stream failed")
	p.fail = func() error {
		if entry, ok := m[key]; !ok || entry.done || s.leases[key] >= 0 {
			t.Fatalf("expected pending download, got leases %v metadata %v", s.leases, m)
		}
		files, err := os.ReadDir(s.dir)
		check(t, err)
		if len(files) != 1 || !strings.HasPrefix(files[0].Name(), key+".") {
			t.Fatalf("expected temporary file for %s, got %v", key, files)
		}
		return want
	}

	r, err := s.Open(t.Context(), "1", track)
	if r != nil || !errors.Is(err, want) {
		t.Fatalf("Open returned (%v, %v), want (nil, %v)", r, err, want)
	}
	files, err := os.ReadDir(s.dir)
	check(t, err)
	if len(s.leases) != 0 || len(m) != 0 || len(files) != 0 {
		t.Fatalf("failed open left leases %v metadata %v files %v", s.leases, m, files)
	}

	consume(t, openTrack(t, s, "1"))
	if !m[key].done || p.opens != 1 {
		t.Fatalf("retry got metadata %v and %d successful provider opens", m, p.opens)
	}
}

func TestIncompleteStreams(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  io.Reader
		want error
	}{
		{"early close", strings.NewReader("opus"), nil},
		{"empty", strings.NewReader(""), io.ErrUnexpectedEOF},
		{"too big", strings.NewReader("opus!"), ErrTooLarge},
		{"broken", io.MultiReader(strings.NewReader("op"), iotest.ErrReader(io.ErrUnexpectedEOF)), io.ErrUnexpectedEOF},
		{"canceled", strings.NewReader("op"), context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := memory{}
			p := &upstream{stream: tc.src}
			s := New(p, m, privateCacheDir(t), 4, time.Minute)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, err := s.Open(ctx, "1", player.Track{ID: id})
			check(t, err)
			if tc.name == "canceled" {
				cancel()
			}
			if tc.want == nil {
				_, err = r.Read(make([]byte, 1))
				check(t, err)
			} else {
				_, err = io.ReadAll(r)
				if !errors.Is(err, tc.want) {
					t.Fatalf("read %v", err)
				}
			}
			check(t, r.Close())
			entries, err := os.ReadDir(s.dir)
			check(t, err)
			if len(entries) != 0 || len(m) != 0 {
				t.Fatalf("leftovers %v %v", entries, m)
			}
			p.stream = nil
			consume(t, openTrack(t, s, "1"))
		})
	}
}

func TestPeriodicCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		m := memory{}
		s := New(&upstream{}, m, privateCacheDir(t), 4, time.Minute)
		consume(t, openTrack(t, s, "1"))
		done := make(chan error, 1)
		go func() { done <- s.RunCleanup(ctx) }()
		synctest.Wait()
		time.Sleep(9 * time.Minute)
		s.cacheMu.Lock()
		count := len(m)
		s.cacheMu.Unlock()
		if count != 1 {
			t.Fatal("premature cleanup")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(m) != 0 {
			t.Fatal("missed cleanup")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func (m memory) Unreleased(context.Context) ([]string, error) {
	var keys []string
	for k, v := range m {
		if v.expiry == 0 {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

func TestRecoverAbandoned(t *testing.T) {
	ctx := t.Context()
	m := memory{}
	s := New(&upstream{}, m, privateCacheDir(t), 4, time.Minute)
	reader := openTrack(t, s, "1")
	consume(t, reader)
	reader = openTrack(t, s, "1")
	writer := openTrack(t, s, "2")
	a, b, c := "dx-"+strings.Repeat("a", 64), "dx-"+strings.Repeat("b", 64), "dx-"+strings.Repeat("c", 64)
	m[a] = record{done: true}
	m[b] = record{}
	m[c] = record{true, time.Now().Add(time.Hour).Unix()}
	m["../legacy"] = record{}
	path := func(k string) string { return filepath.Join(s.dir, k) }
	for _, k := range []string{a, b, b + ".12345", c, c + ".notes", "other.123"} {
		check(t, os.WriteFile(path(k), []byte("test"), 0600))
	}
	check(t, os.Symlink(path(c), path(b+".123")))
	for range 2 {
		check(t, s.Recover(ctx))
	}
	for _, k := range []string{a, b, b + ".12345"} {
		if _, err := os.Lstat(path(k)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(k, err)
		}
		if _, ok := m[k]; ok {
			t.Fatal(k, m)
		}
	}
	for _, k := range []string{c, c + ".notes", "other.123", b + ".123"} {
		_, err := os.Lstat(path(k))
		check(t, err)
	}
	if len(m) != 4 {
		t.Fatal(m)
	}
	consume(t, reader)
	consume(t, writer)
}

func TestInvalidate(t *testing.T) {
	for _, stage := range []string{"writing", "reading", "closed"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			p := &upstream{}
			m := memory{}
			s := New(p, m, privateCacheDir(t), 4, time.Hour)
			track := player.Track{ID: id}
			consume(t, openTrack(t, s, "2"))
			r := openTrack(t, s, "1")
			if stage != "writing" {
				consume(t, r)
				r = openTrack(t, s, "1")
			}
			if stage == "closed" {
				consume(t, r)
			}
			check(t, s.Invalidate(ctx, "1", track))
			if stage != "closed" {
				if _, err := s.Open(ctx, "1", track); !errors.Is(err, ErrBusy) {
					t.Fatal(err)
				}
				consume(t, r)
			}
			if len(m) != 1 {
				t.Fatal(m)
			}
			consume(t, openTrack(t, s, "1"))
			consume(t, openTrack(t, s, "2"))
			if p.opens != 3 {
				t.Fatal(p.opens)
			}
		})
	}
}

func TestRecoverRejectsSymlinkRoot(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "cache")
	check(t, os.Symlink(dir, link))
	path := filepath.Join(dir, "dx-"+strings.Repeat("f", 64)+".123")
	check(t, os.WriteFile(path, []byte("safe"), 0600))
	s := New(nil, memory{}, link, 0, 0)
	if err := s.Recover(t.Context()); err == nil {
		t.Error("accepted symlink root")
	}
	_, err := os.Stat(path)
	check(t, err)
}

func TestBadHitAndFailedReplacement(t *testing.T) {
	m := memory{}
	s := New(&upstream{}, m, privateCacheDir(t), 4, time.Hour)
	consume(t, openTrack(t, s, "1"))
	for key := range m {
		check(t, os.Truncate(filepath.Join(s.dir, key), 0))
	}
	r := openTrack(t, s, "1")
	check(t, r.Close())
	files, err := os.ReadDir(s.dir)
	check(t, err)
	if len(files) != 0 || len(m) != 0 {
		t.Fatal(files, m)
	}
}

func TestRecoverSQLiteRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "cache.db")
	dir := privateCacheDir(t)
	db, err := storage.Open(path)
	check(t, err)
	key := "dx-" + strings.Repeat("7", 64)
	check(t, db.Begin(ctx, key))
	tmp, err := os.CreateTemp(dir, key+".*")
	check(t, err)
	check(t, tmp.Close())
	check(t, db.Begin(ctx, "legacy"))
	check(t, db.Finish(ctx, "legacy"))
	check(t, db.Close())

	db, err = storage.Open(path)
	check(t, err)
	defer db.Close()
	s := New(nil, db, dir, 0, 0)
	check(t, s.Recover(ctx))
	keys, err := db.Unreleased(ctx)
	check(t, err)
	if len(keys) != 1 || keys[0] != "legacy" {
		t.Fatal(keys)
	}
	if _, err := os.Lstat(tmp.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

type canceledReplacement struct {
	memory
	cancel context.CancelFunc
}

// Begin simulates cancellation after a hit turns out to need replacement.
func (m canceledReplacement) Begin(ctx context.Context, key string) error {
	m.cancel()
	return ctx.Err()
}

// Release models a store that rejects canceled writes.
func (m canceledReplacement) Release(ctx context.Context, key string, at int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.memory.Release(ctx, key, at)
}

func TestFailedHitRestoresExpiry(t *testing.T) {
	for _, failure := range []string{"lstat", "directory", "canceled replacement", "open"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			key, err := cacheKey("1", player.Track{ID: id})
			check(t, err)
			m := memory{key: {true, 1010}}
			s := New(nil, canceledReplacement{m, cancel}, privateCacheDir(t), 4, time.Minute)
			s.now = func() time.Time { return time.Unix(1000, 0) }
			path := filepath.Join(s.dir, key)
			switch failure {
			case "lstat":
				path += "\x00"
			case "directory":
				check(t, os.Mkdir(path, 0700))
			case "open":
				check(t, os.WriteFile(path, []byte("opus"), 0000))
				if f, err := os.Open(path); err == nil {
					check(t, f.Close())
					t.Skip("process can read mode 0000 files")
				}
			}
			f, _, err := s.acquire(ctx, "1", key, path)
			if err == nil || f != nil {
				t.Fatalf("acquire returned (%v, %v), want failure", f, err)
			}
			if failure == "canceled replacement" && !errors.Is(err, context.Canceled) {
				t.Fatalf("lost cancellation error: %v", err)
			}
			if m[key] != (record{true, 1060}) || len(s.leases) != 0 {
				t.Fatalf("failed hit left metadata %v and leases %v", m, s.leases)
			}
		})
	}
}

func TestFailedHitKeepsActiveReader(t *testing.T) {
	m := memory{}
	s := New(&upstream{}, m, privateCacheDir(t), 4, time.Minute)
	consume(t, openTrack(t, s, "1"))
	r := openTrack(t, s, "1")
	key, err := cacheKey("1", player.Track{ID: id})
	check(t, err)
	if _, _, err := s.acquire(t.Context(), "1", key, "bad\x00path"); err == nil {
		t.Fatal("expected invalid path error")
	}
	if m[key].expiry != 0 || s.leases[key] != 1 {
		t.Fatalf("active reader lost lease: %v %v", m, s.leases)
	}
	consume(t, r)
	if m[key].expiry == 0 {
		t.Fatal("last reader did not restore expiry")
	}
}
