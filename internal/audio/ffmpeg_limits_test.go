package audio

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"ahonbotto-dx/internal/player"
)

func oggPage(flags byte, lace, data []byte) []byte {
	h := make([]byte, 27)
	copy(h, "OggS")
	h[5], h[26] = flags, byte(len(lace))
	return append(append(h, lace...), data...)
}

func TestPacketLimitsBeforeRead(t *testing.T) {
	head := make([]byte, 19)
	copy(head, "OpusHead")
	head[9] = 2
	first := oggPage(2, []byte{19}, head)
	headers := append(first, oggPage(0, []byte{8}, []byte("OpusTags"))...)
	for _, tc := range []struct {
		name   string
		prefix []byte
		full   int
		extra  byte
	}{
		{"head", nil, 0, 20}, {"tags", first, 16, 17}, {"frame", headers, 5, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stream bytes.Buffer
			stream.Write(tc.prefix)
			for range tc.full {
				stream.Write(oggPage(0, []byte{255}, make([]byte, 255)))
			}
			stream.Write(oggPage(5, []byte{tc.extra}, []byte{42}))
			err := readPackets(&stream, func([]byte) error { t.Fatal("sent oversized packet"); return nil })
			if err == nil || stream.Len() != 1 {
				t.Fatalf("read oversized payload: remaining=%d err=%v", stream.Len(), err)
			}
		})
	}
	data := append(headers, oggPage(0, bytes.Repeat([]byte{255}, 5), make([]byte, 1275))...)
	data = append(data, oggPage(5, []byte{0}, nil)...)
	n := 0
	err := readPackets(bytes.NewReader(data), func(p []byte) error { n = len(p); return nil })
	if err != nil || n != 1275 {
		t.Fatalf("boundary frame: %d %v", n, err)
	}
}

type stuckInput struct{ reading, release chan struct{} }

func (s stuckInput) Read([]byte) (int, error) { close(s.reading); <-s.release; return 0, io.EOF }
func (s stuckInput) Close() error             { <-s.release; return nil }

func TestBoundedCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	input := stuckInput{make(chan struct{}), make(chan struct{})}
	defer close(input.release)
	done := make(chan error, 1)
	go func() { done <- transcode(ctx, input, 1, func([]byte) error { return nil }) }()
	select {
	case <-input.reading:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("no input read")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown waited on uncooperative input")
	}
}

func TestOutputWatchdog(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	input, w := io.Pipe()
	defer w.Close()
	err := transcodeWithTimeout(ctx, input, 1, func([]byte) error { return nil }, 150*time.Millisecond)
	if !errors.Is(err, errDecode) || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("stalled input: %v, parent: %v", err, ctx.Err())
	}
	if _, err := w.Write([]byte("closed")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

func TestWatchdogExcludesPausedSend(t *testing.T) {
	var b Backend
	input, err := b.open(t.Context(), "1", player.Track{Local: "jeff.webm"})
	if err != nil {
		t.Fatal(err)
	}
	frames := 0
	err = transcodeWithTimeout(t.Context(), input, 1, func([]byte) error {
		frames++
		if frames == 1 {
			time.Sleep(750 * time.Millisecond)
		}
		return nil
	}, 500*time.Millisecond)
	if err != nil || frames < 2 {
		t.Fatalf("resume: %d frames, %v", frames, err)
	}
}
