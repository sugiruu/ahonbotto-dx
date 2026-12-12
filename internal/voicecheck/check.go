// Package voicecheck exercises the native DAVE backend entirely in memory.
package voicecheck

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"

	"ahonbotto-dx/internal/securevoice"
	"ahonbotto-dx/internal/transport"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/godave/libdave"
	"github.com/disgoorg/snowflake/v2"
)

type peerCallbacks struct {
	keyPackage []byte
	ready      uint16
}

func (p *peerCallbacks) SendMLSKeyPackage(b []byte) error { p.keyPackage = b; return nil }
func (*peerCallbacks) SendMLSCommitWelcome([]byte) error  { return errors.New("unexpected commit") }
func (p *peerCallbacks) SendReadyForTransition(id uint16) error {
	p.ready = id
	return nil
}
func (*peerCallbacks) SendInvalidCommitWelcome(uint16) error { return errors.New("invalid commit") }

// Check verifies DAVE protocol v1 support and a synthetic Opus round trip.
// It also exchanges encrypted frames with a second MLS member and checks
// that a protocol downgrade disables media on the production connection.
func Check() error {
	return check(append(securevoice.Options(), transport.Options()...))
}

// DisGo exports the option functions but keeps their config types private.
// Infer those types to decorate the configured factory without replacing it.
func configured[T any, O ~func(*T)](opts []O) *T {
	var cfg T
	for _, opt := range opts {
		opt(&cfg)
	}
	return &cfg
}

func check(opts []voice.ManagerConfigOpt) error {
	var cb peerCallbacks
	managerConfig := configured(opts)
	factory := configured(managerConfig.ConnOpts).DaveSessionCreate
	if factory == nil {
		return errors.New("missing DAVE session factory")
	}
	// Only redirect outbound MLS messages. Manager and connection construction
	// still run through both production options. Never call Open.
	opts = append(opts, voice.WithDaveSessionCreateFunc(func(logger *slog.Logger, id godave.UserID, _ godave.Callbacks) godave.Session {
		return factory(logger, id, &cb)
	}))
	manager := voice.NewManager(func(context.Context, snowflake.ID, *snowflake.ID, bool, bool) error { return nil }, 2, opts...)
	manager = transport.Guard(manager)
	defer manager.Close(context.Background())
	conn := manager.CreateConn(1)
	if n, err := conn.UDP().Write([]byte{0xf8, 0xff, 0xfe}); n != 0 || !errors.Is(err, net.ErrClosed) {
		return errors.New("UDP guard did not reject an unkeyed write")
	}
	peer := conn.DAVE()
	if v := libdave.MaxSupportedProtocolVersion(); v < 1 || int(v) != peer.MaxSupportedProtocolVersion() {
		return fmt.Errorf("unsupported DAVE protocol version %d", v)
	}
	peer.SetChannelID(1)
	peer.OnSelectProtocolAck(1)
	if peer.Ready() {
		return errors.New("DAVE ready before MLS handshake")
	}
	if len(cb.keyPackage) == 0 {
		return errors.New("missing MLS key package")
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return err
	}
	// ExternalSender with an ephemeral public key and basic credential ID 3.
	sender := append(vector(pub), 0, 1, 1, 3)
	s := libdave.NewSession("", "")
	s.Init(1, 1, "1")
	s.SetExternalSender(sender)
	peer.OnDaveMLSExternalSenderPackage(sender)
	peer.AddUser("1")
	s.AddRecognizedUser("2")
	proposal, err := addProposal(key, cb.keyPackage)
	if err != nil {
		return err
	}
	// ProcessCommit consumes the leading commit and ignores the appended Welcome.
	commit := s.ProcessProposals(proposal)
	if len(commit) == 0 {
		return errors.New("DAVE failed to create MLS commit")
	}
	result := s.ProcessCommit(commit)
	if result.IsFailed() || result.IsIgnored() {
		return errors.New("MLS commit rejected")
	}
	// Loop back locally with independent ratchets for the same MLS member.
	enc := libdave.NewEncryptor()
	enc.SetKeyRatchet(s.GetKeyRatchet("1"))
	enc.SetPassthroughMode(false)
	dec := libdave.NewDecryptor()
	dec.TransitionToKeyRatchet(s.GetKeyRatchet("1"))
	dec.TransitionToPassthroughMode(false)
	if err := roundTrip(enc, dec); err != nil {
		return err
	}
	welcome, err := welcomeFor(commit, cb.keyPackage)
	if err != nil {
		return err
	}
	const transition = 1
	peer.OnDaveMLSWelcome(transition, welcome)
	if cb.ready != transition || peer.Ready() {
		return errors.New("unexpected readiness after MLS Welcome")
	}
	peer.OnDaveExecuteTransition(transition)
	if !peer.Ready() {
		return errors.New("DAVE peer not ready after MLS transition")
	}
	// Use only member 2's ratchet when authenticating its outbound frames.
	receiver := libdave.NewDecryptor()
	receiver.TransitionToKeyRatchet(s.GetKeyRatchet("2"))
	receiver.TransitionToPassthroughMode(false)
	return exchange(peer, enc, receiver)
}

func roundTrip(enc *libdave.Encryptor, dec *libdave.Decryptor) error {
	const audio = libdave.MediaTypeAudio
	const ssrc = 1
	frame := []byte{0xf8, 0xff, 0xfe} // Opus silence
	enc.AssignSsrcToCodec(ssrc, libdave.CodecOpus)
	ciphertext := make([]byte, enc.GetMaxCiphertextByteSize(audio, len(frame)))
	n, err := enc.Encrypt(audio, ssrc, frame, ciphertext)
	if err != nil {
		return fmt.Errorf("DAVE encrypt: %w", err)
	}
	if n <= len(frame) || n > len(ciphertext) || enc.GetStats(audio).EncryptSuccessCount != 1 {
		return errors.New("DAVE did not encrypt the Opus frame")
	}
	plaintext := make([]byte, dec.GetMaxPlaintextByteSize(audio, n))
	m, err := dec.Decrypt(audio, ciphertext[:n], plaintext)
	if err != nil {
		return fmt.Errorf("DAVE decrypt: %w", err)
	}
	if m != len(frame) || !bytes.Equal(plaintext[:m], frame) || dec.GetStats(audio).DecryptSuccessCount != 1 {
		return errors.New("DAVE did not recover the Opus frame")
	}
	return nil
}

// vector encodes an MLS variable-length vector (RFC 9420 §2.1.2).
func vector(b []byte) []byte {
	if len(b) < 64 {
		return append([]byte{byte(len(b))}, b...)
	}
	if len(b) >= 1<<14 {
		return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))|0x80000000), b...)
	}
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(b))|0x4000), b...)
}

// addProposal signs a single MLS 1.0 public Add proposal as external sender 0.
func addProposal(key *ecdsa.PrivateKey, pkg []byte) ([]byte, error) {
	content := vector(binary.BigEndian.AppendUint64(nil, 1)) // group ID equals channel ID
	content = binary.BigEndian.AppendUint64(content, 0)      // initial epoch
	content = append(content, 2, 0, 0, 0, 0)                 // external sender, index 0
	content = append(content, 0, 2, 0, 1)                    // empty authenticated data, proposal, Add
	content = append(content, pkg...)
	// Protocol version and wire format prefix both FramedContentTBS and MLSMessage.
	msg := append([]byte{0, 1, 0, 1}, content...)
	digest := sha256.Sum256(append(vector([]byte("MLS 1.0 FramedContentTBS")), vector(msg)...))
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		return nil, err
	}
	// The leading zero selects append mode for the proposal list.
	return append([]byte{0}, vector(append(msg, vector(sig)...))...), nil
}

// welcomeFor finds the single recipient's KeyPackageRef (RFC 9420 §5.2)
// in libdave's concatenated Commit and Welcome. Suite 2 uses SHA-256 and
// this one-member EncryptedGroupSecrets list has a two-byte vector length.
func welcomeFor(commit, pkg []byte) ([]byte, error) {
	ref := sha256.Sum256(append(vector([]byte("MLS 1.0 KeyPackage Reference")), vector(pkg)...))
	i := bytes.Index(commit, vector(ref[:]))
	if i < 4 || binary.BigEndian.Uint16(commit[i-4:]) != 2 || commit[i-2]>>6 != 1 {
		return nil, errors.New("missing MLS Welcome for DAVE peer")
	}
	return commit[i-4:], nil
}

// exchange verifies both directions with independent MLS members, then
// attempts to disable encryption on the established connection.
func exchange(peer godave.Session, enc *libdave.Encryptor, dec *libdave.Decryptor) error {
	const audio = libdave.MediaTypeAudio
	frame := []byte{0xf8, 0xff, 0xfe}
	peer.AssignSsrcToCodec(2, godave.CodecOpus)
	out := make([]byte, peer.MaxEncryptedFrameSize(len(frame)))
	n, err := peer.Encrypt(2, frame, out)
	if err != nil || n <= len(frame) || n > len(out) {
		return fmt.Errorf("DAVE outbound encryption failed (size %d, error %v)", n, err)
	}
	plain := make([]byte, dec.GetMaxPlaintextByteSize(audio, n))
	m, err := dec.Decrypt(audio, out[:n], plain)
	if err != nil || m != len(frame) || !bytes.Equal(plain[:m], frame) {
		return errors.New("MLS member failed to decrypt DAVE Opus")
	}

	// Use distinct packets so replay detection cannot satisfy a negative check.
	inbound := func() ([]byte, error) {
		buf := make([]byte, enc.GetMaxCiphertextByteSize(audio, len(frame)))
		n, err := enc.Encrypt(audio, 1, frame, buf)
		if err != nil {
			return nil, fmt.Errorf("MLS member encrypt: %w", err)
		}
		if n <= len(frame) || n > len(buf) {
			return nil, errors.New("MLS member failed to encrypt Opus")
		}
		return buf[:n], nil
	}
	in, err := inbound()
	if err != nil {
		return err
	}
	plain = make([]byte, peer.MaxDecryptedFrameSize("1", len(in)))
	m, err = peer.Decrypt("1", in, plain)
	if err != nil || m != len(frame) || !bytes.Equal(plain[:m], frame) {
		return fmt.Errorf("DAVE inbound decryption failed (size %d, error %v)", m, err)
	}

	in, err = inbound()
	if err != nil {
		return err
	}
	in[0] ^= 1
	plain = make([]byte, peer.MaxDecryptedFrameSize("1", len(in)))
	if m, err := peer.Decrypt("1", in, plain); m != 0 || err == nil {
		return errors.New("DAVE accepted tampered Opus")
	}

	in, err = inbound()
	if err != nil {
		return err
	}
	plain = make([]byte, peer.MaxDecryptedFrameSize("1", len(in)))
	peer.OnDavePrepareTransition(2, 0)
	if peer.Ready() {
		return errors.New("DAVE remained ready during downgrade")
	}
	peer.OnDaveExecuteTransition(2)
	if peer.Ready() {
		return errors.New("DAVE remained ready after downgrade")
	}
	if n, err := peer.Encrypt(2, frame, out); n != 0 || err == nil {
		return errors.New("DAVE allowed encryption after downgrade")
	}
	if m, err := peer.Decrypt("1", in, plain); m != 0 || err == nil {
		return errors.New("DAVE allowed decryption after downgrade")
	}
	return nil
}
