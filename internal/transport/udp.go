package transport

import (
	"context"
	"net"
	"sync"

	"github.com/disgoorg/disgo/voice"
)

// DisGo locks the socket pointer but writes the RTP header, SSRC, buffers
// and encrypter outside that lock. Serialize the entire outbound operation.
type udp struct {
	voice.UDPConn
	mu            sync.Mutex
	opened, keyed bool
}

func (u *udp) Open(ctx context.Context, ip string, port int, ssrc uint32) (string, int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.opened {
		if err := u.closeLocked(); err != nil {
			return "", 0, err
		}
	}
	host, p, err := u.UDPConn.Open(ctx, ip, port, ssrc)
	if err != nil {
		// Discovery can fail after dialing.
		_ = u.UDPConn.Close()
		return "", 0, err
	}
	u.opened = true
	return host, p, nil
}

func (u *udp) SetSecretKey(mode voice.EncryptionMode, key []byte) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.opened {
		return net.ErrClosed
	}
	err := u.UDPConn.SetSecretKey(mode, key)
	u.keyed = err == nil
	return err
}

func (u *udp) Write(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.keyed {
		return 0, net.ErrClosed
	}
	return u.UDPConn.Write(p)
}

func (u *udp) Close() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.closeLocked()
}

func (u *udp) closeLocked() error {
	if !u.opened {
		return nil
	}
	u.opened, u.keyed = false, false
	return u.UDPConn.Close()
}
