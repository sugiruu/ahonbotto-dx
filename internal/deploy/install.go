package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"ahonbotto-dx/internal/deploy/migrate"
	"ahonbotto-dx/internal/deploy/release"
	"ahonbotto-dx/internal/storage"
)

// Options identifies the trusted build and directory holding .env and any existing SQLite database.
type Options struct {
	Bundle, Source, Repo, Scope string
}

type settings struct{ Repo, Scope string }

func validScope(scope string) bool {
	id, err := strconv.ParseUint(scope, 10, 64)
	return scope == "global" || err == nil && id > 0 && strconv.FormatUint(id, 10) == scope
}

// Install starts a new service from a private copy of the provided state.
func (m *Manager) Install(ctx context.Context, o Options) (err error) {
	if !validScope(o.Scope) || o.Repo != "" && !release.ValidRepo(o.Repo) {
		return errors.New("invalid scope or GitHub repository")
	}
	if o.Source == "" || !filepath.IsAbs(o.Bundle) {
		return errors.New("specify a bundle and settings directory")
	}
	if err = m.units.Check(ctx); err != nil {
		return err
	}
	lock, err := m.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	entries, err := lock.ReadDir(-1)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("refusing to overwrite an existing deployment at %s", m.root)
	}
	slot, err := os.MkdirTemp(m.root, "release-")
	if err != nil {
		return err
	}
	app := filepath.Join(slot, "app")
	state := m.path("state")
	installed := false
	defer func() {
		if err == nil {
			return
		}
		recovery, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if installed {
			if failure := m.units.Uninstall(recovery); failure != nil {
				err = errors.Join(err, fmt.Errorf("check the service before retrying installation: %w", failure))
				return
			}
		}
		if installed {
			saved, saveErr := os.MkdirTemp(filepath.Dir(m.root), "ahonbotto-recovery-")
			if saveErr == nil {
				saveErr = os.Rename(state, filepath.Join(saved, "state"))
			}
			if saveErr != nil {
				err = errors.Join(err, fmt.Errorf("preserving state in %s: %w", state, saveErr))
				return
			}
			err = fmt.Errorf("failed deployment state preserved at %s: %w", saved, err)
		}
		for _, path := range []string{slot, state, m.path("settings.json"), m.path("current")} {
			err = errors.Join(err, os.RemoveAll(path))
		}
	}()
	if err = copyBundle(o.Bundle, app); err != nil {
		return err
	}
	if err = m.run(ctx, app, slot, "check"); err != nil {
		return err
	}
	source, err := filepath.Abs(o.Source)
	if err != nil {
		return err
	}
	if _, e := os.Lstat(filepath.Join(source, storage.DefaultPath)); errors.Is(e, os.ErrNotExist) {
		if err = os.Mkdir(state, 0700); err != nil {
			return err
		}
		if err = migrate.Environment(filepath.Join(source, ".env"), filepath.Join(state, ".env")); err != nil {
			return err
		}
	} else if e != nil {
		return e
	} else if err = migrate.Prepare(ctx, source, state); err != nil {
		return fmt.Errorf("copy installation data: %w", err)
	}
	data, err := json.Marshal(settings{o.Repo, o.Scope})
	if err != nil {
		return err
	}
	if err = os.WriteFile(m.path("settings.json"), data, 0600); err != nil {
		return err
	}
	if err = os.Symlink(filepath.Join(filepath.Base(slot), "app"), m.path("current")); err != nil {
		return err
	}
	if err = m.units.Install(ctx); err != nil {
		return err
	}
	installed = true
	if err = m.units.Start(ctx); err != nil {
		return err
	}
	return m.run(ctx, app, state, "register", o.Scope)
}
