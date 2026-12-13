package player

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
	"testing/synctest"
)

func TestVoiceMoveRebindsControlsAndNextPlay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, a := setup(t, nil)
		song := Track{ID: "song"}
		enqueue(t, p, "g", "a", song, 2, new(true))
		x := a.start(t, "a", song)
		p.Pause("g", "a")
		p.VoiceUpdate("g", "a", "b")
		p.VoiceUpdate("g", "a", "")
		p.VoiceUpdate("g", "", "a")
		p.VoiceUpdate("g", "b", "b")
		if s := p.Playing("g"); s.Channel != "b" || s.Queued != 1 || !s.Autoplay || !x.paused() || x.ctx.Err() != nil {
			t.Fatalf("move changed playback: %+v", s)
		}
		if p.Stop("g", "a") || !p.Pause("g", "b") || x.paused() {
			t.Fatal("controls did not follow bot")
		}
		x.end <- nil
		y := a.start(t, "b", song)
		enqueue(t, p, "g", "b", song, 3, nil)
		p.VoiceUpdate("g", "b", "")
		if y.ctx.Err() == nil || !reflect.DeepEqual(p.Playing("g"), State{}) {
			t.Fatal("disconnect did not cancel and clear")
		}
		a.left(t, "g")
		if len(a.starts) != 0 {
			t.Fatal("queued playback survived disconnect")
		}
	})
}

func TestVoiceDisconnectDuringLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan context.Context, 1)
		p, a := setup(t, lookup(func(ctx context.Context, _ Track) (Track, error) {
			started <- ctx
			<-ctx.Done()
			return Track{ID: "late"}, nil
		}))
		song := Track{ID: "song"}
		enqueue(t, p, "g", "a", song, 1, new(true))
		a.start(t, "a", song).end <- nil
		ctx := <-started
		p.VoiceUpdate("g", "a", "b")
		p.VoiceUpdate("g", "b", "")
		if ctx.Err() == nil {
			t.Fatal("lookup survived disconnect")
		}
		a.left(t, "g")
		if len(a.starts) != 0 || !reflect.DeepEqual(p.Playing("g"), State{}) {
			t.Fatal("lookup revived playback")
		}
	})
}

type leavingAudio struct {
	*audio
	release chan struct{}
}

func (a leavingAudio) Disconnect(ctx context.Context, g string) error {
	a.leaves <- g
	<-a.release
	return nil
}

func TestOldVoiceEventsWhileReplacingSameChannel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := leavingAudio{&audio{make(chan call, 2), make(chan string, 2)}, make(chan struct{})}
		p := New(a, nil)
		defer p.Close(context.Background())
		song := Track{ID: "old"}
		enqueue(t, p, "g", "a", song, 1, nil)
		a.start(t, "a", song)
		p.Stop("g", "a")
		a.left(t, "g")
		next := Track{ID: "new"}
		enqueue(t, p, "g", "a", next, 1, nil)
		p.VoiceUpdate("g", "a", "b")
		p.VoiceUpdate("g", "a", "")
		close(a.release)
		a.start(t, "a", next)
		p.VoiceUpdate("g", "a", "")
		a.left(t, "g")
	})
}

func TestEnqueueCheckedBotCache(t *testing.T) {
	p, _ := setup(t, nil)
	bot := "b"
	check := func() string {
		if p.mu.TryLock() {
			p.mu.Unlock()
			t.Fatal("bot cache read outside lock")
		}
		return bot
	}
	add := func() error {
		return p.EnqueueChecked("g", "a", func() string { return "a" }, check, Track{ID: "x"}, 1, nil)
	}
	if err := add(); !errors.Is(err, ErrChannel) || !reflect.DeepEqual(p.Playing("g"), State{}) {
		t.Fatalf("foreign bot: %v", err)
	}
	bot = ""
	if err := add(); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{"", "b"} {
		bot = ch
		if err := add(); !errors.Is(err, ErrChannel) || p.Playing("g").Queued != 0 {
			t.Fatalf("active bot %q: %v", ch, err)
		}
	}
	bot = "a"
	if err := add(); err != nil {
		t.Fatal(err)
	}
	if err := p.EnqueueFrom("g", "a", func() string { return "a" }, Track{ID: "trusted"}, 1, nil); err != nil {
		t.Fatal(err)
	}
}

func TestQueueCapacityCountsWaitingRepeats(t *testing.T) {
	p, _ := setup(t, nil)
	song := Track{ID: "song"}
	if err := p.Enqueue("g", "a", song, 102, nil); !errors.Is(err, ErrCapacity) || !reflect.DeepEqual(p.Playing("g"), State{}) {
		t.Fatalf("oversized first enqueue: %v", err)
	}
	enqueue(t, p, "g", "a", song, 100, new(true))
	enqueue(t, p, "g", "a", song, 0, nil)
	for _, n := range []int{0, math.MaxInt} {
		if err := p.Enqueue("g", "a", Track{Local: "clip"}, n, nil); !errors.Is(err, ErrCapacity) {
			t.Fatalf("overflow: %v", err)
		}
	}
	if s := p.Playing("g"); s.Queued != 100 || !s.Autoplay {
		t.Fatalf("rejection mutated session: %+v", s)
	}
	enqueue(t, p, "other", "b", song, 101, nil)
	p.Next("g", "a")
	enqueue(t, p, "g", "a", song, 1, nil)
}

func TestSessionCapacityReclaimedAfterDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &audio{make(chan call, 40), make(chan string, 40)}
		p := New(a, nil)
		defer p.Close(context.Background())
		song := Track{ID: "song"}
		for i := range 32 {
			enqueue(t, p, fmt.Sprint(i), "a", song, 1, nil)
		}
		if err := p.Enqueue("extra", "b", song, 1, nil); !errors.Is(err, ErrCapacity) {
			t.Fatalf("extra guild: %v", err)
		}
		enqueue(t, p, "0", "a", song, 1, nil)
		p.Stop("0", "a")
		a.left(t, "0")
		enqueue(t, p, "extra", "b", song, 1, nil)
	})
}
