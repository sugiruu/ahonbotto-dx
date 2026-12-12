// Package smoke exercises local bot dependencies with synthetic data.
package smoke

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"ahonbotto-dx/internal/markov"
	"ahonbotto-dx/internal/storage"
	transcodecmd "ahonbotto-dx/internal/transcode"
	"ahonbotto-dx/resources"
)

// Check verifies SQLite, Markov learning, embedded resources and FFmpeg offline.
func Check() error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := checkMarkov(ctx); err != nil {
		return fmt.Errorf("Markov/SQLite: %w", err)
	}
	return CheckMedia(ctx)
}

func checkMarkov(ctx context.Context) (err error) {
	dir, err := os.MkdirTemp("", "ahonbotto-smoke-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	db, err := storage.Open(filepath.Join(dir, "sqlite.db"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()

	service := markov.New(db, nil, markov.Config{})
	msg := markov.Message{Guild: "1", Channel: "2", ID: "3", Text: "offline smoke test", Timestamp: 1700000000000}
	chain, err := service.Toggle(ctx, msg.Guild, msg.Channel)
	if err != nil {
		return err
	}
	if !chain.Enabled {
		return errors.New("chain did not enable")
	}
	if _, err := service.Learn(ctx, msg); err != nil {
		return err
	}
	rows, err := db.Sentences(ctx, chain.ID, 2)
	if err != nil {
		return err
	}
	want := []markov.Sentence{{ID: msg.ID, Text: msg.Text, Timestamp: msg.Timestamp}}
	if !slices.Equal(rows, want) {
		return errors.New("learned sentence did not round-trip")
	}
	disabled, err := service.Toggle(ctx, msg.Guild, msg.Channel)
	if err != nil {
		return err
	}
	rows, err = db.Sentences(ctx, chain.ID, 1)
	if err != nil {
		return err
	}
	if disabled.Enabled || len(rows) != 0 {
		return errors.New("chain did not disable and purge learned sentences")
	}
	return nil
}

// CheckMedia verifies the bundled files and runs a clip through the playback
// sandbox. Startup calls it before opening a Discord connection.
func CheckMedia(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	image, err := resources.FS.ReadFile("images/karen.png")
	if err != nil {
		return err
	}
	if _, err := png.Decode(bytes.NewReader(image)); err != nil {
		return fmt.Errorf("karen.png: %w", err)
	}
	for _, name := range []string{"ayaya", "jeff", "seinfeld", "yee", "yee-xp"} {
		path := "audio/" + name + ".webm"
		clip, err := resources.FS.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.HasPrefix(clip, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
			return fmt.Errorf("%s: missing WebM EBML header", path)
		}
		if name == "jeff" {
			if err := transcode(ctx, clip); err != nil {
				return fmt.Errorf("ffmpeg %s: %w", path, err)
			}
		}
	}
	return nil
}

func transcode(ctx context.Context, clip []byte) error {
	cmd := transcodecmd.Command(ctx, 1)
	cmd.Stdin = bytes.NewReader(clip)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return fmt.Errorf("%w: %s", err, bytes.TrimSpace(exit.Stderr))
		}
		return err
	}
	if !bytes.HasPrefix(out, []byte("OggS")) || !bytes.Contains(out, []byte("OpusHead")) {
		return errors.New("missing Ogg Opus output")
	}
	return nil
}
