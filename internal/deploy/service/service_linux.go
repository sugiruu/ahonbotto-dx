// Package service installs and controls Ahonbotto's Linux systemd user units.
package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Manager uses the calling user's systemd instance. Its zero value is ready to use.
type Manager struct{}

const (
	bot     = "ahonbotto.service"
	updater = "ahonbotto-update.service"
	timer   = "ahonbotto-update.timer"
)

//go:embed ahonbotto.service ahonbotto-update.service ahonbotto-update.timer
var units embed.FS

func command(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func control(ctx context.Context, args ...string) error {
	_, err := command(ctx, "systemctl", append([]string{"--user"}, args...)...)
	return err
}

// Check verifies that the user manager is reachable and will run at boot.
func (Manager) Check(ctx context.Context) error {
	if err := control(ctx, "show", "--property=Version"); err != nil {
		return fmt.Errorf("log in directly as the bot user on a systemd host and check systemctl --user status: %w", err)
	}
	uid := strconv.Itoa(os.Getuid())
	linger, err := command(ctx, "loginctl", "show-user", uid, "--property=Linger", "--value")
	if err != nil {
		return fmt.Errorf("check systemd-logind and run loginctl show-user %s -p Linger: %w", uid, err)
	}
	if linger != "yes" {
		return fmt.Errorf("to keep the bot running after logout and reboot, run loginctl enable-linger %s (as administrator if required)", uid)
	}
	return nil
}

func unitDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "systemd", "user"), nil
}

// Install publishes all three units and enables the bot without starting it.
// Existing unit files are conflicts, even if their contents match.
func (Manager) Install(ctx context.Context) error {
	dir, err := unitDir()
	if err != nil {
		return err
	}
	owned := filepath.Join(dir, ".ahonbotto-dx")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err = os.Mkdir(owned, 0700); err != nil {
		return fmt.Errorf("create unit ownership directory: %w", err)
	}
	// Publish complete files without replacing any destination. Keep the original
	// links as inode references so rollback can distinguish later replacements.
	for _, name := range []string{bot, updater, timer} {
		src := filepath.Join(owned, name)
		data, err := units.ReadFile(name)
		if err == nil {
			err = writeUnit(src, data)
		}
		if err == nil {
			err = os.Link(src, filepath.Join(dir, name))
		}
		if err != nil {
			removeErr := removeRecord(src)
			return errors.Join(err, removeErr, removeUnits(dir, nil))
		}
	}
	err = control(ctx, "daemon-reload")
	loaded := err == nil
	if loaded {
		err = control(ctx, "enable", bot)
	}
	if err == nil {
		return nil
	}

	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	// Only the bot could have been partially enabled. Nothing was started.
	var disable func(string) error
	if loaded {
		disable = func(name string) error {
			if name == bot {
				return control(rollback, "disable", bot)
			}
			return nil
		}
	}
	return errors.Join(err, removeUnits(dir, disable), control(rollback, "daemon-reload"))
}

// Active returns an error unless the bot is active.
func (Manager) Active(ctx context.Context) error {
	return control(ctx, "is-active", "--quiet", bot)
}

// Start waits for the bot's readiness notification.
func (Manager) Start(ctx context.Context) error { return control(ctx, "start", bot) }

// Stop stops the bot without disabling it at boot.
func (Manager) Stop(ctx context.Context) error { return control(ctx, "stop", bot) }

// Restart restarts the bot and waits for readiness.
func (Manager) Restart(ctx context.Context) error { return control(ctx, "restart", bot) }

// EnableUpdates enables and starts the daily update timer.
func (Manager) EnableUpdates(ctx context.Context) error {
	return control(ctx, "enable", "--now", timer)
}

// Uninstall rolls back Install, leaving replaced or edited units untouched.
func (Manager) Uninstall(ctx context.Context) error {
	dir, err := unitDir()
	if err != nil {
		return err
	}
	changed := false
	err = removeUnits(dir, func(name string) error {
		changed = true
		if name == updater {
			return control(ctx, "stop", name)
		}
		return control(ctx, "disable", "--now", name)
	})
	if changed {
		return errors.Join(err, control(ctx, "daemon-reload"))
	}
	return err
}

func removeUnits(dir string, beforeRemove func(string) error) error {
	owned := filepath.Join(dir, ".ahonbotto-dx")
	var problems []error
	for _, name := range []string{timer, updater, bot} {
		src, dst := filepath.Join(owned, name), filepath.Join(dir, name)
		original, err := os.Lstat(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		current, err := os.Lstat(dst)
		if errors.Is(err, os.ErrNotExist) {
			if err = removeRecord(src); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		sum, err := os.ReadFile(src + ".sha256")
		if err != nil {
			return err
		}
		if !current.Mode().IsRegular() || !os.SameFile(original, current) || !matches(dst, sum) {
			problems = append(problems, fmt.Errorf("preserved changed unit %s", dst))
			continue
		}
		if beforeRemove != nil {
			if err := beforeRemove(name); err != nil {
				problems = append(problems, err)
				continue
			}
			// systemctl may block while stopping a process.
			if !unchanged(dst, original, sum) {
				problems = append(problems, fmt.Errorf("unit changed during rollback: %s", dst))
				continue
			}
		}
		if err = os.Remove(dst); err != nil {
			return err
		}
		if err = removeRecord(src); err != nil {
			return err
		}
	}
	if len(problems) == 0 {
		if err := os.Remove(owned); !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return errors.Join(problems...)
}

func checksum(data []byte) []byte {
	return fmt.Appendf(nil, "%x", sha256.Sum256(data))
}

func matches(path string, sum []byte) bool {
	actual, err := os.ReadFile(path)
	return err == nil && bytes.Equal(checksum(actual), sum)
}

func writeUnit(src string, data []byte) error {
	if err := os.WriteFile(src, data, 0644); err != nil {
		return err
	}
	return os.WriteFile(src+".sha256", checksum(data), 0600)
}

func removeRecord(src string) error {
	if err := os.Remove(src); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(src + ".sha256"); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
