package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type workerDial func(context.Context, string, string) (net.Conn, error)

// Forever 4.0.3 workers speak newline-delimited nssocket JSON. Keep the
// selected connection open so a replacement socket cannot receive the stop.
// The CLI falls back to unrelated selectors even for an absolute path.
func findWorker(ctx context.Context, dir, legacy string, dial workerDial) (selected net.Conn, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil && selected != nil {
			selected.Close()
			selected = nil
		}
	}()
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 || !strings.HasPrefix(entry.Name(), "worker.") || !strings.HasSuffix(entry.Name(), ".sock") {
			continue
		}
		c, e := dial(ctx, "unix", filepath.Join(dir, entry.Name()))
		if errors.Is(e, syscall.ECONNREFUSED) || errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return selected, e
		}
		match, e := identify(ctx, c, legacy)
		if e != nil || !match || selected != nil {
			c.Close()
			if e != nil {
				return selected, e
			}
			if match {
				return selected, errors.New("multiple matching Forever workers")
			}
			continue
		}
		selected = c
	}
	return selected, nil
}

func identify(ctx context.Context, c net.Conn, legacy string) (bool, error) {
	deadline, _ := ctx.Deadline()
	if err := c.SetDeadline(deadline); err != nil {
		return false, err
	}
	if _, err := io.WriteString(c, "[\"data\",null]\n"); err != nil {
		return false, err
	}
	var name string
	var data struct {
		File, SourceDir string
		SpawnWith       struct{ Cwd string }
	}
	// Decode only identity fields. Never log worker environments.
	msg := []any{&name, &data}
	if err := json.NewDecoder(io.LimitReader(c, 4<<20)).Decode(&msg); err != nil || len(msg) != 2 || name != "data" {
		return false, errors.New("invalid Forever worker response")
	}
	if data.SpawnWith.Cwd != legacy || data.SourceDir != "" && data.SourceDir != legacy {
		return false, nil
	}
	return data.File == "dist/index.js" || data.File == "./dist/index.js" || data.File == filepath.Join(legacy, "dist/index.js"), nil
}

func stopForever(ctx context.Context, legacy string) (func(context.Context) error, error) {
	return stopWorker(ctx, legacy, new(net.Dialer).DialContext)
}

func stopWorker(ctx context.Context, legacy string, dial workerDial) (func(context.Context) error, error) {
	launcher := filepath.Join(legacy, "node_modules/.bin/forever")
	if info, e := os.Stat(launcher); e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, errors.New("missing executable project Forever launcher for rollback")
	}
	if _, e := regular(filepath.Join(legacy, "dist/index.js")); e != nil {
		return nil, e
	}
	root := os.Getenv("FOREVER_ROOT")
	if root == "" {
		home, e := os.UserHomeDir()
		if e != nil {
			return nil, e
		}
		root = filepath.Join(home, ".forever")
	}
	if !filepath.IsAbs(root) {
		return nil, errors.New("expected absolute FOREVER_ROOT")
	}
	dir := filepath.Join(root, "sock")
	lookup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	worker, err := findWorker(lookup, dir, legacy, dial)
	if err != nil {
		return nil, err
	}
	if worker == nil {
		return nil, errors.New("no matching Forever worker")
	}
	defer worker.Close()
	restore := func(ctx context.Context) error {
		cmd := exec.CommandContext(ctx, launcher, "start", "-m", "50", "dist/index.js")
		cmd.Dir = legacy
		return cmd.Run()
	}
	if err = lookup.Err(); err != nil {
		return nil, err
	}
	// Once dispatched, wait for the monitor's child-exit acknowledgement
	// independently of caller cancellation. Never start a duplicate on timeout.
	if err = worker.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return nil, err
	}
	_, err = io.WriteString(worker, "[\"stop\",null]\n")
	if err == nil {
		var reply []string
		err = json.NewDecoder(io.LimitReader(worker, 4096)).Decode(&reply)
		if err == nil && (len(reply) != 3 || reply[0] != "stop" || reply[1] != "ok") {
			err = errors.New("Forever stop not acknowledged")
		}
	}
	if err == nil && ctx.Err() == nil {
		return restore, nil
	}
	recovery, finish := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer finish()
	if err != nil {
		other, e := findWorker(recovery, dir, legacy, dial)
		if other != nil {
			other.Close()
		}
		if e != nil || other != nil {
			return nil, errors.Join(ctx.Err(), fmt.Errorf("Forever stop uncertain, check legacy worker: %w", err), e)
		}
	}
	return nil, errors.Join(err, ctx.Err(), restore(recovery))
}
