package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
)

func commandEvent(t *testing.T, guild int, respond events.InteractionResponderFunc) *events.ApplicationCommandInteractionCreate {
	t.Helper()
	e := &events.ApplicationCommandInteractionCreate{Respond: respond}
	raw := fmt.Sprintf(`{"type":2,"application_id":"21","guild_id":"%d","id":"22","data":{"type":1,"name":"play"}}`, guild)
	if err := json.Unmarshal([]byte(raw), &e.ApplicationCommandInteraction); err != nil {
		t.Fatal(err)
	}
	return e
}

func componentEvent(t *testing.T, guild int, respond events.InteractionResponderFunc) *events.ComponentInteractionCreate {
	t.Helper()
	e := &events.ComponentInteractionCreate{Respond: respond}
	raw := fmt.Sprintf(`{"type":3,"application_id":"21","guild_id":"%d","id":"23","data":{"component_type":2,"custom_id":"pause"}}`, guild)
	if err := json.Unmarshal([]byte(raw), &e.ComponentInteraction); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestBoundedInteractions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := workers{ctx: t.Context()}
		var commands, components, busy atomic.Int32
		release := make(chan struct{})
		block := func(ctx context.Context, count *atomic.Int32) error {
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != time.Minute {
				t.Error("expected one-minute interaction deadline")
			}
			count.Add(1)
			<-release
			return nil
		}
		command := w.interactions(func(ctx context.Context, _ *events.ApplicationCommandInteractionCreate) error {
			return block(ctx, &commands)
		})
		component := w.components(func(ctx context.Context, _ *events.ComponentInteractionCreate) error {
			return block(ctx, &components)
		})
		respond := func(kind d.InteractionResponseType, data d.InteractionResponseData, _ ...rest.RequestOpt) error {
			msg, ok := data.(d.MessageCreate)
			if kind != d.InteractionResponseTypeCreateMessage || !ok || msg.Flags != d.MessageFlagEphemeral || msg.Content == "" ||
				msg.AllowedMentions == nil || len(msg.AllowedMentions.Parse) != 0 {
				t.Error("expected private busy reply with mentions disabled")
			}
			busy.Add(1)
			<-release
			return nil
		}
		emit := func(guild int) {
			command(commandEvent(t, guild, respond))
			component(componentEvent(t, guild, respond))
		}
		check := func(each, replies int32) {
			t.Helper()
			synctest.Wait()
			if commands.Load() != each || components.Load() != each || busy.Load() != replies {
				t.Errorf("commands %d components %d busy %d, want %d of each and %d busy", commands.Load(), components.Load(), busy.Load(), each, replies)
			}
		}
		emit(0)
		check(0, 0)
		emit(1)
		emit(1)
		for range 20 {
			go command(commandEvent(t, 1, respond))
			go component(componentEvent(t, 1, respond))
		}
		check(2, 4)
		for g := 2; g <= 70; g++ {
			emit(g)
		}
		check(16, 4)
		close(release)
		synctest.Wait()
		emit(1)
		w.wait()
		check(17, 4)
		emit(1)
		check(17, 4)
		if w.active != 0 || w.busy != 0 || len(w.guilds) != 0 {
			t.Error("shutdown retained interaction reservations")
		}
	})
}

func TestShutdownDrainsComponentsAndBusyReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		w := workers{ctx: ctx}
		var canceled atomic.Int32
		component := w.components(func(ctx context.Context, _ *events.ComponentInteractionCreate) error {
			<-ctx.Done()
			canceled.Add(1)
			return ctx.Err()
		})
		release := make(chan struct{})
		reply := func(d.InteractionResponseType, d.InteractionResponseData, ...rest.RequestOpt) error {
			<-release
			return nil
		}
		for range 5 {
			component(componentEvent(t, 1, reply))
		}
		synctest.Wait()
		cancel()
		component(componentEvent(t, 2, reply))
		done := make(chan struct{})
		go func() {
			w.wait()
			close(done)
		}()
		synctest.Wait()
		if canceled.Load() != 4 {
			t.Errorf("canceled %d components, want 4", canceled.Load())
		}
		select {
		case <-done:
			t.Error("shutdown returned before busy reply completed")
		default:
		}
		close(release)
		<-done
	})
}
