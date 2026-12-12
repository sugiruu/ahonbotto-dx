package deploy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"ahonbotto-dx/internal/storage"
)

type units struct {
	calls []string
	fail  bool
}

func (u *units) Check(context.Context) error     { return nil }
func (u *units) Install(context.Context) error   { u.calls = append(u.calls, "install"); return nil }
func (u *units) Uninstall(context.Context) error { u.calls = append(u.calls, "uninstall"); return nil }
func (u *units) Start(context.Context) error {
	u.calls = append(u.calls, "start")
	if u.fail {
		u.fail = false
		return errors.New("not ready")
	}
	return nil
}
func (u *units) Stop(context.Context) error          { u.calls = append(u.calls, "stop"); return nil }
func (u *units) EnableUpdates(context.Context) error { u.calls = append(u.calls, "timer"); return nil }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (*Manager, *units, Options) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	src := filepath.Join(home, "bundle")
	old := filepath.Join(home, "legacy")
	must(t, os.Mkdir(old, 0700))
	must(t, os.WriteFile(filepath.Join(old, ".env"), []byte("DISCORD_TOKEN=fake\nIGNORED=never-copy"), 0600))
	db, err := storage.Open(filepath.Join(old, storage.DefaultPath))
	must(t, err)
	_, err = db.Toggle(t.Context(), "11", "22")
	must(t, err)
	must(t, db.Close())
	for _, file := range []string{"bin/ahonbotto", "bin/ahonctl", ".deps/lib/libdave.so"} {
		path := filepath.Join(src, file)
		must(t, os.MkdirAll(filepath.Dir(path), 0700))
		must(t, os.WriteFile(path, []byte("fake"), 0700))
	}
	m, err := New()
	must(t, err)
	u := new(units)
	m.units = u
	m.refresh = func(context.Context, string) error { return nil }
	m.run = func(_ context.Context, app, dir string, args ...string) error {
		if _, err := os.Stat(filepath.Join(app, "bin/ahonbotto")); err != nil {
			return err
		}
		u.calls = append(u.calls, args...)
		return nil
	}
	m.stop = func(context.Context, string, string) (func(context.Context) error, error) {
		u.calls = append(u.calls, "legacy-stop")
		return func(context.Context) error { u.calls = append(u.calls, "legacy-start"); return nil }, nil
	}
	m.fetch = func(_ context.Context, repo, current, dest string) (string, error) {
		if repo != "owner/bot" || current != "local" {
			t.Fatalf("unexpected origin %q %q", repo, current)
		}
		if err := copyBundle(src, dest); err != nil {
			return "", err
		}
		return "v1.2.3", os.WriteFile(filepath.Join(dest, "VERSION"), []byte("v1.2.3"), 0600)
	}
	return m, u, Options{Bundle: src, Legacy: old, Supervisor: "forever", Scope: "42", Repo: "owner/bot"}
}

func TestMigrationAndUpdate(t *testing.T) {
	m, u, o := fixture(t)
	must(t, m.Install(t.Context(), o))
	if !reflect.DeepEqual(u.calls, []string{"check", "legacy-stop", "install", "start", "register", "42"}) {
		t.Fatal(u.calls)
	}
	if err := m.Install(t.Context(), o); err == nil {
		t.Fatal("overwrote state")
	}
	u.calls = nil
	must(t, m.Update(t.Context()))
	if !reflect.DeepEqual(u.calls, []string{"check", "stop", "start", "register", "42"}) {
		t.Fatal(u.calls)
	}
	for _, name := range []string{"current/VERSION", "previous/VERSION", "state/runtime/db/sqlite.db", "backup/sqlite.db"} {
		if _, err := os.Stat(filepath.Join(m.root, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFailedInstallRestoresPreviousSupervisor(t *testing.T) {
	m, u, o := fixture(t)
	u.fail = true
	if err := m.Install(t.Context(), o); err == nil {
		t.Fatal("expected startup failure")
	}
	if !reflect.DeepEqual(u.calls, []string{"check", "legacy-stop", "install", "start", "uninstall", "legacy-start"}) {
		t.Fatal(u.calls)
	}
	must(t, m.Install(t.Context(), o))
}

func TestFailedUpdateRevertsCodeAndRestarts(t *testing.T) {
	m, u, o := fixture(t)
	must(t, m.Install(t.Context(), o))
	u.calls = nil
	u.fail = true
	if err := m.Update(t.Context()); err == nil {
		t.Fatal("expected failed activation")
	}
	if !reflect.DeepEqual(u.calls, []string{"check", "stop", "start", "stop", "start"}) {
		t.Fatal(u.calls)
	}
	b, err := os.ReadFile(filepath.Join(m.root, "current/VERSION"))
	must(t, err)
	if string(b) != "local" {
		t.Fatal(string(b))
	}
}

func TestRefuseBadCandidateBeforeDowntime(t *testing.T) {
	m, u, o := fixture(t)
	must(t, m.Install(t.Context(), o))
	u.calls = nil
	m.run = func(context.Context, string, string, ...string) error { return errors.New("failed check") }
	if err := m.Update(t.Context()); err == nil || len(u.calls) != 0 {
		t.Fatal(err, u.calls)
	}
}

func TestFailedRegistrationPreservesNewData(t *testing.T) {
	m, u, o := fixture(t)
	m.run = func(_ context.Context, app, dir string, args ...string) error {
		if args[0] == "check" {
			return nil
		}
		must(t, os.WriteFile(filepath.Join(dir, "new-write"), []byte("preserved"), 0600))
		return errors.New("registration failed")
	}
	if err := m.Install(t.Context(), o); err == nil {
		t.Fatal("expected registration failure")
	}
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(m.root), "ahonbotto-recovery-*", "state/new-write"))
	must(t, err)
	if len(matches) != 1 || u.calls[len(u.calls)-1] != "legacy-start" {
		t.Fatalf("lost state after registration failure: %v %v", matches, u.calls)
	}
}

type uncertainStop struct{ *units }

func (s uncertainStop) Stop(context.Context) error {
	s.calls = append(s.calls, "stop")
	return context.Canceled
}
func TestCanceledStopRestartsOldService(t *testing.T) {
	m, u, o := fixture(t)
	must(t, m.Install(t.Context(), o))
	m.units = uncertainStop{u}
	u.calls = nil
	if err := m.Update(t.Context()); err == nil || !reflect.DeepEqual(u.calls, []string{"check", "stop", "start"}) {
		t.Fatal(err, u.calls)
	}
}

func (u *units) Active(context.Context) error { return nil }

type inactive struct{ *units }

func (inactive) Active(context.Context) error { return errors.New("inactive") }

func TestInactiveAndInterruptedUpdate(t *testing.T) {
	m, u, o := fixture(t)
	must(t, m.Install(t.Context(), o))
	u.calls = nil
	m.units = inactive{u}
	if err := m.Update(t.Context()); err == nil || len(u.calls) != 0 {
		t.Fatal("touched stopped service", err, u.calls)
	}
	m.units = u
	m.refresh = func(context.Context, string) error { return nil }
	old, err := m.target("current")
	must(t, err)
	slot, err := os.MkdirTemp(m.root, "release-")
	must(t, err)
	must(t, os.Symlink(old, m.path("pending")))
	must(t, m.switchLink(slot, "current", filepath.Join(filepath.Base(slot), "app")))
	m.fetch = func(context.Context, string, string, string) (string, error) {
		t.Fatal("checked releases before reconciliation")
		return "", nil
	}
	must(t, m.Update(t.Context()))
	restored, err := m.target("current")
	if err != nil || restored != old || !reflect.DeepEqual(u.calls, []string{"stop", "start"}) {
		t.Fatal(err, restored, u.calls)
	}
	if _, err := os.Lstat(m.path("pending")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("still pending")
	}
}
