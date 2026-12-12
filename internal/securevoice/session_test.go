package securevoice

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
)

type callbacks struct {
	godave.Callbacks
	packages int
}

func (c *callbacks) SendMLSKeyPackage(p []byte) error {
	if len(p) > 0 {
		c.packages++
	}
	return nil
}

func assertBlocked(t *testing.T, s godave.Session) {
	t.Helper()
	if s.Ready() {
		t.Fatal("unexpectedly ready")
	}
	frame := []byte{1, 2, 3}
	out := make([]byte, 128)
	if n, err := s.Encrypt(7, frame, out); n != 0 || !errors.Is(err, errUnavailable) {
		t.Fatalf("encrypt returned %d, %v", n, err)
	}
	if n, err := s.Decrypt("2", frame, out); n != 0 || !errors.Is(err, errUnavailable) {
		t.Fatalf("decrypt returned %d, %v", n, err)
	}
	if !bytes.Equal(out, make([]byte, len(out))) {
		t.Fatal("blocked session wrote media")
	}
}

func TestManagerOptions(t *testing.T) {
	m := voice.NewManager(nil, 1, Options()...)
	first := m.CreateConn(10).DAVE()
	second := m.CreateConn(20).DAVE()
	defer first.Close()
	defer second.Close()
	if first == second || first.MaxSupportedProtocolVersion() < 1 {
		t.Fatal("expected distinct DAVE sessions")
	}
	assertBlocked(t, first)
	first.OnSelectProtocolAck(0)
	assertBlocked(t, first)
	assertBlocked(t, second)
}

func TestNativeHandshake(t *testing.T) {
	cb := new(callbacks)
	s := newSession(slog.New(slog.DiscardHandler), "1", cb)
	defer s.Close()
	s.SetChannelID(123)
	s.AssignSsrcToCodec(7, godave.CodecOpus)
	s.OnSelectProtocolAck(1)
	if cb.packages != 1 {
		t.Fatal("missing native MLS key package")
	}
	assertBlocked(t, s)
	s.OnDavePrepareTransition(5, 0)
	s.OnDaveExecuteTransition(5)
	assertBlocked(t, s)
}

// Model a backend that reports ready even before negotiation. Unimplemented
// callbacks panic if the wrapper forwards a rejected protocol event.
type backend struct {
	godave.Session
	ready       bool
	channel     godave.ChannelID
	pending     uint16
	closed      int
	passthrough bool
	failure     error
}

func (*backend) MaxSupportedProtocolVersion() int   { return 1 }
func (b *backend) Ready() bool                      { return b.ready }
func (b *backend) Close() error                     { b.closed++; return nil }
func (b *backend) SetChannelID(id godave.ChannelID) { b.channel = id }
func (*backend) OnSelectProtocolAck(v uint16) {
	if v != 1 {
		panic("invalid ack")
	}
}
func (b *backend) OnDavePrepareTransition(id, v uint16) {
	if v != 1 {
		panic("invalid transition")
	}
	b.pending = id
	b.ready = false
}
func (b *backend) OnDaveExecuteTransition(id uint16) {
	if id == b.pending {
		b.ready = true
	}
}
func (b *backend) Encrypt(_ uint32, p, out []byte) (int, error) {
	if !b.ready {
		panic("encrypted during transition")
	}
	if b.passthrough {
		return copy(out, p), nil
	}
	out[0] = 42
	return 1 + copy(out[1:], p), b.failure
}
func (b *backend) Decrypt(_ godave.UserID, p, out []byte) (int, error) {
	if !b.ready {
		panic("decrypted during transition")
	}
	if b.passthrough {
		return copy(out, p), nil
	}
	return copy(out, p[1:]), b.failure
}

func TestRejectProtocol(t *testing.T) {
	for name, reject := range map[string]func(godave.Session){
		"ack":         func(s godave.Session) { s.OnSelectProtocolAck(0) },
		"immediate":   func(s godave.Session) { s.OnDavePrepareTransition(0, 0) },
		"pending":     func(s godave.Session) { s.OnDavePrepareTransition(5, 0) },
		"epoch":       func(s godave.Session) { s.OnDavePrepareEpoch(1, 0) },
		"unsupported": func(s godave.Session) { s.OnSelectProtocolAck(2) },
	} {
		t.Run(name, func(t *testing.T) {
			s := &session{inner: &backend{ready: true}}
			assertBlocked(t, s)
			s.OnSelectProtocolAck(1)
			if !s.Ready() {
				t.Fatal("expected active session")
			}
			reject(s)
			assertBlocked(t, s)
			s.OnDaveExecuteTransition(5)
			s.OnSelectProtocolAck(1)
			assertBlocked(t, s)
		})
	}
}

func TestMediaLifecycle(t *testing.T) {
	b := &backend{}
	s := &session{inner: b}
	s.SetChannelID(99)
	s.OnSelectProtocolAck(1)
	if b.channel != 99 {
		t.Fatal("missing channel")
	}
	assertBlocked(t, s)
	s.OnDavePrepareTransition(3, 1)
	s.OnDaveExecuteTransition(2)
	assertBlocked(t, s)
	s.OnDaveExecuteTransition(3)
	p := []byte{1, 2, 3}
	out := make([]byte, 0, 128)
	n, err := s.Encrypt(7, p, out)
	if err != nil || n != 4 {
		t.Fatalf("encrypt returned %d, %v", n, err)
	}
	plain := make([]byte, 0, 128)
	n, err = s.Decrypt("2", out[:n], plain)
	if err != nil || !bytes.Equal(plain[:n], p) {
		t.Fatalf("decrypt returned %d, %v", n, err)
	}
	for _, input := range [][]byte{nil, p} {
		if n, err = s.Encrypt(7, input, nil); err == nil || n != 0 {
			t.Fatal("invalid encrypt accepted")
		}
		if n, err = s.Decrypt("2", input, nil); err == nil || n != 0 {
			t.Fatal("invalid decrypt accepted")
		}
	}
	b.failure = errors.New("native failure")
	for _, want := range []error{b.failure, errInvalidFrame} {
		if n, err = s.Encrypt(7, p, out); n != 0 || !errors.Is(err, want) {
			t.Fatalf("encrypt returned %d, %v", n, err)
		}
		if n, err = s.Decrypt("2", p, out); n != 0 || !errors.Is(err, want) {
			t.Fatalf("decrypt returned %d, %v", n, err)
		}
		b.passthrough = true
	}
	s.Close()
	s.Close()
	if b.closed != 1 {
		t.Fatal("duplicate close")
	}
	assertBlocked(t, s)
}

func TestConcurrentMediaAndTransitions(t *testing.T) {
	s := &session{inner: &backend{ready: true}}
	s.OnSelectProtocolAck(1)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			out := make([]byte, 128)
			for range 500 {
				s.Ready()
				s.Encrypt(7, []byte{1, 2}, out)
				s.Decrypt("2", []byte{42, 1, 2}, out)
			}
		})
	}
	for range 500 {
		s.OnDavePrepareTransition(5, 1)
		s.OnDaveExecuteTransition(5)
	}
	s.OnDavePrepareTransition(5, 0)
	wg.Wait()
	assertBlocked(t, s)
}

type events struct {
	backend
	calls []string
}

func (e *events) AddUser(id godave.UserID)    { e.calls = append(e.calls, "add "+string(id)) }
func (e *events) RemoveUser(id godave.UserID) { e.calls = append(e.calls, "remove "+string(id)) }
func (e *events) OnDavePrepareEpoch(epoch int, v uint16) {
	if epoch != 1 || v != 1 {
		panic("unexpected epoch")
	}
	e.calls = append(e.calls, "epoch")
}
func (e *events) OnDaveMLSExternalSenderPackage(p []byte) {
	e.calls = append(e.calls, "sender "+string(p))
}
func (e *events) OnDaveMLSProposals(p []byte) { e.calls = append(e.calls, "proposals "+string(p)) }
func (e *events) OnDaveMLSPrepareCommitTransition(id uint16, p []byte) {
	if id != 5 {
		panic("unexpected commit ID")
	}
	e.calls = append(e.calls, "commit "+string(p))
}
func (e *events) OnDaveMLSWelcome(id uint16, p []byte) {
	if id != 6 {
		panic("unexpected welcome ID")
	}
	e.calls = append(e.calls, "welcome "+string(p))
}

func TestForwardEventsUntilRejection(t *testing.T) {
	e := new(events)
	s := &session{inner: e}
	s.OnSelectProtocolAck(1)
	s.SetChannelID(42)
	send := func() {
		s.OnDavePrepareEpoch(1, 1)
		s.AddUser("2")
		s.OnDaveMLSExternalSenderPackage([]byte("a"))
		s.OnDaveMLSProposals([]byte("b"))
		s.OnDaveMLSPrepareCommitTransition(5, []byte("c"))
		s.OnDaveMLSWelcome(6, []byte("d"))
		s.RemoveUser("2")
	}
	send()
	s.OnDavePrepareTransition(7, 0)
	send()
	want := []string{"epoch", "add 2", "sender a", "proposals b", "commit c", "welcome d", "remove 2"}
	if e.channel != 42 || !slices.Equal(e.calls, want) {
		t.Fatalf("channel %d, events %q", e.channel, e.calls)
	}
}

func TestNativeBufferSizes(t *testing.T) {
	s := newSession(slog.New(slog.DiscardHandler), "1", new(callbacks))
	if s.MaxEncryptedFrameSize(128) <= 128 || s.MaxDecryptedFrameSize("2", 128) != 128 {
		t.Fatal("unexpected native sizes")
	}
	s.Close()
	if s.MaxEncryptedFrameSize(128) != 0 || s.MaxDecryptedFrameSize("2", 128) != 0 {
		t.Fatal("closed session advertised buffers")
	}
}
