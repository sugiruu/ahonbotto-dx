package discord

import (
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

func channelID(id *snowflake.ID) string {
	if id == nil || *id == 0 {
		return ""
	}
	return id.String()
}

func cachedChannel(client *bot.Client, guild, user snowflake.ID) string {
	if user == 0 {
		return ""
	}
	state, ok := client.Caches.VoiceState(guild, user)
	if !ok {
		return ""
	}
	return channelID(state.ChannelID)
}

// VoiceState applies bot moves and disconnects in gateway order. DisGo updates
// its voice cache before dispatch, so an event superseded there is stale.
func (h *Handler) VoiceState(e *events.GuildVoiceStateUpdate) {
	state := e.VoiceState
	client := e.Client()
	if state.GuildID == 0 || state.UserID == 0 || state.UserID != client.ID() {
		return
	}
	next := channelID(state.ChannelID)
	if cachedChannel(client, state.GuildID, state.UserID) != next {
		return
	}
	previous := channelID(e.OldVoiceState.ChannelID)
	if previous == "" && next == "" {
		previous = h.Player.Playing(state.GuildID.String()).Channel
	}
	h.Player.VoiceUpdate(state.GuildID.String(), previous, next)
}

// sharedVoice runs under the player lock. Missing or conflicting cache entries
// deny access while the bot is moving or reconnecting.
func (r request) sharedVoice() string {
	if r.currentVoice == nil || r.currentBot == nil {
		return ""
	}
	caller := r.currentVoice()
	if caller != "" && caller == r.currentBot() {
		return caller
	}
	return ""
}
