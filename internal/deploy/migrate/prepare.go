// Package migrate stages a stopped TypeScript installation for the native bot.
package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"ahonbotto-dx/internal/config"
	"ahonbotto-dx/internal/storage"
	"golang.org/x/sys/unix"
)

// Prepare creates a private destination under an existing parent. The caller
// must keep the legacy bot stopped until staging and cutover finish.
func Prepare(ctx context.Context, legacy, dest string) (err error) {
	if !filepath.IsAbs(legacy) || !filepath.IsAbs(dest) {
		return errors.New("migration paths must be absolute")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	src, err := filepath.EvalSymlinks(legacy)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dest))
	if err != nil {
		return err
	}
	if parent == src || strings.HasPrefix(parent, src+string(filepath.Separator)) {
		return errors.New("destination must be outside the legacy project")
	}
	if err = os.Mkdir(dest, 0700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dest))
		}
	}()
	if err = Environment(filepath.Join(legacy, ".env"), filepath.Join(dest, ".env")); err != nil {
		return err
	}
	return Snapshot(ctx, filepath.Join(src, storage.DefaultPath), filepath.Join(dest, storage.DefaultPath))
}

func regular(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular migration input")
	}
	return info, nil
}

// openPrivate refuses symlinks in every path component, including during races.
func openPrivate(path string, flags int, mode uint64) (*os.File, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: uint64(flags | unix.O_CLOEXEC | unix.O_NONBLOCK), Mode: mode, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

// Environment validates src without process overrides or shell evaluation and
// writes only supported settings to a new private file dst. Neither path may
// contain symlinks. The destination parent must exist.
func Environment(src, dst string) (err error) {
	in, err := openPrivate(src, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("expected regular environment file")
	}
	settings, err := config.ReadSettings(in)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		v := settings[key]
		if strings.ContainsAny(v, "\x00\r\n") {
			return fmt.Errorf("invalid %s", key)
		}
		fmt.Fprintf(&b, "%s=\"%s\"\n", key, v)
	}
	out, err := openPrivate(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if _, err = io.WriteString(out, b.String()); err != nil {
		return err
	}
	return out.Sync()
}

// Snapshot copies a stopped bot's database and committed WAL records into a
// new, standalone SQLite file dst. It creates missing destination directories.
// SQLite only opens the private copy, rebuilding shared memory there.
func Snapshot(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dst, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(dst + suffix); err == nil {
			return os.ErrExist
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), ".snapshot-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	staged := filepath.Join(tmp, "sqlite.db")
	if err = stage(ctx, src, staged); err != nil {
		return err
	}
	return os.Link(staged, dst)
}

func stage(ctx context.Context, src, dst string) error {
	var before [2]os.FileInfo
	for i, suffix := range []string{"", "-wal"} {
		info, err := regular(src + suffix)
		if i == 1 && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		before[i] = info
	}
	if _, err := os.Lstat(src + "-journal"); !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot rule out a pending rollback journal")
	}
	for i, suffix := range []string{"", "-wal"} {
		if before[i] != nil {
			if err := copyFile(ctx, src+suffix, dst+suffix, before[i].Size()); err != nil {
				return err
			}
		}
	}
	for i, suffix := range []string{"", "-wal"} {
		info, err := regular(src + suffix)
		old := before[i]
		if old == nil && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || old == nil || !os.SameFile(old, info) || old.Size() != info.Size() || !old.ModTime().Equal(info.ModTime()) {
			return errors.New("legacy database changed during migration")
		}
	}
	if before[1] != nil {
		if err := validateWAL(ctx, dst, before[1].Size()); err != nil {
			return err
		}
	}
	return validate(ctx, dst)
}

func copyFile(ctx context.Context, src, dst string, size int64) (err error) {
	in, err := openPrivate(src, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	for size > 0 {
		if err = ctx.Err(); err != nil {
			return err
		}
		n, e := io.CopyN(out, in, min(size, 1<<20))
		if e != nil {
			return e
		}
		size -= n
	}
	return out.Sync()
}

func validate(ctx context.Context, path string) (err error) {
	uri := (&url.URL{Scheme: "file", Path: path}).String()
	db, err := sql.Open("sqlite3", uri+"?mode=rw")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	var busy, frames, done int
	if err = db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done); err != nil {
		return err
	}
	if busy != 0 || frames != done {
		return errors.New("incomplete SQLite checkpoint")
	}
	var result string
	if err = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New("SQLite integrity check failed")
	}
	for _, query := range []string{
		"SELECT filename,time_marked_deletion,completed FROM media LIMIT 0",
		"SELECT id,guild,channel,enabled FROM markov_chain LIMIT 0",
		"SELECT id,text,timestamp,markov_chain_id FROM markov_chain_sentences LIMIT 0",
	} {
		if _, err = db.ExecContext(ctx, query); err != nil {
			return errors.New("incompatible legacy SQLite schema")
		}
	}
	return ctx.Err()
}
