package main

import (
	"context"
	"strconv"
	"testing"
	"testing/synctest"

	"ahonbotto-dx/internal/markov"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

// The first two guilds share a worker. The third can make progress independently.
const (
	inboxGuild    snowflake.ID = 1 << 22
	inboxNeighbor snowflake.ID = 9 << 22
	inboxOther    snowflake.ID = 2 << 22
	inboxChannel  snowflake.ID = 42
)

// inboxStore holds the first append so the tests can inspect a full queue.
// Toggle reuses the same chain ID across successive subscriptions.
type inboxStore struct {
	markov.Store
	enabled map[string]bool
	resume  chan struct{}
	writes  chan markov.Sentence
	first   context.Context
}

func (s *inboxStore) Toggle(_ context.Context, guild, channel string) (markov.Chain, error) {
	s.enabled[guild] = !s.enabled[guild]
	id, err := strconv.ParseInt(guild, 10, 64)
	return markov.Chain{ID: id, Guild: guild, Channel: channel, Enabled: s.enabled[guild]}, err
}

func (s *inboxStore) Append(ctx context.Context, _ markov.Chain, batch []markov.Sentence, _ int) error {
	if batch[0].ID == "1" {
		s.first = ctx
		<-s.resume
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, row := range batch {
		s.writes <- row
	}
	return nil
}

func (s *inboxStore) release() {
	select {
	case <-s.resume:
	default:
		close(s.resume)
	}
}

func inboxEvent(guild, id snowflake.ID) *events.GuildMessageCreate {
	return &events.GuildMessageCreate{GenericGuildMessage: &events.GenericGuildMessage{
		GuildID: guild, ChannelID: inboxChannel, MessageID: id,
		Message: discord.Message{GuildID: &guild, ChannelID: inboxChannel, ID: id, Content: "synthetic message"},
	}}
}

type inboxFixture struct {
	store  *inboxStore
	svc    *markov.Service
	send   func(*events.GuildMessageCreate)
	cancel context.CancelFunc
	jobs   *workers
}

func (f *inboxFixture) toggle(t *testing.T, guild snowflake.ID) {
	t.Helper()
	if _, err := f.svc.Toggle(t.Context(), guild.String(), inboxChannel.String()); err != nil {
		t.Fatal(err)
	}
}

// fullInbox blocks one append and fills all 64 pending slots behind it.
func fullInbox(t *testing.T) *inboxFixture {
	t.Helper()
	store := &inboxStore{enabled: make(map[string]bool), resume: make(chan struct{}), writes: make(chan markov.Sentence, 128)}
	svc := markov.New(store, nil, markov.Config{DisableRandomReplies: true})
	ctx, cancel := context.WithCancel(t.Context())
	jobs := &workers{ctx: ctx}
	t.Cleanup(func() {
		cancel()
		store.release()
		jobs.wait()
	})
	f := &inboxFixture{store, svc, jobs.inbox(svc), cancel, jobs}
	f.toggle(t, inboxGuild)
	f.toggle(t, inboxNeighbor)
	f.toggle(t, inboxOther)
	f.send(inboxEvent(inboxGuild, 1))
	synctest.Wait()
	if store.first == nil {
		t.Fatal("first message did not reach the store")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for id := snowflake.ID(2); id <= 65; id++ {
			f.send(inboxEvent(inboxNeighbor, id))
		}
	}()
	synctest.Wait()
	select {
	case <-done:
	default:
		t.Fatal("queue blocked before accepting 64 pending messages")
	}
	if len(store.writes) != 0 {
		t.Fatal("queued messages bypassed the blocked worker")
	}
	return f
}

func (f *inboxFixture) blockedSend(t *testing.T) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.send(inboxEvent(inboxNeighbor, 66))
	}()
	synctest.Wait()
	select {
	case <-done:
		t.Fatal("send returned while the queue was full")
	default:
	}
	return done
}

func (s *inboxStore) wantWrite(t *testing.T, id int) {
	t.Helper()
	select {
	case row := <-s.writes:
		if row.ID != strconv.Itoa(id) {
			t.Fatalf("got message %s, want %d", row.ID, id)
		}
	default:
		t.Fatalf("missing message %d", id)
	}
}

func TestInboxBoundedOrdering(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := fullInbox(t)
		done := f.blockedSend(t)
		f.send(inboxEvent(inboxOther, 67))
		synctest.Wait()
		f.store.wantWrite(t, 67)

		f.store.release()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("sender still blocked after queue drained")
		}
		for id := 1; id <= 66; id++ {
			f.store.wantWrite(t, id)
		}
		if f.store.first.Err() == nil {
			t.Fatal("completed job context was not released")
		}
	})
}

func TestInboxFiltersBeforeEnqueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := fullInbox(t)
		bot := inboxEvent(inboxNeighbor, 70)
		bot.Message.Author.Bot = true
		wrong := inboxEvent(inboxNeighbor, 71)
		wrong.ChannelID, wrong.Message.ChannelID = 43, 43
		unknown := inboxEvent(17<<22, 72)
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.send(bot)
			f.send(wrong)
			f.send(unknown)
		}()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("filtered event waited for queue space")
		}
	})
}

func TestInboxDisableReenable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := fullInbox(t)
		done := f.blockedSend(t)
		f.toggle(t, inboxNeighbor)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("disable did not unblock the sender")
		}
		f.send(inboxEvent(inboxNeighbor, 67))
		f.toggle(t, inboxNeighbor)
		f.store.release()
		f.send(inboxEvent(inboxNeighbor, 68))
		synctest.Wait()
		f.store.wantWrite(t, 1)
		f.store.wantWrite(t, 68)
		if len(f.store.writes) != 0 {
			t.Fatal("old subscription wrote after re-enable")
		}
	})
}

func TestInboxShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := fullInbox(t)
		done := f.blockedSend(t)
		f.cancel()
		// Hold the worker until cancellation has propagated to every job.
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("shutdown left a blocked sender")
		}
		if f.store.first.Err() == nil {
			t.Fatal("shutdown left the active append uncanceled")
		}
		f.store.release()
		f.jobs.wait()
		if len(f.store.writes) != 0 {
			t.Fatal("worker persisted canceled messages")
		}
	})
}
