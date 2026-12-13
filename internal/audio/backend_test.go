package audio

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"ahonbotto-dx/internal/player"
	"ahonbotto-dx/resources"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
)

type manager struct {
	voice.Manager
	conn *connection
}

func (m *manager) CreateConn(snowflake.ID) voice.Conn { return m.conn }
func (m *manager) GetConn(snowflake.ID) voice.Conn    { return m.conn }
func (m *manager) RemoveConn(snowflake.ID)            { m.conn = nil }

type session struct {
	godave.Session
	version int
	readyAt time.Time
}

func (s session) MaxSupportedProtocolVersion() int { return s.version }
func (s session) Ready() bool                      { return !time.Now().Before(s.readyAt) }

type sink struct {
	voice.UDPConn
	frames [][]byte
	err    error
}

func (s *sink) Write(b []byte) (int, error) {
	s.frames = append(s.frames, bytes.Clone(b))
	return len(b), s.err
}

type connection struct {
	voice.Conn
	session  session
	sink     sink
	channel  *snowflake.ID
	joins    int
	speaking voice.SpeakingFlags
}

func (c *connection) Open(_ context.Context, id snowflake.ID, _, _ bool) error {
	c.channel = &id
	c.joins++
	return nil
}
func (c *connection) Close(context.Context)    { c.channel = nil }
func (c *connection) ChannelID() *snowflake.ID { return c.channel }
func (c *connection) UDP() voice.UDPConn       { return &c.sink }
func (c *connection) DAVE() godave.Session     { return c.session }
func (c *connection) SetSpeaking(_ context.Context, f voice.SpeakingFlags) error {
	c.speaking = f
	return nil
}

type sourceFunc func(context.Context, string, player.Track) (io.ReadCloser, error)

func (f sourceFunc) Open(ctx context.Context, g string, tr player.Track) (io.ReadCloser, error) {
	return f(ctx, g, tr)
}

func TestPlayback(t *testing.T) {
	c := &connection{session: session{version: 1}}
	remote := 0
	source := sourceFunc(func(_ context.Context, g string, tr player.Track) (io.ReadCloser, error) {
		if g != "1" || tr.ID != "abcdefghijk" {
			t.Fatal("unexpected source request")
		}
		remote++
		return resources.FS.Open("audio/jeff.webm")
	})
	b := New(&bot.Client{VoiceManager: &manager{conn: c}}, source)
	paused := true
	started := 0
	err := b.PlayStarted(t.Context(), "1", "2", player.Track{Local: "jeff.webm"}, func() bool {
		wasPaused := paused
		paused = false
		return wasPaused
	}, func() {
		started++
		if len(c.sink.frames) != 2 || !bytes.Equal(c.sink.frames[0], voice.SilenceAudioFrame) {
			t.Error("expected pause silence followed by first media frame")
		}
	})
	if started != 1 {
		t.Errorf("started %d times", started)
	}
	if err != nil {
		t.Fatal(err)
	}
	frames := c.sink.frames
	if len(frames) <= 5 || c.speaking != voice.SpeakingFlagNone {
		t.Fatal("incomplete playback")
	}
	for _, p := range frames[len(frames)-5:] {
		if !bytes.Equal(p, voice.SilenceAudioFrame) {
			t.Fatal("missing trailing silence")
		}
	}
	c.sink.err = errors.New("write failed")
	if err := b.PlayStarted(t.Context(), "1", "2", player.Track{ID: "abcdefghijk"}, nil, func() { t.Error("failed write reported playback") }); !errors.Is(err, c.sink.err) || !errors.Is(err, player.ErrTransport) {
		t.Fatal(err)
	}
	if c.joins != 1 || remote != 1 || c.speaking != voice.SpeakingFlagNone {
		t.Fatal("connection or source lifecycle")
	}
	if err := b.Disconnect(t.Context(), "1"); err != nil || c.channel != nil {
		t.Fatal("disconnect failed")
	}
}

func TestNoDAVE(t *testing.T) {
	c := &connection{}
	b := New(&bot.Client{VoiceManager: &manager{conn: c}}, nil)
	if err := b.Play(t.Context(), "1", "2", player.Track{Local: "yee.webm"}, nil); err == nil || c.joins != 0 {
		t.Fatal("accepted unsupported DAVE session")
	}
}

func TestWaitAndPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		c := &connection{session: session{version: 1, readyAt: start.Add(20 * time.Millisecond)}}
		s := sender{conn: c, paused: func() bool { return time.Since(start) < 40*time.Millisecond }}
		frame := []byte{1, 2, 3}
		if err := s.write(t.Context(), frame); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != 40*time.Millisecond || len(c.sink.frames) != 2 ||
			!bytes.Equal(c.sink.frames[0], voice.SilenceAudioFrame) || !bytes.Equal(c.sink.frames[1], frame) {
			t.Fatalf("unexpected frames after %v: %x", time.Since(start), c.sink.frames)
		}
	})
}

type corruptSource struct{ invalidated bool }

func (*corruptSource) Open(context.Context, string, player.Track) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewBufferString("broken audio")), nil
}
func (s *corruptSource) Invalidate(_ context.Context, guild string, t player.Track) error {
	s.invalidated = guild == "1" && t.ID == "abcdefghijk"
	return nil
}
func TestCorruptRemoteEviction(t *testing.T) {
	c := &connection{session: session{version: 1}}
	s := new(corruptSource)
	b := New(&bot.Client{VoiceManager: &manager{conn: c}}, s)
	err := b.Play(t.Context(), "1", "2", player.Track{ID: "abcdefghijk"}, nil)
	if !errors.Is(err, errDecode) || !s.invalidated {
		t.Fatal("invalid stream kept", err)
	}
}

func TestRejectUnknownSourceBeforeJoining(t *testing.T) {
	c := &connection{session: session{version: 1}}
	b := New(&bot.Client{VoiceManager: &manager{conn: c}}, sourceFunc(func(context.Context, string, player.Track) (io.ReadCloser, error) {
		t.Error("unexpected remote lookup")
		return nil, errors.New("unexpected lookup")
	}))
	for _, track := range []player.Track{
		{}, {ID: "https://example.org/audio"}, {ID: "unknown"}, {ID: "abcdefghijk", Local: "jeff.webm"},
		{Local: "other.webm"}, {Local: "../jeff.webm"}, {Local: "/etc/jeff.webm"},
	} {
		if err := b.Play(t.Context(), "1", "2", track, nil); err == nil || c.joins != 0 {
			t.Fatalf("accepted %+v or joined voice before validation", track)
		}
	}
}
