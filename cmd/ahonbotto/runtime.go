package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"ahonbotto-dx/internal/audio"
	"ahonbotto-dx/internal/config"
	"ahonbotto-dx/internal/discord"
	"ahonbotto-dx/internal/markov"
	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	"ahonbotto-dx/internal/securevoice"
	"ahonbotto-dx/internal/smoke"
	"ahonbotto-dx/internal/storage"
	"ahonbotto-dx/internal/transport"
	"ahonbotto-dx/internal/youtube"
	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
)

// run owns the gateway, player and database until cancellation or terminal
// gateway failure. It drains handlers before stopping playback and closing storage.
func run(ctx context.Context, cfg config.Config) error {
	if err := smoke.CheckMedia(ctx); err != nil {
		return err
	}
	ctx, stopGateway := context.WithCancelCause(ctx)
	defer stopGateway(nil)
	logger := sdkLogger(os.Stderr)
	voiceOpts := append(securevoice.Options(), transport.Options()...)
	voiceOpts = append(voiceOpts, voice.WithDaveSessionLogger(logger))
	client, err := disgo.New(cfg.Token,
		bot.WithLogger(logger),
		bot.WithGatewayConfigOpts(
			gateway.WithCloseHandler(onClose(stopGateway)),
			gateway.WithIntents(gateway.IntentGuilds, gateway.IntentGuildVoiceStates,
				gateway.IntentGuildMessages, gateway.IntentMessageContent)),
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagVoiceStates, cache.FlagGuilds)),
		bot.WithVoiceManagerConfigOpts(voiceOpts...))
	if err != nil {
		return errors.New("cannot initialize Discord, check the network and DISCORD_TOKEN")
	}
	client.VoiceManager = transport.Guard(client.VoiceManager)
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client.Close(stop)
	}()
	return serve(ctx, cfg, client)
}

// serve loads persistent state before accepting events. The caller owns the client.
func serve(ctx context.Context, cfg config.Config, client *bot.Client) error {
	store, err := storage.Open(cfg.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	provider := youtube.New(cfg.YouTube, cfg.MaxBytes)
	library := media.New(provider, store, cfg.Cache, cfg.MaxBytes, 10*time.Minute)
	if err := library.Recover(ctx); err != nil {
		return err
	}
	p := player.New(audio.New(client, library), library)
	// Backend operations have their own deadlines. Wait for every worker
	// before closing the store and Discord client they still reference.
	defer p.Close(context.Background())
	learning := markov.New(store, discord.History{Client: client}, cfg.Markov)
	if err := learning.Load(ctx); err != nil {
		return fmt.Errorf("load Markov state: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	jobs := &workers{ctx: ctx}
	defer func() { cancel(); jobs.wait() }()
	h := discord.Handler{Player: p, Media: library, Markov: learning, Import: func(guild string) {
		jobs.launch("history import", func(ctx context.Context) error { return learning.Import(ctx, guild) })
	}}
	client.AddEventListeners(
		bot.NewListenerFunc(h.VoiceState),
		bot.NewListenerFunc(jobs.interactions(h.Interaction)),
		bot.NewListenerFunc(jobs.inbox(learning)))
	if err := client.OpenGateway(ctx); err != nil {
		if errors.Is(context.Cause(ctx), errDisconnected) {
			return errDisconnected
		}
		if ctx.Err() != nil {
			return nil
		}
		return errors.New("gateway connection failed, check token and enabled intents")
	}
	jobs.launch("Markov backfill", learning.Backfill)
	jobs.launch("cache maintenance", library.RunCleanup)
	slog.Info("gateway connected")
	<-ctx.Done()
	if errors.Is(context.Cause(ctx), errDisconnected) {
		return errDisconnected
	}
	return nil
}

// Prevent late gateway callbacks from adding work while the stores close.
type workers struct {
	ctx    context.Context
	mu     sync.Mutex
	wg     sync.WaitGroup
	closed bool
}

func (w *workers) launch(task string, fn func(context.Context) error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.ctx.Err() != nil {
		return
	}
	w.wg.Go(func() {
		if err := fn(w.ctx); err != nil && !errors.Is(err, context.Canceled) {
			// Provider URLs and interaction errors can contain secrets.
			slog.Warn("background task failed", "task", task, "kind", fmt.Sprintf("%T", err))
		}
	})
}

// wait stops admission before waiting so late callbacks cannot race shutdown.
func (w *workers) wait() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.wg.Wait()
}
