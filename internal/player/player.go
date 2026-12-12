// Package player serializes playback and voice connection changes per guild.
package player

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Track describes a remote video by ID or an embedded clip by trusted filename.
// Volume is a linear multiplier. Zero selects unity gain.
type Track struct {
	ID, Title, Local string // Local is reserved for trusted embedded filenames.
	Duration         time.Duration
	Volume           int
}

// Backend plays one track at a time per guild. Calls for different guilds may overlap.
type Backend interface {
	// Play blocks until completion or cancellation.
	Play(ctx context.Context, guild, channel string, track Track, paused func() bool) error
	Disconnect(ctx context.Context, guild string) error
}

// Related selects a follow-up track when autoplay exhausts a queue.
type Related interface {
	Related(context.Context, Track) (Track, error)
}

// State is a playback snapshot. Current is nil while looking up a related track
// or when the guild is idle.
type State struct {
	Channel          string
	Current          *Track
	Queued           int // remaining plays, excluding Current
	Paused, Autoplay bool
}

type entry struct {
	track Track
	times int
}

type session struct {
	State
	queue      []entry
	resolving  bool
	cancel     context.CancelFunc
	disconnect bool
}

const (
	maxQueued   = 100
	maxSessions = 32
)

// Player manages one FIFO queue and playback worker per active guild.
// Each guild can have 100 waiting plays, including repeats, in addition
// to the current play. Up to 32 guilds can run concurrently. A worker
// keeps its slot until backend cleanup completes.
// Its methods are safe for concurrent use.
type Player struct {
	backend  Backend
	related  Related
	mu       sync.Mutex
	sessions map[string]*session
	closed   bool
	workers  sync.WaitGroup
}

// New creates a player. A nil related disables automatic track lookup.
func New(backend Backend, related Related) *Player {
	return &Player{backend: backend, related: related, sessions: make(map[string]*session)}
}

var (
	// ErrChannel indicates a missing guild or channel, or a different active channel.
	ErrChannel = errors.New("missing or mismatched voice channel")
	// ErrCapacity indicates that the guild queue or the player session limit is full.
	ErrCapacity = errors.New("playback capacity exceeded")
	// ErrClosed indicates that shutdown has begun and new tracks cannot be queued.
	ErrClosed = errors.New("player closed")
	// ErrTransport indicates a voice connection failure. Backends should
	// wrap it when playback cannot continue with the next track.
	ErrTransport = errors.New("voice transport failed")
)

// Enqueue appends track to the guild queue for the requested number of plays.
// A zero count means one play. Remote tracks inherit autoplay when autoplay
// is nil and otherwise use the supplied value.
// A local clip disables it. Playback begins asynchronously.
func (p *Player) Enqueue(guild, channel string, track Track, times int, autoplay *bool) error {
	return p.EnqueueFrom(guild, channel, func() string { return channel }, track, times, autoplay)
}

// EnqueueFrom verifies the caller is still in the requested channel after
// media resolution. currentVoice runs under the player lock and must only
// read cached state, without blocking on I/O or calling back into Player.
func (p *Player) EnqueueFrom(guild, channel string, currentVoice func() string, track Track, times int, autoplay *bool) error {
	return p.EnqueueChecked(guild, channel, currentVoice, nil, track, times, autoplay)
}

// EnqueueChecked verifies the caller's and bot's cached channels before
// enqueueing. A nil currentBot skips the bot check for trusted callers.
// An empty bot channel is allowed only when starting a session.
// Both callbacks run under the player lock and must only read
// cached state, without I/O or calls back into Player.
func (p *Player) EnqueueChecked(guild, channel string, currentVoice, currentBot func() string, track Track, times int, autoplay *bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	s := p.sessions[guild]
	if guild == "" || channel == "" || currentVoice == nil || currentVoice() != channel {
		return ErrChannel
	}
	active := s != nil && s.Channel != ""
	if active && s.Channel != channel {
		return ErrChannel
	}
	if currentBot != nil {
		if bot := currentBot(); bot != channel && (bot != "" || active) {
			return ErrChannel
		}
	}
	if times == 0 {
		times = 1
	}
	if times < 0 {
		return errors.New("invalid repeat count")
	}
	// Idle sessions and pending lookups start the first play immediately.
	available := maxQueued + 1
	if active && !s.resolving {
		available = maxQueued - s.Queued
	}
	if times > available || (s == nil && len(p.sessions) >= maxSessions) {
		return ErrCapacity
	}
	if s == nil {
		s = &session{}
		p.sessions[guild] = s
		p.workers.Go(func() { p.run(guild, s) })
	}
	s.Channel = channel
	if track.Local != "" {
		s.Autoplay = false
	} else if autoplay != nil {
		s.Autoplay = *autoplay
	}
	s.queue = append(s.queue, entry{track, times})
	s.Queued += times
	if s.Current == nil || s.resolving {
		s.advance(false)
	}
	return nil
}

// VoiceUpdate applies a bot voice transition. An empty current channel means
// the bot disconnected. Joins and transitions from unrelated channels are ignored.
// Deliver events in order. Once a replacement starts in the same channel,
// channel IDs alone cannot distinguish late events from the old connection.
func (p *Player) VoiceUpdate(guild, previous, current string) {
	if previous == "" || previous == current {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[guild]
	if s == nil || s.Channel != previous || s.disconnect {
		return
	}
	if current == "" {
		s.stop()
		return
	}
	s.Channel = current
}

// Playing returns a guild snapshot for trusted callers. Use [Player.Control]
// with [Inspect] for user requests so the snapshot is channel-scoped.
func (p *Player) Playing(guild string) State {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessions[guild].snapshot()
}

// snapshot copies the track while the player lock protects the session.
func (s *session) snapshot() State {
	if s == nil {
		return State{}
	}
	state := s.State
	if s.Current != nil {
		if s.resolving {
			state.Current = nil
		} else {
			copy := *s.Current
			state.Current = &copy
		}
	}
	return state
}

// Action identifies a playback operation on the caller's voice channel.
type Action string

const (
	Inspect        Action = "playing"
	TogglePause    Action = "pause"
	ToggleAutoplay Action = "autoplay"
	Skip           Action = "next"
	End            Action = "stop"
)

var (
	// ErrIdle indicates that the guild has no active playback session.
	ErrIdle = errors.New("no active playback")
	// ErrPause indicates that a clip or pending lookup cannot be paused.
	ErrPause = errors.New("cannot pause current playback")
)

// Control checks membership, applies action and copies the resulting state
// under one lock. Errors never include playback state. currentVoice must
// read only a local cache and must not call back into Player.
func (p *Player) Control(guild string, currentVoice func() string, action Action) (State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[guild]
	if s == nil || s.Channel == "" {
		return State{}, ErrIdle
	}
	if currentVoice == nil || currentVoice() != s.Channel {
		return State{}, ErrChannel
	}
	switch action {
	case Inspect:
	case TogglePause:
		if s.resolving || s.Current.Local != "" {
			return State{}, ErrPause
		}
		s.Paused = !s.Paused
	case ToggleAutoplay:
		s.Autoplay = !s.Autoplay
		if s.resolving {
			s.stop()
		}
	case Skip:
		s.advance(p.related != nil && !s.resolving)
	case End:
		s.stop()
	default:
		return State{}, errors.New("unknown playback action")
	}
	return s.snapshot(), nil
}

func (p *Player) apply(guild, channel string, action Action) bool {
	_, err := p.Control(guild, func() string { return channel }, action)
	return err == nil
}

// Pause reports whether it toggled pause for a remote track in channel.
func (p *Player) Pause(guild, channel string) bool { return p.apply(guild, channel, TogglePause) }

// Autoplay toggles automatic playback. Turning it off during a related-track
// lookup cancels the lookup and ends the session.
func (p *Player) Autoplay(guild, channel string) bool { return p.apply(guild, channel, ToggleAutoplay) }

// Next skips one play, including a repeat, and reports whether channel was active.
func (p *Player) Next(guild, channel string) bool { return p.apply(guild, channel, Skip) }

// Stop clears the queue and schedules disconnection if channel is active.
func (p *Player) Stop(guild, channel string) bool { return p.apply(guild, channel, End) }

func (s *session) stop() {
	if s.cancel != nil {
		s.cancel()
	}
	*s = session{disconnect: true}
}

func (s *session) advance(allowRelated bool) {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.Paused = false
	if s.Queued == 0 {
		if allowRelated && s.Autoplay && s.Current.Local == "" {
			s.resolving = true
			return
		}
		s.stop()
		return
	}
	s.resolving = false
	head := &s.queue[0]
	track := head.track
	s.Current = &track
	s.Queued--
	head.times--
	if head.times == 0 {
		s.queue[0] = entry{}
		s.queue = s.queue[1:]
	}
}

// A worker owns all backend calls for its guild, including disconnects.
// Commands can replace the pending play while a canceled call is returning.
func (p *Player) run(guild string, s *session) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		if s.disconnect {
			p.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := p.backend.Disconnect(ctx, guild)
			cancel()
			if err != nil {
				slog.Warn("disconnect failed", "error_type", fmt.Sprintf("%T", err))
			}
			p.mu.Lock()
			// Until cleanup returns, voice events belong to the old
			// connection even if a replacement targets the same channel.
			s.disconnect = false
			continue
		}
		if s.Current == nil {
			delete(p.sessions, guild)
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		s.cancel = cancel
		current, channel, resolving := s.Current, s.Channel, s.resolving
		p.mu.Unlock()

		var next Track
		var err error
		if resolving {
			next, err = p.related.Related(ctx, *current)
		} else {
			err = p.backend.Play(ctx, guild, channel, *current, func() bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				return s.Current == current && s.Paused
			})
		}
		// Backend errors may include credentials or media URLs. Log only
		// the type and classification, outside the shared player lock.
		transport := false
		if err != nil && ctx.Err() == nil {
			if resolving {
				slog.Warn("related lookup failed", "error_type", fmt.Sprintf("%T", err))
			} else {
				transport = errors.Is(err, ErrTransport)
				slog.Warn("playback failed", "error_type", fmt.Sprintf("%T", err), "transport", transport)
			}
		}
		p.mu.Lock()
		if ctx.Err() != nil { // A command already advanced the session.
			continue
		}
		cancel()
		s.cancel = nil
		if transport {
			s.stop()
			continue
		}
		if !resolving {
			s.advance(err == nil && p.related != nil)
			continue
		}
		if err != nil || next.ID == "" || next.Local != "" {
			s.stop()
			continue
		}
		s.Current = &next
		s.resolving = false
	}
}

// Close cancels all guilds and waits for backend calls to drain.
func (p *Player) Close(ctx context.Context) error {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		for _, s := range p.sessions {
			if s.Channel != "" {
				s.stop()
			}
		}
	}
	p.mu.Unlock()
	done := make(chan struct{})
	go func() { p.workers.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
