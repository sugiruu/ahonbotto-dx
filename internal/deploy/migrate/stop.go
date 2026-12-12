package migrate

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Stop quiesces the legacy bot for migration. "stopped" is the caller's
// attestation. "forever" uses the project's Forever 4.0.3 installation and
// standard start:forever options. "systemd:<unit>" names one user service.
// On success call restore with a fresh context only if cutover fails.
func Stop(ctx context.Context, legacy, supervisor string) (restore func(context.Context) error, err error) {
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(legacy) {
		return nil, errors.New("expected absolute legacy directory")
	}
	switch supervisor {
	case "stopped":
		return func(context.Context) error { return nil }, nil
	case "forever":
		return stopForever(ctx, legacy)
	}
	unit, ok := strings.CutPrefix(supervisor, "systemd:")
	if !ok || !serviceName.MatchString(unit) {
		return nil, errors.New("expected stopped, forever or systemd:<user service>")
	}
	if !strings.HasSuffix(unit, ".service") {
		unit += ".service"
	}
	return stopService(ctx, legacy, unit)
}

var serviceName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.@:-]*$`)

func stopService(ctx context.Context, legacy, unit string) (func(context.Context) error, error) {
	out, err := exec.CommandContext(ctx, "systemctl", "--user", "show", "--property=LoadState,ActiveState,UnitFileState,WorkingDirectory,ExecStart", unit).Output()
	if err != nil {
		return nil, fmt.Errorf("inspect user service: %w", err)
	}
	state := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		key, value, _ := strings.Cut(line, "=")
		state[key] = value
	}
	if state["WorkingDirectory"] != legacy || !legacyCommand(legacy, state["ExecStart"]) {
		return nil, errors.New("user service must run the legacy dist/index.js in its project directory")
	}
	active, enabled := state["ActiveState"] == "active", state["UnitFileState"] == "enabled"
	if state["LoadState"] != "loaded" || (!active && state["ActiveState"] != "inactive") || (!enabled && state["UnitFileState"] != "disabled") {
		return nil, errors.New("expected a loaded, enabled or disabled user service in a stable state")
	}
	run := func(ctx context.Context, action string) error {
		if err := exec.CommandContext(ctx, "systemctl", "--user", action, unit).Run(); err != nil {
			return fmt.Errorf("%s user service: %w", action, err)
		}
		return nil
	}
	restore := func(ctx context.Context) error {
		var err error
		if enabled {
			err = run(ctx, "enable")
		}
		if active {
			err = errors.Join(err, run(ctx, "start"))
		}
		return err
	}
	if enabled {
		err = run(ctx, "disable")
	}
	if err == nil {
		err = run(ctx, "stop")
	}
	if err != nil {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return nil, errors.Join(err, restore(rollback))
	}
	return restore, nil
}

// Accept only a direct entry point or Node with the script as its first
// argument. A shell command or a reference in an unrelated argument is unsafe.
func legacyCommand(dir, command string) bool {
	if strings.Count(command, "argv[]=") != 1 {
		return false
	}
	prefix, args, ok := strings.Cut(command, " ; argv[]=")
	if !ok || !strings.HasPrefix(prefix, "{ path=") {
		return false
	}
	exe := strings.TrimPrefix(prefix, "{ path=")
	args, _, ok = strings.Cut(args, " ;")
	if !ok || !filepath.IsAbs(exe) {
		return false
	}
	script := filepath.Join(dir, "dist/index.js")
	if exe == script {
		return args == script
	}
	if filepath.Base(exe) != "node" && filepath.Base(exe) != "nodejs" {
		return false
	}
	first, arg, ok := strings.Cut(args, " ")
	return ok && (first == exe || first == filepath.Base(exe)) && (arg == script || arg == "dist/index.js" || arg == "./dist/index.js")
}
