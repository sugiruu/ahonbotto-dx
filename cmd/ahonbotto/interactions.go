package main

import (
	"context"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type interaction interface {
	GuildID() *snowflake.ID
	CreateMessage(discord.MessageCreate, ...rest.RequestOpt) error
}

func (w *workers) interactions(handle func(context.Context, *events.ApplicationCommandInteractionCreate) error) func(*events.ApplicationCommandInteractionCreate) {
	return func(e *events.ApplicationCommandInteractionCreate) {
		w.dispatch(e, func(ctx context.Context) error { return handle(ctx, e) })
	}
}

func (w *workers) components(handle func(context.Context, *events.ComponentInteractionCreate) error) func(*events.ComponentInteractionCreate) {
	return func(e *events.ComponentInteractionCreate) {
		w.dispatch(e, func(ctx context.Context) error { return handle(ctx, e) })
	}
}

// dispatch shares guild and global limits across commands and components.
// Busy replies have a separate budget so slow replies cannot stall the gateway.
func (w *workers) dispatch(e interaction, handle func(context.Context) error) {
	const maxActive, perGuild, maxBusy = 32, 4, 4
	id := e.GuildID()
	if id == nil || *id == 0 {
		return
	}
	guild := *id
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.ctx.Err() != nil {
		return
	}
	if w.active >= maxActive || w.guilds[guild] >= perGuild {
		if w.busy >= maxBusy {
			return
		}
		w.busy++
		w.launchLocked("busy response", func(ctx context.Context) error {
			defer func() {
				w.mu.Lock()
				w.busy--
				w.mu.Unlock()
			}()
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			return e.CreateMessage(discord.MessageCreate{
				Content:         "Bot ocupado. Tente novamente em instantes.",
				Flags:           discord.MessageFlagEphemeral,
				AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}},
			}, rest.WithCtx(ctx))
		})
		return
	}
	if w.guilds == nil {
		w.guilds = make(map[snowflake.ID]int)
	}
	w.active++
	w.guilds[guild]++
	w.launchLocked("interaction", func(ctx context.Context) error {
		defer func() {
			w.mu.Lock()
			w.active--
			w.guilds[guild]--
			if w.guilds[guild] == 0 {
				delete(w.guilds, guild)
			}
			w.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		return handle(ctx)
	})
}
