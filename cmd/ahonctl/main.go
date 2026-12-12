// Command ahonctl installs, migrates and updates the bot as a systemd user service.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"ahonbotto-dx/internal/deploy"
	"ahonbotto-dx/internal/deploy/release"
	"ahonbotto-dx/internal/deploy/service"
)

const usage = `usage: ahonctl install [--env FILE] [--scope global|GUILD] [--repo OWNER/NAME]
       ahonctl migrate --legacy DIR [--supervisor forever|systemd:UNIT|docker:NAME|stopped] [--scope global|GUILD] [--repo OWNER/NAME]
       ahonctl update | auto-update`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := execute(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func execute(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "--help" || args[0] == "help" {
		fmt.Println(usage)
		return nil
	}
	if os.Geteuid() == 0 {
		return errors.New("run ahonctl as the unprivileged bot user")
	}
	m, err := deploy.New()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	switch args[0] {
	case "refresh-units":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return (service.Manager{}).Refresh(ctx)
	case "update", "auto-update":
		if len(args) != 1 {
			return errors.New(usage)
		}
		if args[0] == "update" {
			if err = m.Update(ctx); err != nil {
				return err
			}
			fmt.Println("Release check complete.")
			return nil
		}
		if err = m.EnableUpdates(ctx); err != nil {
			return err
		}
		fmt.Println("Daily signed updates enabled.")
		return nil
	case "install", "migrate":
		o, err := options(ctx, args)
		if err != nil {
			return err
		}
		if err = m.Install(ctx, o); err != nil {
			return err
		}
		fmt.Println("Service ready. Manage with systemctl --user status ahonbotto.service.")
		if o.Repo == "" {
			fmt.Println("Updates are off. Set Repo in ~/.local/share/ahonbotto-dx/settings.json to a trusted GitHub owner/name.")
		}
		return nil
	default:
		return errors.New(usage)
	}
}

func options(ctx context.Context, args []string) (deploy.Options, error) {
	var o deploy.Options
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.StringVar(&o.Repo, "repo", "", "trusted GitHub repository")
	f.StringVar(&o.Scope, "scope", "global", "command registration scope")
	if args[0] == "migrate" {
		f.StringVar(&o.Legacy, "legacy", "", "TypeScript installation")
		f.StringVar(&o.Supervisor, "supervisor", "forever", "legacy supervisor")
	} else {
		f.StringVar(&o.Env, "env", ".env", "bot configuration")
	}
	if err := f.Parse(args[1:]); err != nil {
		return o, err
	}
	if f.NArg() != 0 || o.Legacy == "" && o.Env == "" {
		return o, errors.New(usage)
	}
	exe, err := os.Executable()
	if err != nil {
		return o, err
	}
	o.Bundle = filepath.Dir(filepath.Dir(exe))
	if o.Repo == "" {
		if _, err := os.Lstat(filepath.Join(o.Bundle, ".git")); err != nil {
			return o, nil
		}
		cmd := exec.CommandContext(ctx, "git", "-C", o.Bundle, "config", "--local", "--get", "remote.origin.url")
		if raw, e := cmd.Output(); e == nil {
			o.Repo = repository(strings.TrimSpace(string(raw)))
		}
	}
	return o, nil
}

// repository accepts ordinary GitHub remotes without retaining credentials.
func repository(raw string) string {
	for _, prefix := range []string{"git@github.com:", "https://github.com/", "ssh://git@github.com/"} {
		if repo, ok := strings.CutPrefix(raw, prefix); ok {
			repo = strings.TrimSuffix(repo, ".git")
			if release.ValidRepo(repo) {
				return repo
			}
		}
	}
	return ""
}
