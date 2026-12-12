package main

import (
	"context"
	"log/slog"

	"ahonbotto-dx/internal/discord"
	"ahonbotto-dx/internal/markov"
	"github.com/disgoorg/disgo/events"
)

type messageJob struct {
	ctx     context.Context
	release context.CancelFunc
	event   *events.GuildMessageCreate
}

// inbox keeps messages from the same guild in arrival order and bounds the
// amount of pending work when SQLite or Discord is slow.
func (w *workers) inbox(svc *markov.Service) func(*events.GuildMessageCreate) {
	var queues [8]chan messageJob
	for i := range queues {
		queue := make(chan messageJob, 64)
		queues[i] = queue
		w.launch("message intake", func(ctx context.Context) error {
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case job := <-queue:
					if ctx.Err() != nil {
						job.release()
						return ctx.Err()
					}
					err := discord.Learn(job.ctx, svc, job.event)
					if err != nil && job.ctx.Err() == nil {
						slog.Warn("message processing failed")
					}
					job.release()
				}
			}
		})
	}
	return func(e *events.GuildMessageCreate) {
		if e.Message.Author.Bot {
			return
		}
		ctx, release, ok := svc.MessageContext(w.ctx, e.GuildID.String(), e.ChannelID.String())
		if !ok {
			return
		}
		// Skip the low worker and sequence bits of a Discord snowflake.
		queue := queues[(uint64(e.GuildID)>>22)%uint64(len(queues))]
		select {
		case queue <- messageJob{ctx, release, e}:
		case <-ctx.Done():
			release()
		}
	}
}
