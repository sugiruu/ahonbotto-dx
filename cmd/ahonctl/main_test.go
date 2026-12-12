package main

import (
	"testing"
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
