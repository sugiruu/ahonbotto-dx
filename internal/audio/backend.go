// Package audio streams embedded clips and remote tracks through DisGo voice.
package audio

import (
	"context"
	"errors"
	"io"
	"time"

	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
)

// Source opens remote audio for a guild. The caller owns the returned stream.
type Source interface {
	Open(context.Context, string, player.Track) (io.ReadCloser, error)
}

type invalidator interface {
	Invalidate(context.Context, string, player.Track) error
}

// Backend relies on player serializing Play and Disconnect per guild.
type Backend struct {
	manager voice.Manager
	source  Source
}

// New uses client's voice manager for playback and source for remote tracks.
func New(client *bot.Client, source Source) *Backend {
	return &Backend{manager: client.VoiceManager, source: source}
}

// Disconnect leaves the guild's voice channel if a connection exists.
func (b *Backend) Disconnect(ctx context.Context, guild string) error {
	id, err := snowflake.Parse(guild)
	if err != nil || id == 0 {
		return errors.New("invalid guild ID")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.manager == nil {
		return errors.New("voice manager unavailable")
	}
	if conn := b.manager.GetConn(id); conn != nil {
		conn.Close(ctx)
	}
	return ctx.Err()
}

// Play joins channel and streams one track until completion or cancellation.
// It sends silence while paused and keeps the connection open for the next track.
// Call [Backend.Disconnect] when the guild queue drains.
func (b *Backend) Play(ctx context.Context, guild, channel string, track player.Track, paused func() bool) error {
	return b.PlayStarted(ctx, guild, channel, track, paused, nil)
}

// PlayStarted implements [player.StartingBackend]. A nil callback disables
// first-frame reporting.
func (b *Backend) PlayStarted(ctx context.Context, guild, channel string, track player.Track, paused func() bool, started func()) error {
	id, err := snowflake.Parse(guild)
	if err != nil || id == 0 {
		return errors.New("invalid guild ID")
	}
	ch, err := snowflake.Parse(channel)
	if err != nil || ch == 0 {
		return errors.New("invalid channel ID")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.manager == nil {
		return errors.New("voice manager unavailable")
	}
	if !validSource(track) {
		return media.ErrVideo
	}
	conn := b.manager.CreateConn(id)
	if conn.DAVE() == nil || conn.DAVE().MaxSupportedProtocolVersion() <= 0 {
		b.manager.RemoveConn(id)
		return errors.Join(player.ErrTransport, errors.New("voice requires DAVE"))
	}
	if current := conn.ChannelID(); current == nil || *current != ch {
		join, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = conn.Open(join, ch, false, true)
		cancel()
		if err != nil {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer stop()
			conn.Close(cleanup)
			return errors.Join(player.ErrTransport, err)
		}
	}
	input, err := b.open(ctx, guild, track)
	if err != nil {
		return err
	}

	s := sender{conn: conn, paused: paused}
	defer func() {
		if s.speaking {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer stop()
			conn.SetSpeaking(cleanup, voice.SpeakingFlagNone)
		}
	}()
	err = transcode(ctx, input, track.Volume, func(frame []byte) error {
		if err := s.write(ctx, frame); err != nil {
			return errors.Join(player.ErrTransport, err)
		}
		if started != nil {
			started()
			started = nil
		}
		return nil
	})
	if err != nil {
		if cache, ok := b.source.(invalidator); ok && track.Local == "" && errors.Is(err, errDecode) && ctx.Err() == nil {
			return errors.Join(err, cache.Invalidate(ctx, guild, track))
		}
		return err
	}
	for range 5 {
		if err := s.write(ctx, voice.SilenceAudioFrame); err != nil {
			return errors.Join(player.ErrTransport, err)
		}
	}
	return nil
}

type sender struct {
	conn     voice.Conn
	paused   func() bool
	speaking bool
	next     time.Time
}

// DisGo's UDP writer handles DAVE and transport encryption. Pace writes
// here so transport errors reach Play and pause holds the current packet.
func (s *sender) write(ctx context.Context, frame []byte) error {
	var waiting time.Time
	for {
		if delay := time.Until(s.next); delay > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		const interval = voice.OpusFrameSizeMs * time.Millisecond
		if !s.conn.DAVE().Ready() {
			if waiting.IsZero() {
				waiting = time.Now()
			}
			if time.Since(waiting) > 30*time.Second {
				return errors.New("DAVE session not ready")
			}
			s.next = time.Now().Add(interval)
			continue
		}
		waiting = time.Time{}
		if !s.speaking {
			start, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := s.conn.SetSpeaking(start, voice.SpeakingFlagMicrophone)
			cancel()
			if err != nil {
				return err
			}
			s.speaking = true
			continue
		}
		if time.Since(s.next) > interval {
			s.next = time.Now()
		}
		s.next = s.next.Add(interval)
		if s.paused != nil && s.paused() {
			if _, err := s.conn.UDP().Write(voice.SilenceAudioFrame); err != nil {
				return err
			}
			continue
		}
		_, err := s.conn.UDP().Write(frame)
		return err
	}
}
