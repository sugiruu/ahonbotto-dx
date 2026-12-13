package player

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
)

type call struct {
	ctx     context.Context
	channel string
	track   Track
	paused  func() bool
	end     chan error
}
type audio struct {
	starts chan call
	leaves chan string
}

func (a *audio) Play(ctx context.Context, g, c string, tr Track, paused func() bool) error {
	x := call{ctx, c, tr, paused, make(chan error, 1)}
	a.starts <- x
	select {
	case err := <-x.end:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (a *audio) Disconnect(ctx context.Context, g string) error { a.leaves <- g; return nil }

type lookup func(context.Context, Track) (Track, error)

func (f lookup) Related(ctx context.Context, tr Track) (Track, error) { return f(ctx, tr) }

func setup(t *testing.T, r Related) (*Player, *audio) {
	a := &audio{make(chan call, 10), make(chan string, 10)}
	p := New(a, r)
	t.Cleanup(func() {
		if err := p.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return p, a
}
func enqueue(t *testing.T, p *Player, g, c string, tr Track, n int, auto *bool) {
	t.Helper()
	if err := p.Enqueue(g, c, tr, n, auto); err != nil {
		t.Fatal(err)
	}
}
func (a *audio) start(t *testing.T, c string, tr Track) call {
	t.Helper()
	synctest.Wait()
	select {
	case x := <-a.starts:
		if x.channel != c || x.track != tr {
			t.Fatalf("played %v in %s, wanted %v in %s", x.track, x.channel, tr, c)
		}
		return x
	default:
		t.Fatalf("missing playback of %v", tr)
		return call{}
	}
}
func (a *audio) left(t *testing.T, g string) {
	t.Helper()
	synctest.Wait()
	select {
	case got := <-a.leaves:
		if got != g {
			t.Fatalf("left %s instead of %s", got, g)
		}
	default:
		t.Fatalf("never left %s", g)
	}
}

func TestFIFOControls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, a := setup(t, nil)
		song, other := Track{ID: "a", Title: "First"}, Track{ID: "b"}
		enqueue(t, p, "1", "2", song, 2, new(true))
		x := a.start(t, "2", song)
		enqueue(t, p, "1", "2", other, 0, nil)
		if p.Enqueue("1", "3", other, 1, new(false)) == nil || p.Pause("1", "3") || p.Next("1", "3") || p.Stop("1", "3") || p.Autoplay("1", "3") {
			t.Fatal("foreign channel accepted")
		}
		s := p.Playing("1")
		if s.Channel != "2" || s.Current == nil || *s.Current != song || s.Queued != 2 || !s.Autoplay {
			t.Fatalf("state %+v", s)
		}
		s.Current.Title = "mutated"
		if p.Playing("1").Current.Title != "First" {
			t.Fatal("snapshot aliases player")
		}
		if !p.Pause("1", "2") || !x.paused() || !p.Playing("1").Paused || !p.Pause("1", "2") || x.paused() {
			t.Fatal("pause/resume")
		}
		if !p.Next("1", "2") || x.ctx.Err() == nil {
			t.Fatal("skip did not cancel")
		}
		a.start(t, "2", song).end <- errors.New("bad audio")
		a.start(t, "2", other).end <- nil
		a.left(t, "1")
		if !reflect.DeepEqual(p.Playing("1"), State{}) || p.Autoplay("1", "2") {
			t.Fatal("session not cleared")
		}
	})
}
func TestClipsAndGuildIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, a := setup(t, nil)
		song, clip := Track{ID: "a"}, Track{Local: "yee.webm", Volume: 45}
		enqueue(t, p, "1", "2", song, 1, new(true))
		x := a.start(t, "2", song)
		enqueue(t, p, "1", "2", clip, 1, new(true))
		if p.Playing("1").Autoplay {
			t.Fatal("clip retained autoplay")
		}
		enqueue(t, p, "3", "4", song, 3, new(true))
		y := a.start(t, "4", song)
		if !p.Stop("3", "4") || y.ctx.Err() == nil || x.ctx.Err() != nil {
			t.Fatal("stop leaked across guilds")
		}
		a.left(t, "3")
		x.end <- nil
		z := a.start(t, "2", clip)
		if p.Pause("1", "2") || z.paused() {
			t.Fatal("paused a clip")
		}
		z.end <- nil
		a.left(t, "1")
	})
}

func TestEnqueueDisablesAutoplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, a := setup(t, lookup(func(context.Context, Track) (Track, error) {
			t.Error("unexpected related track lookup")
			return Track{}, nil
		}))
		first, second := Track{ID: "a"}, Track{ID: "b"}
		enqueue(t, p, "1", "2", first, 1, new(true))
		enqueue(t, p, "1", "2", second, 1, new(false))
		a.start(t, "2", first).end <- nil
		a.start(t, "2", second).end <- nil
		a.left(t, "1")
	})
}

func TestAutoplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := Track{ID: "a"}, Track{ID: "b"}
		p, a := setup(t, lookup(func(_ context.Context, tr Track) (Track, error) {
			if tr == first {
				return second, nil
			}
			return Track{}, errors.New("no related tracks")
		}))
		enqueue(t, p, "1", "2", first, 1, nil)
		if !p.Autoplay("1", "2") {
			t.Fatal("toggle failed")
		}
		a.start(t, "2", first).end <- nil
		a.start(t, "2", second).end <- nil
		a.left(t, "1")
	})
}

func TestManualQueueSupersedesRelated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan context.Context, 1)
		release := make(chan struct{})
		p, a := setup(t, lookup(func(ctx context.Context, tr Track) (Track, error) {
			entered <- ctx
			<-release
			return Track{ID: "stale"}, nil
		}))
		song, clip := Track{ID: "a"}, Track{Local: "jeff.webm"}
		enqueue(t, p, "1", "2", song, 1, new(true))
		a.start(t, "2", song).end <- nil
		ctx := <-entered
		enqueue(t, p, "1", "2", clip, 1, nil)
		if ctx.Err() == nil {
			t.Fatal("lookup still active")
		}
		close(release)
		a.start(t, "2", clip).end <- nil
		a.left(t, "1")
	})
}

// delayedAudio returns success even after cancellation, as can happen if
// playback reaches EOF at the same time as a stop command.
type delayedAudio struct {
	*audio
	release chan struct{}
}

func (a *delayedAudio) Play(ctx context.Context, g, c string, tr Track, paused func() bool) error {
	if c == "2" {
		a.starts <- call{ctx: ctx, channel: c, track: tr, paused: paused}
		<-a.release
		return nil
	}
	return a.audio.Play(ctx, g, c, tr, paused)
}

func TestLateCompletionAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &delayedAudio{&audio{make(chan call, 10), make(chan string, 10)}, make(chan struct{})}
		p := New(a, nil)
		defer p.Close(context.Background())
		old, newTrack := Track{ID: "old"}, Track{ID: "new"}
		enqueue(t, p, "1", "2", old, 3, new(true))
		x := a.start(t, "2", old)
		p.Stop("1", "2")
		enqueue(t, p, "1", "3", newTrack, 1, nil)
		synctest.Wait()
		if x.ctx.Err() == nil || len(a.starts) != 0 || len(a.leaves) != 0 {
			t.Error("overlapping backend operations")
		}
		close(a.release)
		a.left(t, "1")
		y := a.start(t, "3", newTrack)
		if !p.Pause("1", "3") || !y.paused() || x.paused() {
			t.Fatal("pause leaked to old playback")
		}
		if s := p.Playing("1"); s.Channel != "3" || s.Queued != 0 || s.Autoplay {
			t.Fatalf("stale state %+v", s)
		}
	})
}

func TestCloseDrainsGuilds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, a := setup(t, nil)
		song := Track{ID: "a"}
		enqueue(t, p, "1", "2", song, 2, nil)
		x := a.start(t, "2", song)
		enqueue(t, p, "3", "4", song, 1, nil)
		y := a.start(t, "4", song)
		if err := p.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		if x.ctx.Err() == nil || y.ctx.Err() == nil || len(a.leaves) != 2 || len(a.starts) != 0 {
			t.Fatal("shutdown did not drain both guilds")
		}
		if err := p.Enqueue("1", "2", song, 1, nil); !errors.Is(err, ErrClosed) {
			t.Fatalf("enqueue after close returned %v", err)
		}
	})
}

type failingDisconnect struct{ *audio }

func (a failingDisconnect) Disconnect(_ context.Context, guild string) error {
	a.leaves <- guild
	return errors.New("secret disconnect detail")
}

func TestFailureLogsAndTransportStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(old)

		a := &audio{make(chan call, 10), make(chan string, 10)}
		p := New(failingDisconnect{a}, lookup(func(context.Context, Track) (Track, error) {
			return Track{}, errors.New("secret related detail")
		}))
		defer p.Close(context.Background())
		const guild, channel = "secret guild", "secret channel"
		song := Track{ID: "secret id", Title: "secret title"}
		enqueue(t, p, guild, channel, song, 2, new(true))
		x := a.start(t, channel, song)
		enqueue(t, p, guild, channel, Track{ID: "queued"}, 1, nil)
		x.end <- fmt.Errorf("secret connection detail: %w", ErrTransport)
		a.left(t, guild)
		if len(a.starts) != 0 || !reflect.DeepEqual(p.Playing(guild), State{}) {
			t.Fatal("transport failure should clear repeats, queue and autoplay")
		}

		enqueue(t, p, guild, channel, song, 2, new(true))
		a.start(t, channel, song).end <- errors.New("secret playback detail")
		a.start(t, channel, song).end <- nil
		a.left(t, guild)

		enqueue(t, p, guild, channel, song, 1, nil)
		a.start(t, channel, song)
		p.Stop(guild, channel)
		a.left(t, guild)
		got := logs.String()
		if strings.Contains(got, "secret") {
			t.Fatal("sensitive data in failure logs")
		}
		for _, want := range []string{"transport=true", "transport=false", "disconnect failed", "related lookup failed", fmt.Sprintf("error_type=%T", errors.New(""))} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in %s", want, got)
			}
		}
		if strings.Count(got, "playback failed") != 2 {
			t.Errorf("expected two playback failures and silent cancellation, got %s", got)
		}
	})
}

func TestControlAuthorizesUnderLock(t *testing.T) {
	p, _ := setup(t, nil)
	enqueue(t, p, "g", "a", Track{ID: "first"}, 2, nil)
	for _, action := range []Action{Inspect, TogglePause, ToggleAutoplay, Skip, End} {
		state, err := p.Control("g", func() string { return "b" }, action)
		if !errors.Is(err, ErrChannel) || !reflect.DeepEqual(state, State{}) {
			t.Fatalf("%s: %+v %v", action, state, err)
		}
	}
	state, err := p.Control("g", func() string {
		if p.mu.TryLock() {
			p.mu.Unlock()
			t.Fatal("session can change during voice check")
		}
		return "a"
	}, TogglePause)
	if err != nil || !state.Paused || state.Current == nil || state.Current.ID != "first" || state.Queued != 1 || state.Autoplay {
		t.Fatalf("%+v %v", state, err)
	}
	state.Current.ID = "modified"
	if p.Playing("g").Current.ID != "first" {
		t.Fatal("control exposed live track")
	}
	if !p.Stop("g", "a") {
		t.Fatal("stop failed")
	}
	enqueue(t, p, "g", "b", Track{ID: "second"}, 1, nil)
	if state.Channel != "a" || p.Playing("g").Current.ID != "second" {
		t.Fatal("snapshot crossed sessions")
	}
	if got, err := p.Control("g", func() string { return "a" }, End); !errors.Is(err, ErrChannel) || !reflect.DeepEqual(got, State{}) || p.Playing("g").Channel != "b" {
		t.Fatalf("stale stop: %+v %v", got, err)
	}
}

func TestConcurrentPauseSnapshots(t *testing.T) {
	p, _ := setup(t, nil)
	enqueue(t, p, "g", "a", Track{ID: "first"}, 1, nil)
	start := make(chan struct{})
	results := make(chan State, 2)
	for range 2 {
		go func() {
			<-start
			state, err := p.Control("g", func() string { return "a" }, TogglePause)
			if err != nil {
				t.Error(err)
			}
			results <- state
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.Paused == second.Paused || p.Playing("g").Paused {
		t.Fatalf("expected one pause and one resume, got %+v and %+v", first, second)
	}
}
