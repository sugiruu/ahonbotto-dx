// Package transport guards DisGo voice joins and outbound audio.
package transport

import (
	"context"
	"slices"
	"sync"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/godave"
	"github.com/disgoorg/snowflake/v2"
)

// Guard wraps a voice manager for safe shutdown. Install it before opening
// the gateway and drain workers that create connections before calling Close.
func Guard(m voice.Manager) voice.Manager { return guardedManager{m} }

type guardedManager struct{ voice.Manager }

// Close snapshots connections under the SDK lock. Closing a connection
// removes it from the manager, which needs the same lock.
func (m guardedManager) Close(ctx context.Context) {
	for _, conn := range slices.Collect(m.Conns()) {
		conn.Close(ctx)
	}
}

// Options installs per-connection guards. Keep the manager's DAVE session
// factory configured separately. Close a failed join before creating a new one.
func Options() []voice.ManagerConfigOpt {
	return []voice.ManagerConfigOpt{voice.WithConnCreateFunc(newConnection)}
}

func newConnection(guild, user snowflake.ID, update voice.StateUpdateFunc, remove func(), opts ...voice.ConnConfigOpt) voice.Conn {
	g := new(gateway)
	opts = append(opts, voice.WithConnGatewayCreateFunc(func(session godave.Session, event voice.EventHandlerFunc, closed voice.CloseHandlerFunc, cfg ...voice.GatewayConfigOpt) voice.Gateway {
		g.Gateway = voice.NewGateway(session, event, closed, cfg...)
		return g
	}), voice.WithUDPConnCreateFunc(func(session godave.Session, lookup voice.SsrcLookupFunc, cfg ...voice.UDPConnConfigOpt) voice.UDPConn {
		return &udp{UDPConn: voice.NewUDPConn(session, lookup, cfg...)}
	}))
	c := &connection{gateway: g, update: update}
	c.Conn = voice.NewConn(guild, user, c.updateState, func() {
		// A remote disconnect removes the connection without sending a leave.
		c.updateMu.Lock()
		c.left = true
		c.updateMu.Unlock()
		remove()
	}, opts...)
	return c
}

type connection struct {
	voice.Conn
	gateway  *gateway
	update   voice.StateUpdateFunc
	updateMu sync.Mutex
	left     bool
}

// DisGo's fresh-session retry calls the embedded Conn.Open directly.
// Serialize its state updates with the final leave and manager removal.
func (c *connection) updateState(ctx context.Context, guild snowflake.ID, ch *snowflake.ID, mute, deaf bool) error {
	c.updateMu.Lock()
	defer c.updateMu.Unlock()
	if c.left {
		return context.Canceled
	}
	if ch == nil {
		// A failed join still needs one leave after gateway cancellation.
		c.left = true
		return c.update(ctx, guild, nil, mute, deaf)
	}

	g := c.gateway
	g.mu.Lock()
	if g.closed || (g.join != nil && g.join.Err() != nil) {
		g.mu.Unlock()
		return context.Canceled
	}
	ctx, cancel := context.WithCancel(ctx)
	g.cancelUpdate = cancel
	g.mu.Unlock()
	defer func() {
		cancel()
		g.mu.Lock()
		g.cancelUpdate = nil
		g.mu.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.update(ctx, guild, ch, mute, deaf); err != nil {
		return err
	}
	return ctx.Err()
}

// DisGo dispatches Gateway.Open asynchronously with its own background
// timeout. Only tie the gateway to the caller while the join is pending.
func (c *connection) Open(ctx context.Context, ch snowflake.ID, mute, deaf bool) error {
	g := c.gateway
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return context.Canceled
	}
	if g.join != nil {
		g.mu.Unlock()
		return discord.ErrGatewayAlreadyConnected
	}
	g.join = ctx
	g.mu.Unlock()
	stop := context.AfterFunc(ctx, g.Close)
	err := ctx.Err()
	if err == nil {
		err = c.Conn.Open(ctx, ch, mute, deaf)
	}
	stop()
	g.mu.Lock()
	g.join = nil
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && g.closed {
		err = context.Canceled
	}
	if err != nil {
		g.closed = true
	}
	g.mu.Unlock()
	if err != nil {
		g.Close()
	}
	return err
}

func (c *connection) Close(ctx context.Context) {
	// Conn.Close sends a voice state update before closing its gateway.
	c.gateway.Close()
	c.Conn.Close(ctx)
}

type gateway struct {
	voice.Gateway
	mu           sync.Mutex
	join         context.Context
	cancel       context.CancelFunc
	cancelUpdate context.CancelFunc
	done         chan struct{}
	closed       bool
	once         sync.Once
}

func (g *gateway) Open(ctx context.Context, state voice.State) error {
	g.mu.Lock()
	if g.closed || (g.join != nil && g.join.Err() != nil) {
		g.mu.Unlock()
		return context.Canceled
	}
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		return err
	}
	if g.done != nil {
		g.mu.Unlock()
		return discord.ErrGatewayAlreadyConnected
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g.cancel = cancel
	g.done = make(chan struct{})
	g.mu.Unlock()

	err := g.Gateway.Open(ctx, state)
	g.mu.Lock()
	close(g.done)
	g.done = nil
	g.cancel = nil
	if g.closed {
		g.mu.Unlock()
		return context.Canceled
	}
	late := err == nil && ctx.Err() != nil
	if late {
		g.closed = true
		err = ctx.Err()
	}
	g.mu.Unlock()
	if late {
		g.Close()
	}
	return err
}

func (g *gateway) Close() {
	g.once.Do(func() {
		g.mu.Lock()
		g.closed = true
		done := g.done
		if g.cancelUpdate != nil {
			g.cancelUpdate()
		}
		if g.cancel != nil {
			g.cancel()
		}
		g.mu.Unlock()
		// Let the SDK finish installing any late socket before closing it.
		if done != nil {
			<-done
		}
		g.Gateway.Close()
	})
}
