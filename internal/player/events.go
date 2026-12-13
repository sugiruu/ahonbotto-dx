package player

import "context"

// EventKind identifies a playback transition.
type EventKind string

const (
	Preparing  EventKind = "preparing"  // The worker is about to start a play.
	Started    EventKind = "started"    // The first media frame was sent.
	Failed     EventKind = "failed"     // Playback returned an error.
	Advanced   EventKind = "advanced"   // Playback moved to another play or lookup.
	Terminated EventKind = "terminated" // The session ended.
)

// Event describes one play of an observed entry. Err is set only for Failed
// and may contain sensitive backend details. Do not log it verbatim.
type Event struct {
	Kind      EventKind
	SessionID string
	Track     Track
	Err       error
}

// StartingBackend extends Backend with first-frame reporting. PlayStarted
// calls started synchronously after sending the first media frame, excluding
// any silence sent while paused or draining.
type StartingBackend interface {
	Backend
	PlayStarted(ctx context.Context, guild, channel string, track Track, paused func() bool, started func()) error
}

type attempt struct {
	observe func(Event)
	id      string
	track   *Track
	end     EventKind
}

func (a *attempt) emit(kind EventKind, err error) {
	if a.observe != nil {
		a.observe(Event{Kind: kind, SessionID: a.id, Track: *a.track, Err: err})
	}
}

func (p *Player) play(ctx context.Context, guild, channel string, s *session, a *attempt) error {
	a.emit(Preparing, nil)
	if err := ctx.Err(); err != nil {
		return err
	}
	paused := func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return s.Current == a.track && s.Paused
	}
	if backend, ok := p.backend.(StartingBackend); ok {
		return backend.PlayStarted(ctx, guild, channel, *a.track, paused, func() {
			p.mu.Lock()
			first := ctx.Err() == nil && s.Current == a.track && s.Loading
			if first {
				s.Loading = false
			}
			p.mu.Unlock()
			if first {
				a.emit(Started, nil)
			}
		})
	}
	return p.backend.Play(ctx, guild, channel, *a.track, paused)
}
