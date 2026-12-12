package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
)

// startGateway bounds both connection and handshake. READY may arrive before
// OpenGateway returns, and a new session can emit it again after a reconnect.
func startGateway(ctx context.Context, client *bot.Client) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	ready := make(chan struct{})
	signal := sync.OnceFunc(func() { close(ready) })
	listener := bot.NewListenerFunc(func(*events.Ready) { signal() })
	client.AddEventListeners(listener)
	defer client.RemoveEventListeners(listener)

	err := client.OpenGateway(ctx)
	if err == nil {
		select {
		case <-ready:
		case <-ctx.Done():
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("waiting for Discord gateway READY: %w", context.Cause(ctx))
	}
	if err != nil {
		return errors.New("gateway connection failed, check token and enabled intents")
	}
	return notifyReady(ctx)
}

// notifyReady sends one systemd readiness datagram when running under Type=notify.
// Go's unixgram addresses accept both filesystem paths and Linux @abstract names.
func notifyReady(ctx context.Context) error {
	socket := os.Getenv("NOTIFY_SOCKET")
	if socket == "" {
		return nil
	}
	if socket[0] != '/' && socket[0] != '@' {
		return errors.New("invalid NOTIFY_SOCKET address")
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unixgram", socket)
	if err != nil {
		return errors.New("cannot connect to NOTIFY_SOCKET")
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetWriteDeadline(deadline); err != nil {
			return errors.New("cannot set NOTIFY_SOCKET deadline")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := conn.Write([]byte("READY=1")); err != nil {
		return errors.New("cannot send readiness to NOTIFY_SOCKET")
	}
	return nil
}
