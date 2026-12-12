package media

import (
	"context"
	"crypto/sha256"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"sync"
)

func (s *Service) startDownload(ctx context.Context, key, path, id string, uncached bool) (io.ReadCloser, error) {
	releaseCtx := context.WithoutCancel(ctx)
	var tmp *os.File
	var err error
	if !uncached {
		tmp, err = os.CreateTemp(s.dir, key+".*")
		if err != nil {
			return nil, errors.Join(err, s.abort(releaseCtx, key, ""))
		}
	}
	src, err := s.provider.Stream(ctx, id)
	if err != nil {
		if tmp == nil {
			s.endWriter(key)
			return nil, err
		}
		return nil, errors.Join(err, tmp.Close(), s.abort(releaseCtx, key, tmp.Name()))
	}
	d := &download{src: src, file: tmp, left: s.maxBytes, ctx: ctx}
	if tmp != nil {
		d.digest = sha256.New()
	}
	return &leaseReader{Reader: d, close: sync.OnceValue(func() error {
		err := src.Close()
		d.mu.Lock()
		defer d.mu.Unlock()
		if tmp == nil {
			s.endWriter(key)
			return err
		}
		// A changed length would publish bytes outside the charge.
		size := s.maxBytes - d.left
		info, statErr := tmp.Stat()
		err = errors.Join(err, statErr, tmp.Close())
		s.cacheMu.Lock()
		defer s.cacheMu.Unlock()
		defer s.clearWriter(key)
		if s.invalid[key] || err != nil || info.Size() != size || !d.hasData || d.terminal != io.EOF || ctx.Err() != nil {
			return errors.Join(err, s.dropDownload(releaseCtx, key, tmp.Name()))
		}
		if err := os.Rename(tmp.Name(), path); err != nil {
			return errors.Join(err, s.dropDownload(releaseCtx, key, tmp.Name()))
		}
		if err := s.cache.Finish(releaseCtx, key); err != nil {
			return errors.Join(err, s.dropDownload(releaseCtx, key, path))
		}
		s.quota.shrink(key, size)
		s.digests[key] = [sha256.Size]byte(d.digest.Sum(nil))
		return s.cache.Release(releaseCtx, key, s.now().Add(s.ttl).Unix())
	})}, nil
}

func (s *Service) clearWriter(key string) {
	delete(s.leases, key)
	delete(s.invalid, key)
}

func (s *Service) endWriter(key string) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.clearWriter(key)
}

func (s *Service) abort(ctx context.Context, key, path string) error {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	s.clearWriter(key)
	return s.dropDownload(ctx, key, path)
}

func (s *Service) dropDownload(ctx context.Context, key, path string) error {
	var err error
	if path != "" {
		_, err = removeRegular(path)
	}
	if err == nil {
		s.quota.shrink(key, 0)
	} else if name := filepath.Base(path); name != key {
		// Retain the failed unlink's charge independently of retries for key.
		s.quota.entries[name] = s.quota.entries[key]
		delete(s.quota.entries, key)
	}
	return errors.Join(err, s.cache.Forget(ctx, key))
}

type leaseReader struct {
	io.Reader
	close func() error
}

func (r *leaseReader) Close() error { return r.close() }

type download struct {
	mu       sync.Mutex
	ctx      context.Context
	src      io.Reader
	file     *os.File
	digest   hash.Hash
	left     int64
	hasData  bool
	terminal error
}

func (d *download) Read(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.terminal != nil {
		return 0, d.terminal
	}
	if err := d.ctx.Err(); err != nil {
		return 0, err
	}
	// Probe one byte beyond the limit so exactly-full streams can reach EOF.
	if int64(len(p)) > d.left {
		p = p[:d.left+1]
	}
	n, err := d.src.Read(p)
	if int64(n) > d.left {
		d.terminal = ErrTooLarge
		return 0, d.terminal
	}
	if n > 0 {
		if d.file != nil {
			if _, e := d.file.Write(p[:n]); e != nil {
				d.terminal = e
				return 0, e
			}
			d.digest.Write(p[:n])
		}
		d.left -= int64(n)
		d.hasData = true
	}
	if err != nil {
		if err == io.EOF && !d.hasData {
			err = io.ErrUnexpectedEOF
		}
		d.terminal = err
	}
	return n, err
}
