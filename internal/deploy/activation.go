package deploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"ahonbotto-dx/internal/deploy/migrate"
	"ahonbotto-dx/internal/storage"
)

// Keep the rollback target on disk until the new gateway is ready and its
// commands are registered. An interrupted update is reconciled before fetching.
func (m *Manager) activate(ctx context.Context, cfg settings, slot, current string) (err error) {
	if err = m.units.Active(ctx); err != nil {
		return err
	}
	if err = os.Symlink(current, m.path("pending")); err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		recovery, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if failure := m.recover(recovery, current); failure != nil {
			err = errors.Join(err, fmt.Errorf("rollback incomplete: %w", failure))
		}
	}()
	if err = m.units.Stop(ctx); err != nil {
		return err
	}
	backup := filepath.Join(slot, "sqlite.db")
	state := m.path("state")
	if err = migrate.Snapshot(ctx, filepath.Join(state, storage.DefaultPath), backup); err != nil {
		return fmt.Errorf("backup before upgrade: %w", err)
	}
	if err = os.MkdirAll(m.path("backup"), 0700); err != nil {
		return err
	}
	if err = os.Rename(backup, m.path("backup/sqlite.db")); err != nil {
		return err
	}
	if err = m.switchLink(slot, "current", filepath.Join(filepath.Base(slot), "app")); err != nil {
		return err
	}
	app := filepath.Join(slot, "app")
	if err = m.refresh(ctx, app); err != nil {
		return err
	}
	if err = m.units.Start(ctx); err != nil {
		return err
	}
	if err = m.run(ctx, app, state, "register", cfg.Scope); err != nil {
		return err
	}
	return os.Remove(m.path("pending"))
}

func (m *Manager) recover(ctx context.Context, old string) error {
	current, err := m.target("current")
	if err != nil {
		return err
	}
	if current != old {
		if err = m.units.Stop(ctx); err != nil {
			return err
		}
		dir, err := os.MkdirTemp(m.root, ".recover-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		if err = m.switchLink(dir, "current", old); err != nil {
			return err
		}
	}
	// Retry even after a previous rollback restored the link but failed while
	// reloading systemd. Preserve the database to avoid losing new writes.
	refreshErr := m.refresh(ctx, m.path(old))
	if err = errors.Join(refreshErr, m.units.Start(ctx)); err != nil {
		return err
	}
	return os.Remove(m.path("pending"))
}
