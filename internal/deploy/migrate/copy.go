package migrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"ahonbotto-dx/internal/storage"
)

// Copy imports settings and SQLite from a stopped bot into the current
// directory. Validate both files before publishing either, without replacing
// existing files, pending SQLite journals or credentials.
func Copy(ctx context.Context, legacy string) error {
	src, err := filepath.Abs(legacy)
	if err != nil {
		return err
	}
	work, err := os.Getwd()
	if err != nil {
		return err
	}
	for _, name := range []string{"runtime", "runtime/db"} {
		info, err := os.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("expected directory %s", name)
		}
	}
	for _, name := range []string{".env", storage.DefaultPath, storage.DefaultPath + "-wal", storage.DefaultPath + "-shm", storage.DefaultPath + "-journal"} {
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("refusing to overwrite or mask %s", name)
		}
	}
	tmp, err := os.MkdirTemp(work, ".migration-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	data := filepath.Join(tmp, "data")
	if err = Prepare(ctx, src, data); err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(storage.DefaultPath), 0700); err != nil {
		return err
	}
	return publish(data)
}

// publish links credentials last so an interrupted migration cannot look like a
// fresh installation with settings but no database.
func publish(data string) error {
	if err := os.Link(filepath.Join(data, storage.DefaultPath), storage.DefaultPath); err != nil {
		return err
	}
	if err := os.Link(filepath.Join(data, ".env"), ".env"); err != nil {
		return errors.Join(err, os.Remove(storage.DefaultPath))
	}
	return nil
}
