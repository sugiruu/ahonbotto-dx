package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ahonbotto-dx/internal/deploy/container"
	"ahonbotto-dx/internal/deploy/migrate"
	"ahonbotto-dx/internal/deploy/release"
)

// Options selects either a legacy project with its supervisor or a new
// installation using a configuration file. Bundle points to a trusted build.
type Options struct {
	Bundle, Legacy, Supervisor, Env, Repo, Scope string
}

type settings struct{ Repo, Scope string }

func validScope(scope string) bool {
	id, err := strconv.ParseUint(scope, 10, 64)
	return scope == "global" || err == nil && id > 0 && strconv.FormatUint(id, 10) == scope
}

// Install checks the bundle before stopping the legacy bot. If cutover fails,
// stop the new service before restoring the old supervisor.
func (m *Manager) Install(ctx context.Context, o Options) (err error) {
	if !validScope(o.Scope) || o.Repo != "" && !release.ValidRepo(o.Repo) {
		return errors.New("invalid scope or GitHub repository")
	}
	if (o.Legacy == "") == (o.Env == "") || !filepath.IsAbs(o.Bundle) {
		return errors.New("specify a bundle and exactly one legacy project or environment file")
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
	var restore func(context.Context) error
	defer func() {
		if err == nil {
			return
		}
		recovery, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if installed {
			if failure := m.units.Uninstall(recovery); failure != nil {
				err = errors.Join(err, fmt.Errorf("check both services before restarting the legacy bot: %w", failure))
				return
			}
		}
		if restore != nil {
			err = errors.Join(err, restore(recovery))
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
	if o.Legacy != "" {
		src, e := filepath.Abs(o.Legacy)
		if e != nil {
			return e
		}
		if name, ok := strings.CutPrefix(o.Supervisor, "docker:"); ok {
			temp := filepath.Join(slot, "legacy")
			restore, err = container.Snapshot(ctx, src, name, temp)
			if err != nil {
				return err
			}
			defer os.RemoveAll(temp)
			src = temp
		} else {
			restore, err = m.stop(ctx, src, o.Supervisor)
			if err != nil {
				return err
			}
		}
		if err = migrate.Prepare(ctx, src, state); err != nil {
			return fmt.Errorf("copy legacy state: %w", err)
		}
	} else {
		if err = os.Mkdir(state, 0700); err != nil {
			return err
		}
		if err = migrate.Environment(o.Env, filepath.Join(state, ".env")); err != nil {
			return err
		}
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
