package media

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"ahonbotto-dx/internal/player"
)

// Cleanup serializes expiry lookup with lease changes so a stale snapshot
// cannot remove a newly reopened file.
func (s *Service) Cleanup(ctx context.Context) error {
	now := s.now()
	s.searchMu.Lock()
	for k, r := range s.searches {
		if !now.Before(r.until) {
			r.timer.Stop()
			delete(s.searches, k)
		}
	}
	s.searchMu.Unlock()
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if err := s.checkDir(); err != nil {
		return err
	}
	keys, err := s.cache.Expired(ctx, now.Unix())
	if err != nil {
		return err
	}
	return s.discardIdle(ctx, keys)
}

// Invalidate evicts a confirmed decode failure. Existing readers can finish,
// but no new reader can acquire the bad stream or republish its bytes.
func (s *Service) Invalidate(ctx context.Context, guild string, t player.Track) error {
	key, err := cacheKey(guild, t)
	if err != nil {
		return err
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if err := s.checkDir(); err != nil {
		return err
	}
	if s.leases[key] != 0 {
		s.invalid[key] = true
	}
	return s.discard(context.WithoutCancel(ctx), key)
}

// Open also guards the first admission for callers that omit Recover.
func (s *Service) ensureRecovered(ctx context.Context) error {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.recovered {
		return nil
	}
	return s.recoverLocked(ctx)
}

// Recover runs at startup with exclusive ownership of the cache directory.
// On first use, remove owned regular files from earlier runs. Their keys
// cannot identify a guild and their trusted digests did not survive restart.
// Repeated calls preserve current downloads and completed entries.
func (s *Service) Recover(ctx context.Context) error {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	return s.recoverLocked(ctx)
}

func (s *Service) recoverLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkDir(); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !s.recovered && owned.MatchString(entry.Name()) {
			if err := s.discardIdle(ctx, []string{entry.Name()}); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		match := ownedTemp.FindStringSubmatch(entry.Name())
		if match == nil || s.leases[match[1]] != 0 {
			continue
		}
		if removed, err := removeRegular(filepath.Join(s.dir, entry.Name())); err != nil {
			errs = append(errs, err)
		} else if removed {
			s.quota.shrink(entry.Name(), 0)
		}
	}
	// Older Cache implementations only support ordinary expiry.
	if store, ok := s.cache.(interface {
		Unreleased(context.Context) ([]string, error)
	}); ok {
		keys, err := store.Unreleased(ctx)
		if err == nil {
			err = s.discardIdle(ctx, keys)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) == 0 {
		s.recovered = true
	}
	return errors.Join(errs...)
}

func (s *Service) discardIdle(ctx context.Context, keys []string) error {
	var errs []error
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		if owned.MatchString(key) && s.leases[key] == 0 {
			removed, err := removeRegular(filepath.Join(s.dir, key))
			if removed {
				s.quota.shrink(key, 0)
				delete(s.digests, key)
				err = s.cache.Forget(ctx, key)
			}
			if err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Service) discard(ctx context.Context, key string) error {
	delete(s.digests, key)
	// The last reader may close long after Invalidate checked the directory.
	if err := s.checkDir(); err != nil {
		return errors.Join(err, s.cache.Forget(ctx, key))
	}
	removed, err := removeRegular(filepath.Join(s.dir, key))
	if removed && s.leases[key] == 0 {
		s.quota.shrink(key, 0)
	}
	// Even when unlink fails, prevent a cache hit via the database.
	return errors.Join(err, s.cache.Forget(ctx, key))
}

// The parent is trusted configuration. Never follow a symlink at the
// cache directory itself, even if the configured path has a trailing slash.
func (s *Service) checkDir() error {
	if s.dir == "" {
		return errors.New("empty cache directory")
	}
	info, err := os.Lstat(filepath.Clean(s.dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || !privateCacheObject(info) {
		return errors.New("cache requires a private directory owned by the current user")
	}
	return nil
}

// A missing file also permits dropping its metadata. Leave symlinks,
// directories and other non-regular entries alone.
func removeRegular(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return false, nil
		}
		err = os.Remove(path)
	}
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return err == nil, err
}

// RunCleanup removes expired entries every ten minutes until ctx is canceled.
// It omits paths and backend error details from retry warnings.
func (s *Service) RunCleanup(ctx context.Context) error {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := s.Cleanup(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("media cleanup failed, retrying next interval")
			}
		}
	}
}
