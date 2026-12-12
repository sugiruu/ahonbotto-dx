package transport

import (
	"context"
	"errors"
	"iter"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	botgateway "github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
)

func testManager(update voice.StateUpdateFunc) voice.Manager {
	opts := append(Options(), voice.WithDaveSessionCreateFunc(func(*slog.Logger, godave.UserID, godave.Callbacks) godave.Session { return &testSession{} }))
	return voice.NewManager(update, 1, opts...)
}

func TestStaleSessionUpdates(t *testing.T) {
	for _, remote := range []bool{false, true} {
		joins, leaves := 0, 0
		manager := testManager(func(_ context.Context, _ snowflake.ID, ch *snowflake.ID, _, _ bool) error {
			if ch == nil {
				leaves++
				return nil
			}
			joins++
			return errors.New("unexpected join")
		})
		old := manager.CreateConn(2).(*connection)
		wantLeaves := 1
		if remote {
			var event botgateway.EventVoiceStateUpdate
			event.UserID, event.GuildID = 1, 2
			manager.HandleVoiceStateUpdate(event)
			wantLeaves = 0
		} else {
			old.Close(t.Context())
		}
		next := manager.CreateConn(2)
		// handleGatewayClose calls the underlying SDK Open and then Close on failure.
		if err := old.Conn.Open(t.Context(), 3, false, true); !errors.Is(err, context.Canceled) {
			t.Errorf("stale reopen: %v", err)
		}
		old.Conn.Close(t.Context())
		if joins != 0 || leaves != wantLeaves || next == old || manager.GetConn(2) != next {
			t.Errorf("remote=%v: joins=%d leaves=%d, want 0 and %d", remote, joins, leaves, wantLeaves)
		}
		next.Close(t.Context())
	}
}

func TestCloseCancelsFreshSessionUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		finished := false
		manager := testManager(func(ctx context.Context, _ snowflake.ID, ch *snowflake.ID, _, _ bool) error {
			if ch == nil {
				if !finished {
					t.Error("leave overtook reconnect")
				}
				return ctx.Err()
			}
			close(started)
			<-ctx.Done()
			finished = true
			return ctx.Err()
		})
		c := manager.CreateConn(2).(*connection)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- c.Conn.Open(ctx, 3, false, true) }()
		<-started
		c.Close(t.Context())
		if err := <-result; !errors.Is(err, context.Canceled) || ctx.Err() != nil {
			t.Fatalf("reopen returned %v, parent %v", err, ctx.Err())
		}
	})
}

type snapshotManager struct {
	voice.Manager
	iterating bool
}

func (m *snapshotManager) Close(context.Context) { panic("unsafe SDK Close called") }

func (m *snapshotManager) Conns() iter.Seq[voice.Conn] {
	return func(yield func(voice.Conn) bool) {
		m.iterating = true
		defer func() { m.iterating = false }()
		m.Manager.Conns()(yield)
	}
}

func TestGuardClosesSnapshot(t *testing.T) {
	m := new(snapshotManager)
	var leaves int
	m.Manager = testManager(func(ctx context.Context, _ snowflake.ID, ch *snowflake.ID, _, _ bool) error {
		if m.iterating {
			t.Fatal("close during locked iteration")
		}
		if ctx != t.Context() || ch != nil {
			t.Fatal("unexpected voice update")
		}
		leaves++
		return nil
	})
	guarded := Guard(m)
	guarded.CreateConn(2)
	guarded.CreateConn(3)
	guarded.Close(t.Context())
	guarded.Close(t.Context())
	if leaves != 2 || m.GetConn(2) != nil || m.GetConn(3) != nil {
		t.Fatalf("expected both connections removed, got %d leaves", leaves)
	}
}

func TestFailedJoinAllowsOnlyCleanup(t *testing.T) {
	failure := errors.New("join failed")
	joins, leaves := 0, 0
	manager := testManager(func(_ context.Context, guild snowflake.ID, ch *snowflake.ID, mute, deaf bool) error {
		if ch == nil {
			leaves++
			return nil
		}
		if guild != 2 || *ch != 3 || mute || !deaf {
			t.Fatal("join arguments changed")
		}
		joins++
		return failure
	})
	c := manager.CreateConn(2).(*connection)
	if err := c.Open(t.Context(), 3, false, true); !errors.Is(err, failure) {
		t.Fatalf("initial join: %v", err)
	}
	if err := c.Conn.Open(t.Context(), 3, false, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("retry after failed join: %v", err)
	}
	c.Close(t.Context())
	c.Conn.Close(t.Context())
	if joins != 1 || leaves != 1 {
		t.Fatalf("got %d joins and %d leaves, want one each", joins, leaves)
	}
}
