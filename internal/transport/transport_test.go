package transport

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
)

type fakeGateway struct {
	voice.Gateway
	opens, closes int
	started       chan struct{}
	release       chan struct{}
}

func (f *fakeGateway) Open(ctx context.Context, _ voice.State) error {
	f.opens++
	if f.started != nil {
		close(f.started)
		<-ctx.Done()
		<-f.release // simulate a dial that succeeds despite cancellation
	}
	return nil
}
func (f *fakeGateway) Close() { f.closes++ }

func TestCloseDrainsGatewayOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeGateway{started: make(chan struct{}), release: make(chan struct{})}
		g := &gateway{Gateway: f}
		result := make(chan error, 1)
		go func() { result <- g.Open(t.Context(), voice.State{}) }()
		<-f.started
		done := make(chan struct{})
		go func() { g.Close(); close(done) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("close returned during open")
		default:
		}
		close(f.release)
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		<-done
		if err := g.Open(t.Context(), voice.State{}); !errors.Is(err, context.Canceled) || f.opens != 1 || f.closes != 1 {
			t.Fatal(err, f)
		}
	})
}

func TestJoinLifetime(t *testing.T) {
	for _, success := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		f := new(fakeGateway)
		g := &gateway{Gateway: f}
		c := &connection{Conn: fakeConn{open: func() error {
			if !success {
				cancel()
				return ctx.Err()
			}
			return nil
		}}, gateway: g}
		err := c.Open(ctx, 1, false, true)
		cancel()
		if (err == nil) != success {
			t.Fatal(err)
		}
		err = g.Open(t.Context(), voice.State{})
		if success && (err != nil || f.opens != 1) {
			t.Fatal("successful join lost reconnect", err)
		}
		if !success && (!errors.Is(err, context.Canceled) || f.opens != 0) {
			t.Fatal("late open reached gateway", err)
		}
	}
}

type fakeConn struct {
	voice.Conn
	open func() error
}

func (f fakeConn) Open(context.Context, snowflake.ID, bool, bool) error { return f.open() }

type fakeUDP struct {
	voice.UDPConn
	writes, closes  int
	generation, key int
	fail            bool
}

func (f *fakeUDP) Open(context.Context, string, int, uint32) (string, int, error) {
	if f.fail {
		return "", 0, net.ErrClosed
	}
	f.generation++
	return "local", 1, nil
}
func (f *fakeUDP) Close() error { f.closes++; return nil }
func (f *fakeUDP) SetSecretKey(voice.EncryptionMode, []byte) error {
	if f.fail {
		return net.ErrClosed
	}
	f.key = f.generation
	return nil
}
func (f *fakeUDP) Write(p []byte) (int, error) {
	if f.key != f.generation {
		return 0, errors.New("stale key")
	}
	f.writes++
	return len(p), nil
}

func TestUDPReconnect(t *testing.T) {
	f := new(fakeUDP)
	u := &udp{UDPConn: f}
	blocked := func() {
		t.Helper()
		before := f.writes
		if n, err := u.Write([]byte{1}); n != 0 || err == nil || f.writes != before {
			t.Fatal("unkeyed write reached UDP", err)
		}
	}
	open := func() {
		t.Helper()
		if _, _, err := u.Open(t.Context(), "", 1, 1); err != nil {
			t.Fatal(err)
		}
	}
	key := func() error { return u.SetSecretKey(voice.EncryptionModeAEADAES256GCMRTPSize, make([]byte, 32)) }
	blocked()
	open()
	blocked()
	if err := key(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if _, err := u.Write([]byte{1}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if f.writes != 16 {
		t.Fatal(f.writes)
	}
	open()
	if f.closes != 1 {
		t.Fatal("old socket leaked")
	}
	blocked()
	if err := key(); err != nil {
		t.Fatal(err)
	}
	f.fail = true
	if key() == nil {
		t.Fatal("expected key failure")
	}
	blocked()
	if _, _, err := u.Open(t.Context(), "", 1, 2); err == nil || f.closes != 3 {
		t.Fatal(err, f.closes)
	}
	blocked()
	f.fail = false
	open()
	if err := key(); err != nil {
		t.Fatal(err)
	}
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	blocked()
}

func TestOptionsPerConnection(t *testing.T) {
	opts := append(Options(), voice.WithDaveSessionCreateFunc(func(*slog.Logger, godave.UserID, godave.Callbacks) godave.Session { return &testSession{} }))
	manager := voice.NewManager(func(ctx context.Context, _ snowflake.ID, _ *snowflake.ID, _, _ bool) error { return ctx.Err() }, 1, opts...)
	a, b := manager.CreateConn(2), manager.CreateConn(3)
	if _, ok := a.UDP().(*udp); !ok || a.UDP() == b.UDP() {
		t.Fatal("missing per-connection UDP wrapper")
	}
	if _, ok := a.Gateway().(*gateway); !ok || a.Gateway() == b.Gateway() {
		t.Fatal("missing per-connection gateway wrapper")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.Open(ctx, 4, false, true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if !a.Gateway().(*gateway).closed || b.Gateway().(*gateway).closed {
		t.Fatal("incorrect cancellation scope")
	}
	a.Close(t.Context())
	if manager.GetConn(2) != nil {
		t.Fatal("closed connection retained")
	}
	b.Close(t.Context())
}

type testSession struct{ godave.Session }

func (*testSession) Close() error { return nil }

func TestGatewayLateSuccessAfterTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := &fakeGateway{started: make(chan struct{}), release: make(chan struct{})}
	g := &gateway{Gateway: f}
	go func() { <-f.started; cancel(); close(f.release) }()
	if err := g.Open(ctx, voice.State{}); !errors.Is(err, context.Canceled) || f.closes != 1 {
		t.Fatalf("late socket survived: %v, closes=%d", err, f.closes)
	}
}

func TestWritesDuringReconnect(t *testing.T) {
	u := &udp{UDPConn: new(fakeUDP)}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 1000 {
			if _, err := u.Write([]byte{1}); err != nil && !errors.Is(err, net.ErrClosed) {
				t.Error(err)
			}
		}
	})
	for range 100 {
		if _, _, err := u.Open(t.Context(), "", 1, 1); err != nil {
			t.Fatal(err)
		}
		if err := u.SetSecretKey(voice.EncryptionModeAEADAES256GCMRTPSize, make([]byte, 32)); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
}
