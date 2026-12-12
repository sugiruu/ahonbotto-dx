package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"

	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
)

func TestBoundedInteractions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		w := workers{ctx: ctx}
		var running, busy atomic.Int32
		release := make(chan struct{})
		dispatch := w.interactions(func(ctx context.Context, e *events.ApplicationCommandInteractionCreate) error {
			running.Add(1)
			defer running.Add(-1)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil
		})
		emit := func(guild int) {
			e := new(events.ApplicationCommandInteractionCreate)
			raw := fmt.Sprintf(`{"type":2,"application_id":"21","guild_id":"%d","id":"22","data":{"type":1,"name":"search"}}`, guild)
			if err := json.Unmarshal([]byte(raw), &e.ApplicationCommandInteraction); err != nil {
				t.Fatal(err)
			}
			e.Respond = func(kind d.InteractionResponseType, data d.InteractionResponseData, _ ...rest.RequestOpt) error {
				msg, ok := data.(d.MessageCreate)
				if !ok || msg.Flags != d.MessageFlagEphemeral || msg.Content == "" {
					t.Error("expected private busy reply")
				}
				busy.Add(1)
				<-release
				return nil
			}
			dispatch(e)
		}
		for range 50 {
			emit(1)
		}
		synctest.Wait()
		if running.Load() != 4 || busy.Load() != 4 {
			t.Fatalf("one guild: active %d busy %d", running.Load(), busy.Load())
		}
		for g := 2; g <= 70; g++ {
			emit(g)
		}
		synctest.Wait()
		if running.Load() != 32 || busy.Load() != 4 {
			t.Fatalf("global: active %d busy %d", running.Load(), busy.Load())
		}
		close(release)
		synctest.Wait()
		if running.Load() != 0 {
			t.Fatal("workers did not drain")
		}
		emit(1)
		w.wait()
		if busy.Load() != 4 {
			t.Fatal("capacity was not restored")
		}
	})
}
