package main

import (
	"context"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// interactions reserves capacity before launching work. Overload replies have
// their own small budget so a slow Discord API cannot block gateway dispatch.
func (w *workers) interactions(handle func(context.Context, *events.ApplicationCommandInteractionCreate) error) func(*events.ApplicationCommandInteractionCreate) {
	const maxActive, perGuild = 32, 4
	var mu sync.Mutex
	active := 0
	guilds := make(map[snowflake.ID]int)
	busy := make(chan struct{}, 4)
	return func(e *events.ApplicationCommandInteractionCreate) {
		id := e.GuildID()
		if id == nil || *id == 0 {
			return
		}
		guild := *id
		mu.Lock()
		if active >= maxActive || guilds[guild] >= perGuild {
			mu.Unlock()
			select {
			case busy <- struct{}{}:
				w.launch("busy response", func(ctx context.Context) error {
					defer func() { <-busy }()
					ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
					defer cancel()
					return e.CreateMessage(discord.MessageCreate{Content: "Bot ocupado. Tente novamente em instantes.", Flags: discord.MessageFlagEphemeral}, rest.WithCtx(ctx))
				})
			default:
			}
			return
		}
		active++
		guilds[guild]++
		mu.Unlock()
		w.launch("interaction", func(ctx context.Context) error {
			defer func() {
				mu.Lock()
				active--
				guilds[guild]--
				if guilds[guild] == 0 {
					delete(guilds, guild)
				}
				mu.Unlock()
			}()
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			return handle(ctx, e)
		})
	}
}
