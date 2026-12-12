package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"ahonbotto-dx/internal/config"
	"ahonbotto-dx/internal/markov"
	"ahonbotto-dx/internal/storage"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type startupGateway struct {
	gateway.Gateway
	open func(context.Context) error
}

func (g startupGateway) Open(ctx context.Context) error { return g.open(ctx) }

type startupRest struct {
	rest.Rest
	sent chan string
}

func (r startupRest) CreateMessage(_ snowflake.ID, msg discord.MessageCreate, _ ...rest.RequestOpt) (*discord.Message, error) {
	r.sent <- msg.Content
	return &discord.Message{}, nil
}

func startupClient(open func(context.Context) error) *bot.Client {
	c := &bot.Client{Logger: slog.Default(), Gateway: startupGateway{open: open}}
	c.EventManager = bot.NewEventManager(c)
	return c
}

func TestStartupRestoresBeforeFirstEvent(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	cfg := config.Config{Database: filepath.Join(dir, "sqlite.db"), Cache: filepath.Join(dir, "cache"), Markov: markov.Config{Limit: 1, MinWords: 1, MaxWords: 1, MinIncrease: 100}}
	store, err := storage.Open(cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	chain, err := store.Toggle(ctx, "11", "12")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, chain, []markov.Sentence{{ID: "100", Timestamp: 1, Text: "old"}}, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	sent := make(chan string, 1)
	var client *bot.Client
	client = startupClient(func(ctx context.Context) error {
		e := inboxEvent(11, 101)
		e.GenericEvent = events.NewGenericEvent(client, 0, 0)
		e.ChannelID, e.Message.ChannelID = 12, 12
		e.Message.Content = "first"
		e.Message.CreatedAt = time.UnixMilli(2)
		client.EventManager.DispatchEvent(e)
		select {
		case reply := <-sent:
			if reply != "first" {
				t.Fatalf("unexpected reply %q", reply)
			}
			cancel()
		case <-ctx.Done():
			t.Fatal("first message lost")
		}
		return nil
	})
	client.Rest = startupRest{sent: sent}
	if err := serve(ctx, cfg, client); err != nil {
		t.Fatal(err)
	}
	store, err = storage.Open(cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, err := store.Sentences(t.Context(), chain.ID, 10)
	if err != nil || len(rows) != 1 || rows[0].ID != "101" {
		t.Fatal(rows, err)
	}
}

func TestGatewayStartupErrors(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")
	for _, cause := range []error{nil, context.Canceled, errDisconnected} {
		ctx, cancel := context.WithCancelCause(t.Context())
		client := startupClient(func(context.Context) error {
			if cause != nil {
				cancel(cause)
			}
			return errors.New("synthetic")
		})
		err := serve(ctx, config.Config{Database: ":memory:", Cache: filepath.Join(t.TempDir(), "cache")}, client)
		cancel(nil)
		if cause == nil && err == nil || cause == context.Canceled && err != nil || cause == errDisconnected && !errors.Is(err, cause) {
			t.Fatal(cause, err)
		}
	}
}
