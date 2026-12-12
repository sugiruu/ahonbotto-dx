package audio

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	"ahonbotto-dx/internal/player"
)

func TestEmbeddedClips(t *testing.T) {
	for _, name := range []string{"ayaya.webm", "jeff.webm", "seinfeld.webm", "yee.webm", "yee-xp.webm"} {
		t.Run(name, func(t *testing.T) {
			var backend Backend
			input, err := backend.open(t.Context(), "1", player.Track{Local: name})
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			err = transcode(t.Context(), input, 0, func(packet []byte) error {
				if len(packet) > 1275 || packet[0]&3 != 0 {
					t.Errorf("invalid single-frame packet %x", packet[0])
				}
				count++
				return nil
			})
			if err != nil || count < 2 {
				t.Fatalf("%d frames, error %v", count, err)
			}
		})
	}
}

func TestGain(t *testing.T) {
	encode := func(volume int) []byte {
		t.Helper()
		var b Backend
		f, err := b.open(t.Context(), "1", player.Track{Local: "jeff.webm"})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := transcode(t.Context(), f, volume, func(p []byte) error { _, err := out.Write(p); return err }); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	normal := encode(0)
	if !bytes.Equal(normal, encode(1)) || bytes.Equal(normal, encode(2)) {
		t.Fatal("unexpected volume behavior")
	}
}

func TestCorruptInput(t *testing.T) {
	for _, data := range []string{"", "bad audio"} {
		err := transcode(t.Context(), io.NopCloser(strings.NewReader(data)), 0, func([]byte) error { t.Error("unexpected frame"); return nil })
		if err == nil {
			t.Fatal("accepted corrupt input")
		}
	}
}

func TestCancelBlockedRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, w := io.Pipe()
	defer w.Close()
	done := make(chan error, 1)
	go func() { done <- transcode(ctx, r, 0, func([]byte) error { return nil }) }()
	if _, err := w.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked on stdin")
	}
}

func TestPlaybackContainers(t *testing.T) {
	for _, format := range []string{"flac", "webm", "mp4"} {
		t.Run(format, func(t *testing.T) {
			args := []string{"-v", "error", "-f", "lavfi", "-i", "sine=duration=0.1"}
			if format == "mp4" {
				args = append(args, "-movflags", "frag_keyframe+empty_moov", "-c:a", "aac")
			}
			cmd := exec.CommandContext(t.Context(), "/usr/bin/ffmpeg", append(args, "-f", format, "pipe:1")...)
			cmd.Env = []string{"LANG=C"}
			clip, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			frames := 0
			err = transcode(t.Context(), io.NopCloser(bytes.NewReader(clip)), 1, func([]byte) error { frames++; return nil })
			if format == "flac" {
				if !errors.Is(err, errDecode) || frames != 0 {
					t.Fatalf("unexpected FLAC playback: %d frames, %v", frames, err)
				}
			} else if err != nil || frames == 0 {
				t.Fatalf("%d frames, %v", frames, err)
			}
		})
	}
}
