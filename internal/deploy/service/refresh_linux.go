package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Refresh publishes this binary's units without starting or restarting anything.
// Running it from the previous bundle restores that version's definitions.
func (Manager) Refresh(ctx context.Context) error {
	return refresh(ctx, units)
}

type replacement struct {
	path, staged, backup string
	original, next       os.FileInfo
	oldSum, newSum       []byte
}

func unchanged(path string, original os.FileInfo, sum []byte) bool {
	current, err := os.Lstat(path)
	return err == nil && current.Mode().IsRegular() && os.SameFile(current, original) && matches(path, sum)
}

func refresh(ctx context.Context, bundle fs.FS) error {
	dir, err := unitDir()
	if err != nil {
		return err
	}
	owned := filepath.Join(dir, ".ahonbotto-dx")
	info, err := os.Lstat(owned)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid ownership directory %s", owned)
	}
	lock, err := os.Open(owned)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}

	stage, err := os.MkdirTemp(owned, "refresh-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)

	// Prepare complete replacements on the same filesystem before publishing.
	var changes []replacement
	for _, name := range []string{bot, updater, timer} {
		src, dst := filepath.Join(owned, name), filepath.Join(dir, name)
		original, err := os.Lstat(src)
		if err != nil {
			return err
		}
		record, err := os.Lstat(src + ".sha256")
		if err != nil {
			return err
		}
		if !record.Mode().IsRegular() {
			return fmt.Errorf("invalid checksum for %s", name)
		}
		sum, err := os.ReadFile(src + ".sha256")
		if err != nil {
			return err
		}
		if !unchanged(dst, original, sum) {
			return fmt.Errorf("preserved changed unit %s", dst)
		}
		data, err := fs.ReadFile(bundle, name)
		if err != nil {
			return err
		}
		newSum := checksum(data)
		if bytes.Equal(sum, newSum) {
			continue
		}
		tmp := filepath.Join(stage, name)
		if err := writeUnit(tmp, data); err != nil {
			return err
		}
		if err := os.Link(tmp, tmp+".public"); err != nil {
			return err
		}
		for _, change := range []replacement{
			{path: src, staged: tmp, original: original, oldSum: sum, newSum: newSum},
			{path: src + ".sha256", staged: tmp + ".sha256", original: record, oldSum: checksum(sum), newSum: checksum(newSum)},
			{path: dst, staged: tmp + ".public", original: original, oldSum: sum, newSum: newSum},
		} {
			change.next, err = os.Lstat(change.staged)
			if err != nil {
				return err
			}
			change.backup = change.staged + ".old"
			if err := os.Link(change.path, change.backup); err != nil {
				return err
			}
			changes = append(changes, change)
		}
	}

	return publish(ctx, changes)
}

func publish(ctx context.Context, changes []replacement) error {
	for i, change := range changes {
		var err error
		if !unchanged(change.path, change.original, change.oldSum) {
			err = fmt.Errorf("changed during refresh: %s", change.path)
		} else {
			err = os.Rename(change.staged, change.path)
		}
		if err != nil {
			return errors.Join(err, restore(changes[:i]))
		}
	}
	if err := control(ctx, "daemon-reload"); err != nil {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return errors.Join(err, restore(changes), control(rollback, "daemon-reload"))
	}
	return nil
}

func restore(changes []replacement) error {
	var problems []error
	for i := len(changes) - 1; i >= 0; i-- {
		change := changes[i]
		if !unchanged(change.path, change.next, change.newSum) {
			problems = append(problems, fmt.Errorf("preserved changed file %s", change.path))
		} else if err := os.Rename(change.backup, change.path); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}
