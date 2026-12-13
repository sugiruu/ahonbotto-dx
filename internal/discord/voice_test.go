package discord

import (
	"testing"

	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

func TestBotVoiceTransitions(t *testing.T) {
	f := newRouteFixture(t)
	r := routeRequest("play", "42", map[string]any{"query": "aaaaaaaaaaa", "times": 2})
	r.guild = "11"
	f.run(t, r)
	e, api, c := interactionEvent(t, "22", interactionGuild, `{"type":1,"name":"player"}`)
	old, next := snowflake.ID(42), snowflake.ID(43)
	c.botVoice = &next
	update := func(user snowflake.ID, previous, current *snowflake.ID) {
		f.VoiceState(&events.GuildVoiceStateUpdate{
			GenericGuildVoiceState: &events.GenericGuildVoiceState{GenericEvent: e.GenericEvent, VoiceState: d.VoiceState{GuildID: 11, UserID: user, ChannelID: current}},
			OldVoiceState:          d.VoiceState{GuildID: 11, UserID: user, ChannelID: previous},
		})
	}
	update(13, &old, &next)
	if f.Player.Playing("11").Channel != "42" {
		t.Fatal("moved on a member event")
	}
	update(21, &old, &next)
	update(21, &next, nil) // Superseded disconnect with the bot still cached in the new channel.
	if s := f.Player.Playing("11"); s.Channel != "43" || s.Queued != 1 {
		t.Fatalf("move: %+v", s)
	}
	c.voice = &next
	if err := f.Interaction(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if api.embed().Title != "Tocando · First" {
		t.Fatal("new channel not authorized")
	}
	c.botVoice = nil
	update(21, &next, nil)
	if s := f.Player.Playing("11"); s.Channel != "" || s.Queued != 0 || s.Current != nil {
		t.Fatalf("disconnect: %+v", s)
	}
}

func TestQueueCapacityReply(t *testing.T) {
	f := newRouteFixture(t)
	r := routeRequest("play", "42", map[string]any{"query": "aaaaaaaaaaa", "times": 100})
	f.run(t, r)
	if got := f.run(t, r); got.Content != "Limite de reprodução atingido. Tente novamente mais tarde." || f.Player.Playing("1").Queued != 99 {
		t.Fatal(got)
	}
}
