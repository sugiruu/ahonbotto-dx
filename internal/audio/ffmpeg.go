package audio

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	transcodecmd "ahonbotto-dx/internal/transcode"
)

var errDecode = errors.New("invalid audio stream")

// transcode owns input. Closing it also unblocks the stdin copy goroutine
// when playback stops while a remote read is pending.
func transcode(ctx context.Context, input io.ReadCloser, volume int, send func([]byte) error) error {
	return transcodeWithTimeout(ctx, input, volume, send, 30*time.Second)
}

func transcodeWithTimeout(ctx context.Context, input io.ReadCloser, volume int, send func([]byte) error, stall time.Duration) (result error) {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	var started *exec.Cmd
	defer func() {
		if result != nil {
			cancel()
		}
		shutdownErr := shutdown(started, input)
		if ctx.Err() != nil {
			result = ctx.Err()
		} else if result == nil {
			result = shutdownErr
		}
	}()
	if volume < 0 || volume > 100 {
		return errors.New("invalid audio volume")
	}
	if volume == 0 {
		volume = 1
	}

	cmd := transcodecmd.Command(child, volume)
	cmd.Stdin = input
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	started = cmd
	// Interrupt reads even if a descendant still holds the write end.
	stop := context.AfterFunc(child, func() { out.Close() })
	defer stop()

	// Only complete audio frames count as progress. A blocked input, silent
	// decoder or trickle of partial pages all exhaust the same budget.
	// The sender holds a frame throughout a pause, outside the read budget.
	timer := time.AfterFunc(stall, func() { out.Close() })
	var sendErr error
	readErr := readPackets(bufio.NewReader(out), func(packet []byte) error {
		if !timer.Stop() {
			return context.DeadlineExceeded
		}
		if sendErr = send(packet); sendErr != nil {
			return sendErr
		}
		timer.Reset(stall)
		return nil
	})
	expired := !timer.Stop()
	if sendErr != nil {
		return sendErr
	}
	if expired {
		return errors.Join(errDecode, context.DeadlineExceeded)
	}
	if readErr != nil {
		return errors.Join(errDecode, readErr)
	}
	return nil
}

// Wait reaps the child before joining os/exec's stdin copier. Neither that
// copier nor an arbitrary ReadCloser is guaranteed to honor cancellation.
// Bound their combined grace period, including after a clean Ogg EOS.
func shutdown(cmd *exec.Cmd, input io.Closer) error {
	closed := make(chan error, 1)
	go func() { closed <- input.Close() }()
	waited := make(chan error, 1)
	if cmd != nil {
		go func() { waited <- cmd.Wait() }()
	} else {
		waited = nil
	}
	deadline := time.After(2 * time.Second)
	var closeErr, waitErr error
	for closed != nil || waited != nil {
		select {
		case closeErr = <-closed:
			closed = nil
		case waitErr = <-waited:
			waited = nil
		case <-deadline:
			return errors.Join(errDecode, errors.New("ffmpeg shutdown timed out"))
		}
	}
	if waitErr != nil {
		return errors.Join(errDecode, fmt.Errorf("ffmpeg: %w", waitErr))
	}
	return closeErr
}

// readPackets consumes FFmpeg's single-stream Ogg Opus output. Each lacing
// value below 255 terminates a packet, even across page boundaries.
func readPackets(r io.Reader, send func([]byte) error) error {
	var header [27]byte
	var lace [255]byte
	// FFmpeg emits a family-zero stereo header and strips source metadata.
	// Keep a separate budget for encoder tags and one 20 ms voice frame.
	const maxTags = 4096
	var storage [maxTags]byte
	packet := storage[:0]
	count := 0
	for header[5]&4 == 0 { // end-of-stream flag
		if _, err := io.ReadFull(r, header[:]); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return fmt.Errorf("incomplete Ogg output: %w", err)
		}
		if string(header[:4]) != "OggS" || header[4] != 0 {
			return errors.New("invalid Ogg page")
		}
		segments := lace[:header[26]]
		if _, err := io.ReadFull(r, segments); err != nil {
			return err
		}
		for _, size := range segments {
			n := len(packet)
			limit := 1275
			switch count {
			case 0:
				limit = 19
			case 1:
				limit = maxTags
			}
			if int(size) > limit-n {
				return errors.New("oversized Ogg packet")
			}
			packet = packet[:n+int(size)]
			if _, err := io.ReadFull(r, packet[n:]); err != nil {
				return err
			}
			if size == 255 {
				continue
			}
			switch count {
			case 0:
				if len(packet) < 19 || string(packet[:8]) != "OpusHead" || packet[9] != 2 {
					return errors.New("expected stereo Opus")
				}
			case 1:
				if len(packet) < 8 || string(packet[:8]) != "OpusTags" {
					return errors.New("missing Opus tags")
				}
			default:
				if len(packet) == 0 {
					return errors.New("empty Opus packet")
				}
				if err := send(packet); err != nil {
					return err
				}
			}
			count++
			packet = packet[:0]
		}
	}
	if count <= 2 || len(packet) != 0 {
		return errors.New("incomplete Opus stream")
	}
	return nil
}
