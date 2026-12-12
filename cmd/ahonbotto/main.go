// Command ahonbotto explicitly separates offline checks, registration and login.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ahonbotto-dx/internal/config"
	"ahonbotto-dx/internal/discord"
	"ahonbotto-dx/internal/smoke"
	"ahonbotto-dx/internal/voicecheck"
	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/snowflake/v2"
)

const usage = "usage: ahonbotto check | register <global|guild-id> | run"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := execute(ctx, os.Args[1:])
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// execute validates the requested mode before loading secrets or opening a client.
// The offline check never reads the environment file.
func execute(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	var guild snowflake.ID
	switch args[0] {
	case "check":
		if len(args) != 1 {
			return errors.New(usage)
		}
		if err := voicecheck.Check(); err != nil {
			return err
		}
		if err := smoke.Check(); err != nil {
			return err
		}
		fmt.Println("Offline checks passed: SQLite, Markov, embedded media, FFmpeg/Opus and DAVE encryption.")
		return nil
	case "register":
		if len(args) != 2 {
			return errors.New(usage)
		}
		if args[1] != "global" {
			id, err := snowflake.Parse(args[1])
			if err != nil || id == 0 || id.String() != args[1] {
				return errors.New(usage)
			}
			guild = id
		}
	case "run":
		if len(args) != 1 {
			return errors.New(usage)
		}
	default:
		return errors.New(usage)
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if args[0] == "run" {
		return run(ctx, cfg)
	}
	client, err := disgo.New(cfg.Token, bot.WithLogger(sdkLogger(os.Stderr)))
	if err != nil {
		return errors.New("cannot initialize Discord REST client, check DISCORD_TOKEN")
	}
	defer client.Close(context.Background())
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := discord.Register(ctx, client, guild); err != nil {
		return errors.New("command registration failed, check application access and retry")
	}
	fmt.Println("Registered slash commands for", args[1])
	return nil
}

// Managed instances and command registration share the staged credentials,
// even if the user's systemd manager inherited unrelated shell settings.
func loadConfig() (config.Config, error) {
	if os.Getenv("AHONBOTTO_MANAGED") == "1" {
		return config.LoadFile(".env")
	}
	return config.Load(".env")
}
