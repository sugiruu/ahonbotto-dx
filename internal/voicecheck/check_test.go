package voicecheck

import (
	"strings"
	"testing"

	"ahonbotto-dx/internal/securevoice"
	"ahonbotto-dx/internal/transport"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave/golibdave"
	"github.com/disgoorg/godave/libdave"
)

func TestCheck(t *testing.T) {
	if err := Check(); err != nil {
		t.Fatal(err)
	}
}

func TestRejectPassthrough(t *testing.T) {
	enc := libdave.NewEncryptor()
	enc.SetPassthroughMode(true)
	dec := libdave.NewDecryptor()
	dec.TransitionToPassthroughMode(true)
	if err := roundTrip(enc, dec); err == nil {
		t.Fatal("plaintext passthrough passed the encryption check")
	}
}

func TestRejectUnguardedSession(t *testing.T) {
	opts := append(transport.Options(), voice.WithDaveSessionCreateFunc(golibdave.NewSession))
	if err := check(opts); err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected downgrade failure with bare GoDave, got %v", err)
	}
}

func TestRejectUnguardedTransport(t *testing.T) {
	if err := check(securevoice.Options()); err == nil || !strings.Contains(err.Error(), "UDP") {
		t.Fatalf("expected unguarded UDP failure, got %v", err)
	}
}
