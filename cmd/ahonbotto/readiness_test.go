package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"ahonbotto-dx/internal/config"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
)

func TestGatewayWaitsForReady(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	synctest.Test(t, func(t *testing.T) {
		client := startupClient(func(context.Context) error { return nil })
		done := make(chan error, 1)
		go func() { done <- startGateway(t.Context(), client) }()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("startup returned before READY: %v", err)
		default:
		}
		client.EventManager.DispatchEvent(&events.Ready{})
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestGatewayStartupTimeout(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	for _, phase := range []string{"open", "ready"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client := startupClient(func(ctx context.Context) error {
					if phase == "open" {
						<-ctx.Done()
						return ctx.Err()
					}
					return nil
				})
				if err := startGateway(t.Context(), client); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("want startup timeout, got %v", err)
				}
			})
		})
	}
}

func TestGatewayCanceledBeforeReady(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		client := startupClient(func(context.Context) error { return nil })
		done := make(chan error, 1)
		go func() { done <- startGateway(ctx, client) }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("want cancellation, got %v", err)
		}
	})
}

func TestGatewayNotify(t *testing.T) {
	for _, kind := range []string{"path", "abstract"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "notify")
			if kind == "abstract" {
				if runtime.GOOS != "linux" {
					t.Skip("Linux abstract socket")
				}
				path = "@" + path
			}
			t.Setenv("NOTIFY_SOCKET", path)
			socket, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
			if err != nil {
				t.Fatal(err)
			}
			defer socket.Close()
			ctx, cancel := context.WithCancel(t.Context())
			canceled := startupClient(func(context.Context) error {
				cancel()
				return nil
			})
			if err := startGateway(ctx, canceled); !errors.Is(err, context.Canceled) {
				t.Fatalf("want cancellation, got %v", err)
			}
			assertNoNotification(t, socket)

			var client *bot.Client
			client = startupClient(func(context.Context) error {
				client.EventManager.DispatchEvent(&events.Ready{})
				client.EventManager.DispatchEvent(&events.Ready{})
				return nil
			})
			if err := startGateway(t.Context(), client); err != nil {
				t.Fatal(err)
			}
			if err := socket.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			var b [64]byte
			n, err := socket.Read(b[:])
			if err != nil || string(b[:n]) != "READY=1" {
				t.Fatalf("notification %q, err %v", b[:n], err)
			}
			client.EventManager.DispatchEvent(&events.Ready{})
			assertNoNotification(t, socket)
		})
	}
}

func assertNoNotification(t *testing.T, socket *net.UnixConn) {
	t.Helper()
	if err := socket.SetReadDeadline(time.Now().Add(10 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var buf [64]byte
	if n, err := socket.Read(buf[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("unexpected notification %q, err %v", buf[:n], err)
	}
}

func TestGatewayNotifyFailure(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", filepath.Join(t.TempDir(), "missing"))
	var client *bot.Client
	client = startupClient(func(context.Context) error {
		client.EventManager.DispatchEvent(&events.Ready{})
		return nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	cfg := config.Config{Database: ":memory:", Cache: filepath.Join(t.TempDir(), "cache")}
	if err := serve(ctx, cfg, client); err == nil {
		t.Fatal("ignored notification failure")
	}
}
