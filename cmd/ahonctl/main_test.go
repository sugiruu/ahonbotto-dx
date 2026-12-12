package main

import (
	"os"
	"path/filepath"
	"testing"

	"ahonbotto-dx/internal/config"
	"ahonbotto-dx/internal/storage"
)

func TestRepository(t *testing.T) {
	for raw, want := range map[string]string{
		"git@github.com:Owner/DX.git":             "Owner/DX",
		"https://github.com/owner/repo.git":       "owner/repo",
		"ssh://git@github.com/user/bot":           "user/bot",
		"https://github.com.evil.example/a/b":     "",
		"https://token@github.com/owner/repo.git": "",
		"file:///dev/null":                        "",
	} {
		if got := repository(raw); got != want {
			t.Errorf("unexpected repository %q", got)
		}
	}
}

func TestRejectIncompleteCommand(t *testing.T) {
	for _, args := range [][]string{nil, {"install", "--legacy", "folder"}, {"migrate"}, {"migrate", "--legacy", "path", "--env", "file"}, {"update", "--repo", "other/repo"}, {"auto-update", "--now"}, {"bad"}} {
		if err := execute(t.Context(), args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestDataOnlyMigration(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "old")
	dst := filepath.Join(root, "new")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Mkdir(dst, 0700))
	db, err := storage.Open(filepath.Join(src, storage.DefaultPath))
	must(err)
	_, err = db.Toggle(t.Context(), "11", "22")
	must(err)
	must(db.Close())
	must(os.WriteFile(filepath.Join(src, ".env"), []byte("DISCORD_TOKEN=fake\nUNUSED=discard\n"), 0600))
	t.Chdir(dst)
	t.Setenv("HOME", filepath.Join(root, "unused"))
	t.Setenv("PATH", "")
	args := []string{"migrate", "--legacy", "../old"}
	must(execute(t.Context(), args))
	cfg, err := config.LoadFile(".env")
	must(err)
	if cfg.Token != "fake" {
		t.Fatal("bad settings")
	}
	db, err = storage.Open(storage.DefaultPath)
	must(err)
	rows, err := db.Enabled(t.Context())
	must(err)
	must(db.Close())
	if len(rows) != 1 || rows[0].Channel != "22" {
		t.Fatal(rows)
	}
	if err := execute(t.Context(), args); err == nil {
		t.Fatal("existing copy was overwritten")
	}
	if _, err := os.Stat(os.Getenv("HOME")); !os.IsNotExist(err) {
		t.Fatal("migration touched service state")
	}
}
