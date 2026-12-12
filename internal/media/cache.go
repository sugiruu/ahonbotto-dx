package media

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"

	"ahonbotto-dx/internal/player"
)

// Cache tracks downloads and expiry independently of file storage.
type Cache interface {
	// Complete reports a hit and atomically clears its expiry.
	Complete(context.Context, string) (bool, error)
	Begin(context.Context, string) error
	Finish(context.Context, string) error
	// Release sets the deletion deadline in Unix seconds.
	Release(context.Context, string, int64) error
	Expired(context.Context, int64) ([]string, error)
	Forget(context.Context, string) error
}

var (
	// ErrTooLarge identifies a stream that exceeds the configured byte limit.
	ErrTooLarge = errors.New("media exceeds byte limit")
	// ErrBusy indicates another operation has exclusive access to this cache entry.
	ErrBusy   = errors.New("media download in progress")
	ownedTemp = regexp.MustCompile(`^(dx-[0-9a-f]{64})\.[0-9]{1,10}$`)
	owned     = regexp.MustCompile(`^dx-[0-9a-f]{64}$`)
)

func cacheKey(guild string, t player.Track) (string, error) {
	if guild == "" || t.Local != "" || !IsVideoID(t.ID) || t.Duration < 0 {
		return "", ErrVideo
	}
	return fmt.Sprintf("dx-%x", sha256.Sum256([]byte(guild+"\x00"+t.ID))), nil
}

// Open returns a cached stream or starts a download for t. The caller must
// close the stream even after cancellation. Only a download read through EOF
// and closed successfully becomes eligible for reuse. Hits must match the
// SHA-256 recorded from provider bytes by this service, so the first open
// after a restart downloads a fresh copy.
func (s *Service) Open(ctx context.Context, guild string, t player.Track) (io.ReadCloser, error) {
	key, err := cacheKey(guild, t)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := filepath.Join(s.dir, key)
	if err := s.ensureRecovered(ctx); err != nil {
		return nil, err
	}
	hit, uncached, err := s.acquire(ctx, guild, key, path)
	if err != nil {
		return nil, err
	}
	releaseCtx := context.WithoutCancel(ctx)
	if hit != nil {
		return &leaseReader{Reader: hit, close: sync.OnceValue(func() error {
			return errors.Join(hit.Close(), s.release(releaseCtx, key))
		})}, nil
	}
	return s.startDownload(ctx, key, path, t.ID, uncached)
}

// acquire reserves a reader on a hit or an exclusive download on a miss.
func (s *Service) acquire(ctx context.Context, guild, key, path string) (file *os.File, uncached bool, retErr error) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.invalid[key] || s.leases[key] < 0 {
		return nil, false, ErrBusy
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, false, err
	}
	if err := s.checkDir(); err != nil {
		return nil, false, err
	}
	hit, err := s.cache.Complete(ctx, key)
	if err != nil {
		return nil, false, err
	}
	if hit {
		// Complete cleared the deadline. Restore it before unlocking if
		// acquisition fails and no existing reader will release the entry.
		defer func() {
			if retErr != nil && s.leases[key] == 0 {
				// Invalidation during hashing already discarded the deadline.
				if s.invalid[key] {
					delete(s.invalid, key)
					retErr = errors.Join(retErr, s.discard(context.WithoutCancel(ctx), key))
					return
				}
				if err := s.cache.Release(context.WithoutCancel(ctx), key, s.now().Add(s.ttl).Unix()); err != nil {
					retErr = errors.Join(retErr, err)
				}
			}
		}()
		if path != filepath.Join(s.dir, key) {
			return nil, false, errors.New("invalid cache path")
		}
		if want, ok := s.digests[key]; ok {
			f, err := s.verifiedHit(ctx, key, want)
			if f != nil || err != nil {
				return f, false, err
			}
		}
	}
	if s.leases[key] > 0 {
		return nil, false, ErrBusy
	}
	delete(s.digests, key)
	// Clear any unusable or uncommitted file before starting a replacement.
	// A failed download must not leave it behind without metadata.
	if removed, err := removeRegular(path); err != nil {
		return nil, false, err
	} else if !removed {
		return nil, false, fmt.Errorf("non-regular cache entry %s", key)
	}
	s.quota.shrink(key, 0)
	if !s.quota.reserve(key, guild, s.maxBytes) {
		if hit {
			if err := s.cache.Forget(ctx, key); err != nil {
				return nil, false, err
			}
		}
		s.leases[key] = -1
		return nil, true, nil
	}
	if err := s.cache.Begin(ctx, key); err != nil {
		s.quota.shrink(key, 0)
		return nil, false, err
	}
	s.leases[key] = -1
	return nil, false, nil
}

// privateCacheObject excludes other owners and all group or public access.
func privateCacheObject(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0077 == 0
}

// verifiedHit takes a provisional lease while hashing so unrelated entries
// remain available. The caller holds cacheMu on entry and return.
func (s *Service) verifiedHit(ctx context.Context, key string, want [sha256.Size]byte) (*os.File, error) {
	f, err := openCacheFile(s.dir, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.leases[key]++
	s.cacheMu.Unlock()
	valid, err := verifyCacheFile(ctx, f, s.maxBytes, want)
	s.cacheMu.Lock()
	if valid && !s.invalid[key] {
		return f, nil
	}
	s.leases[key]--
	if s.invalid[key] {
		err = errors.Join(err, ErrBusy)
	}
	if s.leases[key] == 0 {
		delete(s.leases, key)
	}
	return nil, errors.Join(err, f.Close())
}

// openCacheFile pins a private directory and refuses symlinks at both
// levels. A substituted FIFO must never block before the descriptor check.
func openCacheFile(dir, key string) (*os.File, error) {
	root, err := os.OpenFile(filepath.Clean(dir), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Stat()
	if err != nil {
		return nil, err
	}
	if !privateCacheObject(info) {
		return nil, errors.New("unsafe cache directory")
	}
	fd, err := syscall.Openat(int(root.Fd()), key, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), key), nil
}

// hashReader checks cancellation between bounded io.Copy reads.
type hashReader struct {
	ctx context.Context
	r   io.Reader
}

func (r hashReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// verifyCacheFile bounds hashing by the initial size and rewinds the same
// descriptor for playback. Changed content requires a refill.
func verifyCacheFile(ctx context.Context, f *os.File, limit int64, want [sha256.Size]byte) (bool, error) {
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || !privateCacheObject(info) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return false, errors.New("unsafe cache file")
	}
	if info.Size() <= 0 || info.Size() > limit {
		return false, nil
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(hashReader{ctx, f}, info.Size()))
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	after, err := f.Stat()
	if err != nil {
		return false, err
	}
	if n != info.Size() || after.Size() != n || [sha256.Size]byte(h.Sum(nil)) != want {
		return false, nil
	}
	_, err = f.Seek(0, io.SeekStart)
	return err == nil, err
}

func (s *Service) release(ctx context.Context, key string) error {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.leases[key] > 1 {
		s.leases[key]--
		return nil
	}
	delete(s.leases, key)
	if s.invalid[key] {
		delete(s.invalid, key)
		return s.discard(ctx, key)
	}
	return s.cache.Release(ctx, key, s.now().Add(s.ttl).Unix())
}
