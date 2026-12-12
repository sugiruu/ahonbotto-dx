package discord

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"ahonbotto-dx/internal/audio"
	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	"ahonbotto-dx/internal/storage"
	"ahonbotto-dx/resources"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
)

type jeffProvider struct {
	media.Provider
	streams int
}

func (*jeffProvider) Resolve(_ context.Context, id string) (player.Track, error) {
	return player.Track{ID: id, Title: "Jeff"}, nil
}

func (p *jeffProvider) Stream(_ context.Context, id string) (io.ReadCloser, error) {
	if id != "abcdefghijk" {
		return nil, fmt.Errorf("unexpected video %q", id)
	}
	p.streams++
	return resources.FS.Open("audio/jeff.webm")
}

type playbackManager struct {
	voice.Manager
	conn *playbackConn
}

func (m playbackManager) CreateConn(id snowflake.ID) voice.Conn {
	m.conn.guild = id
	return m.conn
}

func (m playbackManager) GetConn(id snowflake.ID) voice.Conn {
	if id != m.conn.guild {
		return nil
	}
	return m.conn
}

type playbackSession struct{ godave.Session }

func (playbackSession) MaxSupportedProtocolVersion() int { return 1 }
func (playbackSession) Ready() bool                      { return true }

type playbackSink struct {
	voice.UDPConn
	frames [][]byte
}

func (s *playbackSink) Write(frame []byte) (int, error) {
	s.frames = append(s.frames, bytes.Clone(frame))
	return len(frame), nil
}

type playbackConn struct {
	voice.Conn
	guild        snowflake.ID
	channel      *snowflake.ID
	joins        []snowflake.ID
	sink         playbackSink
	plays        [][][]byte
	closes       int
	disconnected chan struct{}
}

func (c *playbackConn) Open(_ context.Context, channel snowflake.ID, _, _ bool) error {
	c.channel = &channel
	c.joins = append(c.joins, channel)
	return nil
}

func (c *playbackConn) ChannelID() *snowflake.ID { return c.channel }
func (c *playbackConn) DAVE() godave.Session     { return playbackSession{} }
func (c *playbackConn) UDP() voice.UDPConn       { return &c.sink }

func (c *playbackConn) SetSpeaking(_ context.Context, flags voice.SpeakingFlags) error {
	if flags == voice.SpeakingFlagNone {
		c.plays = append(c.plays, c.sink.frames)
		c.sink.frames = nil
	}
	return nil
}

func (c *playbackConn) Close(context.Context) {
	c.channel = nil
	c.closes++
	if c.closes == 1 {
		close(c.disconnected)
	}
}

func TestQueuePlaybackReusesCompletedCache(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "media.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	provider := new(jeffProvider)
	service := media.New(provider, db, filepath.Join(t.TempDir(), "cache"), 0, 0)
	conn := &playbackConn{disconnected: make(chan struct{})}
	client := &bot.Client{VoiceManager: playbackManager{conn: conn}}
	p := player.New(audio.New(client, service), service)
	defer p.Close(context.Background())
	h := Handler{Player: p, Media: service}

	event, api, caches := interactionEvent(t, "22", interactionGuild, `{
		"type":1,"name":"queue","options":[
			{"type":3,"name":"video","value":"abcdefghijk"},
			{"type":4,"name":"times","value":2}
		]}`)
	channel := snowflake.ID(42)
	caches.voice = &channel
	if err := h.Interaction(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	api.content("Na fila · Jeff × 2")

	// Wait for natural disconnect before draining the worker and inspecting its writes.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	select {
	case <-conn.disconnected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for queue to drain and disconnect")
	}
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if conn.guild != 11 || !slices.Equal(conn.joins, []snowflake.ID{42}) || conn.closes != 1 {
		t.Fatalf("guild %d, joins %v, disconnects %d", conn.guild, conn.joins, conn.closes)
	}
	if len(conn.plays) != 2 || provider.streams != 1 {
		t.Fatalf("got %d plays and %d upstream streams, want 2 and 1", len(conn.plays), provider.streams)
	}
	for i, frames := range conn.plays {
		if len(frames) <= 5 || !slices.ContainsFunc(frames, func(frame []byte) bool {
			return len(frame) > 0 && !bytes.Equal(frame, voice.SilenceAudioFrame)
		}) {
			t.Fatalf("play %d missing Opus audio (%d frames)", i+1, len(frames))
		}
		for _, frame := range frames[len(frames)-5:] {
			if !bytes.Equal(frame, voice.SilenceAudioFrame) {
				t.Fatalf("play %d missing trailing silence", i+1)
			}
		}
	}
	keys, err := db.Expired(ctx, time.Now().Add(2*time.Hour).Unix())
	if err != nil || len(keys) != 1 {
		t.Fatalf("expected one released cache entry, got %v, err %v", keys, err)
	}
	if complete, err := db.Complete(ctx, keys[0]); err != nil || !complete {
		t.Fatalf("cache complete = %t, err %v", complete, err)
	}
}
