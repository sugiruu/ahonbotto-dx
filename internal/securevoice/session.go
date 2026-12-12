// Package securevoice requires encrypted DAVE media on every voice connection.
package securevoice

import (
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/godave/golibdave"
)

// Options installs a separate fail-closed DAVE session per connection.
func Options() []voice.ManagerConfigOpt {
	return []voice.ManagerConfigOpt{voice.WithDaveSessionCreateFunc(newSession)}
}

func newSession(logger *slog.Logger, id godave.UserID, callbacks godave.Callbacks) godave.Session {
	return &session{inner: golibdave.NewSession(logger, id, callbacks)}
}

var (
	errUnavailable  = errors.New("securevoice: DAVE encryption unavailable")
	errInvalidFrame = errors.New("securevoice: invalid or unprotected DAVE frame")
)

type session struct {
	channel    atomic.Uint64
	mu         sync.Mutex
	inner      godave.Session
	negotiated bool
	rejected   bool
	closed     bool
}

// DisGo holds its gateway lock here. Defer setting the native channel until
// epoch initialization, since native callbacks take that same gateway lock.
func (s *session) SetChannelID(id godave.ChannelID) {
	s.channel.Store(uint64(id))
}

func (s *session) MaxSupportedProtocolVersion() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inner.MaxSupportedProtocolVersion()
}

func (s *session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.inner.Close()
}

func (s *session) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readyLocked()
}

func (s *session) readyLocked() bool {
	return s.negotiated && !s.rejected && !s.closed && s.inner.Ready()
}

func (s *session) MaxEncryptedFrameSize(size int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	return s.inner.MaxEncryptedFrameSize(size)
}

func (s *session) MaxDecryptedFrameSize(id godave.UserID, size int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	return s.inner.MaxDecryptedFrameSize(id, size)
}

// Check readiness under the same lock as the native call. A transition can
// race the sender's earlier Ready check. DisGo sizes output by capacity.
func (s *session) Encrypt(ssrc uint32, frame, out []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.readyLocked() {
		return 0, errUnavailable
	}
	if len(frame) == 0 || cap(out) <= len(frame) {
		return 0, errInvalidFrame
	}
	n, err := s.inner.Encrypt(ssrc, frame, out[:cap(out)])
	if err != nil {
		return 0, err
	}
	// DAVE authentication and framing must add bytes to an Opus packet.
	if n <= len(frame) || n > cap(out) {
		return 0, errInvalidFrame
	}
	return n, nil
}

func (s *session) Decrypt(id godave.UserID, frame, out []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.readyLocked() {
		return 0, errUnavailable
	}
	if len(frame) == 0 || cap(out) < len(frame) {
		return 0, errInvalidFrame
	}
	n, err := s.inner.Decrypt(id, frame, out[:cap(out)])
	if err != nil {
		return 0, err
	}
	// GoDave copies input unchanged for a user without a decryptor.
	if n <= 0 || n >= len(frame) {
		return 0, errInvalidFrame
	}
	return n, nil
}

func (s *session) update(fn func(godave.Session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed && !s.rejected {
		fn(s.inner)
	}
}

// Version zero enables passthrough and even makes native Ready return true.
// Refuse it permanently for this connection, including immediate transitions.
func (s *session) acceptLocked(version uint16) bool {
	if version == 0 || int(version) > s.inner.MaxSupportedProtocolVersion() {
		s.rejected = true
		return false
	}
	return true
}

func (s *session) OnSelectProtocolAck(version uint16) {
	s.update(func(d godave.Session) {
		if s.acceptLocked(version) {
			d.SetChannelID(godave.ChannelID(s.channel.Load()))
			d.OnSelectProtocolAck(version)
			s.negotiated = true
		}
	})
}

func (s *session) OnDavePrepareTransition(id, version uint16) {
	s.update(func(d godave.Session) {
		if s.acceptLocked(version) {
			d.OnDavePrepareTransition(id, version)
		}
	})
}

func (s *session) OnDaveExecuteTransition(id uint16) {
	s.update(func(d godave.Session) { d.OnDaveExecuteTransition(id) })
}

func (s *session) OnDavePrepareEpoch(epoch int, version uint16) {
	s.update(func(d godave.Session) {
		if s.acceptLocked(version) {
			d.SetChannelID(godave.ChannelID(s.channel.Load()))
			d.OnDavePrepareEpoch(epoch, version)
		}
	})
}

func (s *session) AssignSsrcToCodec(ssrc uint32, codec godave.Codec) {
	s.update(func(d godave.Session) { d.AssignSsrcToCodec(ssrc, codec) })
}

func (s *session) AddUser(id godave.UserID) {
	s.update(func(d godave.Session) { d.AddUser(id) })
}

func (s *session) RemoveUser(id godave.UserID) {
	s.update(func(d godave.Session) { d.RemoveUser(id) })
}

func (s *session) OnDaveMLSExternalSenderPackage(data []byte) {
	s.update(func(d godave.Session) { d.OnDaveMLSExternalSenderPackage(data) })
}

func (s *session) OnDaveMLSProposals(data []byte) {
	s.update(func(d godave.Session) { d.OnDaveMLSProposals(data) })
}

func (s *session) OnDaveMLSPrepareCommitTransition(id uint16, data []byte) {
	s.update(func(d godave.Session) { d.OnDaveMLSPrepareCommitTransition(id, data) })
}

func (s *session) OnDaveMLSWelcome(id uint16, data []byte) {
	s.update(func(d godave.Session) { d.OnDaveMLSWelcome(id, data) })
}
