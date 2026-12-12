package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"ahonbotto-dx/internal/deploy/release"
)

var slotPath = regexp.MustCompile(`^release-[0-9]+/app$`)

func (m *Manager) settings() (settings, error) {
	data, err := os.ReadFile(m.path("settings.json"))
	if err != nil {
		return settings{}, err
	}
	var cfg settings
	if json.Unmarshal(data, &cfg) != nil || !validScope(cfg.Scope) || !release.ValidRepo(cfg.Repo) {
		return settings{}, errors.New("set Repo to the trusted GitHub owner/name in settings.json and check Scope")
	}
	return cfg, nil
}

// EnableUpdates opts into daily checks against the repository pinned at install.
func (m *Manager) EnableUpdates(ctx context.Context) error {
	lock, err := m.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err = m.settings(); err != nil {
		return err
	}
	if err = m.units.Check(ctx); err != nil {
		return err
	}
	return m.units.EnableUpdates(ctx)
}

// switchLink replaces one symlink with a single same-filesystem rename.
func (m *Manager) switchLink(slot, name, target string) error {
	tmp := filepath.Join(slot, "next-link")
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, m.path(name))
}

func (m *Manager) target(name string) (string, error) {
	s, err := os.Readlink(m.path(name))
	if err != nil {
		return "", err
	}
	if !slotPath.MatchString(s) {
		return "", fmt.Errorf("unexpected %s deployment link", name)
	}
	return s, nil
}

// Update verifies and smoke-tests a new release while the bot runs. Only
// after that does it stop the service, back up SQLite and switch versions.
func (m *Manager) Update(ctx context.Context) error {
	lock, err := m.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg, err := m.settings()
	if err != nil {
		return err
	}
	if old, e := m.target("pending"); e == nil {
		return m.recover(ctx, old)
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if err = m.units.Active(ctx); err != nil {
		return err
	}
	current, err := m.target("current")
	if err != nil {
		return err
	}
	previous, err := m.target("previous")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := os.ReadFile(m.path("current/VERSION"))
	if err != nil {
		return err
	}
	slot, err := os.MkdirTemp(m.root, "release-")
	if err != nil {
		return err
	}
	app := filepath.Join(slot, "app")
	defer func() {
		active, err := m.target("current")
		if err == nil && m.path(active) != app {
			os.RemoveAll(slot)
		}
	}()
	version, err := m.fetch(ctx, cfg.Repo, strings.TrimSpace(string(data)), app)
	if err != nil || version == "" {
		return err
	}
	if err = m.run(ctx, app, slot, "check"); err != nil {
		return err
	}
	if err = m.units.Check(ctx); err != nil {
		return err
	}
	if err = m.activate(ctx, cfg, slot, current); err != nil {
		return err
	}
	if err = m.switchLink(slot, "previous", current); err != nil {
		return fmt.Errorf("updated but could not save previous link: %w", err)
	}
	if previous != "" && previous != current {
		if err = os.RemoveAll(m.path(filepath.Dir(previous))); err != nil {
			return fmt.Errorf("updated but could not retire old version: %w", err)
		}
	}
	return nil
}
