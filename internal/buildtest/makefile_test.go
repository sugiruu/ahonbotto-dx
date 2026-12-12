// Package buildtest runs Makefile recipes offline in disposable workspaces.
package buildtest

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func workspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	makefile, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), makefile, 0600); err != nil {
		t.Fatal(err)
	}
	// Keep the real curl outside the recipe's search path.
	for _, tool := range []string{"mkdir", "chmod", "mktemp", "sha256sum", "mv", "rm"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	const curl = `#!/bin/sh
set -eu
echo called >> calls
while [ "$1" != -o ]; do shift; done
echo "$2" >> paths
printf fixture > "$2"
exit "$CURL_STATUS"
`
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(curl), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func archive(dir, status, sha string) error {
	cmd := exec.Command("make", "SHA="+sha, ".deps/dave.zip")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + dir, "CURL_STATUS=" + status}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

func TestRejectSymlinksBeforeDownload(t *testing.T) {
	for _, name := range []string{".deps", ".deps/include", ".deps/include/dave", ".deps/lib", ".deps/build", ".deps/mod", "bin", ".deps/dave.zip", ".deps/dave.pc", "bin/ahonbotto"} {
		t.Run(name, func(t *testing.T) {
			dir := workspace(t)
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), path); err != nil {
				t.Fatal(err)
			}
			if archive(dir, "1", "invalid") == nil {
				t.Error("accepted symlink")
			}
			if _, err := os.Stat(filepath.Join(dir, "calls")); !os.IsNotExist(err) {
				t.Error("download attempted")
			}
		})
	}
}

func TestArchivePublication(t *testing.T) {
	dir := workspace(t)
	sha := fmt.Sprintf("%x", sha256.Sum256([]byte("fixture")))
	for _, tc := range []struct {
		status, hash string
		success      bool
	}{{"1", sha, false}, {"0", strings.Repeat("0", 64), false}, {"0", sha, true}} {
		err := archive(dir, tc.status, tc.hash)
		if (err == nil) != tc.success {
			t.Fatalf("unexpected archive result: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, ".deps/dave.zip"))
		if tc.success {
			if err != nil || string(data) != "fixture" {
				t.Fatal("missing verified archive")
			}
		} else if !os.IsNotExist(err) {
			t.Fatal("published failed download")
		}
	}
	// A cache hit must still validate directories without invoking curl.
	if err := archive(dir, "1", sha); err != nil {
		t.Fatalf("cache hit failed: %v", err)
	}
	lib := filepath.Join(dir, ".deps/lib")
	if err := os.Rename(lib, lib+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), lib); err != nil {
		t.Fatal(err)
	}
	if archive(dir, "1", sha) == nil {
		t.Error("skipped directory validation on cache hit")
	}
	log, err := os.ReadFile(filepath.Join(dir, "paths"))
	if err != nil {
		t.Fatal(err)
	}
	paths := strings.Fields(string(log))
	seen := map[string]bool{}
	for _, path := range paths {
		if seen[path] {
			t.Error("reused temporary path")
		}
		seen[path] = true
		if _, err := os.Lstat(filepath.Join(dir, path)); !os.IsNotExist(err) {
			t.Error("left temporary file")
		}
	}
	if len(paths) != 3 {
		t.Error("expected three download attempts")
	}
}
