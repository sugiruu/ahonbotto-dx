package discord

import (
	"context"
	"errors"

	"ahonbotto-dx/internal/markov"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// History reads Discord message pages for Markov backfills.
type History struct{ Client *bot.Client }

var _ markov.History = History{}

func historyID(value string) (snowflake.ID, error) {
	id, err := snowflake.Parse(value)
	if err != nil || id == 0 || id.String() != value {
		return 0, errors.New("invalid history snowflake")
	}
	return id, nil
}

// Fetch returns at most 100 messages from a channel verified to belong to guild.
// An empty before starts at the newest message. Other cursors are exclusive.
func (h History) Fetch(ctx context.Context, guild, channel, before string, limit int) ([]markov.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	gid, err := historyID(guild)
	if err != nil {
		return nil, err
	}
	cid, err := historyID(channel)
	if err != nil {
		return nil, err
	}
	var cursor snowflake.ID
	if before != "" {
		cursor, err = historyID(before)
		if err != nil {
			return nil, err
		}
	}
	if limit <= 0 {
		return nil, nil
	}

	// REST messages can omit guild_id. Verify the stored channel binding
	// before requesting any content, including during startup restores.
	ch, err := h.Client.Rest.GetChannel(cid, rest.WithCtx(ctx))
	if err != nil {
		return nil, err
	}
	gc, ok := ch.(discord.GuildChannel)
	if !ok || gc.ID() != cid || gc.GuildID() != gid {
		return nil, errors.New("history channel does not belong to guild")
	}
	page, err := h.Client.Rest.GetMessages(cid, 0, cursor, 0, min(limit, 100), rest.WithCtx(ctx))
	if err != nil {
		return nil, err
	}
	out := make([]markov.Message, 0, len(page))
	for _, m := range page {
		msg, err := learningMessage(gid, cid, m)
		if err != nil {
			return nil, err
		}
		if cursor == 0 || m.ID < cursor {
			out = append(out, msg)
		}
	}
	return out, nil
}

func learningMessage(guild, channel snowflake.ID, m discord.Message) (markov.Message, error) {
	if guild == 0 || channel == 0 || m.ID == 0 || m.ChannelID != channel || (m.GuildID != nil && *m.GuildID != guild) {
		return markov.Message{}, errors.New("invalid message identity or guild channel")
	}
	return markov.Message{
		Guild: guild.String(), Channel: channel.String(), ID: m.ID.String(),
		Text: m.Content, Timestamp: m.CreatedAt.UnixMilli(),
		Bot: m.Author.Bot, Embeds: len(m.Embeds) > 0,
	}, nil
}

// Learn processes one guild event synchronously, including any generated reply.
func Learn(ctx context.Context, svc *markov.Service, e *events.GuildMessageCreate) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.MessageID != e.Message.ID {
		return errors.New("inconsistent guild message ID")
	}
	msg, err := learningMessage(e.GuildID, e.ChannelID, e.Message)
	if err != nil {
		return err
	}
	reply, err := svc.Learn(ctx, msg)
	if err != nil || reply == "" {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = e.Client().Rest.CreateMessage(e.ChannelID, discord.MessageCreate{
		Content:         reply,
		AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}},
	}, rest.WithCtx(ctx))
	return err
}
