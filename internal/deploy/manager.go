// Package deploy coordinates a per-user Linux installation. Runtime data
// remains separate from immutable release directories.
package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"ahonbotto-dx/internal/deploy/migrate"
	"ahonbotto-dx/internal/deploy/release"
	"ahonbotto-dx/internal/deploy/service"
	"golang.org/x/sys/unix"
)

type supervisor interface {
	Active(context.Context) error
	Check(context.Context) error
	Install(context.Context) error
	Uninstall(context.Context) error
	Start(context.Context) error
	Stop(context.Context) error
	EnableUpdates(context.Context) error
}

// Manager owns the deployment root and runs only one change at a time.
type Manager struct {
	root    string
	units   supervisor
	refresh func(context.Context, string) error
	run     func(context.Context, string, string, ...string) error
	stop    func(context.Context, string, string) (func(context.Context) error, error)
	fetch   func(context.Context, string, string, string) (string, error)
}

// New selects the same home-relative installation as the embedded user units.
func New() (*Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return nil, errors.New("absolute home directory required")
	}
	return &Manager{root: filepath.Join(home, ".local/share/ahonbotto-dx"), units: service.Manager{}, refresh: refreshUnits, run: runBot, stop: migrate.Stop, fetch: release.Fetch}, nil
}

func (m *Manager) path(name string) string { return filepath.Join(m.root, name) }

func (m *Manager) lock() (*os.File, error) {
	if err := os.MkdirAll(m.root, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(m.root, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0077 != 0 {
		f.Close()
		return nil, errors.New("deployment root must be private and owned by the current user")
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock deployment (another operation may be running): %w", err)
	}
	return f, nil
}

func runBot(ctx context.Context, app, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, filepath.Join(app, "bin/ahonbotto"), args...)
	cmd.Dir = dir
	cmd.Env = []string{"LANG=C", "PATH=/usr/bin:/bin"}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("bot %s: %w", args[0], err)
	}
	return nil
}

func copyFile(src, dest string) error {
	in, err := os.OpenFile(src, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	if i, err := in.Stat(); err != nil || !i.Mode().IsRegular() {
		return errors.New("expected regular bundle file")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Sync(), out.Close())
}

var versionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func copyBundle(src, dest string) error {
	for _, name := range []string{"bin/ahonbotto", "bin/ahonctl", ".deps/lib/libdave.so"} {
		if err := copyFile(filepath.Join(src, name), filepath.Join(dest, name)); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(filepath.Join(src, "VERSION"))
	version := "local"
	if err == nil {
		version = strings.TrimSpace(string(data))
		if !versionPattern.MatchString(version) {
			return errors.New("invalid bundle version")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(filepath.Join(dest, "VERSION"), []byte(version), 0600)
}

// Use the units embedded in the selected release, including during rollback.
func refreshUnits(ctx context.Context, app string) error {
	cmd := exec.CommandContext(ctx, filepath.Join(app, "bin/ahonctl"), "refresh-units")
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
