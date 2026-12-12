package markov

import "context"

// Each enablement has its own lifetime, even if SQLite reuses the chain ID.
type subscription struct {
	channel string
	ctx     context.Context
	cancel  context.CancelFunc
}

// reset replaces all data from the previous channel before publishing the new
// subscription. The caller either holds g.mu or owns an unpublished guild.
func (g *guildState) reset(chain Chain, rows []Sentence) {
	if old := g.active.Swap(nil); old != nil {
		old.cancel()
	}
	g.chain, g.rows, g.chance = chain, rows, 0
	g.model = model{}
	g.ids = nil
	if !chain.Enabled {
		return
	}
	g.ids = make(map[string]struct{}, len(rows))
	for _, row := range rows {
		g.ids[row.ID] = struct{}{}
		g.model.add(row)
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.active.Store(&subscription{chain.Channel, ctx, cancel})
}

// MessageContext scopes work to the current enablement of a guild channel.
// It returns false for inactive channels. Disabling learning cancels queued
// messages and pending deliveries even if the same channel is enabled again.
// The caller must release the context after processing the message.
func (s *Service) MessageContext(parent context.Context, guild, channel string) (context.Context, context.CancelFunc, bool) {
	g := s.state(guild)
	if g == nil || parent.Err() != nil {
		return nil, nil, false
	}
	sub := g.active.Load()
	if sub == nil || sub.channel != channel {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(sub.ctx)
	stop := context.AfterFunc(parent, cancel)
	return ctx, func() { stop(); cancel() }, true
}
