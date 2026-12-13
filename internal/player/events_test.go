package player

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
)

func TestSessionSnapshotAndReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, a := setup(t, nil)
		voice := func() string { return "a" }
		song, clip := Track{ID: "one"}, Track{Local: "clip"}
		enqueue(t, p, "g", "a", song, 3, nil)
		a.start(t, "a", song)
		enqueue(t, p, "g", "a", clip, 2, nil)
		snapshot := p.Playing("g")
		id := snapshot.SessionID
		want := []QueueEntry{{song, 2}, {clip, 2}}
		if id == "" || snapshot.Queued != 4 || !slices.Equal(snapshot.Upcoming, want) {
			t.Fatalf("snapshot %+v", snapshot)
		}
		snapshot.Upcoming[0].Times = 99
		snapshot.Upcoming[1].Track.Local = "changed"
		if got, err := p.ControlSession("g", voice, id, snapshot.PlayID, Inspect); err != nil || !slices.Equal(got.Upcoming, want) {
			t.Fatalf("inspect %+v %v", got, err)
		}
		if _, err := p.ControlSession("g", func() string { return "b" }, id, snapshot.PlayID, End); !errors.Is(err, ErrChannel) {
			t.Fatal(err)
		}
		if got, err := p.ControlSession("g", voice, id, snapshot.PlayID, Skip); err != nil || got.SessionID != id || got.Upcoming[0].Times != 1 {
			t.Fatalf("skip %+v %v", got, err)
		}
		p.Stop("g", "a")
		enqueue(t, p, "g", "a", song, 1, nil)
		for _, stale := range []string{"", id} {
			for _, action := range []Action{Inspect, TogglePause, ToggleAutoplay, Skip, End} {
				got, err := p.ControlSession("g", voice, stale, snapshot.PlayID, action)
				if !errors.Is(err, ErrIdle) || got.SessionID != "" || got.Current != nil {
					t.Fatalf("stale %s %+v %v", action, got, err)
				}
			}
		}
		if got := p.Playing("g"); got.SessionID == "" || got.SessionID == id || got.Paused || got.Autoplay {
			t.Fatalf("replacement %+v", got)
		}
	})
}

type reportingAudio struct {
	*audio
	frames chan func()
}

func (b reportingAudio) PlayStarted(ctx context.Context, g, c string, tr Track, paused func() bool, started func()) error {
	b.frames <- started
	return b.Play(ctx, g, c, tr, paused)
}

func TestObservedRepeatsAndFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := reportingAudio{&audio{make(chan call, 2), make(chan string, 1)}, make(chan func(), 1)}
		p := New(b, nil)
		defer p.Close(context.Background())
		song, clip := Track{ID: "song"}, Track{Local: "clip"}
		var events []Event
		add := func(track Track, times int) {
			err := p.EnqueueObserved("g", "a", func() string { return "a" }, nil, track, times, nil, func(e Event) {
				state := p.Playing("g")
				if e.Track != track || (e.Kind == Preparing && !state.Loading) || (e.Kind == Started && state.Loading) {
					t.Errorf("event %+v state %+v", e, state)
				}
				events = append(events, e)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		add(song, 2)
		id := p.Playing("g").SessionID
		add(clip, 2)
		add(song, 3)
		first := b.start(t, "a", song)
		if p.Pause("g", "a") {
			t.Fatal("accepted pause before first frame")
		}
		late := <-b.frames
		download := errors.New("download")
		first.end <- download
		second := b.start(t, "a", song)
		late()
		if !p.Playing("g").Loading {
			t.Fatal("stale frame cleared loading")
		}
		start := <-b.frames
		start()
		start()
		second.end <- nil
		last := b.start(t, "a", clip)
		last.end <- errors.Join(ErrTransport, errors.New("write"))
		b.left(t, "g")
		want := []EventKind{Preparing, Failed, Advanced, Preparing, Started, Advanced, Preparing, Failed, Terminated, Failed}
		if len(events) != len(want) {
			t.Fatalf("events %+v", events)
		}
		for i, e := range events {
			if e.Kind != want[i] || e.SessionID != id || (e.Err != nil) != (e.Kind == Failed) {
				t.Fatalf("event %d %+v", i, e)
			}
		}
		if !errors.Is(events[1].Err, download) || !errors.Is(events[7].Err, ErrTransport) || events[9].Err != ErrTransport || events[9].Track != song {
			t.Fatalf("failures %+v", events)
		}
	})
}

func TestObserverEndsBeforeAutoplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		next := Track{ID: "next"}
		release := make(chan struct{})
		p, a := setup(t, lookup(func(context.Context, Track) (Track, error) { <-release; return next, nil }))
		song := Track{ID: "song"}
		var kinds []EventKind
		if err := p.EnqueueObserved("g", "a", func() string { return "a" }, nil, song, 1, new(true), func(e Event) { kinds = append(kinds, e.Kind) }); err != nil {
			t.Fatal(err)
		}
		a.start(t, "a", song).end <- nil
		synctest.Wait()
		if s := p.Playing("g"); !s.Loading || s.Current != nil {
			t.Fatalf("lookup %+v", s)
		}
		close(release)
		a.start(t, "a", next).end <- ErrTransport
		a.left(t, "g")
		if !slices.Equal(kinds, []EventKind{Preparing, Advanced}) {
			t.Fatalf("events %v", kinds)
		}
	})
}

func TestObserverCanStopDuringPreparation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, a := setup(t, nil)
		var kinds []EventKind
		err := p.EnqueueObserved("g", "a", func() string { return "a" }, nil, Track{ID: "song"}, 1, nil, func(e Event) {
			kinds = append(kinds, e.Kind)
			if e.Kind == Preparing {
				p.Stop("g", "a")
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		a.left(t, "g")
		if len(a.starts) != 0 || !slices.Equal(kinds, []EventKind{Preparing, Terminated}) {
			t.Fatalf("events %v", kinds)
		}
	})
}
