// Package container stages a legacy Docker deployment for migration.
package container

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"ahonbotto-dx/internal/config"
)

var (
	validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	validID   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Snapshot copies legacy/.env and the stopped container's SQLite directory
// into a new private dest. Paths must contain no symlinks or ".." components.
// Before stopping the container, Snapshot validates the staged settings and
// requires Compose service ahonbotto, a project working directory resolving
// to legacy, and exactly one matching DISCORD_TOKEN in the container.
// Only the "no" and "unless-stopped" Docker restart policies are
// supported. On success the caller owns dest and can restart the original
// container with restore after stopping any replacement.
//
// On failure Snapshot removes partial output and attempts to restart the
// container if stop was attempted. A non-nil restore on error allows retrying
// a failed restart.
func Snapshot(ctx context.Context, legacy, name, dest string) (restore func(context.Context) error, err error) {
	if !validName.MatchString(name) || legacy == "" || dest == "" {
		return nil, errors.New("invalid migration arguments")
	}
	// Reject parent traversal before filepath cleans away potential symlinks.
	for _, path := range []string{legacy, dest} {
		if strings.Contains("/"+path+"/", "/../") {
			return nil, errors.New("parent traversal in migration path")
		}
	}
	dest = filepath.Clean(dest)
	source, err := directory(legacy)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	parent, err := directory(filepath.Dir(dest))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	base := filepath.Base(dest)
	if err = parent.Mkdir(base, 0700); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, parent.RemoveAll(base))
		}
	}()
	out, err := parent.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	if err = copyEnv(source, out); err != nil {
		return nil, err
	}
	if err = out.MkdirAll("runtime/db", 0700); err != nil {
		return nil, err
	}

	env, err := out.Open(".env")
	if err != nil {
		return nil, err
	}
	settings, err := config.ReadSettings(env)
	env.Close()
	if err != nil {
		return nil, errors.New("invalid legacy .env settings")
	}

	id, err := inspect(ctx, name, legacy, source, settings["DISCORD_TOKEN"])
	if err != nil {
		return nil, err
	}
	restart := func(c context.Context) error { return run(c, "start", id) }
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = run(ctx, "stop", id); err == nil {
		err = copyDB(ctx, id, out)
	}
	if err == nil {
		return restart, nil
	}

	// A cancelled stop may have reached the daemon even if the CLI failed.
	recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if startErr := restart(recovery); startErr != nil {
		return restart, errors.Join(err, startErr)
	}
	return nil, err
}

// Pin each directory before traversing the next component.
func directory(path string) (*os.Root, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(abs, "/") {
		if part == "" {
			continue
		}
		info, err := root.Lstat(part)
		if err != nil || !info.IsDir() {
			root.Close()
			return nil, errors.New("expected a directory without symlinks")
		}
		next, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		actual, err := next.Stat(".")
		if err != nil || !os.SameFile(info, actual) {
			next.Close()
			return nil, errors.New("migration directory changed")
		}
		root = next
	}
	return root, nil
}

func copyEnv(src, out *os.Root) error {
	info, err := src.Lstat(".env")
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() == 0 {
		return errors.New("expected a nonempty regular legacy .env without links")
	}
	f, err := src.OpenFile(".env", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return errors.New("legacy .env changed")
	}
	return writeFile(out, ".env", f)
}

func writeFile(out *os.Root, name string, r io.Reader) error {
	f, err := out.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Close())
}

func inspect(ctx context.Context, name, legacy string, source *os.Root, token string) (string, error) {
	// Keep credentials out of argv and diagnostics, including JSON errors.
	const format = `{
  "ID":{{json .Id}},
  "Status":{{json .State.Status}},
  "Running":{{json .State.Running}},
  "AutoRemove":{{json .HostConfig.AutoRemove}},
  "Policy":{{json .HostConfig.RestartPolicy.Name}},
  "WorkingDir":{{json .Config.WorkingDir}},
  "Service":{{json (index .Config.Labels "com.docker.compose.service")}},
  "Project":{{json (index .Config.Labels "com.docker.compose.project.working_dir")}},
  "Env":{{json .Config.Env}}
}`
	var b bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", "inspect", "--type", "container", "--format", format, name)
	cmd.Stdout = &b
	if err := cmd.Run(); err != nil {
		return "", errors.Join(ctx.Err(), fmt.Errorf("docker inspect: %w", err))
	}
	var info struct {
		ID, Status, Policy, WorkingDir, Service, Project string
		Running                                          bool
		AutoRemove                                       *bool
		Env                                              []string
	}
	if json.Unmarshal(b.Bytes(), &info) != nil || !validID.MatchString(info.ID) ||
		info.Status != "running" || !info.Running ||
		info.AutoRemove == nil || *info.AutoRemove || info.WorkingDir != "/opt/ahonbotto" {
		return "", errors.New("expected a running, persistent container working in /opt/ahonbotto")
	}
	if info.Policy != "no" && info.Policy != "unless-stopped" {
		return "", errors.New("unsupported Docker restart policy")
	}
	if info.Service != "ahonbotto" || !sameProject(info.Project, legacy, source) {
		return "", errors.New("expected Compose service ahonbotto in the legacy project directory")
	}
	if !matchesToken(info.Env, token) {
		return "", errors.New("expected one container DISCORD_TOKEN matching legacy .env")
	}
	return info.ID, nil
}

// The supplied path was opened without symlinks. Check the resolved label
// against both its absolute path and the directory pinned before copying.
func sameProject(project, legacy string, source *os.Root) bool {
	if !filepath.IsAbs(project) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(project)
	if err != nil {
		return false
	}
	abs, err := filepath.Abs(legacy)
	if err != nil || resolved != abs {
		return false
	}
	pinned, err := source.Stat(".")
	if err != nil {
		return false
	}
	current, err := os.Stat(resolved)
	return err == nil && os.SameFile(pinned, current)
}

func matchesToken(env []string, token string) bool {
	found := false
	for _, entry := range env {
		key, value, set := strings.Cut(entry, "=")
		if key != "DISCORD_TOKEN" {
			continue
		}
		if found || !set || value == "" || value != token {
			return false
		}
		found = true
	}
	return found
}

func run(ctx context.Context, action, id string) error {
	if err := exec.CommandContext(ctx, "docker", action, id).Run(); err != nil {
		return errors.Join(ctx.Err(), fmt.Errorf("docker %s: %w", action, err))
	}
	return nil
}

func copyDB(ctx context.Context, id string, out *os.Root) error {
	// Read the archive ourselves so Docker never extracts links or special files.
	cmd := exec.CommandContext(ctx, "docker", "cp", id+":/opt/ahonbotto/runtime/db", "-")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	err = extract(stdout, out)
	if err == nil {
		_, err = io.Copy(io.Discard, stdout)
	} else {
		cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if err != nil || waitErr != nil {
		return errors.Join(ctx.Err(), errors.New("docker cp failed or returned an unsafe database archive"), waitErr)
	}
	return ctx.Err()
}

func extract(r io.Reader, out *os.Root) error {
	tr := tar.NewReader(r)
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF && found {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir && (h.Name == "db/" || h.Name == "db") {
			continue
		}
		name, ok := strings.CutPrefix(h.Name, "db/")
		if !ok || h.Typeflag != tar.TypeReg || (!validName.MatchString(name) && name != ".gitkeep") {
			return errors.New("invalid database entry")
		}
		if name == "sqlite.db" {
			if h.Size == 0 {
				return errors.New("empty database")
			}
			found = true
		}
		if err = writeFile(out, "runtime/db/"+name, tr); err != nil {
			return err
		}
	}
}
