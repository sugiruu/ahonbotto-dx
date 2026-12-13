package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"ahonbotto-dx/internal/player"
	"ahonbotto-dx/internal/text"
	"ahonbotto-dx/resources"
	"github.com/disgoorg/disgo/bot"
	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type request struct {
	guild, channel, user, id, name, avatar string
	observe                                func(player.Event)
	currentVoice, currentBot               func() string
	options                                map[string]d.SlashCommandOption
}

const playHint = "Use /play para buscar ou adicionar um vídeo à fila."

var invalid = errors.New("invalid command options")

// Decode raw option values defensively. DisGo's convenience getters panic on
// mismatched types, which can occur while an old command schema is cached.
func option[T string | bool | int](r request, name string, def T) (T, error) {
	o, ok := r.options[name]
	if !ok {
		return def, nil
	}
	var value T
	if bytes.Equal(o.Value, []byte("null")) || json.Unmarshal(o.Value, &value) != nil {
		return def, invalid
	}
	return value, nil
}

func caller(e d.Interaction, client *bot.Client) (request, error) {
	gid := e.GuildID()
	if gid == nil || *gid == 0 || e.Channel().MessageChannel == nil || e.Channel().ID() == 0 || e.Member() == nil || e.User().ID == 0 || e.ID() == 0 {
		return request{}, invalid
	}
	r := request{guild: gid.String(), channel: e.Channel().ID().String(), user: e.User().ID.String(), id: e.ID().String()}

	guild, user := *gid, e.User().ID
	r.currentVoice = func() string {
		if client.ID() == 0 {
			return ""
		}
		return cachedChannel(client, guild, user)
	}
	r.currentBot = func() string { return cachedChannel(client, guild, client.ID()) }
	return r, nil
}

func decode(e *events.ApplicationCommandInteractionCreate, data d.SlashCommandInteractionData) (request, error) {
	client := e.Client()
	r, err := caller(&e.ApplicationCommandInteraction, client)
	if err != nil {
		return r, err
	}
	r.name, r.options = data.CommandName(), data.Options
	r.avatar = e.User().EffectiveAvatarURL()
	if r.name == "about" {
		if self, ok := client.Caches.SelfUser(); ok {
			r.avatar = self.EffectiveAvatarURL()
		}
	}
	if r.name == "avatar" {
		id, err := option(r, "user", "")
		if err != nil {
			return r, err
		}
		if id != "" {
			target, err := snowflake.Parse(id)
			user, ok := data.Resolved.Users[target]
			if err != nil || !ok || target == 0 {
				return r, invalid
			}
			r.avatar = user.EffectiveAvatarURL()
		}
	}
	return r, nil
}

func message(response text.Response) (d.MessageUpdate, error) {
	m := d.MessageUpdate{AllowedMentions: &d.AllowedMentions{Parse: []d.AllowedMentionType{}}}
	if response.Content != "" {
		m.Content = &response.Content
	}
	if response.Title != "" || response.Description != "" || response.ImageURL != "" {
		embed := d.Embed{Title: response.Title, Description: response.Description, URL: response.URL, Color: 0x1882ac}
		if response.ImageURL != "" {
			embed.Image = &d.EmbedResource{URL: response.ImageURL}
		}
		if response.ThumbnailURL != "" {
			embed.Thumbnail = &d.EmbedResource{URL: response.ThumbnailURL}
		}
		m.Embeds = &[]d.Embed{embed}
	}
	if response.Attachment != "" {
		data, err := resources.FS.ReadFile("images/" + response.Attachment)
		if err != nil {
			return m, err
		}
		m.Files = []*d.File{d.NewFile(response.Attachment, "Karen", bytes.NewReader(data))}
	}
	return m, nil
}

// privatePlayback keeps track details out of the public text channel.
// Discord fixes reply visibility when the interaction is deferred.
func privatePlayback(name string) bool {
	switch name {
	case "play", "player", "search", "queue", "select", "playing", "pause", "autoplay", "next", "stop":
		return true
	}
	_, clip := clips[name]
	return clip
}

// Interaction defers a slash command before doing any blocking work, then edits
// the original reply. It ignores other interaction types and returns both
// command and delivery errors when applicable.
func (h *Handler) Interaction(ctx context.Context, e *events.ApplicationCommandInteractionCreate) error {
	data, ok := e.Data.(d.SlashCommandInteractionData)
	if !ok {
		return nil
	}
	if err := e.DeferCreateMessage(privatePlayback(data.CommandName()), rest.WithCtx(ctx)); err != nil {
		return err
	}
	r, err := decode(e, data)
	target := responseTarget{e.Client().Rest, e.ApplicationID(), e.Token()}
	var confirmed func()
	r.observe, confirmed = h.failureNotice(target)
	defer confirmed()
	var reply result
	if err == nil {
		work, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		_, legacyVideo := r.options["video"]
		switch {
		case r.name == "search", r.name == "select", r.name == "queue" && legacyVideo:
			reply, err = say(playHint)
		case r.name == "playing":
			reply, err = say("Use /player para ver e controlar a reprodução.")
		default:
			reply, err = h.handle(work, r)
		}
	}
	return h.deliver(ctx, target, r, reply, err, false)
}

func (r request) argument(key string) (string, error) {
	value, err := option(r, key, "")
	if err != nil || strings.TrimSpace(value) == "" || len([]rune(value)) > 500 {
		return "", fmt.Errorf("%w: %s", invalid, key)
	}
	return value, nil
}
